package store

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

var (
	ErrFleetNotFound       = errors.New("fleet entry does not exist")
	ErrFleetDuplicate      = errors.New("fleet name or SSH identity already exists")
	ErrFleetCredentialUsed = errors.New("remove or replace machines using the Fleet credential before deleting it")
	ErrFleetTopicAccess    = errors.New("fleet topic is not owned by this node or is archived")
	ErrFleetAliasCollision = errors.New("fleet machine label collision")
	ErrFleetLabelsInvalid  = errors.New("invalid Fleet machine labels")
)

const (
	FleetAliasCountLimit       = 16
	FleetAliasBytesLimit       = 128
	FleetDescriptionBytesLimit = 512
)

type FleetMachineSettings struct {
	Name         string
	Aliases      []string
	Description  string
	Endpoint     string
	Port         int
	Account      string
	CredentialID string
	HostKey      string
	NodeIDs      []string
}

type FleetMachine struct {
	ID string
	FleetMachineSettings
	CreatedAt string
}

// FleetSnapshot contains public metadata only. Fleet private keys are write-only.
type FleetSnapshot struct {
	Revision    uint64
	Credentials []sshkeys.Key
	Machines    []FleetMachine
}

type FleetPolicy string

const (
	FleetDeny     FleetPolicy = "deny"
	FleetApproval FleetPolicy = "approval"
	FleetAllow    FleetPolicy = "allow"
)

type FleetShare struct {
	MachineID string
	Policy    FleetPolicy
}

// FleetInventory works without a configured encryption key.
func (s *Store) FleetInventory(ctx context.Context) (FleetSnapshot, error) {
	return readValue(ctx, s, "FleetInventory", func(tx *sql.Tx) (FleetSnapshot, error) {
		return readFleetInventory(ctx, tx)
	})
}

