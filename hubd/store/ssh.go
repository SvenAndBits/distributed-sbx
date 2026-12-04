package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

var (
	ErrSSHDuplicate    = errors.New("SSH public identity already imported")
	ErrSSHKeyNotFound  = errors.New("SSH key does not exist")
	ErrSSHKeySelected  = errors.New("clear or replace the selected SSH key before deleting it")
	ErrSSHCorrupt      = errors.New("stored SSH material is corrupt")
	ErrSSHStateMissing = errors.New("topic SSH snapshot missing; restart the sandbox")
	ErrSSHBinding      = errors.New("SSH binding is stale or ineligible; restart the sandbox")
)

const sshKeyIDBytes = 24

// SSHSettings reads only public metadata, even when the encryption key is absent.
func (s *Store) SSHSettings(ctx context.Context) (sshkeys.Snapshot, error) {
	return readValue(ctx, s, "SSHSettings", func(tx *sql.Tx) (sshkeys.Snapshot, error) {
		return readSSHSettings(ctx, tx)
	})
}

func readSSHSettings(ctx context.Context, tx *sql.Tx) (sshkeys.Snapshot, error) {
	snapshot := sshkeys.Snapshot{Keys: []sshkeys.Key{}}
	err := tx.QueryRowContext(ctx, `SELECT revision, COALESCE(authentication_key_id, ''),
	COALESCE(signing_key_id, ''), committer_name, committer_email, additional_known_hosts
	FROM ssh_settings WHERE id = 1`).Scan(&snapshot.Revision, &snapshot.AuthenticationKeyID,
		&snapshot.SigningKeyID, &snapshot.CommitterName, &snapshot.CommitterEmail, &snapshot.AdditionalKnownHosts)
	if err != nil {
		return sshkeys.Snapshot{}, fmt.Errorf("read SSH settings: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, label, algorithm, fingerprint, public_key, created_at
	FROM ssh_keys ORDER BY created_at, id`)
	if err != nil {
		return sshkeys.Snapshot{}, fmt.Errorf("read SSH collection: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var key sshkeys.Key
		if err := rows.Scan(&key.ID, &key.Label, &key.Algorithm, &key.Fingerprint, &key.PublicKey, &key.CreatedAt); err != nil {
			return sshkeys.Snapshot{}, fmt.Errorf("read SSH key metadata: %w", err)
		}
		snapshot.Keys = append(snapshot.Keys, key)
	}
	if err := rows.Err(); err != nil {
		return sshkeys.Snapshot{}, fmt.Errorf("read SSH collection: %w", err)
	}
	snapshot.KnownHosts = sshkeys.BundledKnownHosts() + snapshot.AdditionalKnownHosts
	if !strings.HasSuffix(snapshot.KnownHosts, "\n") {
		snapshot.KnownHosts += "\n"
	}
	// Validate public disk metadata without ever decrypting the private column.
	if err := sshkeys.ValidateSnapshot(snapshot); err != nil {
		if errors.Is(err, sshkeys.ErrSnapshotTooLarge) {
			return sshkeys.Snapshot{}, fmt.Errorf("validate SSH collection size: %w", err)
		}
		return sshkeys.Snapshot{}, ErrSSHCorrupt
	}
	return snapshot, nil
}

// advanceSSHRevision serializes writers before their first read, including across
// separate connections to the SQLite file. The transaction rolls this bump back
// if validation, sealing, or a later write fails.
func advanceSSHRevision(ctx context.Context, tx *sql.Tx, expected uint64) error {
	result, err := tx.ExecContext(ctx, "UPDATE ssh_settings SET revision = revision + 1 WHERE id = 1 AND revision = ?", expected)
	if err != nil {
		return fmt.Errorf("advance SSH revision: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read SSH revision result: %w", err)
	}
	// The caller's expected revision must match even for imports and deletes.
	if n != 1 {
		return ErrStaleRevision
	}
	return nil
}

// ImportSSHKey seals a parsed OpenSSH key immediately and adds an immutable public
// identity. It never changes either selection; the returned snapshot has no secret.
func (s *Store) ImportSSHKey(ctx context.Context, expectedRevision uint64, label string, privateKey, passphrase []byte) (sshkeys.Snapshot, error) {
	if err := sshkeys.ValidateLabel(label); err != nil {
		return sshkeys.Snapshot{}, fmt.Errorf("validate SSH key label: %w", err)
	}
	material, key, err := sshkeys.Import(privateKey, passphrase)
	if err != nil {
		return sshkeys.Snapshot{}, fmt.Errorf("import SSH key: %w", err)
	}
	defer clear(material)
	sealed, err := s.encryptSecret(string(material))
	if err != nil {
		return sshkeys.Snapshot{}, err
	}
	key.ID, err = secret("ssh_", sshKeyIDBytes)
	if err != nil {
		return sshkeys.Snapshot{}, err
	}
	key.Label, key.CreatedAt = label, s.stamp()
	return writeValue(ctx, s, "ImportSSHKey", func(tx *sql.Tx) (sshkeys.Snapshot, error) {
		if err := advanceSSHRevision(ctx, tx, expectedRevision); err != nil {
			return sshkeys.Snapshot{}, err
		}
		var duplicate bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ssh_keys WHERE fingerprint = ? OR public_key = ?)
		OR EXISTS(SELECT 1 FROM fleet_credentials WHERE fingerprint = ?)`, key.Fingerprint, key.PublicKey, key.Fingerprint).Scan(&duplicate); err != nil {
			return sshkeys.Snapshot{}, fmt.Errorf("check SSH identity: %w", err)
		}
		// Caller validation: Fleet identities cannot acquire an unrestricted Git path.
		if duplicate {
			return sshkeys.Snapshot{}, ErrSSHDuplicate
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO ssh_keys (id, label, algorithm, fingerprint, public_key, private_key, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, key.ID, key.Label, key.Algorithm, key.Fingerprint, key.PublicKey, sealed, key.CreatedAt); err != nil {
			return sshkeys.Snapshot{}, fmt.Errorf("store encrypted SSH key: %w", err)
		}
		return readSSHSettings(ctx, tx)
	})
}

