package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

var (
	ErrVaultDenied   = errors.New("vault grant unavailable")
	ErrVaultRevision = errors.New("vault selection revision conflict")
	ErrVaultInvalid  = errors.New("invalid vault selection")
)

// TopicVault reads operator status in a single database snapshot. A sandbox
// topic with no approval has revision zero, disabled auth, and no grants.
// This is operator status, not an agent discovery endpoint: it includes retired
// identities, which callers must not expose as usable grants.
func (s *Store) TopicVault(ctx context.Context, topicID string) (vault.Status, error) {
	return readValue(ctx, s, "TopicVault", func(tx *sql.Tx) (vault.Status, error) {
		return readTopicVault(ctx, tx, topicID, s.stamp())
	})
}

func readTopicVault(ctx context.Context, tx *sql.Tx, topicID, now string) (vault.Status, error) {
	status := vault.Status{Grants: []vault.Grant{}}
	var appliedJSON sql.NullString
	err := tx.QueryRowContext(
		ctx, `
		SELECT COALESCE(v.revision, 0), COALESCE(v.access_epoch, 0), COALESCE(v.enabled, 0), COALESCE(tv.archived, 0), n.hosts_json
		FROM topics t
		LEFT JOIN topic_vault v ON v.topic_id = t.id
		LEFT JOIN topic_vault_network_applied n ON n.topic_id = t.id
		LEFT JOIN topic_views tv ON tv.topic_id = t.id AND tv.node_id = t.node_id
		WHERE t.id = ?`, topicID,
	).Scan(&status.Revision, &status.AccessEpoch, &status.Enabled, &status.Archived, &appliedJSON)
	// The caller can only approve or inspect an existing topic.
	if errors.Is(err, sql.ErrNoRows) {
		return vault.Status{}, ErrVaultDenied
	}
	if err != nil {
		return vault.Status{}, fmt.Errorf("read topic vault status: %w", err)
	}
	var appliedHosts []string
	// No observation is no evidence of a vault contribution, not evidence that
	// a VM applied current config. Any nonempty desired contribution stays pending.
	if appliedJSON.Valid {
		if err := json.Unmarshal([]byte(appliedJSON.String), &appliedHosts); err != nil {
			return vault.Status{}, fmt.Errorf("decode applied vault network: %w", err)
		}
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, kind, name, host, identity_json, network_json, guest, retired, issued_until
		FROM topic_vault_grants
		WHERE topic_id = ? AND (retired = 0 OR issued_until > ?)
		ORDER BY kind, name, host, retired, id`, topicID, now)
	if err != nil {
		return vault.Status{}, fmt.Errorf("read topic vault grants: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var desiredHosts []string
	for rows.Next() {
		grant, err := scanVaultGrant(rows)
		if err != nil {
			return vault.Status{}, err
		}
		status.Grants = append(status.Grants, grant)
		// Only agent profiles contribute vault egress. A secret grant's hosts are
		// the project's own declared destinations, already in the sandbox policy.
		if status.Enabled && grant.Kind == vault.AgentGrant && !grant.Retired {
			desiredHosts = append(desiredHosts, grant.Network.Allow...)
		}
	}
	if err := rows.Err(); err != nil {
		return vault.Status{}, fmt.Errorf("read topic vault grants: %w", err)
	}
	slices.Sort(desiredHosts)
	status.NetworkPending = !slices.Equal(slices.Compact(desiredHosts), appliedHosts)
	return status, nil
}

// RecordVaultNetworkApplied records only the vault host contribution actually
// accepted by the VM manager, before preparation is reported ready. It is an
// observation, not an approval: hosts may differ from current desired hosts if
// an operator edited the selection while preparation was in flight.
//
// The owning node must supply the current lifecycle generation and operation ID.
// An empty operation ID cannot establish an observation, including on reattach.
// An opaque incarnation cannot order two observations under one operation: only
// identical retries are accepted there. A changed policy/incarnation needs a new
// hub-owned operation, never a guessed current ID on a restored VM.
func (s *Store) RecordVaultNetworkApplied(
	ctx context.Context, nodeID, topicID string, generation uint64,
	operationID, incarnation string, hosts []string,
) error {
	// The caller must supply a signed-range generation and nonempty observation
	// identities.
	if generation > math.MaxInt64 || strings.TrimSpace(operationID) == "" || strings.TrimSpace(incarnation) == "" {
		return fmt.Errorf("%w: applied network needs a signed-range generation, operation ID and incarnation", ErrVaultInvalid)
	}
	normalized, err := vault.NormalizeNetworkHosts(hosts)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrVaultInvalid, err)
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return fmt.Errorf("encode applied vault network: %w", err)
	}
	return s.write(ctx, "RecordVaultNetworkApplied", func(tx *sql.Tx) error {
		var current int
		err := tx.QueryRowContext(ctx, `
		SELECT 1 FROM topics t
		JOIN topic_lifecycles l ON l.topic_id = t.id
		JOIN topic_operations o ON o.topic_id = t.id
		WHERE t.id = ? AND t.node_id = ?
		AND l.generation = ? AND o.generation = ? AND o.id = ?`,
			topicID, nodeID, int64(generation), int64(generation), operationID).Scan(&current)
		// The caller cannot report another node's policy, a previous
		// generation or an older operation from a same-generation soft reset.
		if errors.Is(err, sql.ErrNoRows) {
			return ErrVaultDenied
		}
		if err != nil {
			return fmt.Errorf("authorize applied vault network: %w", err)
		}
		var previousGeneration uint64
		var previousOperation, previousIncarnation, previousHosts string
		err = tx.QueryRowContext(
			ctx, `
		SELECT generation, operation_id, incarnation, hosts_json
		FROM topic_vault_network_applied WHERE topic_id = ?`, topicID,
		).Scan(&previousGeneration, &previousOperation, &previousIncarnation, &previousHosts)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read previous applied vault network: %w", err)
		}
		if err == nil && previousGeneration == generation && previousOperation == operationID {
			// Node incarnations are opaque, not a clock. Never let a second report
			// silently replace this operation's already accepted observation.
			if previousIncarnation != incarnation || previousHosts != string(encoded) {
				return fmt.Errorf("%w: operation already reported a different vault network observation", ErrVaultDenied)
			}
			return nil // Exact retry; retain the time of the original observation.
		}
		if _, err := tx.ExecContext(ctx, `
		INSERT INTO topic_vault_network_applied
		(topic_id, generation, operation_id, incarnation, hosts_json, applied_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(topic_id) DO UPDATE SET
		generation = excluded.generation, operation_id = excluded.operation_id,
		incarnation = excluded.incarnation, hosts_json = excluded.hosts_json, applied_at = excluded.applied_at`,
			topicID, int64(generation), operationID, incarnation, string(encoded), s.stamp()); err != nil {
			return fmt.Errorf("record applied vault network: %w", err)
		}
		return nil
	})
}

// ValidateVaultRevision checks that a caller's revision and its successor fit
// the nonnegative SQLite signed integer range.
func ValidateVaultRevision(revision int64) error {
	if revision < 0 || revision == math.MaxInt64 {
		return fmt.Errorf("%w: revision out of range", ErrVaultInvalid)
	}
	return nil
}

// ReplaceTopicVault atomically replaces an operator-approved snapshot. Every
// successful edit increments revision, including an identical selection. Runtime
// identity, default-project or network changes get fresh grant IDs; provisioning
// changes do not. Removed IDs are never resurrected, even for the same identity.
//
// The broker must serialize this call with resolve/mint/record/deliver under its
// mutex. SQL transactions protect the approval itself, not an upstream Google call.
func (s *Store) ReplaceTopicVault(
	ctx context.Context, topicID string, revision int64, selection vault.Selection,
) (vault.Status, error) {
	if err := ValidateVaultRevision(revision); err != nil {
		return vault.Status{}, err
	}
	next, err := selection.ApprovedGrants()
	if err != nil {
		return vault.Status{}, fmt.Errorf("%w: %w", ErrVaultInvalid, err)
	}
	return writeValue(ctx, s, "ReplaceTopicVault", func(tx *sql.Tx) (vault.Status, error) {
		now := s.stamp()
		status, err := replaceTopicVault(ctx, tx, topicID, revision, selection.Enabled, next, now)
		if err != nil {
			return vault.Status{}, err
		}
		return status, nil
	})
}

// replaceTopicVault shares the caller's transaction so creation can commit its
// approvals together with the topic, lifecycle and first preparation operation.
// next has already passed ApprovedGrants validation.
func replaceTopicVault(
	ctx context.Context, tx *sql.Tx, topicID string, revision int64,
	enabled bool, next []vault.Grant, now string,
) (vault.Status, error) {
	current, err := readTopicVault(ctx, tx, topicID, now)
	if err != nil {
		return vault.Status{}, err
	}
	// Caller validation: cloud integrations require a project-backed sandbox;
	// an ad-hoc topic may only retain the disabled, empty selection.
	if enabled || len(next) > 0 {
		var project bool
		if err := tx.QueryRowContext(ctx, "SELECT project_id IS NOT NULL FROM topics WHERE id=?", topicID).Scan(&project); err != nil {
			return vault.Status{}, fmt.Errorf("read vault topic project: %w", err)
		}
		if !project {
			return vault.Status{}, fmt.Errorf("%w: ad-hoc topics cannot have vault approvals", ErrVaultInvalid)
		}
	}
	// A stale caller must not overwrite approvals made since its status read.
	if current.Revision != revision {
		return vault.Status{}, ErrVaultRevision
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO topic_vault (topic_id, revision, enabled) VALUES (?, ?, ?)
		ON CONFLICT(topic_id) DO UPDATE SET revision = excluded.revision, enabled = excluded.enabled`,
		topicID, revision+1, enabled); err != nil {
		return vault.Status{}, fmt.Errorf("replace topic vault status: %w", err)
	}
	// Retire first so unique current-name/host indexes hold throughout replacement.
	if _, err := tx.ExecContext(ctx,
		`UPDATE topic_vault_grants SET retired = 1 WHERE topic_id = ?`, topicID); err != nil {
		return vault.Status{}, fmt.Errorf("retire topic vault grants: %w", err)
	}
	for _, grant := range next {
		for _, old := range current.Grants {
			if !old.Retired && old.SameIdentity(grant) {
				grant.ID = old.ID
				break
			}
		}
		if err := writeVaultGrant(ctx, tx, topicID, grant); err != nil {
			return vault.Status{}, err
		}
	}
	// Only expired retired evidence is disposable; current selections stay.
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM topic_vault_grants WHERE topic_id = ? AND retired = 1 AND issued_until <= ?`,
		topicID, now); err != nil {
		return vault.Status{}, fmt.Errorf("prune retired topic vault grants: %w", err)
	}
	return readTopicVault(ctx, tx, topicID, now)
}

// topicCreationVault freezes the normalized initial approval for request replay.
// It is independent of the mutable current grants.
func topicCreationVault(topic Topic) (string, []vault.Grant, error) {
	// The caller cannot attach agent, build or minting authority without a
	// project-backed sandbox, even when the GCP auth master switch is off.
	if topic.ProjectID == 0 && (topic.Vault.Enabled || len(topic.Vault.Profiles) > 0 ||
		len(topic.Vault.Registries) > 0 || len(topic.Vault.Secrets) > 0) {
		return "", nil, fmt.Errorf("%w: vault approvals require a project-backed sandbox topic", ErrVaultInvalid)
	}
	grants, err := topic.Vault.ApprovedGrants()
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", ErrVaultInvalid, err)
	}
	encoded, err := json.Marshal(struct {
		Enabled bool          `json:"enabled"`
		Grants  []vault.Grant `json:"grants"`
	}{Enabled: topic.Vault.Enabled, Grants: grants})
	if err != nil {
		return "", nil, fmt.Errorf("encode topic creation vault: %w", err)
	}
	return string(encoded), grants, nil
}

func initializeTopicVault(ctx context.Context, tx *sql.Tx, topic Topic, grants []vault.Grant, now string) error {
	// A caller's disabled-empty selection needs no approval row. Status
	// therefore starts at revision zero for that case.
	if !topic.Vault.Enabled && len(grants) == 0 {
		return nil
	}
	_, err := replaceTopicVault(ctx, tx, topic.ID, 0, topic.Vault.Enabled, grants, now)
	return err
}

// advanceVaultAccessEpoch shares the archive view's transaction. A never-approved
// sandbox still needs the fence, so an offline node cannot reuse an epoch-zero
// bearer after the topic is unarchived and first granted access.
func advanceVaultAccessEpoch(ctx context.Context, tx *sql.Tx, nodeID, topicID string) error {
	var epoch int64
	err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(v.access_epoch, 0)
		FROM topics t LEFT JOIN topic_vault v ON v.topic_id = t.id
		WHERE t.id = ? AND t.node_id = ?`, topicID, nodeID).Scan(&epoch)
	// A caller's view on a host, absent topic or non-owning node grants no vault
	// access and must not create an epoch row or invalidate another node's bearer.
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read vault access epoch for archive: %w", err)
	}
	// The disk's signed SQLite integer must not overflow into a REAL or wrap and
	// authorize an old bearer. Refuse the whole archive when the fence is exhausted.
	if epoch == math.MaxInt64 {
		return fmt.Errorf("%w: vault access epoch exhausted", ErrVaultInvalid)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO topic_vault (topic_id, revision, enabled, access_epoch) VALUES (?, 0, 0, ?)
		ON CONFLICT(topic_id) DO UPDATE SET access_epoch = excluded.access_epoch`, topicID, epoch+1); err != nil {
		return fmt.Errorf("advance vault access epoch for archive: %w", err)
	}
	return nil
}

func writeVaultGrant(ctx context.Context, tx *sql.Tx, topicID string, grant vault.Grant) error {
	if grant.ID != "" {
		_, err := tx.ExecContext(ctx,
			`UPDATE topic_vault_grants SET retired = 0 WHERE id = ? AND topic_id = ?`,
			grant.ID, topicID)
		if err != nil {
			return fmt.Errorf("retain topic vault grant: %w", err)
		}
		return nil
	}
	identity, err := json.Marshal(grant.GCP)
	if err != nil {
		return fmt.Errorf("encode vault identity: %w", err)
	}
	network, err := json.Marshal(grant.Network)
	if err != nil {
		return fmt.Errorf("encode vault network: %w", err)
	}
	if _, err := tx.ExecContext(
		ctx, `
		INSERT INTO topic_vault_grants
		(id, topic_id, kind, name, host, identity_json, network_json, guest)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		NewID("vgr"), topicID, grant.Kind, grant.Name, grant.Host, string(identity), string(network),
		grant.Guest,
	); err != nil {
		return fmt.Errorf("insert topic vault grant: %w", err)
	}
	return nil
}