func readFleetInventory(ctx context.Context, tx *sql.Tx) (FleetSnapshot, error) {
	snapshot := FleetSnapshot{Credentials: []sshkeys.Key{}, Machines: []FleetMachine{}}
	if err := tx.QueryRowContext(ctx, "SELECT revision FROM fleet_settings WHERE id=1").Scan(&snapshot.Revision); err != nil {
		return snapshot, fmt.Errorf("read Fleet revision: %w", err)
	}
	rows, err := tx.QueryContext(ctx, "SELECT id, label, algorithm, fingerprint, public_key, created_at FROM fleet_credentials ORDER BY label, id")
	if err != nil {
		return snapshot, fmt.Errorf("read Fleet credentials: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var key sshkeys.Key
		if err := rows.Scan(&key.ID, &key.Label, &key.Algorithm, &key.Fingerprint, &key.PublicKey, &key.CreatedAt); err != nil {
			return snapshot, fmt.Errorf("read Fleet credential: %w", err)
		}
		snapshot.Credentials = append(snapshot.Credentials, key)
	}
	if err := rows.Err(); err != nil {
		return snapshot, fmt.Errorf("read Fleet credentials: %w", err)
	}
	if err := rows.Close(); err != nil {
		return snapshot, fmt.Errorf("close Fleet credentials: %w", err)
	}
	rows, err = tx.QueryContext(ctx, "SELECT id, name, endpoint, port, account, credential_id, host_key, created_at, aliases, description FROM fleet_machines ORDER BY name, id")
	if err != nil {
		return snapshot, fmt.Errorf("read Fleet machines: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var machine FleetMachine
		var aliases string
		if err := rows.Scan(&machine.ID, &machine.Name, &machine.Endpoint, &machine.Port, &machine.Account, &machine.CredentialID, &machine.HostKey, &machine.CreatedAt, &aliases, &machine.Description); err != nil {
			return snapshot, fmt.Errorf("read Fleet machine: %w", err)
		}
		if err := json.Unmarshal([]byte(aliases), &machine.Aliases); err != nil {
			return snapshot, fmt.Errorf("read Fleet machine aliases: %w", err)
		}
		machine.NodeIDs = []string{}
		snapshot.Machines = append(snapshot.Machines, machine)
	}
	if err := rows.Err(); err != nil {
		return snapshot, fmt.Errorf("read Fleet machines: %w", err)
	}
	if err := rows.Close(); err != nil {
		return snapshot, fmt.Errorf("close Fleet machines: %w", err)
	}
	for i := range snapshot.Machines {
		rows, err := tx.QueryContext(ctx, "SELECT node_id FROM fleet_machine_nodes WHERE machine_id=? ORDER BY node_id", snapshot.Machines[i].ID)
		if err != nil {
			return snapshot, fmt.Errorf("read Fleet eligible nodes: %w", err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return snapshot, fmt.Errorf("read Fleet eligible node: %w", err)
			}
			snapshot.Machines[i].NodeIDs = append(snapshot.Machines[i].NodeIDs, id)
		}
		err = rows.Err()
		closeErr := rows.Close()
		if err != nil {
			return snapshot, fmt.Errorf("read Fleet eligible nodes: %w", err)
		}
		if closeErr != nil {
			return snapshot, fmt.Errorf("close Fleet eligible nodes: %w", closeErr)
		}
	}
	return snapshot, nil
}

// advanceFleetRevision takes the SQLite writer lock before validation reads, so
// global/Fleet imports also exclude each other across separate Store connections.
func advanceFleetRevision(ctx context.Context, tx *sql.Tx, expected uint64) error {
	result, err := tx.ExecContext(ctx, "UPDATE fleet_settings SET revision=revision+1 WHERE id=1 AND revision=?", expected)
	if err != nil {
		return fmt.Errorf("advance Fleet revision: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read Fleet revision result: %w", err)
	}
	// Caller validation: stale inventory and share edits cannot overwrite newer edits.
	if n != 1 {
		return ErrStaleRevision
	}
	return nil
}

// GenerateFleetCredential stores a new Ed25519 identity through the import path.
func (s *Store) GenerateFleetCredential(ctx context.Context, expected uint64, label string) (FleetSnapshot, error) {
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return FleetSnapshot{}, fmt.Errorf("generate Fleet credential: %w", err)
	}
	defer clear(privateKey)
	block, err := ssh.MarshalPrivateKey(privateKey, "")
	if err != nil {
		return FleetSnapshot{}, fmt.Errorf("marshal Fleet credential: %w", err)
	}
	defer clear(block.Bytes)
	encoded := pem.EncodeToMemory(block)
	defer clear(encoded)
	return s.ImportFleetCredential(ctx, expected, label, encoded, nil)
}

func (s *Store) ImportFleetCredential(ctx context.Context, expected uint64, label string, privateKey, passphrase []byte) (FleetSnapshot, error) {
	if err := sshkeys.ValidateLabel(label); err != nil {
		return FleetSnapshot{}, fmt.Errorf("validate Fleet credential label: %w", err)
	}
	material, key, err := sshkeys.Import(privateKey, passphrase)
	if err != nil {
		return FleetSnapshot{}, fmt.Errorf("import Fleet credential: %w", err)
	}
	defer clear(material)
	sealed, err := s.encryptSecret(string(material))
	if err != nil {
		return FleetSnapshot{}, err
	}
	key.ID, err = secret("flc_", sshKeyIDBytes)
	if err != nil {
		return FleetSnapshot{}, err
	}
	key.Label, key.CreatedAt = label, s.stamp()
	return writeValue(ctx, s, "ImportFleetCredential", func(tx *sql.Tx) (FleetSnapshot, error) {
		if err := advanceFleetRevision(ctx, tx, expected); err != nil {
			return FleetSnapshot{}, err
		}
		var duplicate bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ssh_keys WHERE fingerprint=?) OR
		EXISTS(SELECT 1 FROM fleet_credentials WHERE fingerprint=? OR label=?)`, key.Fingerprint, key.Fingerprint, label).Scan(&duplicate); err != nil {
			return FleetSnapshot{}, fmt.Errorf("check Fleet credential identity: %w", err)
		}
		// Caller validation: the same identity must never have an unrestricted global path.
		if duplicate {
			return FleetSnapshot{}, ErrFleetDuplicate
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO fleet_credentials (id,label,algorithm,fingerprint,public_key,private_key,created_at) VALUES (?,?,?,?,?,?,?)`, key.ID, label, key.Algorithm, key.Fingerprint, key.PublicKey, sealed, key.CreatedAt); err != nil {
			return FleetSnapshot{}, fmt.Errorf("store Fleet credential: %w", err)
		}
		return readFleetInventory(ctx, tx)
	})
}

