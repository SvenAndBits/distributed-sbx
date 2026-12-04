package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// DefaultFleetApprovalLifetime leaves time for hubd to answer before the node's
// 100-second Fleet operation timeout. Configured lifetimes may only shorten it.
const DefaultFleetApprovalLifetime = 90 * time.Second

var (
	ErrFleetDenied      = errors.New("fleet signing access is denied")
	ErrFleetPending     = errors.New("fleet request is waiting for approval")
	ErrFleetRequestGone = errors.New("fleet request expired or was cancelled")
)

// FleetAuthority is captured at socket open from an authenticated connection.
// It pins Generation and the applied boot.
type FleetAuthority struct {
	NodeID, TopicID, ConnectionID string
	Generation                    uint64
	Binding                       sshkeys.Binding
}

type FleetRequest struct {
	ID        string `json:"requestId"`
	TopicID   string `json:"topicId"`
	MachineID string `json:"machineId"`
	NodeID    string `json:"nodeId"`
	Machine   string `json:"machine"`
	Account   string `json:"account"`
	Address   string `json:"address"`
	Port      int    `json:"port"`
	Deadline  string `json:"deadline"`
}

func (s *Store) fleetAuthority(ctx context.Context, tx *sql.Tx, authority FleetAuthority) error {
	return s.fleetTopicAuthority(ctx, tx, authority, true)
}

func (s *Store) fleetTopicAuthority(ctx context.Context, tx *sql.Tx, authority FleetAuthority, requireBoot bool) error {
	var owned bool
	var generation sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT t.node_id=? AND NOT EXISTS
	(SELECT 1 FROM topic_views v WHERE v.topic_id=t.id AND v.node_id=t.node_id AND v.archived=1),
	l.generation FROM topics t
	LEFT JOIN topic_lifecycles l ON l.topic_id=t.id WHERE t.id=?`, authority.NodeID, authority.TopicID).
		Scan(&owned, &generation)
	// Caller validation: unknown, foreign and archived topics have no authority.
	if errors.Is(err, sql.ErrNoRows) || err == nil && !owned {
		return ErrFleetTopicAccess
	}
	if err != nil {
		return fmt.Errorf("read Fleet topic authority: %w", err)
	}
	// Every topic has lifecycle data; missing expected data never gains authority.
	if !generation.Valid {
		return ErrNoLifecycle
	}
	// Caller validation: sockets cannot survive environment replacement.
	if authority.Generation == 0 || generation.Int64 <= 0 || uint64(generation.Int64) != authority.Generation {
		return ErrFleetTopicAccess
	}
	if requireBoot {
		// Caller validation: require the actual applied guest boot, not just generation.
		if authority.Binding.Generation != authority.Generation {
			return ErrFleetTopicAccess
		}
		if _, err := s.authorizedSSH(ctx, tx, authority.NodeID, authority.TopicID, authority.Binding); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ValidateFleetAuthority(ctx context.Context, authority FleetAuthority) error {
	return s.read(ctx, "ValidateFleetAuthority", func(tx *sql.Tx) error {
		return s.fleetAuthority(ctx, tx, authority)
	})
}

// FleetConfig may be read during prepare before a sandbox has applied its boot.
// It asserts current ownership/generation and configured access, never grants
// signing or connectivity. Signing always requires the actual sandbox boot.
func (s *Store) FleetConfig(ctx context.Context, authority FleetAuthority) ([]fleet.Target, error) {
	return readValue(ctx, s, "FleetConfig", func(tx *sql.Tx) ([]fleet.Target, error) {
		if err := s.fleetTopicAuthority(ctx, tx, authority, false); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT m.id,m.name,m.endpoint,m.port,m.account,c.public_key,m.host_key,m.aliases,m.description
		FROM fleet_machines m JOIN fleet_credentials c ON c.id=m.credential_id
		JOIN topic_fleet_shares s ON s.machine_id=m.id AND s.topic_id=?
		JOIN fleet_machine_nodes n ON n.machine_id=m.id AND n.node_id=?
		WHERE s.policy!='deny' ORDER BY m.name,m.id`, authority.TopicID, authority.NodeID)
		if err != nil {
			return nil, fmt.Errorf("read Fleet public config: %w", err)
		}
		defer func() { _ = rows.Close() }()
		targets := []fleet.Target{}
		for rows.Next() {
			var target fleet.Target
			var aliases string
			if err := rows.Scan(&target.ID, &target.Name, &target.Host, &target.Port, &target.Account, &target.PublicKey, &target.HostKey, &aliases, &target.Description); err != nil {
				return nil, fmt.Errorf("read Fleet target: %w", err)
			}
			if err := json.Unmarshal([]byte(aliases), &target.Aliases); err != nil {
				return nil, fmt.Errorf("read Fleet target aliases: %w", err)
			}
			targets = append(targets, target)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read Fleet targets: %w", err)
		}
		return targets, nil
	})
}