// ResolveAgentVaultGrant resolves an immutable ID for the authenticated owning
// node and the access epoch bound to its bearer. Host, archived, stale-epoch,
// master-disabled and retired grants all deny.
// Every process in a topic uses this same approval; process identity is not a grant.
func (s *Store) ResolveAgentVaultGrant(
	ctx context.Context, nodeID, topicID, grantID string, accessEpoch uint64,
) (vault.Grant, error) {
	// The caller's unsigned wire epoch must fit SQLite's signed integer range.
	if accessEpoch > math.MaxInt64 {
		return vault.Grant{}, fmt.Errorf("%w: access epoch out of range", ErrVaultInvalid)
	}
	return s.resolveVaultGrant(ctx, nodeID, topicID, vault.AgentGrant, grantID, int64(accessEpoch))
}

// ResolveBuildVaultGrant resolves an exact approved registry authority, independent
// of the agent master switch. The broker additionally checks the preparation/job
// before minting and calls FinalizeVaultBuildIssuance after Google returns.
// Exclusive cloud-over-static routing is the broker's responsibility.
func (s *Store) ResolveBuildVaultGrant(ctx context.Context, nodeID, topicID, host string) (vault.Grant, error) {
	host, err := vault.ExactGrantHost(host)
	if err != nil {
		return vault.Grant{}, fmt.Errorf("%w: %w", ErrVaultInvalid, err)
	}
	return s.resolveVaultGrant(ctx, nodeID, topicID, vault.BuildGrant, host, 0)
}