// RenameFleetCredential changes only the public label, preserving signing and access state.
func (s *Store) RenameFleetCredential(ctx context.Context, expected uint64, id, label string) (FleetSnapshot, error) {
	if err := sshkeys.ValidateLabel(label); err != nil {
		return FleetSnapshot{}, fmt.Errorf("validate Fleet credential label: %w", err)
	}
	return writeValue(ctx, s, "RenameFleetCredential", func(tx *sql.Tx) (FleetSnapshot, error) {
		if err := advanceFleetRevision(ctx, tx, expected); err != nil {
			return FleetSnapshot{}, err
		}
		var exists, duplicate bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM fleet_credentials WHERE id=?), EXISTS(SELECT 1 FROM fleet_credentials WHERE label=? AND id!=?)", id, label, id).Scan(&exists, &duplicate); err != nil {
			return FleetSnapshot{}, fmt.Errorf("check Fleet credential label: %w", err)
		}
		// Caller validation: an unknown credential cannot be renamed.
		if !exists {
			return FleetSnapshot{}, ErrFleetNotFound
		}
		// Caller validation: labels are unique, excluding the credential itself.
		if duplicate {
			return FleetSnapshot{}, ErrFleetDuplicate
		}
		if _, err := tx.ExecContext(ctx, "UPDATE fleet_credentials SET label=? WHERE id=?", label, id); err != nil {
			return FleetSnapshot{}, fmt.Errorf("rename Fleet credential: %w", err)
		}
		return readFleetInventory(ctx, tx)
	})
}

func (s *Store) DeleteFleetCredential(ctx context.Context, expected uint64, id string) (FleetSnapshot, error) {
	return writeValue(ctx, s, "DeleteFleetCredential", func(tx *sql.Tx) (FleetSnapshot, error) {
		if err := advanceFleetRevision(ctx, tx, expected); err != nil {
			return FleetSnapshot{}, err
		}
		var used bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM fleet_machines WHERE credential_id=?)", id).Scan(&used); err != nil {
			return FleetSnapshot{}, fmt.Errorf("check Fleet credential use: %w", err)
		}
		// Caller validation: a machine cannot be left without its credential.
		if used {
			return FleetSnapshot{}, ErrFleetCredentialUsed
		}
		if err := deleteFleetEntry(ctx, tx, "DELETE FROM fleet_credentials WHERE id=?", id); err != nil {
			return FleetSnapshot{}, err
		}
		return readFleetInventory(ctx, tx)
	})
}

