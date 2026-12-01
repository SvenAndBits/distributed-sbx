// Package store is the hub's record of which nodes exist and who is allowed to
// be one.
//
// SQLite comes from modernc.org/sqlite, which is SQLite translated to Go rather
// than bound to it: the hub daemon stays CGO-free, so it cross-compiles and
// ships as one static binary like the node does. The schema itself lives in
// migrations.go, applied on open.
//
// Secrets the hub *compares* — enrollment tokens, the operator password,
// session tokens — are stored as SHA-256 hashes and looked up by hash. They are
// full-entropy random values, so a lookup by hash is both the fastest and the
// only comparison that happens — there is no secret-dependent branch for timing
// to leak.
//
// Secrets the hub *presents* rather than compares — including the GitHub token
// and harness environment values — cannot be hashed, so they are sealed with
// the column cipher in hubd/store/crypt under an in-memory data encryption key.
// See encryptSecret/decryptSecret below and ErrSecretsUnavailable for the path
// when no key is loaded.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite" // the driver, registered as "sqlite"

	"github.com/SvenAndBits/distributed-sbx/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/protocol"
	"github.com/SvenAndBits/distributed-sbx/vault"
)

// ErrSecretsUnavailable is returned by every path that would read or write a
// hub encrypted secret when the data encryption key is not
// loaded — a hub that has not been bootstrapped, or one whose platform root is
// gone. The hub still runs: nodes enrol, topics list, the overview draws. Only
// features using encrypted secrets require the key, including an explicitly
// enabled relay TLS listener. They report the missing key rather than replacing
// durable material or storing plaintext.
var ErrSecretsUnavailable = errors.New(
	"hub secrets are unavailable: the encryption key is not loaded (re-run setup, or recover)",
)

// Node is a node the hub knows about, whether or not it is connected right now.
type Node struct {
	ID string `json:"id"`
	// Name is the machine's own: the hostname it reports at every connection,
	// read and never written by an operator. DisplayName is the hub-side rename
	// and is empty until somebody sets one.
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Platform    string `json:"platform"`
	Version     string `json:"version"`
	// ProjectDir is where this node keeps checked-out repositories.
	ProjectDir string `json:"projectDir"`
	// Home is the home directory of the user the daemon runs as, which is where
	// a topic about no project starts.
	Home string `json:"home"`
	// CanCheckout is whether it can fetch a repository it does not have yet.
	CanCheckout            bool   `json:"canCheckout"`
	SandboxLogRoot         string `json:"sandboxLogRoot"`
	SandboxDiagnosticsRoot string `json:"sandboxDiagnosticsRoot"`
	EnrolledAt             string `json:"enrolledAt"`
	LastSeenAt             string `json:"lastSeenAt"`
}

// TopicView is the hub's own view of a topic that lives on a node.
//
// Archiving and stopping are the operator's decisions about the list the hub
// draws, so they are the hub's to remember. A topic nobody has touched has no
// row and this shape's zero value.
type TopicView struct {
	NodeID   string `json:"nodeId"`
	TopicID  string `json:"topicId"`
	Archived bool   `json:"archived"`
	// Stopped is stopped by the operator until they start it again: a lane of
	// its own on the page, between active and archived. Never both — setting
	// either clears the other, because "stopped" and "put away" are one
	// decision, not two.
	Stopped     bool `json:"stopped"`
	Reactivated bool `json:"-"`
}

// TopicViewPatch is what may be changed about one. A nil field is left alone,
// which is what distinguishes "do not touch this" from "clear it".
type TopicViewPatch struct {
	Archived *bool
	Stopped  *bool
}

// GithubLink is public metadata for one saved GitHub connection.
type GithubLink struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Login string `json:"login"`
	// Kind is how the link was made: GithubPAT for a token the operator pasted,
	// GithubOAuth for one GitHub minted through the device flow. The screen says
	// so, because undoing a link is a different errand for each.
	Kind     string `json:"kind"`
	LinkedAt string `json:"linkedAt"`
	Revision int64  `json:"revision"`
	Present  bool   `json:"present"`
}

// GithubCredential includes the decrypted token for GitHub requests only.
type GithubCredential struct {
	GithubLink
	Token string `json:"-"`
}

// The two ways an account gets linked. Stored as text rather than a number
// because a database somebody opens by hand should say what it means.
const (
	// GithubPAT is a personal access token, pasted.
	GithubPAT = "pat"
	// GithubOAuth is a token from the device flow.
	GithubOAuth = "oauth"
)

// ProjectNode is which node a project was last worked on, which is how the node
// is defaulted.
type ProjectNode struct {
	ProjectID int64 `json:"projectId"`
	// Repo is the repository, as "owner/name".
	Repo   string `json:"repo"`
	NodeID string `json:"nodeId"`
	UsedAt string `json:"usedAt"`
}

// ProjectIcon is the picture an operator chose for a project.
type ProjectIcon struct {
	ProjectID int64 `json:"projectId"`
	// Repo is the repository, as "owner/name".
	Repo string `json:"repo"`
	// Icon is a data URI. The hub never looks inside it: it arrives from the
	// browser in this form and goes back out in it, and what it says it is has
	// already been checked before it got here.
	Icon      string `json:"icon"`
	UpdatedAt string `json:"updatedAt"`
}

// NodeIcon is the picture an operator chose for a machine, the same way and for
// the same reason as ProjectIcon. A node's own name is the machine's; this is
// the hub's.
type NodeIcon struct {
	// NodeID is the machine's id, which survives a restart of its daemon.
	NodeID    string `json:"nodeId"`
	Icon      string `json:"icon"`
	UpdatedAt string `json:"updatedAt"`
}

// ProjectFavorite is a project the operator marked to keep at hand.
//
// The row is the whole of it: a project is a favourite because there is a row
// for it, and stops being one when the row goes.
type ProjectFavorite struct {
	ProjectID int64 `json:"projectId"`
	// Repo is the repository, as "owner/name".
	Repo string `json:"repo"`
	// CreatedAt is when it was marked.
	CreatedAt string `json:"createdAt"`
}

// EnrollmentToken is an enrollment token as the operator sees it. Never the
// token itself.
type EnrollmentToken struct {
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt"`
	// UsesAllowed is how many nodes this token may enrol, and Uses how many it
	// already has.
	UsesAllowed int    `json:"usesAllowed"`
	Uses        int    `json:"uses"`
	LastUsedAt  string `json:"lastUsedAt,omitempty"`
}

// IssuedToken is what the operator has to be told about a token they just
// issued.
type IssuedToken struct {
	// Token is the plaintext, returned once and never stored.
	Token       string `json:"token"`
	ExpiresAt   string `json:"expiresAt"`
	UsesAllowed int    `json:"usesAllowed"`
}

// How long a token stands, and how many nodes it may enrol, when the operator
// says nothing. Short and single-use, because the common case is one token
// pasted into one container within the minute — a token that outlives that is a
// key to the hub sitting in a shell history.
const (
	DefaultTokenLifetime = time.Hour
	DefaultTokenUses     = 1
)

// A ceiling on both, so a typo cannot mint something permanent.
const (
	maxTokenLifetime = 7 * 24 * time.Hour
	maxTokenUses     = 100
)

// TokenGrant is what the operator may ask for when issuing a token. A zero
// field takes the default.
type TokenGrant struct {
	// Lifetime is how long the token stands for.
	Lifetime time.Duration
	// Uses is how many nodes it may enrol before it is spent.
	Uses int
}

// ErrInvalidGrant is an enrollment token the hub will not mint.
var ErrInvalidGrant = errors.New("invalid grant")

// Enrollment is what a successful enrollment gives the node.
type Enrollment struct {
	Node Node
	// Credential is what to present on every later reconnection.
	Credential string
}

// ErrEnroll is a node presenting something the hub will not accept. It is
// deliberately one error: telling a caller whether a secret was unknown, used
// or malformed tells an attacker the same thing.
var ErrEnroll = errors.New("enrollment refused")

const (
	tokenPrefix      = "enr_"
	sessionPrefix    = "ses_"
	credentialPrefix = "ndc_"
	nodePrefix       = "nod_"
)

// timeFormat is what JavaScript's Date.toISOString produces, which is what
// every timestamp column in this database already holds. It matters that it is
// fixed-width: expiry and reaping are string comparisons in SQL, and a format
// whose fractional part varied in length would sort wrongly.
const timeFormat = "2006-01-02T15:04:05.000Z07:00"

// busyTimeout defends against a second hub or backup holding the database lock.
// This process serializes writers; readers use independent WAL snapshots.
const busyTimeout = 5 * time.Second

const operationalReadConnections = 4

// rowQuerier reads one row from a transaction or a pool.
type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// writerDSN is the data source of the writer connection at path. WAL and
// foreign keys are per-connection settings, so they go in the DSN rather than
// in an Exec that would only ever reach one connection of a pool.
func writerDSN(path string) string {
	return fmt.Sprintf(
		// NORMAL can lose recent ordinary commits on power loss; see
		// docs/idl/0078-commit-ordinary-hubd-writes-with-synchronous-normal.md.
		"file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(%d)",
		url.PathEscape(path), busyTimeout.Milliseconds(),
	)
}

// Store is the hub database.
// Reads inside or feeding the same write transaction stay on the writer.
type Store struct {
	// writer is the one write connection. Only the transaction helpers
	// (transaction.go) use it.
	writer  *sql.DB
	readers *sql.DB
	// transactions configures the transaction helpers (transaction.go).
	transactions transactionConfig
	// now is the clock. It is a field so that a test can make a token expire
	// without waiting for it to.
	now                   func() time.Time
	fleetApprovalLifetime time.Duration
	// cipher seals and opens presented secrets. Nil when the DEK is not
	// loaded — a hub that has not been bootstrapped — in which case every secret
	// path returns ErrSecretsUnavailable rather than touching plaintext.
	cipher *crypt.Cipher
}