func (s *Store) fleetSigningMachine(ctx context.Context, tx *sql.Tx, authority FleetAuthority, machineID string) (FleetMachine, sshkeys.Key, FleetPolicy, error) {
	if err := s.fleetAuthority(ctx, tx, authority); err != nil {
		return FleetMachine{}, sshkeys.Key{}, "", err
	}
	var m FleetMachine
	var key sshkeys.Key
	var policy FleetPolicy
	var aliases string
	err := tx.QueryRowContext(ctx, `SELECT m.id,m.name,m.endpoint,m.port,m.account,m.credential_id,m.host_key,m.aliases,m.description,
	c.id,c.label,c.algorithm,c.fingerprint,c.public_key,c.created_at,s.policy FROM fleet_machines m
	JOIN fleet_credentials c ON c.id=m.credential_id JOIN topic_fleet_shares s ON s.machine_id=m.id AND s.topic_id=?
	JOIN fleet_machine_nodes n ON n.machine_id=m.id AND n.node_id=? WHERE m.id=?`, authority.TopicID, authority.NodeID, machineID).
		Scan(&m.ID, &m.Name, &m.Endpoint, &m.Port, &m.Account, &m.CredentialID, &m.HostKey, &aliases, &m.Description, &key.ID, &key.Label, &key.Algorithm, &key.Fingerprint, &key.PublicKey, &key.CreatedAt, &policy)
	// Caller validation: requested IDs must have a non-denied share and eligibility.
	if errors.Is(err, sql.ErrNoRows) || err == nil && policy == FleetDeny {
		return m, key, policy, ErrFleetDenied
	}
	if err != nil {
		return m, key, policy, fmt.Errorf("read Fleet signing machine: %w", err)
	}
	if err := json.Unmarshal([]byte(aliases), &m.Aliases); err != nil {
		return m, key, policy, fmt.Errorf("read Fleet signing machine aliases: %w", err)
	}
	return m, key, policy, nil
}