// SaveFleetMachine creates when id is empty, otherwise replaces the complete
// machine and eligibility set. Only non-label edits cancel pending requests/permits.
func (s *Store) SaveFleetMachine(ctx context.Context, expected uint64, id string, settings FleetMachineSettings) (FleetSnapshot, error) {
	if err := ValidateFleetMachine(&settings); err != nil {
		return FleetSnapshot{}, err
	}
	creating := id == ""
	var err error
	if creating {
		id, err = secret("flm_", sshKeyIDBytes)
		if err != nil {
			return FleetSnapshot{}, err
		}
	}
	return writeValue(ctx, s, "SaveFleetMachine", func(tx *sql.Tx) (FleetSnapshot, error) {
		if err := advanceFleetRevision(ctx, tx, expected); err != nil {
			return FleetSnapshot{}, err
		}
		inventory, err := readFleetInventory(ctx, tx)
		if err != nil {
			return FleetSnapshot{}, err
		}
		clearAccess := creating
		if err := validateFleetIdentity(inventory, id, settings); err != nil {
			return FleetSnapshot{}, err
		}
		for _, machine := range inventory.Machines {
			// Caller validation: compare the saved non-label fields before deciding whether to revoke access.
			if machine.ID == id {
				oldNodes, newNodes := slices.Clone(machine.NodeIDs), slices.Clone(settings.NodeIDs)
				slices.Sort(oldNodes)
				slices.Sort(newNodes)
				clearAccess = machine.Name != settings.Name || machine.Endpoint != settings.Endpoint || machine.Port != settings.Port || machine.Account != settings.Account || machine.CredentialID != settings.CredentialID || machine.HostKey != settings.HostKey || !slices.Equal(oldNodes, newNodes)
			}
		}
		// Caller validation: all references must exist before the machine is persisted.
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM fleet_credentials WHERE id=?)", settings.CredentialID).Scan(&exists); err != nil {
			return FleetSnapshot{}, fmt.Errorf("check Fleet credential: %w", err)
		}
		if !exists {
			return FleetSnapshot{}, ErrFleetNotFound
		}
		for _, node := range settings.NodeIDs {
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM nodes WHERE id=?)", node).Scan(&exists); err != nil {
				return FleetSnapshot{}, fmt.Errorf("check Fleet node: %w", err)
			}
			if !exists {
				return FleetSnapshot{}, ErrFleetNotFound
			}
		}
		aliases, err := json.Marshal(settings.Aliases)
		if err != nil {
			return FleetSnapshot{}, fmt.Errorf("encode Fleet aliases: %w", err)
		}
		if creating {
			_, err = tx.ExecContext(ctx, `INSERT INTO fleet_machines (id,name,endpoint,port,account,credential_id,host_key,created_at,aliases,description) VALUES (?,?,?,?,?,?,?,?,?,?)`, id, settings.Name, settings.Endpoint, settings.Port, settings.Account, settings.CredentialID, settings.HostKey, s.stamp(), string(aliases), settings.Description)
		} else {
			var result sql.Result
			result, err = tx.ExecContext(ctx, `UPDATE fleet_machines SET name=?,endpoint=?,port=?,account=?,credential_id=?,host_key=?,aliases=?,description=? WHERE id=?`, settings.Name, settings.Endpoint, settings.Port, settings.Account, settings.CredentialID, settings.HostKey, string(aliases), settings.Description, id)
			if err == nil {
				var n int64
				n, err = result.RowsAffected()
				if err == nil && n == 0 {
					return FleetSnapshot{}, ErrFleetNotFound
				}
			}
		}
		if err != nil {
			return FleetSnapshot{}, fmt.Errorf("write Fleet machine: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM fleet_machine_nodes WHERE machine_id=?", id); err != nil {
			return FleetSnapshot{}, fmt.Errorf("replace Fleet eligible nodes: %w", err)
		}
		for _, node := range settings.NodeIDs {
			if _, err := tx.ExecContext(ctx, "INSERT INTO fleet_machine_nodes (machine_id,node_id) VALUES (?,?)", id, node); err != nil {
				return FleetSnapshot{}, fmt.Errorf("write Fleet eligible node: %w", err)
			}
		}
		// Caller validation: approval state remains valid when only descriptive labels changed.
		if clearAccess {
			if err := clearFleetMachineAccess(ctx, tx, id); err != nil {
				return FleetSnapshot{}, err
			}
		}
		return readFleetInventory(ctx, tx)
	})
}