// Open opens the hub database, creating it if this is the first run.
//
// cipher is the loaded column cipher, or nil when the hub has no data
// encryption key yet. A nil cipher does not stop the hub, so open succeeds
// either way and each secret path reports ErrSecretsUnavailable until a key is
// bootstrapped.
// fleetApprovalLifetime must be positive and no longer than DefaultFleetApprovalLifetime.
func Open(ctx context.Context, path string, cipher *crypt.Cipher, fleetApprovalLifetime time.Duration) (*Store, error) {
	return OpenWithClock(ctx, path, cipher, time.Now, fleetApprovalLifetime)
}

// OpenWithClock opens the store with the clock used for persisted timestamps
// and expiry decisions. Tests use it to cross leases without waiting.
func OpenWithClock(
	ctx context.Context, path string, cipher *crypt.Cipher, now func() time.Time,
	fleetApprovalLifetime time.Duration,
) (*Store, error) {
	return openWithTransactions(ctx, path, cipher, now, fleetApprovalLifetime, defaultTransactionConfig())
}

// openWithTransactions opens the store with the given transaction helper
// configuration. Tests pass theirs here, so it is in place before the store
// starts its background worker.
func openWithTransactions(
	ctx context.Context, path string, cipher *crypt.Cipher, now func() time.Time,
	fleetApprovalLifetime time.Duration, transactions transactionConfig,
) (*Store, error) {
	// Caller validation: approvals must finish before the node's operation timeout.
	if fleetApprovalLifetime <= 0 || fleetApprovalLifetime > DefaultFleetApprovalLifetime {
		return nil, fmt.Errorf("fleet approval lifetime must be positive and at most %s, got %s", DefaultFleetApprovalLifetime, fleetApprovalLifetime)
	}
	db, err := sql.Open("sqlite", writerDSN(path))
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}

	// One connection. A one-operator hub with a handful of rows has nothing to
	// gain from concurrent writers and everything to lose from SQLITE_BUSY, and
	// it makes every transaction here trivially serialisable.
	db.SetMaxOpenConns(1)

	// Before anything reads: a hub that opened a database it is too old for has
	// to fail here, not halfway through serving.
	if err := migrate(ctx, db); err != nil {
		_ = db.Close()

		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}

	readerDSN := fmt.Sprintf("file:%s?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(%d)", url.PathEscape(path), busyTimeout.Milliseconds())
	readers, err := sql.Open("sqlite", readerDSN)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open operational readers: %w", err), db.Close())
	}
	readers.SetMaxOpenConns(operationalReadConnections)
	s := &Store{writer: db, readers: readers, transactions: transactions, now: now, cipher: cipher, fleetApprovalLifetime: fleetApprovalLifetime}
	return s, nil
}

// encryptSecret seals a presented secret for storage, or reports
// ErrSecretsUnavailable when no key is loaded.
func (s *Store) encryptSecret(plaintext string) (string, error) {
	if s.cipher == nil {
		return "", ErrSecretsUnavailable
	}

	sealed, err := s.cipher.Encrypt([]byte(plaintext))
	if err != nil {
		return "", fmt.Errorf("encrypt secret: %w", err)
	}

	return sealed, nil
}

// decryptSecret opens a stored secret value. An empty stored value is no secret
// — the state a cleared column is left in by the encryption-at-rest migration,
// and before anything has been re-entered — and is returned as absent rather
// than run through the cipher.
func (s *Store) decryptSecret(stored string) (value string, present bool, err error) {
	if stored == "" {
		return "", false, nil
	}
	if s.cipher == nil {
		return "", false, ErrSecretsUnavailable
	}

	plaintext, err := s.cipher.Decrypt(stored)
	if err != nil {
		return "", false, fmt.Errorf("decrypt secret: %w", err)
	}

	return string(plaintext), true, nil
}

// Close releases the database.
func (s *Store) Close() error {
	if err := errors.Join(s.readers.Close(), s.writer.Close()); err != nil {
		return fmt.Errorf("close hub database: %w", err)
	}

	return nil
}

// CreateEnrollmentToken issues an enrollment token. The plaintext is returned
// once and never stored: the operator pastes it into a container's environment,
// and if they lose it they issue another.
func (s *Store) CreateEnrollmentToken(ctx context.Context, grant TokenGrant) (IssuedToken, error) {
	lifetime := grant.Lifetime
	if lifetime == 0 {
		lifetime = DefaultTokenLifetime
	}
	if lifetime < time.Millisecond || lifetime > maxTokenLifetime {
		return IssuedToken{}, fmt.Errorf(
			"%w: lifetime must be between 1ms and %s", ErrInvalidGrant, maxTokenLifetime,
		)
	}

	uses := grant.Uses
	if uses == 0 {
		uses = DefaultTokenUses
	}
	if uses < 1 || uses > maxTokenUses {
		return IssuedToken{}, fmt.Errorf(
			"%w: uses must be a whole number between 1 and %d", ErrInvalidGrant, maxTokenUses,
		)
	}

	token, err := secret(tokenPrefix, 24)
	if err != nil {
		return IssuedToken{}, err
	}

	created := s.now().UTC()
	createdAt := Stamp(created)
	expiresAt := Stamp(created.Add(lifetime))

	_, err = s.exec(
		ctx, "CreateEnrollmentToken",
		`INSERT INTO enrollment_tokens (token_hash, created_at, expires_at, uses_allowed)
		 VALUES (?, ?, ?, ?)`,
		hash(token), createdAt, expiresAt, uses,
	)
	if err != nil {
		return IssuedToken{}, fmt.Errorf("insert enrollment token: %w", err)
	}

	return IssuedToken{Token: token, ExpiresAt: expiresAt, UsesAllowed: uses}, nil
}

// ListEnrollmentTokens lists every token ever issued, newest first.
func (s *Store) ListEnrollmentTokens(ctx context.Context) ([]EnrollmentToken, error) {
	rows, err := s.readers.QueryContext(
		ctx,
		`SELECT created_at, expires_at, uses_allowed, uses, last_used_at
		 FROM enrollment_tokens ORDER BY created_at DESC, rowid DESC`,
	)
	if err != nil {
		return nil, fmt.Errorf("list enrollment tokens: %w", err)
	}
	defer func() { _ = rows.Close() }()

	tokens := []EnrollmentToken{}
	for rows.Next() {
		var t EnrollmentToken
		var lastUsed sql.NullString
		if err := rows.Scan(
			&t.CreatedAt, &t.ExpiresAt, &t.UsesAllowed, &t.Uses, &lastUsed,
		); err != nil {
			return nil, fmt.Errorf("scan enrollment token: %w", err)
		}
		t.LastUsedAt = lastUsed.String
		tokens = append(tokens, t)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list enrollment tokens: %w", err)
	}

	return tokens, nil
}

// ForgetNode forgets a node outright: the record and the credential go, so the
// daemon on that machine can no longer reconnect and has to be enrolled again.
//
// Whether it was connected is not this layer's business — the caller drops the
// tunnel, because a socket is not in the database.
func (s *Store) ForgetNode(ctx context.Context, id string) (bool, error) {
	deleted, err := writeValue(ctx, s, "ForgetNode", func(tx *sql.Tx) (int64, error) {
		// The work goes with it, and so does what the operator decided about it. A
		// node that enrols again is a new node with a new id, so a topic left
		// behind here is a topic on a machine that no longer exists: it can never
		// be shown, because the overview only lists topics whose node answered, and
		// it can never be deleted, because deleting one asks its node first and
		// that node will not be connected again. It would simply accumulate.
		for _, table := range []string{
			"topic_views", "topics", "forgotten_topics",
		} {
			if _, err := tx.ExecContext(
				ctx, "DELETE FROM "+table+" WHERE node_id = ?", id,
			); err != nil {
				return 0, fmt.Errorf("forget node %s: drop %s: %w", id, table, err)
			}
		}

		result, err := tx.ExecContext(ctx, "DELETE FROM nodes WHERE id = ?", id)
		if err != nil {
			return 0, fmt.Errorf("forget node %s: %w", id, err)
		}

		deleted, err := result.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("forget node %s: %w", id, err)
		}
		// Its parts of project moves went with it, and a move it was the last
		// owing node of is finished.
		if err := finishProjectMoves(ctx, tx); err != nil {
			return 0, fmt.Errorf("forget node %s: %w", id, err)
		}

		return deleted, nil
	})
	if err != nil {
		return false, err
	}

	return deleted > 0, nil
}

// Topic is a piece of work an operator is paying attention to.
//
// The hub's, entirely. A node knows the id — every terminal and sandbox it runs
// carries one — and nothing else: what the work is called, which repository it is about, and
// when it started are answers only a person cares about, and a machine that
// stored them stored them for nobody.
type Topic struct {
	ProjectID       int64  `json:"projectId"`
	ID              string `json:"id"`
	NodeID          string `json:"nodeId"`
	CreateRequestID string `json:"-"`
	Name            string `json:"name"`
	// Repo is a GitHub repository as "owner/name", or empty for a topic about
	// no project at all — which is an ordinary thing to have.
	Repo string `json:"repo"`
	// Dir is the project checkout on the topic's node, the VM's source. Empty
	// for an ad-hoc topic, which starts in the guest's home.
	Dir string `json:"dir"`
	// NameSource says where Name came from, and so what may change it: the
	// directory this hub derived it from, or a person. See the migration that added it.
	NameSource string `json:"nameSource"`
	// Vault is the initial operator-approved selection, consumed only at creation.
	// Topic reads do not populate it; TopicVault reads current grants and revision.
	Vault vault.Selection `json:"-"`
	// Fleet is the initial machine selection, consumed only at creation. Current
	// shares are read through TopicFleetShares, never this field.
	Fleet []string `json:"-"`
	// MCP is the initial request and its normalized differences. Current settings
	// are read through MCPSettings and MCPTopicOverrides, not this field.
	MCP MCPInitialSettings `json:"-"`
	// ImageTag is the exact combined default sandbox image version this topic
	// boots, under protocol.SandboxImageRepository. Chosen at creation, kept by
	// Destroy & recreate unless the operator names another.
	ImageTag string `json:"imageTag"`
	// Docker is the create-time answer to the managed engine's switch, and no
	// column on this table: a topic's storage row is seeded from the
	// hub-wide defaults by a trigger, and this overrides that row's `enabled`
	// for this topic alone. Absent leaves the default in place.
	Docker *bool `json:"-"`
	// ClaudeDesktop is the create-time answer to the Claude Desktop switch.
	// Current state is read through TopicClaudeDesktop, not this field.
	ClaudeDesktop bool   `json:"-"`
	CreatedAt     string `json:"createdAt"`
	// ExpectedCreatedTopicID is set only on create calls that assume a committed
	// request. The caller may recover that topic, not create a new one.
	ExpectedCreatedTopicID string `json:"-"`
}