// UpdateSSHSettings atomically replaces the public selections, identity and trust
// additions. The bundled host keys are not editable through this method.
func (s *Store) UpdateSSHSettings(ctx context.Context, expectedRevision uint64, settings sshkeys.Settings) (sshkeys.Snapshot, error) {
	return writeValue(ctx, s, "UpdateSSHSettings", func(tx *sql.Tx) (sshkeys.Snapshot, error) {
		if err := advanceSSHRevision(ctx, tx, expectedRevision); err != nil {
			return sshkeys.Snapshot{}, err
		}
		snapshot, err := readSSHSettings(ctx, tx)
		if err != nil {
			return sshkeys.Snapshot{}, err
		}
		if err := sshkeys.ValidateSettings(settings, snapshot.Keys); err != nil {
			return sshkeys.Snapshot{}, fmt.Errorf("validate SSH settings: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ssh_settings SET authentication_key_id = NULLIF(?, ''),
		signing_key_id = NULLIF(?, ''), committer_name = ?, committer_email = ?, additional_known_hosts = ? WHERE id = 1`,
			settings.AuthenticationKeyID, settings.SigningKeyID, settings.CommitterName, settings.CommitterEmail, settings.AdditionalKnownHosts); err != nil {
			return sshkeys.Snapshot{}, fmt.Errorf("write SSH settings: %w", err)
		}
		return readSSHSettings(ctx, tx)
	})
}

// DeleteSSHKey rejects selected keys. Committing removal is the revocation point:
// later TopicSSHIdentities/SignTopicSSH requests cannot use the old identity.
func (s *Store) DeleteSSHKey(ctx context.Context, expectedRevision uint64, keyID string) (sshkeys.Snapshot, error) {
	return writeValue(ctx, s, "DeleteSSHKey", func(tx *sql.Tx) (sshkeys.Snapshot, error) {
		if err := advanceSSHRevision(ctx, tx, expectedRevision); err != nil {
			return sshkeys.Snapshot{}, err
		}
		var selected bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ssh_settings
		WHERE authentication_key_id = ? OR signing_key_id = ?)`, keyID, keyID).Scan(&selected); err != nil {
			return sshkeys.Snapshot{}, fmt.Errorf("check SSH selections: %w", err)
		}
		if selected {
			return sshkeys.Snapshot{}, ErrSSHKeySelected
		}
		result, err := tx.ExecContext(ctx, "DELETE FROM ssh_keys WHERE id = ?", keyID)
		if err != nil {
			return sshkeys.Snapshot{}, fmt.Errorf("delete SSH identity: %w", err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return sshkeys.Snapshot{}, fmt.Errorf("read SSH deletion result: %w", err)
		}
		if n == 0 {
			return sshkeys.Snapshot{}, ErrSSHKeyNotFound
		}
		return readSSHSettings(ctx, tx)
	})
}

// captureTopicSSH runs only inside acceptance of a VM-booting operation. Delivery
// retries, reconcile and reads never call it. Epoch advancement retires the old
// applied binding immediately, even if restart later retains lifecycle readiness.
func captureTopicSSH(ctx context.Context, tx *sql.Tx, topicID string, op *lifecycle.Operation) error {
	snapshot, err := readSSHSettings(ctx, tx)
	if err != nil {
		return err
	}
	var epoch uint64
	if err := tx.QueryRowContext(ctx, `INSERT INTO topic_ssh (topic_id, access_epoch) VALUES (?, 1)
	ON CONFLICT(topic_id) DO UPDATE SET access_epoch = access_epoch + 1 RETURNING access_epoch`, topicID).Scan(&epoch); err != nil {
		return fmt.Errorf("advance topic SSH epoch: %w", err)
	}
	application := sshkeys.Application{Binding: sshkeys.Binding{OperationID: op.ID, Generation: op.Generation, Epoch: epoch, Revision: snapshot.Revision}, Snapshot: snapshot}
	data, err := json.Marshal(application)
	if err != nil {
		return fmt.Errorf("encode pending SSH snapshot: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE topic_ssh SET pending_json = ? WHERE topic_id = ?", string(data), topicID); err != nil {
		return fmt.Errorf("capture topic SSH snapshot: %w", err)
	}
	return nil
}

// retireTopicSSH preserves evidence but makes both pending and applied bindings
// unusable. Repeated failures/reconciliation do not repeatedly advance the epoch.
func retireTopicSSH(ctx context.Context, tx *sql.Tx, topicID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE topic_ssh SET access_epoch = access_epoch + 1, pending_json = NULL
	WHERE topic_id = ? AND (pending_json IS NOT NULL OR json_extract(applied_json, '$.binding.epoch') = access_epoch)`, topicID)
	if err != nil {
		return fmt.Errorf("retire topic SSH binding: %w", err)
	}
	return nil
}

// TopicSSHState reads public pending/applied evidence. Missing is an integration
// error requiring a sandbox restart, never an implicit unsigned configuration.
func (s *Store) TopicSSHState(ctx context.Context, topicID string) (sshkeys.TopicState, error) {
	return readTopicSSH(ctx, s.readers, topicID)
}

// TopicSSHContext returns existing public state only to its eligible owning node.
// A retired binding cannot obtain today's epoch merely by asking for context.
func (s *Store) TopicSSHContext(ctx context.Context, nodeID, topicID string, generation uint64) (sshkeys.TopicState, error) {
	return readValue(ctx, s, "TopicSSHContext", func(tx *sql.Tx) (sshkeys.TopicState, error) {
		if err := sshOwner(ctx, tx, nodeID, topicID); err != nil {
			return sshkeys.TopicState{}, err
		}
		state, err := readTopicSSH(ctx, tx, topicID)
		if err != nil {
			return sshkeys.TopicState{}, err
		}
		application := state.Pending
		if application == nil {
			application = state.Applied
		}
		// The caller must be asking about an accepted or applied live boot generation.
		if application == nil || application.Binding.Generation != generation || application.Binding.Epoch != state.Epoch {
			return sshkeys.TopicState{}, ErrSSHBinding
		}
		if err := s.sshLifecycle(ctx, tx, nodeID, topicID, application.Binding); err != nil {
			return sshkeys.TopicState{}, err
		}
		return state, nil
	})
}

func readTopicSSH(ctx context.Context, q querier, topicID string) (sshkeys.TopicState, error) {
	var state sshkeys.TopicState
	var pending, applied sql.NullString
	err := q.QueryRowContext(ctx, "SELECT access_epoch, pending_json, applied_json FROM topic_ssh WHERE topic_id = ?", topicID).Scan(&state.Epoch, &pending, &applied)
	if errors.Is(err, sql.ErrNoRows) {
		return state, ErrSSHStateMissing
	}
	if err != nil {
		return state, fmt.Errorf("read topic SSH state: %w", err)
	}
	for _, entry := range []struct {
		data   sql.NullString
		target **sshkeys.Application
	}{{pending, &state.Pending}, {applied, &state.Applied}} {
		// The disk may be damaged; an invalid snapshot is never unconfigured state.
		if entry.data.Valid {
			if err := json.Unmarshal([]byte(entry.data.String), entry.target); err != nil || *entry.target == nil {
				return sshkeys.TopicState{}, ErrSSHCorrupt
			}
			app := *entry.target
			if app.Binding.OperationID == "" || app.Binding.Generation == 0 || app.Binding.Epoch == 0 || app.Binding.Revision != app.Snapshot.Revision || app.Binding.Epoch > state.Epoch {
				return sshkeys.TopicState{}, ErrSSHCorrupt
			}
			if err := sshkeys.ValidateSnapshot(app.Snapshot); err != nil {
				return sshkeys.TopicState{}, ErrSSHCorrupt
			}
		}
	}
	return state, nil
}

// sshLifecycle screens persistent ownership and eligibility. The RPC layer must
// additionally authenticate the CURRENT node daemon instance; daemon restarts may
// reattach the exact applied guest boot, never capture current global settings.
func (s *Store) sshLifecycle(ctx context.Context, tx *sql.Tx, nodeID, topicID string, binding sshkeys.Binding) error {
	if err := sshOwner(ctx, tx, nodeID, topicID); err != nil {
		return err
	}
	row, err := s.lifecycleRow(ctx, tx, topicID)
	if err != nil {
		return err
	}
	// Relay maintenance does not create a guest boot. Preserve only the exact
	// already-applied SSH binding; maintenance cannot acquire a new identity.
	if row.Op != nil && row.Op.Kind == lifecycle.KindRearmRelay && row.State == lifecycle.StateReady && row.Generation == binding.Generation {
		state, err := readTopicSSH(ctx, tx, topicID)
		if err != nil {
			return err
		}
		if state.Applied != nil && state.Applied.Binding == binding {
			return nil
		}
		return ErrSSHBinding
	}
	if row.Generation != binding.Generation || row.Op == nil || row.Op.ID != binding.OperationID || row.Op.Generation != binding.Generation {
		return ErrSSHBinding
	}
	if row.State == lifecycle.StatePreparing && (row.Op.Status == lifecycle.StatusAccepted || row.Op.Status == lifecycle.StatusRunning) {
		return nil
	}
	if row.State == lifecycle.StateReady && row.Op.Status == lifecycle.StatusSucceeded {
		return nil
	}
	return ErrSSHBinding
}

func sshOwner(ctx context.Context, tx *sql.Tx, nodeID, topicID string) error {
	var owned bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topics t
	WHERE t.id = ? AND t.node_id = ? AND NOT EXISTS
	(SELECT 1 FROM topic_views v WHERE v.topic_id = t.id AND v.node_id = t.node_id AND v.archived = 1))`, topicID, nodeID).Scan(&owned); err != nil {
		return fmt.Errorf("read SSH topic ownership: %w", err)
	}
	// The caller cannot borrow another node's topic or an archived one.
	if !owned {
		return ErrSSHBinding
	}
	return nil
}

// AcknowledgeTopicSSH records application before setup/clone completes. Only the
// pending operation may acquire a boot identity; an exact duplicate is idempotent.
// A different boot must be a newly accepted VM operation, not a reconnect report.
func (s *Store) AcknowledgeTopicSSH(ctx context.Context, nodeID, topicID string, binding sshkeys.Binding) (sshkeys.Application, error) {
	// The caller must provide a real, bounded guest boot identity.
	if strings.TrimSpace(binding.BootID) == "" || len(binding.BootID) > sshkeys.MaxBootIDBytes {
		return sshkeys.Application{}, ErrSSHBinding
	}
	return writeValue(ctx, s, "AcknowledgeTopicSSH", func(tx *sql.Tx) (sshkeys.Application, error) {
		// Acquire the writer lock before reading, so a concurrent acceptance cannot
		// supersede a snapshot between validation and this acknowledgment's commit.
		if _, err := tx.ExecContext(ctx, "UPDATE topic_ssh SET access_epoch = access_epoch WHERE topic_id = ?", topicID); err != nil {
			return sshkeys.Application{}, fmt.Errorf("lock SSH application: %w", err)
		}
		if err := s.sshLifecycle(ctx, tx, nodeID, topicID, binding); err != nil {
			return sshkeys.Application{}, err
		}
		state, err := readTopicSSH(ctx, tx, topicID)
		if err != nil {
			return sshkeys.Application{}, err
		}
		if state.Epoch != binding.Epoch {
			return sshkeys.Application{}, ErrSSHBinding
		}
		if state.Applied != nil && state.Applied.Binding == binding {
			return *state.Applied, nil
		}
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic_operations
		WHERE topic_id = ? AND id = ? AND status IN (?, ?))`, topicID, binding.OperationID, lifecycle.StatusAccepted, lifecycle.StatusRunning).Scan(&active); err != nil {
			return sshkeys.Application{}, fmt.Errorf("read pending SSH operation: %w", err)
		}
		// A caller cannot first apply configuration after preparation already ended.
		if !active {
			return sshkeys.Application{}, ErrSSHBinding
		}
		want := binding
		want.BootID = ""
		if state.Pending == nil || state.Pending.Binding != want {
			return sshkeys.Application{}, ErrSSHBinding
		}
		application := *state.Pending
		application.Binding = binding
		data, err := json.Marshal(application)
		if err != nil {
			return sshkeys.Application{}, fmt.Errorf("encode SSH acknowledgment: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE topic_ssh SET applied_json = ?, pending_json = NULL WHERE topic_id = ?", string(data), topicID); err != nil {
			return sshkeys.Application{}, fmt.Errorf("apply SSH snapshot: %w", err)
		}
		return application, nil
	})
}

func (s *Store) authorizedSSH(ctx context.Context, tx *sql.Tx, nodeID, topicID string, binding sshkeys.Binding) (sshkeys.Application, error) {
	if err := s.sshLifecycle(ctx, tx, nodeID, topicID, binding); err != nil {
		return sshkeys.Application{}, err
	}
	state, err := readTopicSSH(ctx, tx, topicID)
	if err != nil {
		return sshkeys.Application{}, err
	}
	// The caller must name the applied boot, not just the current generation.
	if binding.BootID == "" || state.Epoch != binding.Epoch || state.Applied == nil || state.Applied.Binding != binding {
		return sshkeys.Application{}, ErrSSHBinding
	}
	return *state.Applied, nil
}

// TopicSSHIdentities returns snapshot key IDs intersected with the live collection.
// This read and SignTopicSSH share the same revocation serialization boundary.
func (s *Store) TopicSSHIdentities(ctx context.Context, nodeID, topicID string, binding sshkeys.Binding) ([]sshkeys.Key, error) {
	// Keep authorization on the writer to serialize live-key checks with revocation.
	return writeValue(ctx, s, "TopicSSHIdentities", func(tx *sql.Tx) ([]sshkeys.Key, error) {
		application, err := s.authorizedSSH(ctx, tx, nodeID, topicID, binding)
		if err != nil {
			return nil, err
		}
		keys := []sshkeys.Key{}
		for _, key := range application.Snapshot.Keys {
			var live bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM ssh_keys WHERE id = ?)", key.ID).Scan(&live); err != nil {
				return nil, fmt.Errorf("check live SSH identity: %w", err)
			}
			if live {
				keys = append(keys, key)
			}
		}
		return keys, nil
	})
}

// SignTopicSSH authorizes and signs within one database transaction. No private
// key or signer escapes hubd. Requests authorized before a deletion's commit may
// complete; later requests fail, including those on previously opened sockets.
func (s *Store) SignTopicSSH(ctx context.Context, nodeID, topicID string, binding sshkeys.Binding, keyID string, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	// Keep authorization and signing on the writer to serialize them with key revocation.
	return writeValue(ctx, s, "SignTopicSSH", func(tx *sql.Tx) (*ssh.Signature, error) {
		application, err := s.authorizedSSH(ctx, tx, nodeID, topicID, binding)
		if err != nil {
			return nil, err
		}
		for _, key := range application.Snapshot.Keys {
			if key.ID == keyID {
				return s.signSSHKey(ctx, tx, key, data, flags)
			}
		}
		return nil, ErrSSHKeyNotFound
	})
}

func (s *Store) signSSHKey(ctx context.Context, tx *sql.Tx, key sshkeys.Key, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	var sealed, publicText, fingerprint, algorithm string
	err := tx.QueryRowContext(ctx, "SELECT private_key, public_key, fingerprint, algorithm FROM ssh_keys WHERE id = ?", key.ID).Scan(&sealed, &publicText, &fingerprint, &algorithm)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSSHKeyNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read encrypted SSH key: %w", err)
	}
	// The disk's live metadata must still describe the immutable snapshot identity.
	if publicText != key.PublicKey || fingerprint != key.Fingerprint || algorithm != key.Algorithm {
		return nil, ErrSSHCorrupt
	}
	plaintext, present, err := s.decryptSecret(sealed)
	if errors.Is(err, ErrSecretsUnavailable) {
		return nil, err
	}
	if err != nil || !present {
		return nil, ErrSSHCorrupt
	}
	material := []byte(plaintext)
	defer clear(material)
	signer, err := ssh.ParsePrivateKey(material)
	// Bind decrypted material to the public identity, detecting ciphertext swaps.
	if err != nil || strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) != key.PublicKey || ssh.FingerprintSHA256(signer.PublicKey()) != key.Fingerprint {
		return nil, ErrSSHCorrupt
	}
	signature, err := sshkeys.Sign(signer, data, flags)
	if err != nil {
		return nil, fmt.Errorf("sign topic SSH payload: %w", err)
	}
	return signature, nil
}