// LabelFleetMachine changes only descriptive fields, preserving SSH configuration and approval state.
func (s *Store) LabelFleetMachine(ctx context.Context, expected uint64, id string, aliases []string, description string) (uint64, error) {
	return writeValue(ctx, s, "LabelFleetMachine", func(tx *sql.Tx) (uint64, error) {
		if err := advanceFleetRevision(ctx, tx, expected); err != nil {
			return 0, err
		}
		inventory, err := readFleetInventory(ctx, tx)
		if err != nil {
			return 0, err
		}
		index := slices.IndexFunc(inventory.Machines, func(machine FleetMachine) bool { return machine.ID == id })
		// Caller validation: labeling requires an existing machine, never an implicit creation.
		if index < 0 {
			return 0, ErrFleetNotFound
		}
		settings := inventory.Machines[index].FleetMachineSettings
		settings.Aliases, settings.Description = aliases, description
		if err := ValidateFleetLabels(&settings); err != nil {
			return 0, err
		}
		if err := validateFleetIdentity(inventory, id, settings); err != nil {
			return 0, err
		}
		encoded, err := json.Marshal(settings.Aliases)
		if err != nil {
			return 0, fmt.Errorf("encode Fleet aliases: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE fleet_machines SET aliases=?,description=? WHERE id=?", string(encoded), settings.Description, id); err != nil {
			return 0, fmt.Errorf("label Fleet machine: %w", err)
		}
		return inventory.Revision, nil
	})
}

func validateFleetIdentity(inventory FleetSnapshot, id string, settings FleetMachineSettings) error {
	for _, machine := range inventory.Machines {
		// Caller validation: the existing row does not collide with its replacement.
		if machine.ID == id {
			continue
		}
		// Caller validation: names retain exact uniqueness; comparisons involving aliases ignore case.
		if machine.Name == settings.Name {
			return ErrFleetDuplicate
		}
		for _, alias := range machine.Aliases {
			// Caller validation: a name cannot reuse another machine's alias.
			if strings.EqualFold(alias, settings.Name) {
				return fmt.Errorf("%w: name %q matches alias %q on machine %q", ErrFleetAliasCollision, settings.Name, alias, machine.Name)
			}
		}
		for _, alias := range settings.Aliases {
			// Caller validation: an alias cannot reuse another machine's name.
			if strings.EqualFold(alias, machine.Name) {
				return fmt.Errorf("%w: alias %q matches machine %q", ErrFleetAliasCollision, alias, machine.Name)
			}
			for _, existing := range machine.Aliases {
				// Caller validation: aliases identify one machine across the whole inventory.
				if strings.EqualFold(alias, existing) {
					return fmt.Errorf("%w: alias %q matches alias on machine %q", ErrFleetAliasCollision, alias, machine.Name)
				}
			}
		}
	}
	return nil
}

func (s *Store) DeleteFleetMachine(ctx context.Context, expected uint64, id string) (FleetSnapshot, error) {
	return writeValue(ctx, s, "DeleteFleetMachine", func(tx *sql.Tx) (FleetSnapshot, error) {
		if err := advanceFleetRevision(ctx, tx, expected); err != nil {
			return FleetSnapshot{}, err
		}
		if err := deleteFleetEntry(ctx, tx, "DELETE FROM fleet_machines WHERE id=?", id); err != nil {
			return FleetSnapshot{}, err
		}
		return readFleetInventory(ctx, tx)
	})
}

func deleteFleetEntry(ctx context.Context, tx *sql.Tx, query, id string) error {
	result, err := tx.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("delete Fleet entry: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read Fleet deletion result: %w", err)
	}
	// Caller validation: unknown IDs are errors, not successful deletions.
	if n != 1 {
		return ErrFleetNotFound
	}
	return nil
}

// TopicFleetShares returns explicit shares; every absent machine denies access.
func (s *Store) TopicFleetShares(ctx context.Context, topicID string) (uint64, []FleetShare, error) {
	var revision uint64
	shares, err := readValue(ctx, s, "TopicFleetShares", func(tx *sql.Tx) ([]FleetShare, error) {
		if err := tx.QueryRowContext(ctx, "SELECT revision FROM fleet_settings WHERE id=1").Scan(&revision); err != nil {
			return nil, fmt.Errorf("read Fleet revision: %w", err)
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM topics WHERE id=?)", topicID).Scan(&exists); err != nil {
			return nil, fmt.Errorf("read Fleet topic: %w", err)
		}
		// Caller validation: missing topics are not empty inventories.
		if !exists {
			return nil, ErrFleetNotFound
		}
		rows, err := tx.QueryContext(ctx, "SELECT machine_id,policy FROM topic_fleet_shares WHERE topic_id=? ORDER BY machine_id", topicID)
		if err != nil {
			return nil, fmt.Errorf("read Fleet shares: %w", err)
		}
		defer func() { _ = rows.Close() }()
		shares := []FleetShare{}
		for rows.Next() {
			var share FleetShare
			if err := rows.Scan(&share.MachineID, &share.Policy); err != nil {
				return nil, fmt.Errorf("read Fleet share: %w", err)
			}
			shares = append(shares, share)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read Fleet shares: %w", err)
		}
		return shares, nil
	})
	if err != nil {
		return 0, nil, err
	}
	return revision, shares, nil
}