// Where a topic's name came from.
const (
	// NameDefault is derived from the directory, and may be improved upon.
	NameDefault = "default"
	// NameUser was typed by a person, and nothing overwrites it.
	NameUser = "user"
)

// TopicByCreateRequest is the topic one creation request already committed,
// and whether there was one. It is how a retry is recognised before the
// creation is worked out again — the store recovers the row on conflict too,
// but a caller that has to settle an input the row already holds needs to know
// first.
func (s *Store) TopicByCreateRequest(ctx context.Context, requestID string) (Topic, bool, error) {
	if requestID == "" {
		return Topic{}, false, nil
	}
	found, _, err := topicByCreateRequest(ctx, s.readers, requestID)
	if errors.Is(err, sql.ErrNoRows) {
		return Topic{}, false, nil
	}
	if err != nil {
		return Topic{}, false, err
	}

	return found, true, nil
}

// FindTopic is one, by id, and whether there was one.
func (s *Store) FindTopic(ctx context.Context, id string) (Topic, bool, error) {
	found, err := s.topic(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Topic{}, false, nil
	}
	if err != nil {
		return Topic{}, false, err
	}

	return found, true, nil
}

// topic is one, by id.
func (s *Store) topic(ctx context.Context, id string) (Topic, error) {
	var found Topic
	if err := s.readers.QueryRowContext(
		ctx,
		`SELECT id, node_id, create_request_id, name, COALESCE(project_id,0), `+topicProject+`, dir, name_source, image_tag, created_at
		 FROM topics WHERE id = ?`,
		id,
	).Scan(
		&found.ID, &found.NodeID, &found.CreateRequestID, &found.Name, &found.ProjectID, &found.Repo, &found.Dir,
		&found.NameSource, &found.ImageTag, &found.CreatedAt,
	); err != nil {
		return Topic{}, fmt.Errorf("read topic %s: %w", id, err)
	}

	return found, nil
}

func insertTopic(ctx context.Context, tx *sql.Tx, topic Topic, createVault string) (bool, error) {
	// Caller validation: a request that skipped checks for a committed topic
	// must go directly to recovery, even if deletion freed its request ID.
	if topic.ExpectedCreatedTopicID != "" {
		return false, nil
	}
	createMCP, err := topicCreationMCP(topic)
	if err != nil {
		return false, err
	}
	createFleet, err := marshalFleetSelection(topic.Fleet)
	if err != nil {
		return false, err
	}
	project, err := optionalProjectID(ctx, tx, topic.ProjectID)
	if err != nil {
		return false, fmt.Errorf("record topic %s: %w", topic.ID, err)
	}
	result, err := tx.ExecContext(
		ctx,
		`INSERT INTO topics
		   (id, node_id, create_request_id, name, project_id, dir, name_source, image_tag, created_at,
		    create_node_id, create_name, create_project_id, create_dir, create_name_source,
		    create_vault, create_fleet, mcp_enabled, create_mcp, claude_desktop, create_claude_desktop)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(create_request_id) WHERE create_request_id != '' DO NOTHING`,
		topic.ID, topic.NodeID, topic.CreateRequestID, topic.Name, project, topic.Dir,
		topic.NameSource, topic.ImageTag, topic.CreatedAt,
		topic.NodeID, topic.Name, topic.ProjectID, topic.Dir, topic.NameSource,
		createVault, createFleet,
		topic.MCP.Enabled, createMCP,
		topic.ClaudeDesktop, topic.ClaudeDesktop,
	)
	if err != nil {
		return false, fmt.Errorf("record topic %s: %w", topic.ID, err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("record topic %s: %w", topic.ID, err)
	}
	if inserted == 1 {
		for tool, level := range topic.MCP.Differences {
			if _, err := tx.ExecContext(ctx, "INSERT INTO mcp_topic_overrides (topic_id, tool, level) VALUES (?, ?, ?)", topic.ID, tool, level); err != nil {
				return false, fmt.Errorf("record initial topic MCP override: %w", err)
			}
		}
	}
	return inserted == 1, nil
}

func recoverTopicCreation(ctx context.Context, tx *sql.Tx, topic Topic, createVault string) (Topic, error) {
	existing, original, err := topicByCreateRequest(ctx, tx, topic.CreateRequestID)
	// Caller validation: the skipped checks apply only to the original topic,
	// not to a replacement with the same request ID and payload.
	if topic.ExpectedCreatedTopicID != "" &&
		(errors.Is(err, sql.ErrNoRows) || err == nil && existing.ID != topic.ExpectedCreatedTopicID) {
		return Topic{}, fmt.Errorf("%w: original topic for request %s no longer exists", ErrCreateRequestConflict, topic.CreateRequestID)
	}
	if err != nil {
		return Topic{}, fmt.Errorf("recover topic creation request %s: %w", topic.CreateRequestID, err)
	}
	if !sameTopicCreation(original, topic, createVault) {
		return Topic{}, fmt.Errorf("%w: request %s was already used for another topic", ErrCreateRequestConflict, topic.CreateRequestID)
	}
	return existing, nil
}

type topicCreation struct {
	Fleet         string
	NodeID        string
	Name          string
	ProjectID     int64
	Dir           string
	NameSource    string
	Vault         string
	MCP           string
	ClaudeDesktop bool
}

func topicByCreateRequest(ctx context.Context, q querier, requestID string) (Topic, topicCreation, error) {
	var found Topic
	var original topicCreation
	if err := q.QueryRowContext(
		ctx,
		`SELECT id, node_id, create_request_id, name, COALESCE(project_id,0), `+topicProject+`, dir, name_source, image_tag, created_at,
		        create_node_id, create_name, create_project_id, create_dir, create_name_source,
		        create_vault, create_fleet, create_mcp, create_claude_desktop
		 FROM topics WHERE create_request_id = ?`,
		requestID,
	).Scan(
		&found.ID, &found.NodeID, &found.CreateRequestID, &found.Name, &found.ProjectID, &found.Repo, &found.Dir,
		&found.NameSource, &found.ImageTag, &found.CreatedAt,
		&original.NodeID, &original.Name, &original.ProjectID, &original.Dir, &original.NameSource,
		&original.Vault,
		&original.Fleet,
		&original.MCP,
		&original.ClaudeDesktop,
	); err != nil {
		return Topic{}, topicCreation{}, fmt.Errorf("read topic creation request %s: %w", requestID, err)
	}
	return found, original, nil
}

// sameTopicCreation compares what the operator asked for, which is why the
// image tag is not in it: the tag on the row was resolved by the hub from the
// registry, not asserted by the caller, and the current version can move
// between a lost response and its retry. A retry recovers the committed topic
// with the pin it committed.
func sameTopicCreation(left topicCreation, right Topic, createVault string) bool {
	rightMCP, err := topicCreationMCP(right)
	// Caller validation: invalid MCP settings cannot replay a committed create.
	if err != nil {
		return false
	}
	rightFleet, err := marshalFleetSelection(right.Fleet)
	// Caller validation: a changed or invalid selection cannot replay a committed create.
	if err != nil {
		return false
	}
	return left.NodeID == right.NodeID && left.Name == right.Name && left.ProjectID == right.ProjectID &&
		left.Dir == right.Dir && left.NameSource == right.NameSource &&
		left.Vault == createVault && left.MCP == rightMCP &&
		left.Fleet == rightFleet && left.ClaudeDesktop == right.ClaudeDesktop
}

// RenameTopic gives one a new name and says where the name came from, and
// reports whether there was a topic to name.
//
// The source is written with the name rather than inferred from it, because
// nothing about a string says who chose it — which is the whole reason the
// column is there.
func (s *Store) RenameTopic(ctx context.Context, id, name, source string) (bool, error) {
	answer, err := s.exec(
		ctx, "RenameTopic", "UPDATE topics SET name = ?, name_source = ? WHERE id = ?", name, source, id,
	)
	if err != nil {
		return false, fmt.Errorf("rename topic %s: %w", id, err)
	}

	renamed, err := answer.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rename topic %s: %w", id, err)
	}

	return renamed > 0, nil
}

// TopicProvenance is the config a sandboxed topic's VM was last successfully
// built from. Only the runtime hash identifies a recorded preparation; the
// original byte-hash columns remain on disk without being read or overwritten.
func (s *Store) TopicProvenance(ctx context.Context, id string) (runtimeHash, commit string, recorded bool, err error) {
	if err := s.readers.QueryRowContext(
		ctx,
		`SELECT built_runtime_config_hash, built_commit
		 FROM topics WHERE id = ?`,
		id,
	).Scan(&runtimeHash, &commit); err != nil {
		return "", "", false, fmt.Errorf("read topic %s provenance: %w", id, err)
	}
	return runtimeHash, commit, runtimeHash != "", nil
}