// registryHostList is the `IN` list and its arguments for every authority that
// names the registry the caller asked for. A mapping approved before Docker
// Hub's names collapsed onto one is stored under whichever name the operator
// wrote, and no migration rewrites an operator's rows — so the read accepts
// every spelling of the one authority the caller canonicalized.
func registryHostList(host string) (string, []any) {
	names := vault.RegistryHostNames(host)
	args := make([]any, 0, len(names))
	for _, name := range names {
		args = append(args, name)
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(names)), ","), args
}

// ResolveSecretVaultGrant resolves an approved injection by its immutable ID for
// the authenticated owning node, against the topic's current access epoch. The
// GCP auth master switch gates it exactly as it gates an agent profile: an
// injection lives under that integration, so turning it off stops issuance.
// Archived, stale-epoch, master-disabled, retired and withdrawn approvals all
// deny, and the node reads every one of them as a withdrawal.
func (s *Store) ResolveSecretVaultGrant(
	ctx context.Context, nodeID, topicID, grantID string, accessEpoch uint64,
) (vault.Grant, error) {
	// The caller's unsigned wire epoch must fit SQLite's signed integer range.
	if accessEpoch > math.MaxInt64 {
		return vault.Grant{}, fmt.Errorf("%w: access epoch out of range", ErrVaultInvalid)
	}
	return s.resolveVaultGrant(ctx, nodeID, topicID, vault.SecretGrant, grantID, int64(accessEpoch))
}