// TopicFleetMachines intersects shares with explicitly eligible nodes. The caller must authenticate nodeID; a supplied label is not proof.
// Listing asserts configured access only, not SSH connectivity or approval.
func (s *Store) TopicFleetMachines(ctx context.Context, nodeID, topicID string) ([]FleetMachine, error) {
	return readValue(ctx, s, "TopicFleetMachines", func(tx *sql.Tx) ([]FleetMachine, error) {
		var owned bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topics t WHERE t.id=? AND t.node_id=?
		AND NOT EXISTS(SELECT 1 FROM topic_views v WHERE v.topic_id=t.id AND v.node_id=t.node_id AND v.archived=1))`, topicID, nodeID).Scan(&owned); err != nil {
			return nil, fmt.Errorf("read Fleet topic ownership: %w", err)
		}
		// Caller validation: nodes cannot borrow another topic or an archived authority.
		if !owned {
			return nil, ErrFleetTopicAccess
		}
		snapshot, err := readFleetInventory(ctx, tx)
		if err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT s.machine_id FROM topic_fleet_shares s JOIN fleet_machine_nodes n
		ON n.machine_id=s.machine_id WHERE s.topic_id=? AND n.node_id=? AND s.policy!='deny'`, topicID, nodeID)
		if err != nil {
			return nil, fmt.Errorf("read accessible Fleet machines: %w", err)
		}
		defer func() { _ = rows.Close() }()
		accessible := map[string]bool{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, fmt.Errorf("read accessible Fleet machine: %w", err)
			}
			accessible[id] = true
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read accessible Fleet machines: %w", err)
		}
		machines := []FleetMachine{}
		for _, machine := range snapshot.Machines {
			// Caller validation: missing/denied shares and ineligible nodes never list.
			if accessible[machine.ID] {
				machines = append(machines, machine)
			}
		}
		return machines, nil
	})
}