// SetTopicProvenance records what a sandboxed topic's VM was just built from,
// replacing the previous record — the badge compares against the last
// successful build, not a history. It reports whether there was a topic to
// record it on, and refuses an empty hash: that is the "not recorded" mark.
func (s *Store) SetTopicProvenance(ctx context.Context, id, runtimeHash, commit string) (bool, error) {
	if runtimeHash == "" {
		return false, errors.New("a recorded provenance carries a runtime config hash")
	}

	answer, err := s.exec(
		ctx, "SetTopicProvenance",
		`UPDATE topics SET built_commit = ?, built_runtime_config_hash = ?
		 WHERE id = ?`,
		commit, runtimeHash, id,
	)
	if err != nil {
		return false, fmt.Errorf("record topic %s provenance: %w", id, err)
	}

	recorded, err := answer.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("record topic %s provenance: %w", id, err)
	}

	return recorded > 0, nil
}

// A topic the operator deleted whose machine has not been told yet.
//
// A row exists only while there is something left to do about it or something
// left to say: one that the machine has done is deleted, and one the hub gave
// up on stays until the operator has seen it. So the table is the backlog and
// nothing else — there is no tombstone to keep, because a tag this hub has no
// topic for is ignored rather than adopted.
// GoldenCleanupContext retains only the optional cache hook's evidence after
// topic deletion. Source authority and current hub settings are acquired later.
type GoldenCleanupContext struct {
	ProjectID     int64                `json:"projectId"`
	Dir           string               `json:"dir"`
	Image         protocol.GoldenImage `json:"image"`
	AppliedConfig string               `json:"appliedConfig"`
}

type Forget struct {
	GoldenContext *GoldenCleanupContext
	TopicID       string
	NodeID        string
	OperationID   string
	Generation    uint64
	Manifest      protocol.TopicResources
	Results       *protocol.CleanupAck
	// CreatedAt is when the operator deleted it, which is what the giving up is
	// measured from.
	CreatedAt string
	// Attempts is how many times a machine has been asked and not done it.
	Attempts int
	// LastError is what went wrong the last time, for an operator wondering why
	// a machine still has something running on it.
	LastError string
	// LastTriedAt is when that was, so a hub with several stuck deletions on
	// one machine can show the freshest rather than the oldest.
	LastTriedAt string
	// GaveUp is set when the hub has stopped asking. The topic is deleted
	// either way; what is no longer promised is that the work stopped.
	GaveUp bool
}

const cleanupLeftoversAlert = "cleanup_leftovers"