// FleetSign creates an attempt or issues a signature in one writer transaction.
// A requestID exercises only that exact attempt. No auth blob/signature persists.
// Once is consumed on issuance; a lost HTTP response never refunds or replays it.
func (s *Store) FleetSign(ctx context.Context, authority FleetAuthority, machineID, requestID string, binding sshkeys.FleetSessionBinding, data []byte, flags agent.SignatureFlags) (*ssh.Signature, *FleetRequest, error) {
	var pending *FleetRequest
	signature, err := writeValue(ctx, s, "FleetSign", func(tx *sql.Tx) (*ssh.Signature, error) {
		// Go state the body fills is reset at the start of each run (IDL 0088).
		pending = nil
		// Acquire the writer before reading policy: edits and Once issuance serialize.
		if _, err := tx.ExecContext(ctx, "UPDATE fleet_settings SET revision=revision WHERE id=1"); err != nil {
			return nil, fmt.Errorf("lock Fleet issuance: %w", err)
		}
		m, key, policy, err := s.fleetSigningMachine(ctx, tx, authority, machineID)
		if err != nil {
			return nil, err
		}
		credential, err := sshkeys.PublicKey(key.PublicKey)
		if err != nil {
			return nil, ErrSSHCorrupt
		}
		host, err := sshkeys.PublicKey(m.HostKey)
		if err != nil {
			return nil, ErrSSHCorrupt
		}
		checked, err := sshkeys.ValidateFleetUserAuth(data, binding, m.Account, credential, host, flags)
		if err != nil {
			return nil, fmt.Errorf("validate Fleet authentication: %w", err)
		}
		defer clear(checked)
		now := s.now().UTC()
		decision := ""
		if requestID != "" {
			var deadline string
			err := tx.QueryRowContext(ctx, `SELECT expires_at,decision FROM fleet_pending_requests WHERE id=? AND topic_id=? AND machine_id=? AND node_id=? AND connection_id=?`, requestID, authority.TopicID, machineID, authority.NodeID, authority.ConnectionID).Scan(&deadline, &decision)
			// Caller validation: cancelled or foreign attempts cannot issue.
			if errors.Is(err, sql.ErrNoRows) {
				return nil, ErrFleetRequestGone
			}
			if err != nil {
				return nil, fmt.Errorf("read Fleet attempt: %w", err)
			}
			expires, err := time.Parse(time.RFC3339Nano, deadline)
			if err != nil {
				return nil, fmt.Errorf("read Fleet request deadline: %w", err)
			}
			// Caller validation: expiry and denial override every permit.
			if !now.Before(expires) || decision == "deny" {
				return nil, ErrFleetRequestGone
			}
		}
		allowed := policy == FleetAllow || decision == "once"
		if !allowed {
			var kind string
			var expires sql.NullString
			err := tx.QueryRowContext(ctx, "SELECT kind,expires_at FROM fleet_permits WHERE topic_id=? AND machine_id=?", authority.TopicID, machineID).Scan(&kind, &expires)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("read Fleet permit: %w", err)
			}
			if err == nil {
				allowed = kind == "topic"
				if kind == "timed" {
					deadline, err := time.Parse(time.RFC3339Nano, expires.String)
					if err != nil {
						return nil, fmt.Errorf("read Fleet permit deadline: %w", err)
					}
					allowed = now.Before(deadline)
				}
			}
		}
		if !allowed {
			// Caller validation: an already-decided permit revoked or expired before
			// issuance fails this attempt; it cannot become a hidden approval wait.
			if decision != "" {
				return nil, ErrFleetRequestGone
			}
			if requestID != "" {
				return nil, ErrFleetPending
			}
			id, err := secret("flr_", sshKeyIDBytes)
			if err != nil {
				return nil, err
			}
			pending = &FleetRequest{ID: id, TopicID: authority.TopicID, MachineID: m.ID, NodeID: authority.NodeID, Machine: m.Name, Account: m.Account, Address: m.Endpoint, Port: m.Port, Deadline: Stamp(now.Add(s.fleetApprovalLifetime))}
			if _, err := tx.ExecContext(ctx, `INSERT INTO fleet_pending_requests(id,topic_id,machine_id,node_id,connection_id,expires_at) VALUES(?,?,?,?,?,?)`, id, authority.TopicID, m.ID, authority.NodeID, authority.ConnectionID, pending.Deadline); err != nil {
				return nil, fmt.Errorf("create Fleet approval request: %w", err)
			}
			return nil, nil
		}
		if requestID != "" {
			if _, err := tx.ExecContext(ctx, "DELETE FROM fleet_pending_requests WHERE id=?", requestID); err != nil {
				return nil, fmt.Errorf("consume Fleet attempt: %w", err)
			}
		}
		var sealed string
		if err := tx.QueryRowContext(ctx, "SELECT private_key FROM fleet_credentials WHERE id=?", key.ID).Scan(&sealed); err != nil {
			return nil, fmt.Errorf("read Fleet credential: %w", err)
		}
		plaintext, present, err := s.decryptSecret(sealed)
		if err != nil {
			return nil, err
		}
		if !present {
			return nil, ErrSSHCorrupt
		}
		material := []byte(plaintext)
		defer clear(material)
		signer, err := ssh.ParsePrivateKey(material)
		// Disk integrity: ciphertext must match the validated public credential.
		if err != nil || strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) != key.PublicKey || ssh.FingerprintSHA256(signer.PublicKey()) != key.Fingerprint {
			return nil, ErrSSHCorrupt
		}
		// IDL 0088: the signature leaves the store only after the commit, and
		// signing has no effect outside the process, so it may repeat.
		signature, err := sshkeys.Sign(signer, checked, flags)
		if err != nil {
			return nil, fmt.Errorf("sign Fleet authentication: %w", err)
		}
		return signature, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return signature, pending, nil
}