// SetTopicFleetShare changes only this topic's policy, never machine eligibility.
// Only changed policies invalidate permits; pending attempts are rechecked by
// the later signing implementation at issuance.
func (s *Store) SetTopicFleetShare(ctx context.Context, expected uint64, topicID, machineID string, policy FleetPolicy) (FleetSnapshot, error) {
	// Caller validation: only the three approved share policies are persisted.
	if policy != FleetDeny && policy != FleetApproval && policy != FleetAllow {
		return FleetSnapshot{}, errors.New("fleet policy must be deny, approval or allow")
	}
	return writeValue(ctx, s, "SetTopicFleetShare", func(tx *sql.Tx) (FleetSnapshot, error) {
		if err := advanceFleetRevision(ctx, tx, expected); err != nil {
			return FleetSnapshot{}, err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topics WHERE id=?) AND EXISTS(SELECT 1 FROM fleet_machines WHERE id=?)`, topicID, machineID).Scan(&exists); err != nil {
			return FleetSnapshot{}, fmt.Errorf("check Fleet share references: %w", err)
		}
		// Caller validation: a share cannot reference an absent topic or machine.
		if !exists {
			return FleetSnapshot{}, ErrFleetNotFound
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM fleet_permits WHERE topic_id=? AND machine_id=? AND NOT EXISTS
		(SELECT 1 FROM topic_fleet_shares WHERE topic_id=? AND machine_id=? AND policy=?)`, topicID, machineID, topicID, machineID, policy); err != nil {
			return FleetSnapshot{}, fmt.Errorf("clear Fleet share permits: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO topic_fleet_shares (topic_id,machine_id,policy) VALUES (?,?,?)
		ON CONFLICT(topic_id,machine_id) DO UPDATE SET policy=excluded.policy`, topicID, machineID, policy); err != nil {
			return FleetSnapshot{}, fmt.Errorf("write Fleet share: %w", err)
		}
		return readFleetInventory(ctx, tx)
	})
}

func clearFleetMachineAccess(ctx context.Context, tx *sql.Tx, machineID string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM fleet_pending_requests WHERE machine_id=?", machineID); err != nil {
		return fmt.Errorf("cancel Fleet machine requests: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM fleet_permits WHERE machine_id=?", machineID); err != nil {
		return fmt.Errorf("clear Fleet machine permits: %w", err)
	}
	return nil
}

func clearTopicFleetAccess(ctx context.Context, tx *sql.Tx, topicID string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM fleet_pending_requests WHERE topic_id=?", topicID); err != nil {
		return fmt.Errorf("cancel topic Fleet requests: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM fleet_permits WHERE topic_id=?", topicID); err != nil {
		return fmt.Errorf("clear topic Fleet permits: %w", err)
	}
	return nil
}

func clearLifecycleFleetAccess(ctx context.Context, tx *sql.Tx, topicID string, op *lifecycle.Operation) error {
	// Stop suspends sandbox storage through a real operation. Preserve approvals
	// during that suspend and its reports, not during other operations while stopped.
	if op != nil && op.Kind == lifecycle.KindSuspend {
		var stopped bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic_views v JOIN topics t
		ON t.id=v.topic_id AND t.node_id=v.node_id WHERE t.id=? AND v.stopped=1 AND v.archived=0)`, topicID).Scan(&stopped); err != nil {
			return fmt.Errorf("read Fleet stopped state: %w", err)
		}
		if stopped {
			return nil
		}
	}
	return clearTopicFleetAccess(ctx, tx, topicID)
}

// ValidateFleetMachine validates public fields and canonicalizes the host key.
// API handlers use the same validation as the store before beginning a mutation.
func ValidateFleetMachine(settings *FleetMachineSettings) error {
	if err := ValidateFleetLabels(settings); err != nil {
		return err
	}
	// Caller validation: names are bounded display text, not SSH aliases.
	if settings.Name == "" || strings.TrimSpace(settings.Name) != settings.Name || len(settings.Name) > 128 || strings.ContainsFunc(settings.Name, unicode.IsControl) {
		return errors.New("fleet machine name must contain 1–128 bytes without surrounding whitespace or control characters")
	}
	// Caller validation: only one direct DNS/IP endpoint is accepted, no scopes or SSH directives.
	if err := fleet.ValidateEndpoint(settings.Endpoint, settings.Port); err != nil {
		return fmt.Errorf("validate Fleet endpoint: %w", err)
	}
	if err := fleet.ValidateAccount(settings.Account); err != nil {
		return fmt.Errorf("validate Fleet account: %w", err)
	}
	key, err := sshkeys.PublicKey(settings.HostKey)
	// Caller validation: only one supported raw public key is a Fleet host pin.
	if err != nil {
		return errors.New("fleet host key must contain one raw Ed25519, RSA or ECDSA public key")
	}
	settings.HostKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	seen := map[string]bool{}
	for _, node := range settings.NodeIDs {
		// Caller validation: an eligibility set cannot contain empty or repeated IDs.
		if node == "" || seen[node] {
			return errors.New("fleet eligible nodes must contain unique nonempty IDs")
		}
		seen[node] = true
	}
	return nil
}

// ValidateFleetLabels bounds display-only labels and trims aliases in place.
func ValidateFleetLabels(settings *FleetMachineSettings) error {
	// Caller validation: labels have bounded size and cannot contain control characters.
	if len(settings.Aliases) > FleetAliasCountLimit {
		return fmt.Errorf("%w: aliases must contain at most %d entries", ErrFleetLabelsInvalid, FleetAliasCountLimit)
	}
	// Caller validation: descriptions are bounded one-line display text.
	if len(settings.Description) > FleetDescriptionBytesLimit || strings.ContainsFunc(settings.Description, unicode.IsControl) {
		return fmt.Errorf("%w: description must contain at most %d bytes without control characters", ErrFleetLabelsInvalid, FleetDescriptionBytesLimit)
	}
	aliases := make([]string, 0, len(settings.Aliases))
	for _, value := range settings.Aliases {
		alias := strings.TrimSpace(value)
		// Caller validation: inspect controls before trimming so a trailing newline is refused.
		if alias == "" || len(alias) > FleetAliasBytesLimit || strings.ContainsFunc(value, unicode.IsControl) {
			return fmt.Errorf("%w: aliases must contain 1–%d bytes without control characters", ErrFleetLabelsInvalid, FleetAliasBytesLimit)
		}
		// Caller validation: repeating the machine's own name is not a distinct alias.
		if strings.EqualFold(alias, settings.Name) {
			return fmt.Errorf("%w: alias %q matches machine %q", ErrFleetAliasCollision, alias, settings.Name)
		}
		for _, existing := range aliases {
			// Caller validation: each alias appears only once, irrespective of case.
			if strings.EqualFold(alias, existing) {
				return fmt.Errorf("%w: alias %q is repeated on machine %q", ErrFleetAliasCollision, alias, settings.Name)
			}
		}
		aliases = append(aliases, alias)
	}
	settings.Aliases = aliases
	return nil
}