// ForgetTopic drops a topic and everything the operator decided about it, and
// records that its machine still has to be told.
//
// One transaction: the errand is how the machine ever hears about this, and a
// deletion without one is work left running that nothing will ever stop.
func (s *Store) ForgetTopic(ctx context.Context, id, nodeID string) (bool, error) {
	const operation = "ForgetTopic"
	// errTopicGone rolls back the deletions made in this body when the topic
	// row was already gone.
	errTopicGone := errors.New("topic was already deleted")
	forgotten, err := writeValue(ctx, s, operation, func(tx *sql.Tx) (bool, error) {
		var err error
		var (
			projectID     int64
			dir           string
			appliedConfig string
		)
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(project_id, 0), dir, COALESCE(l.applied_sandbox_config,'') FROM topics LEFT JOIN topic_lifecycles l ON l.topic_id=topics.id WHERE topics.id = ?", id).Scan(&projectID, &dir, &appliedConfig); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return false, fmt.Errorf("read topic %s for deletion: %w", id, err)
		}
		goldenContext := ""
		// Ad-hoc topics have no project and therefore no project Docker cache.
		if projectID != 0 {
			command := GoldenCleanupContext{ProjectID: projectID, Dir: dir, AppliedConfig: appliedConfig}
			command.Image, err = goldenImage(ctx, tx, command.ProjectID, nodeID)
			if err != nil {
				return false, err
			}
			raw, err := json.Marshal(command)
			if err != nil {
				return false, fmt.Errorf("encode deleted topic cache inputs: %w", err)
			}
			goldenContext = string(raw)
		}

		operationID := NewID("clup")
		var generation uint64
		manifest := protocol.TopicResources{}
		var resourceGeneration uint64
		var recreateCleanup string
		if err := tx.QueryRowContext(
			ctx, `SELECT l.generation, l.resource_generation, COALESCE(o.cleanup, '')
		      FROM topic_lifecycles l
		      LEFT JOIN topic_operations o ON o.topic_id = l.topic_id
		      WHERE l.topic_id = ?`, id,
		).Scan(&generation, &resourceGeneration, &recreateCleanup); err != nil {
			return false, fmt.Errorf("read topic %s lifecycle for deletion: %w", id, err)
		}
		if recreateCleanup != "" {
			var retained protocol.TopicResources
			if err := json.Unmarshal([]byte(recreateCleanup), &retained); err != nil {
				return false, fmt.Errorf("read topic %s retained recreate cleanup: %w", id, err)
			}
			mergeTopicResources(&manifest, retained)
		}
		if resourceGeneration > generation {
			return false, fmt.Errorf("topic %s has invalid resource generation %d at lifecycle generation %d", id, resourceGeneration, generation)
		}
		mergeTopicResources(&manifest, recreateGenerationResources(id, resourceGeneration, generation))
		storage, err := topicSandboxStorage(ctx, tx, id)
		if err != nil {
			return false, err
		}
		deferred, err := deferredSandboxCleanup(ctx, tx, id)
		if err != nil {
			return false, err
		}
		mergeTopicResources(&manifest, deferred)
		mergeTopicResources(&manifest, protocol.TopicResources{DockerVolumes: []string{storage.VolumeIdentity}})
		encodedManifest, err := json.Marshal(manifest)
		if err != nil {
			return false, fmt.Errorf("encode topic %s cleanup manifest: %w", id, err)
		}

		if _, err := tx.ExecContext(ctx, "DELETE FROM topic_views WHERE topic_id = ?", id); err != nil {
			return false, fmt.Errorf("forget what was decided about topic %s: %w", id, err)
		}
		// Not a foreign key: a node-level notice has an empty topic id, which no
		// topic row could be the parent of.
		if _, err := tx.ExecContext(ctx, "DELETE FROM notices WHERE topic_id = ?", id); err != nil {
			return false, fmt.Errorf("forget topic %s notices: %w", id, err)
		}

		answer, err := tx.ExecContext(ctx, "DELETE FROM topics WHERE id = ?", id)
		if err != nil {
			return false, fmt.Errorf("forget topic %s: %w", id, err)
		}

		gone, err := answer.RowsAffected()
		if err != nil {
			return false, fmt.Errorf("forget topic %s: %w", id, err)
		}
		if gone == 0 {
			return false, errTopicGone
		}

		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO forgotten_topics
		 (topic_id, node_id, operation_id, generation, manifest, created_at, golden_context)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(topic_id) DO NOTHING`,
			// Due immediately: the deletion asks the machine on its way out, and it
			// takes the errand the same way the drain does. Whoever claims it first
			// runs it, and the other finds it taken.
			id, nodeID, operationID, generation, string(encodedManifest), s.stamp(), goldenContext,
		); err != nil {
			return false, fmt.Errorf("record that topic %s has to be ended: %w", id, err)
		}
		return true, nil
	})
	if errors.Is(err, errTopicGone) {
		return false, nil
	}
	if err != nil || !forgotten {
		return false, err
	}

	return true, nil
}

// PendingForgets is every deletion a machine still has to be told about and
// that is due to be asked again, oldest first.
//
// Due rather than simply outstanding: the backlog is drained whenever anybody
// looks at the hub, and the app polls every couple of seconds. Without a pace,
// a machine that is briefly unwell would be asked hundreds of times a minute
// and its whole allowance of patience would be gone before anybody could look.
func (s *Store) PendingForgets(ctx context.Context, notSince time.Time) ([]Forget, error) {
	return s.forgets(
		ctx,
		"WHERE gave_up = 0 AND last_tried_at < ? ORDER BY created_at, rowid",
		Stamp(notSince),
	)
}

// UnfinishedForgets is every row there is: by construction each one is either
// waiting for its machine or waiting for the operator to see it.
func (s *Store) UnfinishedForgets(ctx context.Context) ([]Forget, error) {
	return s.forgets(ctx, "ORDER BY created_at, rowid")
}

func (s *Store) forgets(ctx context.Context, where string, args ...any) ([]Forget, error) {
	rows, err := s.readers.QueryContext(
		ctx,
		`SELECT topic_id, node_id, operation_id, generation, manifest, results,
		        created_at, attempts, last_error, last_tried_at, gave_up, golden_context
		 FROM forgotten_topics `+where,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("read the deletion backlog: %w", err)
	}
	defer rows.Close() //nolint:errcheck // the rows error is checked below

	pending := []Forget{}
	for rows.Next() {
		var one Forget
		var manifest, results, goldenContext string
		if err := rows.Scan(
			&one.TopicID, &one.NodeID, &one.OperationID, &one.Generation, &manifest, &results,
			&one.CreatedAt, &one.Attempts, &one.LastError,
			&one.LastTriedAt, &one.GaveUp, &goldenContext,
		); err != nil {
			return nil, fmt.Errorf("read a deletion: %w", err)
		}
		if goldenContext != "" {
			one.GoldenContext = &GoldenCleanupContext{}
			if err := json.Unmarshal([]byte(goldenContext), one.GoldenContext); err != nil {
				return nil, fmt.Errorf("read deletion cache inputs: %w", err)
			}
		}
		if err := json.Unmarshal([]byte(manifest), &one.Manifest); err != nil {
			return nil, fmt.Errorf("read deletion %s manifest: %w", one.TopicID, err)
		}
		if results != "" {
			one.Results = &protocol.CleanupAck{}
			if err := json.Unmarshal([]byte(results), one.Results); err != nil {
				return nil, fmt.Errorf("read deletion %s results: %w", one.TopicID, err)
			}
		}
		pending = append(pending, one)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the deletion backlog: %w", err)
	}

	return pending, nil
}

// ClaimForget takes an errand, so that only one caller runs it.
//
// The claim is the same write as the pace: stamping the attempt is what makes
// the errand not due, and doing it before the request rather than after is what
// stops two callers holding the same one. There are two of them — the deletion
// itself, which asks the machine on the way out, and the drain.
//
// False means somebody else has it, or the hub has given up on it, or it is not
// due yet.
func (s *Store) ClaimForget(
	ctx context.Context, topicID string, at, notSince time.Time,
) (bool, error) {
	answer, err := s.exec(
		ctx, "ClaimForget",
		`UPDATE forgotten_topics SET last_tried_at = ?
		 WHERE topic_id = ? AND gave_up = 0 AND last_tried_at < ?`,
		Stamp(at), topicID, Stamp(notSince),
	)
	if err != nil {
		return false, fmt.Errorf("claim the deletion of topic %s: %w", topicID, err)
	}

	claimed, err := answer.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim the deletion of topic %s: %w", topicID, err)
	}

	return claimed > 0, nil
}

// Forget is one errand, by the topic it was about.
func (s *Store) Forget(ctx context.Context, topicID string) (Forget, error) {
	found, err := s.forgets(ctx, "WHERE topic_id = ?", topicID)
	if err != nil {
		return Forget{}, err
	}
	if len(found) == 0 {
		return Forget{}, fmt.Errorf("read the deletion of topic %s: %w", topicID, sql.ErrNoRows)
	}

	return found[0], nil
}

// SettleForget records that a machine has ended a deleted topic's work, which
// is the end of the errand: the row goes.
func (s *Store) SettleForget(ctx context.Context, topicID string) error {
	if _, err := s.exec(
		ctx, "SettleForget", "DELETE FROM forgotten_topics WHERE topic_id = ?", topicID,
	); err != nil {
		return fmt.Errorf("settle the deletion of topic %s: %w", topicID, err)
	}

	return nil
}

// FailForget records that a machine was asked and did not do it, and answers
// with the errand as it now stands.
//
// Only one the hub is still asking about. An attempt already in flight when
// another one succeeded finds the row gone, which is the right answer: there is
// nothing left to fail at.
func (s *Store) FailForget(
	ctx context.Context, topicID, why string, at time.Time,
) (Forget, error) {
	return s.FailCleanup(ctx, topicID, why, nil, at)
}

// FailCleanup retains a failed or partial typed acknowledgement with the
// durable errand. The command manifest never expands from node-reported data.
func (s *Store) FailCleanup(
	ctx context.Context, topicID, why string, ack *protocol.CleanupAck, at time.Time,
) (Forget, error) {
	errand, err := s.Forget(ctx, topicID)
	if err != nil {
		return Forget{}, err
	}
	results := ""
	manifest := errand.Manifest
	if ack != nil {
		encoded, err := json.Marshal(ack)
		if err != nil {
			return Forget{}, fmt.Errorf("encode deletion %s results: %w", topicID, err)
		}
		results = string(encoded)
	}
	encodedManifest, err := json.Marshal(manifest)
	if err != nil {
		return Forget{}, fmt.Errorf("encode deletion %s manifest: %w", topicID, err)
	}
	if _, err := s.exec(
		ctx, "FailCleanup",
		`UPDATE forgotten_topics
		 SET attempts = attempts + 1, last_error = ?, last_tried_at = ?, manifest = ?, results = ?
		 WHERE topic_id = ? AND gave_up = 0`,
		why, Stamp(at), string(encodedManifest), results, topicID,
	); err != nil {
		return Forget{}, fmt.Errorf("record a failed deletion of topic %s: %w", topicID, err)
	}

	return s.Forget(ctx, topicID)
}

func mergeCleanupLeftovers(manifest *protocol.TopicResources, ack *protocol.CleanupAck) {
	mergeTopicResources(manifest, protocol.TopicResources{
		Terminals: ack.Terminals.Leftovers, VMs: ack.VMs.Leftovers, Snapshots: ack.Snapshots.Leftovers,
		Prepared: ack.Prepared.Leftovers, Output: ack.Output.Leftovers, Signing: ack.Signing.Leftovers,
		Sentinels: ack.Sentinels.Leftovers, Minted: ack.Minted.Leftovers,
		DockerWorking: ack.DockerWorking.Leftovers, DockerVolumes: ack.DockerVolumes.Leftovers,
	})
}

func mergeTopicResources(into *protocol.TopicResources, from protocol.TopicResources) {
	merge := func(dst *[]string, values []string) {
		for _, value := range values {
			if !slices.Contains(*dst, value) {
				*dst = append(*dst, value)
			}
		}
		slices.Sort(*dst)
	}
	merge(&into.Terminals, from.Terminals)
	merge(&into.VMs, from.VMs)
	merge(&into.Snapshots, from.Snapshots)
	merge(&into.Prepared, from.Prepared)
	merge(&into.Output, from.Output)
	merge(&into.Signing, from.Signing)
	merge(&into.Sentinels, from.Sentinels)
	merge(&into.Minted, from.Minted)
	merge(&into.DockerWorking, from.DockerWorking)
	merge(&into.DockerVolumes, from.DockerVolumes)
}

func topicResourcesEmpty(resources protocol.TopicResources) bool {
	return len(resources.Terminals) == 0 && len(resources.VMs) == 0 && len(resources.Snapshots) == 0 &&
		len(resources.Prepared) == 0 && len(resources.Output) == 0 && len(resources.Signing) == 0 &&
		len(resources.Sentinels) == 0 && len(resources.Minted) == 0 && len(resources.DockerWorking) == 0 && len(resources.DockerVolumes) == 0
}

func recreateGenerationResources(topicID string, first, last uint64) protocol.TopicResources {
	resources := protocol.TopicResources{}
	if first > last {
		return resources
	}
	for generation := first; ; generation++ {
		identity := protocol.TopicResourceIdentity(topicID, generation)
		resources.VMs = append(resources.VMs, protocol.SandboxResourceIdentity(topicID, generation))
		resources.Snapshots = append(resources.Snapshots, protocol.SandboxResourceIdentity(topicID, generation))
		resources.Prepared = append(resources.Prepared, identity)
		resources.Output = append(resources.Output, identity)
		resources.Signing = append(resources.Signing, identity)
		resources.Sentinels = append(resources.Sentinels, identity)
		resources.Minted = append(resources.Minted, identity)
		resources.DockerWorking = append(resources.DockerWorking, protocol.DockerWorkingResourceIdentity(topicID, generation))
		if generation == last {
			break
		}
	}
	return resources
}

// AbandonForget stops the hub asking a machine about a deletion.
//
// The row stays, because the operator has not been told yet. The topic is gone
// either way — that was never in question — and what ends is the promise that
// the work stopped.
func (s *Store) AbandonForget(ctx context.Context, topicID string) error {
	errand, err := s.Forget(ctx, topicID)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(cleanupLeftovers(errand))
	if err != nil {
		return fmt.Errorf("encode abandoned deletion %s leftovers: %w", topicID, err)
	}
	return s.write(ctx, "AbandonForget", func(tx *sql.Tx) error {
		marked, err := tx.ExecContext(
			ctx, "UPDATE forgotten_topics SET gave_up = 1 WHERE topic_id = ? AND gave_up = 0", topicID,
		)
		if err != nil {
			return fmt.Errorf("give up on the deletion of topic %s: %w", topicID, err)
		}
		changed, err := marked.RowsAffected()
		if err != nil {
			return fmt.Errorf("give up on the deletion of topic %s: %w", topicID, err)
		}
		// Two backlog workers can reach an expired errand from snapshots taken on
		// either side of a claim. The first owns the one persistent alert.
		if changed == 0 {
			return nil
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO node_alerts
		 (id, node_id, topic_id, kind, leftovers, last_error, last_tried_at, attempts, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			NewID("alr"), errand.NodeID, topicID, cleanupLeftoversAlert, string(encoded), errand.LastError,
			errand.LastTriedAt, errand.Attempts, s.stamp(),
		); err != nil {
			return fmt.Errorf("record abandoned deletion %s alert: %w", topicID, err)
		}
		return nil
	})
}

func cleanupLeftovers(errand Forget) protocol.TopicResources {
	if errand.Results == nil {
		return errand.Manifest
	}
	leftovers := protocol.TopicResources{}
	mergeCleanupLeftovers(&leftovers, errand.Results)
	return leftovers
}

// AcknowledgeForgets is the operator saying they have seen what this hub gave
// up on for a machine. Those rows have nothing left to do or to say, so they go.
func (s *Store) AcknowledgeForgets(ctx context.Context, nodeID string) (int, error) {
	return writeValue(ctx, s, "AcknowledgeForgets", func(tx *sql.Tx) (int, error) {
		answer, err := tx.ExecContext(ctx, "DELETE FROM forgotten_topics WHERE node_id = ? AND gave_up = 1", nodeID)
		if err != nil {
			return 0, fmt.Errorf("acknowledge what was not ended on node %s: %w", nodeID, err)
		}
		if _, err := tx.ExecContext(
			ctx, "UPDATE node_alerts SET acknowledged_at = ? WHERE node_id = ? AND acknowledged_at = ''",
			s.stamp(), nodeID,
		); err != nil {
			return 0, fmt.Errorf("acknowledge node %s cleanup alerts: %w", nodeID, err)
		}

		seen, err := answer.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("acknowledge what was not ended on node %s: %w", nodeID, err)
		}
		return int(seen), nil
	})
}

// Topics is every topic on every node, oldest first.
func (s *Store) Topics(ctx context.Context) ([]Topic, error) {
	rows, err := s.readers.QueryContext(
		ctx,
		`SELECT id, node_id, create_request_id, name, COALESCE(project_id,0), `+topicProject+`, dir, name_source, image_tag, created_at
		 FROM topics ORDER BY created_at, rowid`,
	)
	if err != nil {
		return nil, fmt.Errorf("read the topics: %w", err)
	}
	defer rows.Close() //nolint:errcheck // the rows error is checked below

	topics := []Topic{}
	for rows.Next() {
		var topic Topic
		if err := rows.Scan(
			&topic.ID, &topic.NodeID, &topic.CreateRequestID, &topic.Name, &topic.ProjectID, &topic.Repo, &topic.Dir,
			&topic.NameSource, &topic.ImageTag, &topic.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("read a topic: %w", err)
		}
		topics = append(topics, topic)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the topics: %w", err)
	}

	return topics, nil
}

// TopicViews is every topic the operator has archived, on any node.
func (s *Store) TopicViews(ctx context.Context) ([]TopicView, error) {
	rows, err := s.readers.QueryContext(
		ctx, "SELECT node_id, topic_id, archived, stopped FROM topic_views",
	)
	if err != nil {
		return nil, fmt.Errorf("list topic views: %w", err)
	}
	defer func() { _ = rows.Close() }()

	views := []TopicView{}
	for rows.Next() {
		view, err := scanTopicView(rows)
		if err != nil {
			return nil, err
		}
		views = append(views, view)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list topic views: %w", err)
	}

	return views, nil
}

// TopicView is the operator's filing of one topic, the zero view when it has none.
func (s *Store) TopicView(ctx context.Context, nodeID, topicID string) (TopicView, error) {
	view, err := scanTopicView(s.readers.QueryRowContext(ctx, "SELECT node_id,topic_id,archived,stopped FROM topic_views WHERE node_id=? AND topic_id=?", nodeID, topicID))
	if errors.Is(err, sql.ErrNoRows) {
		return TopicView{NodeID: nodeID, TopicID: topicID}, nil
	}
	return view, err
}

// SetTopicView records what the operator did to a topic and answers with the
// whole state, so a caller never has to guess what the fields it did not send
// now are.
//
// Vault issuance observes Archived from this committed view. The caller must
// hold its broker mutex across this write and against resolve/mint/record/deliver:
// a SQL transaction cannot serialize a completed lookup with a later Google call.
// A sandbox's transition into archived also advances its durable access epoch,
// invalidating old agent bearers even if its node never observed the archive.
func (s *Store) SetTopicView(
	ctx context.Context, nodeID, topicID string, patch TopicViewPatch,
) (TopicView, error) {
	return writeValue(ctx, s, "SetTopicView", func(tx *sql.Tx) (TopicView, error) {
		next := TopicView{NodeID: nodeID, TopicID: topicID}

		row := tx.QueryRowContext(
			ctx,
			`SELECT node_id, topic_id, archived, stopped
		 FROM topic_views WHERE node_id = ? AND topic_id = ?`,
			nodeID, topicID,
		)

		switch existing, err := scanTopicView(row); {
		case err == nil:
			next = existing
		case !errors.Is(err, sql.ErrNoRows):
			return TopicView{}, err
		}
		wasArchived := next.Archived
		wasStopped := next.Stopped

		if patch.Archived != nil {
			next.Archived = *patch.Archived
			if next.Archived {
				next.Stopped = false
			}
		}
		if patch.Stopped != nil {
			next.Stopped = *patch.Stopped
			if next.Stopped {
				next.Archived = false
			}
		}
		_, err := tx.ExecContext(
			ctx,
			`INSERT INTO topic_views (node_id, topic_id, archived, stopped)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT (node_id, topic_id)
		 DO UPDATE SET archived = excluded.archived, stopped = excluded.stopped`,
			nodeID, topicID, next.Archived, next.Stopped,
		)
		if err != nil {
			return TopicView{}, fmt.Errorf("set topic view %s/%s: %w", nodeID, topicID, err)
		}
		if !wasArchived && next.Archived {
			if err := clearTopicFleetAccess(ctx, tx, topicID); err != nil {
				return TopicView{}, err
			}
			if err := advanceVaultAccessEpoch(ctx, tx, nodeID, topicID); err != nil {
				return TopicView{}, err
			}
			// Fence SSH in the same filing commit, even when the node misses the view.
			if _, err := tx.ExecContext(ctx, `UPDATE topic_ssh SET access_epoch = access_epoch + 1, pending_json = NULL
		WHERE topic_id = ? AND EXISTS (SELECT 1 FROM topics WHERE id = ? AND node_id = ?)`, topicID, topicID, nodeID); err != nil {
				return TopicView{}, fmt.Errorf("archive topic SSH binding: %w", err)
			}
		}
		next.Reactivated = (wasArchived || wasStopped) && !next.Archived && !next.Stopped
		if next.Reactivated {
			if err := clearTopicFleetAccess(ctx, tx, topicID); err != nil {
				return TopicView{}, err
			}
		}
		// Start: the operator asked a topic that was stopped, by them or by idling, to run again.
		start := patch.Stopped != nil && !*patch.Stopped && !next.Archived
		if err := s.fileSandboxLifecycle(ctx, tx, nodeID, topicID, next, start, wasStopped); err != nil {
			return TopicView{}, err
		}
		return next, nil
	})
}

// ReapNodes forgets every node last seen before cutoff and reports which. A
// machine that has been gone for a month is a machine that is not coming back,
// and a list of ghosts is worse than an empty one — but the hub only decides
// that about nodes it cannot currently reach, which the caller filters for with
// keep.
func (s *Store) ReapNodes(
	ctx context.Context, cutoff string, keep map[string]bool,
) ([]string, error) {
	// Not a node that still has work on it, and not one with anything left to
	// say about work it was never told to end.
	//
	// Forgetting a node takes its topics — their names, their projects and what
	// the operator archived — and since they moved here there is nothing left
	// on the machine to restore them from: it enrols again as a new node with a
	// new id. A laptop that has been in a drawer for a month is not a reason to
	// throw away what somebody called their work.
	//
	// The errands are the same argument in a sharper form. One the hub gave up
	// on is a warning that a sandbox may still be running on that machine on
	// the operator's behalf, and reaping the node would delete the only place
	// that says so, unread. Dismissing it deletes the row, which is what makes
	// the machine reapable — so this waits for a person rather than deciding
	// for them.
	rows, err := s.readers.QueryContext(
		ctx,
		`SELECT id FROM nodes
		 WHERE last_seen_at < ?
		   AND id NOT IN (SELECT node_id FROM topics)
		   AND id NOT IN (SELECT node_id FROM forgotten_topics)`,
		cutoff,
	)
	if err != nil {
		return nil, fmt.Errorf("find stale nodes: %w", err)
	}

	doomed := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()

			return nil, fmt.Errorf("scan stale node: %w", err)
		}
		if !keep[id] {
			doomed = append(doomed, id)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("find stale nodes: %w", err)
	}

	// Close the read snapshot before forgetting nodes on the writer.
	for _, id := range doomed {
		if _, err := s.ForgetNode(ctx, id); err != nil {
			return nil, err
		}
	}

	return doomed, nil
}

// ListNodes lists every enrolled node, oldest first.
func (s *Store) ListNodes(ctx context.Context) ([]Node, error) {
	// rowid breaks the tie, not id: ids are random, so two nodes enrolled in
	// the same millisecond would otherwise come back in a different order every
	// time the operator looked.
	rows, err := s.readers.QueryContext(ctx, nodeColumns+" FROM nodes ORDER BY enrolled_at, rowid")
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	nodes := []Node{}
	for rows.Next() {
		node, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}

	return nodes, nil
}

// Node is one enrolled node, or nil if the hub has never heard of it.
func (s *Store) Node(ctx context.Context, id string) (*Node, error) {
	node, err := scanNode(s.readers.QueryRowContext(ctx, nodeColumns+" FROM nodes WHERE id = ?", id))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	}

	return &node, nil
}

// MarkSeen records that a node is still there. The hub calls it while a tunnel
// is open, so that a node which has been connected for a week does not look
// like one last seen a week ago.
func (s *Store) MarkSeen(ctx context.Context, id string) error {
	if _, err := s.exec(
		ctx, "MarkSeen",
		"UPDATE nodes SET last_seen_at = ? WHERE id = ?", s.stamp(), id,
	); err != nil {
		return fmt.Errorf("mark node %s seen: %w", id, err)
	}

	return nil
}

// RecordInventory writes down what a node has on it now.
//
// The same columns enrollment fills, written again because the answer has
// changed: somebody installed or removed the program this machine clones with. What is stored is only ever the last thing a reachable node
// said — it is what the hub shows about a machine it cannot currently reach,
// and what it starts from before the first live answer of a run.
func (s *Store) RecordInventory(
	ctx context.Context, id string, canCheckout bool,
	sandboxLogRoot, sandboxDiagnosticsRoot string,
) error {
	if _, err := s.exec(
		ctx, "RecordInventory",
		"UPDATE nodes SET can_checkout = ?, sandbox_log_root = ?, sandbox_diagnostics_root = ? WHERE id = ?",
		canCheckout, sandboxLogRoot, sandboxDiagnosticsRoot, id,
	); err != nil {
		return fmt.Errorf("record what node %s has: %w", id, err)
	}

	return nil
}

// Enroll accepts a node presenting secret, which is an enrollment token the
// first time and the issued credential every time after.
//
// A node re-describes itself on every connection, because what version it runs
// is a property of the running daemon rather than of the record.
func (s *Store) Enroll(
	ctx context.Context, secret string, description protocol.EnrollRequest,
) (Enrollment, error) {
	switch {
	case strings.HasPrefix(secret, tokenPrefix):
		return s.enrollNew(ctx, secret, description)
	case strings.HasPrefix(secret, credentialPrefix):
		return s.reconnect(ctx, secret, description)
	}

	return Enrollment{}, ErrEnroll
}

// HasOperator is whether this hub has been set up yet. False on the very first
// run, and only then: the server answers it by minting a password and printing
// it once.
func (s *Store) HasOperator(ctx context.Context) (bool, error) {
	var one int
	err := s.readers.QueryRowContext(ctx, "SELECT 1 FROM operator WHERE id = 1").Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read operator: %w", err)
	}

	return true, nil
}

// SetOperatorPassword sets the operator's password. The argument is already a
// hash — what a password has to survive is a stolen database file, and only the
// auth package knows what that costs.
func (s *Store) SetOperatorPassword(ctx context.Context, passwordHash string) error {
	if _, err := s.exec(
		ctx, "SetOperatorPassword",
		`INSERT INTO operator (id, password_hash, created_at) VALUES (1, ?, ?)
		 ON CONFLICT (id) DO UPDATE SET password_hash = excluded.password_hash`,
		passwordHash, s.stamp(),
	); err != nil {
		return fmt.Errorf("set operator password: %w", err)
	}

	return nil
}

// OperatorPasswordHash is the stored hash, or empty if no password is set.
func (s *Store) OperatorPasswordHash(ctx context.Context) (string, error) {
	var passwordHash string
	err := s.readers.QueryRowContext(
		ctx, "SELECT password_hash FROM operator WHERE id = 1",
	).Scan(&passwordHash)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("read operator password: %w", err)
	}

	return passwordHash, nil
}

// CreateOperatorSession opens a logged-in session and returns the token for it,
// which like every other secret here is stored only as a hash.
func (s *Store) CreateOperatorSession(ctx context.Context, lifetime time.Duration) (string, error) {
	token, err := secret(sessionPrefix, 32)
	if err != nil {
		return "", err
	}

	created := s.now().UTC()
	if _, err := s.exec(
		ctx, "CreateOperatorSession",
		"INSERT INTO operator_sessions (token_hash, created_at, expires_at) VALUES (?, ?, ?)",
		hash(token), Stamp(created), Stamp(created.Add(lifetime)),
	); err != nil {
		return "", fmt.Errorf("open operator session: %w", err)
	}

	return token, nil
}

// OperatorSessionValid is whether this token still stands for a logged-in
// operator. Expired rows are dropped as they are met, which is the only
// sweeping a one-operator hub needs.
func (s *Store) OperatorSessionValid(ctx context.Context, token string) (bool, error) {
	var expiresAt string
	err := s.readers.QueryRowContext(
		ctx,
		"SELECT expires_at FROM operator_sessions WHERE token_hash = ?", hash(token),
	).Scan(&expiresAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read operator session: %w", err)
	}

	if expiresAt > s.stamp() {
		return true, nil
	}

	return false, s.CloseOperatorSession(ctx, token)
}

// CloseOperatorSession logs a session out.
func (s *Store) CloseOperatorSession(ctx context.Context, token string) error {
	if _, err := s.exec(
		ctx, "CloseOperatorSession",
		"DELETE FROM operator_sessions WHERE token_hash = ?", hash(token),
	); err != nil {
		return fmt.Errorf("close operator session: %w", err)
	}

	return nil
}

// RememberProjectNode remembers that work on a project happened on a node, for
// next time.
func (s *Store) RememberProjectNode(ctx context.Context, repo int64, nodeID string) error {
	if err := s.inProject(ctx, "RememberProjectNode", repo, func(tx *sql.Tx, project int64) error {
		_, err := tx.ExecContext(
			ctx,
			`INSERT INTO project_nodes (project_id, node_id, used_at) VALUES (?, ?, ?)
			 ON CONFLICT (project_id)
			 DO UPDATE SET node_id = excluded.node_id, used_at = excluded.used_at`,
			project, nodeID, s.stamp(),
		)
		if err != nil {
			return fmt.Errorf("write: %w", err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("remember project node for %d: %w", repo, err)
	}

	return nil
}

// ProjectNodes is where each project was last worked on, for defaulting the
// node.
func (s *Store) ProjectNodes(ctx context.Context) ([]ProjectNode, error) {
	rows, err := s.readers.QueryContext(
		ctx, "SELECT p.id, p.namespace, n.node_id, n.used_at FROM project_nodes n JOIN projects p ON p.id = n.project_id ORDER BY n.used_at DESC",
	)
	if err != nil {
		return nil, fmt.Errorf("list project nodes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	projects := []ProjectNode{}
	for rows.Next() {
		var p ProjectNode
		if err := rows.Scan(&p.ProjectID, &p.Repo, &p.NodeID, &p.UsedAt); err != nil {
			return nil, fmt.Errorf("scan project node: %w", err)
		}
		projects = append(projects, p)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list project nodes: %w", err)
	}

	return projects, nil
}

// SetProjectIcon gives a project a picture, replacing whatever it had.
func (s *Store) SetProjectIcon(ctx context.Context, repo int64, icon string) (ProjectIcon, error) {
	p, err := s.Project(ctx, repo)
	if err != nil {
		return ProjectIcon{}, err
	}
	stored := ProjectIcon{ProjectID: repo, Repo: p.Namespace, Icon: icon, UpdatedAt: s.stamp()}

	if err := s.inProject(ctx, "SetProjectIcon", repo, func(tx *sql.Tx, project int64) error {
		_, err := tx.ExecContext(
			ctx,
			`INSERT INTO project_icons (project_id, icon, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT (project_id)
			 DO UPDATE SET icon = excluded.icon, updated_at = excluded.updated_at`,
			project, stored.Icon, stored.UpdatedAt,
		)
		if err != nil {
			return fmt.Errorf("write: %w", err)
		}
		return nil
	}); err != nil {
		return ProjectIcon{}, fmt.Errorf("set the icon for %d: %w", repo, err)
	}

	return stored, nil
}

// ClearProjectIcon takes a project's picture away. A project that had none is
// not an error: unsetting twice is a thing a second tab does.
func (s *Store) ClearProjectIcon(ctx context.Context, repo int64) error {
	if _, err := s.exec(
		ctx, "ClearProjectIcon", "DELETE FROM project_icons WHERE project_id = ?", repo,
	); err != nil {
		return fmt.Errorf("clear the icon for %d: %w", repo, err)
	}

	return nil
}

// ProjectIcons is every icon the operator has set.
//
// All of them at once, because they are wanted all at once: a list of projects
// and a sidebar of topics both draw the whole set, and a request per project
// would be one round trip per row of a screen.
func (s *Store) ProjectIcons(ctx context.Context) ([]ProjectIcon, error) {
	rows, err := s.readers.QueryContext(
		ctx, "SELECT p.id, p.namespace, i.icon, i.updated_at FROM project_icons i JOIN projects p ON p.id = i.project_id ORDER BY p.provider,p.instance,p.namespace,p.id",
	)
	if err != nil {
		return nil, fmt.Errorf("list project icons: %w", err)
	}
	defer func() { _ = rows.Close() }()

	icons := []ProjectIcon{}
	for rows.Next() {
		var icon ProjectIcon
		if err := rows.Scan(&icon.ProjectID, &icon.Repo, &icon.Icon, &icon.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan project icon: %w", err)
		}
		icons = append(icons, icon)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list project icons: %w", err)
	}

	return icons, nil
}

// ShownName is what the hub calls a machine: the operator's name for it when
// there is one, and the machine's own hostname otherwise.
func (n Node) ShownName() string {
	if n.DisplayName != "" {
		return n.DisplayName
	}

	return n.Name
}

// RenameNode sets the operator's name for a machine, or clears it back to the
// machine's own with an empty name. The machine's name is left alone: it is
// what the node reports, and it is what an empty display name falls back to.
//
// A node that has been forgotten is not renamed — there is nothing left to
// rename — and the caller is told so.
func (s *Store) RenameNode(ctx context.Context, id, displayName string) (bool, error) {
	result, err := s.exec(
		ctx, "RenameNode", "UPDATE nodes SET display_name = ? WHERE id = ?", displayName, id,
	)
	if err != nil {
		return false, fmt.Errorf("rename node %s: %w", id, err)
	}

	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rename node %s: %w", id, err)
	}

	return changed > 0, nil
}

// SetNodeIcon gives a machine a picture, replacing whatever it had.
func (s *Store) SetNodeIcon(ctx context.Context, id, icon string) (NodeIcon, error) {
	stored := NodeIcon{NodeID: id, Icon: icon, UpdatedAt: s.stamp()}

	if _, err := s.exec(
		ctx, "SetNodeIcon",
		`INSERT INTO node_icons (node_id, icon, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT (node_id)
		 DO UPDATE SET icon = excluded.icon, updated_at = excluded.updated_at`,
		stored.NodeID, stored.Icon, stored.UpdatedAt,
	); err != nil {
		return NodeIcon{}, fmt.Errorf("set the icon for node %s: %w", id, err)
	}

	return stored, nil
}

// ClearNodeIcon takes a machine's picture away. One that had none is not an
// error, for the same reason unsetting a project icon twice is not.
func (s *Store) ClearNodeIcon(ctx context.Context, id string) error {
	if _, err := s.exec(ctx, "ClearNodeIcon", "DELETE FROM node_icons WHERE node_id = ?", id); err != nil {
		return fmt.Errorf("clear the icon for node %s: %w", id, err)
	}

	return nil
}

// NodeIcons is every icon the operator has set, all at once for the reason
// ProjectIcons is: a sidebar of topics and a screen of machines both draw the
// whole set, and a request per node would be one round trip per row.
func (s *Store) NodeIcons(ctx context.Context) ([]NodeIcon, error) {
	rows, err := s.readers.QueryContext(
		ctx, "SELECT node_id, icon, updated_at FROM node_icons ORDER BY node_id",
	)
	if err != nil {
		return nil, fmt.Errorf("list node icons: %w", err)
	}
	defer func() { _ = rows.Close() }()

	icons := []NodeIcon{}
	for rows.Next() {
		var icon NodeIcon
		if err := rows.Scan(&icon.NodeID, &icon.Icon, &icon.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan node icon: %w", err)
		}
		icons = append(icons, icon)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list node icons: %w", err)
	}

	return icons, nil
}

// SetProjectFavorite marks a project as a favourite. Marking one that already
// is keeps the mark it has: the second tab that clicks the star does not move
// the project.
func (s *Store) SetProjectFavorite(ctx context.Context, repo int64) (ProjectFavorite, error) {
	p, err := s.Project(ctx, repo)
	if err != nil {
		return ProjectFavorite{}, err
	}
	favorite := ProjectFavorite{ProjectID: repo, Repo: p.Namespace, CreatedAt: s.stamp()}

	// The no-op update is what makes the existing row come back: DO NOTHING
	// returns nothing, and the caller is told when the mark was made rather
	// than when it was asked for again.
	if err := s.inProject(ctx, "SetProjectFavorite", repo, func(tx *sql.Tx, project int64) error {
		if err := tx.QueryRowContext(
			ctx,
			`INSERT INTO project_favorites (project_id, created_at) VALUES (?, ?)
			 ON CONFLICT (project_id) DO UPDATE SET created_at = created_at
			 RETURNING created_at`,
			project, favorite.CreatedAt,
		).Scan(&favorite.CreatedAt); err != nil {
			return fmt.Errorf("write: %w", err)
		}
		return nil
	}); err != nil {
		return ProjectFavorite{}, fmt.Errorf("favourite %d: %w", repo, err)
	}

	return favorite, nil
}

// ClearProjectFavorite unmarks a project. One that was not marked is not an
// error: unmarking twice is a thing a second tab does.
func (s *Store) ClearProjectFavorite(ctx context.Context, repo int64) error {
	if _, err := s.exec(
		ctx, "ClearProjectFavorite", "DELETE FROM project_favorites WHERE project_id = ?", repo,
	); err != nil {
		return fmt.Errorf("unfavourite %d: %w", repo, err)
	}

	return nil
}

// ProjectFavorites is every project the operator marked, by name.
//
// All of them at once, for the reason ProjectIcons is: a screen of projects
// draws the whole set, and a request per project would be a round trip per row.
func (s *Store) ProjectFavorites(ctx context.Context) ([]ProjectFavorite, error) {
	rows, err := s.readers.QueryContext(
		ctx, "SELECT p.id, p.namespace, f.created_at FROM project_favorites f JOIN projects p ON p.id = f.project_id ORDER BY p.provider,p.instance,p.namespace,p.id",
	)
	if err != nil {
		return nil, fmt.Errorf("list project favourites: %w", err)
	}
	defer func() { _ = rows.Close() }()

	favorites := []ProjectFavorite{}
	for rows.Next() {
		var favorite ProjectFavorite
		if err := rows.Scan(&favorite.ProjectID, &favorite.Repo, &favorite.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan project favourite: %w", err)
		}
		favorites = append(favorites, favorite)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list project favourites: %w", err)
	}

	return favorites, nil
}

func (s *Store) enrollNew(
	ctx context.Context, token string, description protocol.EnrollRequest,
) (Enrollment, error) {
	tokenHash := hash(token)

	var expiresAt string
	var usesAllowed, uses int
	err := s.readers.QueryRowContext(
		ctx,
		"SELECT expires_at, uses_allowed, uses FROM enrollment_tokens WHERE token_hash = ?",
		tokenHash,
	).Scan(&expiresAt, &usesAllowed, &uses)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Enrollment{}, ErrEnroll
	case err != nil:
		return Enrollment{}, fmt.Errorf("read enrollment token: %w", err)
	}

	// Both bounds are checked here, where enrollment actually happens, rather
	// than swept in the background: a token that stayed valid would be a
	// permanent key to the hub sitting in a container's environment, and a
	// sweep that has not run yet is not a bound.
	if expiresAt <= s.stamp() || uses >= usesAllowed {
		return Enrollment{}, ErrEnroll
	}

	id, err := secret(nodePrefix, 16)
	if err != nil {
		return Enrollment{}, err
	}
	credential, err := secret(credentialPrefix, 24)
	if err != nil {
		return Enrollment{}, err
	}

	seen := s.stamp()
	node := Node{
		ID:          id,
		Name:        description.Name,
		Platform:    description.Platform,
		Version:     description.Version,
		ProjectDir:  description.ProjectDir,
		Home:        description.Home,
		CanCheckout: description.CanCheckout,
		EnrolledAt:  seen,
		LastSeenAt:  seen,
	}

	// One transaction: a node record without its token's use counted would let
	// the token enrol one more node than the operator allowed.
	return writeValue(ctx, s, "Enroll", func(tx *sql.Tx) (Enrollment, error) {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO nodes (id, name, platform, version, project_dir, home,
		                    can_checkout, credential_hash, enrolled_at, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			node.ID, node.Name, node.Platform, node.Version, node.ProjectDir,
			node.Home, node.CanCheckout, hash(credential), node.EnrolledAt, node.LastSeenAt,
		); err != nil {
			return Enrollment{}, fmt.Errorf("insert node: %w", err)
		}

		if _, err := tx.ExecContext(
			ctx,
			"UPDATE enrollment_tokens SET uses = uses + 1, last_used_at = ? WHERE token_hash = ?",
			node.LastSeenAt, tokenHash,
		); err != nil {
			return Enrollment{}, fmt.Errorf("count enrollment token use: %w", err)
		}
		return Enrollment{Node: node, Credential: credential}, nil
	})
}

func (s *Store) reconnect(
	ctx context.Context, credential string, description protocol.EnrollRequest,
) (Enrollment, error) {
	node, err := scanNode(
		s.readers.QueryRowContext(ctx, nodeColumns+" FROM nodes WHERE credential_hash = ?", hash(credential)),
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Enrollment{}, ErrEnroll
	case err != nil:
		return Enrollment{}, err
	}

	// Re-read at every reconnection rather than remembered: `gh` gets
	// installed, and a node that can check out now could not an hour ago.
	node.Name = description.Name
	node.Platform = description.Platform
	node.Version = description.Version
	node.ProjectDir = description.ProjectDir
	node.Home = description.Home
	node.CanCheckout = description.CanCheckout
	node.LastSeenAt = s.stamp()

	if _, err := s.exec(
		ctx, "Enroll",
		`UPDATE nodes SET name = ?, platform = ?, version = ?, project_dir = ?,
		                  home = ?, can_checkout = ?, last_seen_at = ?
		 WHERE id = ?`,
		node.Name, node.Platform, node.Version, node.ProjectDir,
		node.Home, node.CanCheckout, node.LastSeenAt, node.ID,
	); err != nil {
		return Enrollment{}, fmt.Errorf("update node %s: %w", node.ID, err)
	}

	return Enrollment{Node: node, Credential: credential}, nil
}

// stamp is the current time in the format every timestamp column holds.
func (s *Store) stamp() string {
	return Stamp(s.now())
}

// Stamp is a time in the format every timestamp column holds. It is exported
// because comparing a stored timestamp against "now" is something callers
// outside this package do, and doing it in any other format would compare two
// strings that only look alike.
func Stamp(t time.Time) string {
	return t.UTC().Format(timeFormat)
}

// Time reads a stored timestamp back. It is the inverse of Stamp, and it is
// exported for the same reason.
//
// An unparseable value — including the empty string a column defaults to — comes
// back as the zero time rather than as an error. There is nothing a caller could
// do with the error that is better than the absence: the row is data this hub
// wrote, and one that has been damaged is a fact this hub no longer knows.
func Time(stamp string) time.Time {
	at, err := time.Parse(timeFormat, stamp)
	if err != nil {
		return time.Time{}
	}

	return at.UTC()
}

// scanner is what a *sql.Row and a *sql.Rows have in common, so that a query for
// one record and a query for many can share the scanning.
//
// "No rows" comes back wrapped like any other scan failure. Callers that treat
// it as an absence rather than an error say so with errors.Is, which reaches
// through the wrapping.
type scanner interface {
	Scan(dest ...any) error
}

const nodeColumns = `SELECT id, name, display_name, platform, version, project_dir, home,
                            can_checkout, sandbox_log_root, sandbox_diagnostics_root, enrolled_at, last_seen_at`

func scanNode(row scanner) (Node, error) {
	var node Node

	if err := row.Scan(
		&node.ID, &node.Name, &node.DisplayName, &node.Platform, &node.Version,
		&node.ProjectDir, &node.Home, &node.CanCheckout, &node.SandboxLogRoot, &node.SandboxDiagnosticsRoot,
		&node.EnrolledAt, &node.LastSeenAt,
	); err != nil {
		return Node{}, fmt.Errorf("scan node: %w", err)
	}

	return node, nil
}

func scanTopicView(row scanner) (TopicView, error) {
	var view TopicView

	if err := row.Scan(&view.NodeID, &view.TopicID, &view.Archived, &view.Stopped); err != nil {
		return TopicView{}, fmt.Errorf("scan topic view: %w", err)
	}

	return view, nil
}

// NewID is an identifier for something the hub records: a prefix, an underscore
// and eight bytes of randomness. Exported because topics are the hub's now, and
// the hub is what names them.
func NewID(prefix string) string {
	id, err := secret(prefix+"_", 8)
	if err != nil {
		// crypto/rand does not fail on any platform this daemon runs on, and a
		// hub that cannot generate ids has nothing useful left to do.
		panic("store: no randomness available: " + err.Error())
	}

	return id
}

// secret is a prefixed, full-entropy random token.
func secret(prefix string, size int) (string, error) {
	buffer := make([]byte, size)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("read randomness: %w", err)
	}

	return prefix + hex.EncodeToString(buffer), nil
}

func hash(value string) string {
	sum := sha256.Sum256([]byte(value))

	return hex.EncodeToString(sum[:])
}