// ResolveGuestRegistryVaultGrant resolves the approved registry mapping behind
// one guest Docker pull: an exact authority, approved with guest access, for
// the authenticated owning node and the access epoch bound to the caller's
// bearer. It is deliberately not ResolveBuildVaultGrant with an extra check —
// the two authorize different things. That one belongs to a preparation the hub
// is running and is fenced by the lifecycle operation; this one belongs to a
// bearer inside a live VM and is fenced by the archive epoch, exactly as an
// agent token is. A mapping approved without `guest` denies here, and the hub's
// own static registry credentials are never reachable from this path at all.
func (s *Store) ResolveGuestRegistryVaultGrant(
	ctx context.Context, nodeID, topicID, host string, accessEpoch uint64,
) (vault.Grant, error) {
	host, err := vault.ExactGrantHost(host)
	if err != nil {
		return vault.Grant{}, fmt.Errorf("%w: %w", ErrVaultInvalid, err)
	}
	// The caller's unsigned wire epoch must fit SQLite's signed integer range.
	if accessEpoch > math.MaxInt64 {
		return vault.Grant{}, fmt.Errorf("%w: access epoch out of range", ErrVaultInvalid)
	}
	list, names := registryHostList(host)
	args := append([]any{topicID, nodeID}, names...)
	args = append(args, int64(accessEpoch))
	row := s.readers.QueryRowContext(ctx, `
		SELECT g.id, g.kind, g.name, g.host, g.identity_json, g.network_json, g.guest, g.retired, g.issued_until
		FROM topic_vault_grants g
		JOIN topics t ON t.id = g.topic_id
		JOIN topic_vault v ON v.topic_id = t.id
		LEFT JOIN topic_views tv ON tv.topic_id = t.id AND tv.node_id = t.node_id
		WHERE t.id = ? AND t.node_id = ? AND COALESCE(tv.archived, 0) = 0
		AND g.kind = 'build' AND g.retired = 0 AND g.guest = 1
		AND g.host IN (`+list+`) AND v.access_epoch = ?`,
		args...)
	grant, err := scanVaultGrant(row)
	if errors.Is(err, sql.ErrNoRows) {
		return vault.Grant{}, ErrVaultDenied
	}
	return grant, err
}