func (s *Store) FleetRequests(ctx context.Context) ([]FleetRequest, error) {
	rows, err := s.readers.QueryContext(ctx, `SELECT r.id,r.topic_id,r.machine_id,r.node_id,m.name,m.account,m.endpoint,m.port,r.expires_at FROM fleet_pending_requests r JOIN fleet_machines m ON m.id=r.machine_id WHERE r.decision='' ORDER BY r.expires_at,r.id`)
	if err != nil {
		return nil, fmt.Errorf("list Fleet requests: %w", err)
	}
	defer func() { _ = rows.Close() }()
	requests := []FleetRequest{}
	for rows.Next() {
		var request FleetRequest
		if err := rows.Scan(&request.ID, &request.TopicID, &request.MachineID, &request.NodeID, &request.Machine, &request.Account, &request.Address, &request.Port, &request.Deadline); err != nil {
			return nil, fmt.Errorf("read Fleet request: %w", err)
		}
		deadline, err := time.Parse(time.RFC3339Nano, request.Deadline)
		if err != nil {
			return nil, fmt.Errorf("read Fleet deadline: %w", err)
		}
		// Caller validation: expired attempts are not operator attention.
		if s.now().Before(deadline) {
			requests = append(requests, request)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read Fleet requests: %w", err)
	}
	return requests, nil
}

// DecideFleetRequest revalidates captured authority inside the current-connection
// guard. Timed permits start at this decision, never at first use. live must be
// a synchronous, nonblocking check of the attempt's lifetime, not a forwarded
// cancellation context; it must not acquire locks or call the store.
func (s *Store) DecideFleetRequest(ctx context.Context, authority FleetAuthority, id, decision string, live func() bool) error {
	// Caller validation: no caller-selected duration or custom decision is accepted.
	if decision != "once" && decision != "timed" && decision != "topic" && decision != "deny" {
		return errors.New("fleet decision must be once, timed, topic or deny")
	}
	return s.write(ctx, "DecideFleetRequest", func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE fleet_settings SET revision=revision WHERE id=1"); err != nil {
			return fmt.Errorf("lock Fleet decision: %w", err)
		}
		var machine, deadline, current string
		err := tx.QueryRowContext(ctx, `SELECT machine_id,expires_at,decision FROM fleet_pending_requests WHERE id=? AND topic_id=? AND node_id=? AND connection_id=?`, id, authority.TopicID, authority.NodeID, authority.ConnectionID).Scan(&machine, &deadline, &current)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrFleetRequestGone
		}
		if err != nil {
			return fmt.Errorf("read Fleet decision request: %w", err)
		}
		expires, err := time.Parse(time.RFC3339Nano, deadline)
		if err != nil {
			return fmt.Errorf("read Fleet request deadline: %w", err)
		}
		// Caller validation: an attempt accepts one decision, before expiry.
		if current != "" || !s.now().Before(expires) {
			return ErrFleetRequestGone
		}
		if _, _, _, err := s.fleetSigningMachine(ctx, tx, authority, machine); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE fleet_pending_requests SET decision=? WHERE id=?", decision, id); err != nil {
			return fmt.Errorf("record Fleet decision: %w", err)
		}
		if decision == "timed" || decision == "topic" {
			var permitDeadline *string
			if decision == "timed" {
				value := Stamp(s.now().Add(15 * time.Minute))
				permitDeadline = &value
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO fleet_permits(topic_id,machine_id,kind,expires_at) VALUES(?,?,?,?) ON CONFLICT(topic_id,machine_id) DO UPDATE SET kind=excluded.kind,expires_at=excluded.expires_at`, authority.TopicID, machine, decision, permitDeadline); err != nil {
				return fmt.Errorf("record Fleet permit: %w", err)
			}
		}
		// Caller validation: this synchronous check is the decision/cancellation
		// linearization point. A dead attempt rolls back all tentative writes even
		// when its cancellation watcher has not run. Cancellation after this gate
		// is post-decision and never refunds a committed permit or Once approval;
		// the transaction context may still abort the commit safely.
		if !live() {
			return ErrFleetRequestGone
		}
		return nil
	})
}

func (s *Store) CancelFleetRequest(ctx context.Context, id string) error {
	if _, err := s.exec(ctx, "CancelFleetRequest", "DELETE FROM fleet_pending_requests WHERE id=?", id); err != nil {
		return fmt.Errorf("cancel Fleet request: %w", err)
	}
	return nil
}