// GoldenRegistryGrant identifies the topic approval selected for a project pull.
// AccessEpoch must remain current until the broker delivers the minted token.
type GoldenRegistryGrant struct {
	Grant       vault.Grant
	TopicID     string
	AccessEpoch uint64
}

// ResolveGoldenRegistryVaultGrant selects the newest inserted guest approval on
// this node and project. Unlike topic registry callers, golden callers require
// the vault master switch. Grant rowids order new approvals, not later edits to
// an unchanged approval, which deliberately retain the immutable grant ID.
func (s *Store) ResolveGoldenRegistryVaultGrant(ctx context.Context, nodeID string, projectID int64, host string) (GoldenRegistryGrant, error) {
	host, err := vault.ExactGrantHost(host)
	if err != nil {
		return GoldenRegistryGrant{}, fmt.Errorf("%w: %w", ErrVaultInvalid, err)
	}
	list, names := registryHostList(host)
	args := append([]any{nodeID, projectID}, names...)
	var chosen GoldenRegistryGrant
	err = s.readers.QueryRowContext(ctx, `
		SELECT t.id, v.access_epoch
		FROM topic_vault_grants g
		JOIN topics t ON t.id = g.topic_id
		JOIN topic_vault v ON v.topic_id = t.id
		LEFT JOIN topic_views tv ON tv.topic_id = t.id AND tv.node_id = t.node_id
		WHERE t.node_id = ? AND t.project_id = ?
		AND COALESCE(tv.archived, 0) = 0 AND v.enabled = 1
		AND g.kind = 'build' AND g.retired = 0 AND g.guest = 1
		AND g.host IN (`+list+`) ORDER BY g.rowid DESC LIMIT 1`, args...).Scan(&chosen.TopicID, &chosen.AccessEpoch)
	if errors.Is(err, sql.ErrNoRows) { // Hide projects without a current approval on the authenticated node.
		return GoldenRegistryGrant{}, ErrVaultDenied
	}
	if err != nil {
		return GoldenRegistryGrant{}, fmt.Errorf("resolve golden registry approval: %w", err)
	}
	chosen.Grant, err = s.ResolveGuestRegistryVaultGrant(ctx, nodeID, chosen.TopicID, host, chosen.AccessEpoch)
	return chosen, err
}

func (s *Store) resolveVaultGrant(ctx context.Context, nodeID, topicID, kind, key string, accessEpoch int64) (vault.Grant, error) {
	// Authorization is one SQL read: callers cannot nominate an account, another
	// node's topic, or an archived/withdrawn approval.
	list, names := registryHostList(key)
	args := append([]any{topicID, nodeID, kind, key, accessEpoch, key, accessEpoch}, names...)
	row := s.readers.QueryRowContext(ctx, `
		SELECT g.id, g.kind, g.name, g.host, g.identity_json, g.network_json, g.guest, g.retired, g.issued_until
		FROM topic_vault_grants g
		JOIN topics t ON t.id = g.topic_id
		JOIN topic_vault v ON v.topic_id = t.id
		LEFT JOIN topic_views tv ON tv.topic_id = t.id AND tv.node_id = t.node_id
		WHERE t.id = ? AND t.node_id = ? AND COALESCE(tv.archived, 0) = 0
		AND g.kind = ? AND g.retired = 0
		AND ((g.kind = 'agent' AND g.id = ? AND v.enabled = 1 AND v.access_epoch = ?)
		  OR (g.kind = 'secret' AND g.id = ? AND v.enabled = 1 AND v.access_epoch = ?)
		  OR (g.kind = 'build' AND g.host IN (`+list+`)))`,
		args...)
	grant, err := scanVaultGrant(row)
	if errors.Is(err, sql.ErrNoRows) {
		return vault.Grant{}, ErrVaultDenied
	}
	return grant, err
}

func scanVaultGrant(row scanner) (vault.Grant, error) {
	var grant vault.Grant
	var identity, network string
	if err := row.Scan(&grant.ID, &grant.Kind, &grant.Name, &grant.Host, &identity, &network,
		&grant.Guest, &grant.Retired, &grant.IssuedUntil); err != nil {
		return vault.Grant{}, fmt.Errorf("read vault grant: %w", err)
	}
	if err := json.Unmarshal([]byte(identity), &grant.GCP); err != nil {
		return vault.Grant{}, fmt.Errorf("decode vault identity: %w", err)
	}
	if err := json.Unmarshal([]byte(network), &grant.Network); err != nil {
		return vault.Grant{}, fmt.Errorf("decode vault network: %w", err)
	}
	return grant, nil
}

// RecordVaultIssuedExpiry retains the greatest actual Google-issued token expiry,
// not a token. It is evidence, not authorization: retired/disabled grants can be
// recorded so a completed issuance is never concealed by withdrawal. Call before
// delivering a token, under the broker mutex shared with approval/lifecycle edits.
// A missing grant (including a deleted topic) returns ErrVaultDenied.
// Build issuance uses FinalizeVaultBuildIssuance instead, which records evidence
// and fences lifecycle changes in its own short transaction after Google returns.
func (s *Store) RecordVaultIssuedExpiry(ctx context.Context, topicID, grantID string, expiry time.Time) error {
	stamp, err := s.vaultIssuedExpiry(expiry)
	if err != nil {
		return err
	}
	return s.write(ctx, "RecordVaultIssuedExpiry", func(tx *sql.Tx) error {
		if err := recordVaultIssuedExpiry(ctx, tx, topicID, grantID, stamp); err != nil {
			return err
		}
		return nil
	})
}

// FinalizeVaultBuildIssuance is the post-Google issuance boundary. It first
// records the actual expiry for the owning node/topic/grant, then checks the
// current sandbox, archive, build-grant and accepted/running operation fences.
// Stale authorization commits the expiry evidence before returning ErrVaultDenied;
// ownership or missing-grant denial writes no evidence to another topic.
//
// A successful commit linearizes issuance against every lifecycle write. The
// caller must withhold the token on every error, and must not hold this database
// transaction over Google I/O or HTTP delivery. A later lifecycle transition does
// not recall an issuance that already committed. Pass the original resolved grant
// ID and operation ID, never a replacement obtained after minting.
func (s *Store) FinalizeVaultBuildIssuance(
	ctx context.Context, nodeID, topicID, operationID, grantID string, expiry time.Time,
) error {
	stamp, err := s.vaultIssuedExpiry(expiry)
	if err != nil {
		return err
	}
	authorized, err := writeValue(ctx, s, "FinalizeVaultBuildIssuance", func(tx *sql.Tx) (bool, error) {
		var owned bool
		if err := tx.QueryRowContext(
			ctx,
			`SELECT EXISTS(SELECT 1 FROM topics WHERE id = ? AND node_id = ?)`, topicID, nodeID,
		).Scan(&owned); err != nil {
			return false, fmt.Errorf("check vault build issuance ownership: %w", err)
		}
		// A caller cannot record issuance evidence against another node's topic.
		if !owned {
			return false, ErrVaultDenied
		}
		if err := recordVaultIssuedExpiry(ctx, tx, topicID, grantID, stamp); err != nil {
			return false, err
		}
		var authorized bool
		if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM topics t
			JOIN topic_vault v ON v.topic_id = t.id
			JOIN topic_vault_grants g ON g.topic_id = t.id
			JOIN topic_lifecycles l ON l.topic_id = t.id
			JOIN topic_operations o ON o.topic_id = t.id AND o.generation = l.generation
			LEFT JOIN topic_views tv ON tv.topic_id = t.id AND tv.node_id = t.node_id
			WHERE t.id = ? AND t.node_id = ? AND COALESCE(tv.archived, 0) = 0
			AND g.id = ? AND g.kind = 'build' AND g.retired = 0
			AND o.id = ? AND o.id <> '' AND o.status IN ('accepted', 'running')
		)`, topicID, nodeID, grantID, operationID).Scan(&authorized); err != nil {
			return false, fmt.Errorf("check final vault build authorization: %w", err)
		}
		return authorized, nil
	})
	if err != nil {
		return err
	}
	// Lifecycle or approval may have changed while Google minted. Evidence is
	// durable even though the caller must now withhold the derived credential.
	if !authorized {
		return ErrVaultDenied
	}
	return nil
}

func (s *Store) vaultIssuedExpiry(expiry time.Time) (string, error) {
	// Round upward to the store's millisecond precision, never understating validity.
	if truncated := expiry.Truncate(time.Millisecond); !truncated.Equal(expiry) {
		expiry = truncated.Add(time.Millisecond)
	}
	// The caller records real future expiries representable by the fixed SQL stamp.
	if !expiry.After(s.now()) || expiry.UTC().Year() < 1 || expiry.UTC().Year() > 9999 {
		return "", fmt.Errorf("%w: issued expiry must be in the future and before year 10000", ErrVaultInvalid)
	}
	return Stamp(expiry), nil
}

func recordVaultIssuedExpiry(ctx context.Context, tx *sql.Tx, topicID, grantID, expiry string) error {
	result, err := tx.ExecContext(ctx, `
		UPDATE topic_vault_grants SET issued_until = MAX(issued_until, ?)
		WHERE topic_id = ? AND id = ?`, expiry, topicID, grantID)
	if err != nil {
		return fmt.Errorf("record vault issued expiry: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("record vault issued expiry: %w", err)
	}
	if count == 0 {
		return ErrVaultDenied
	}
	return nil
}
