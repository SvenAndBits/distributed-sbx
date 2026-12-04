package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

var (
	ErrRelayPortClash = errors.New("declared relay port conflicts with the public relay port")
	ErrRelayTopicID   = errors.New("declared relay requires a topic id shaped tpc_ plus 16 lowercase hex digits")
)

// LifecycleCommand reads the complete first-delivery command before the caller
// consults mutable checkout or hub configuration.
func (s *Store) LifecycleCommand(ctx context.Context, topicID, opID string) (*protocol.LifecycleCommand, error) {
	var pinned string
	if err := s.readers.QueryRowContext(ctx, `SELECT relay_command_json FROM topic_operations WHERE topic_id=? AND id=?`, topicID, opID).Scan(&pinned); err != nil {
		return nil, fmt.Errorf("read lifecycle command %s: %w", opID, err)
	}
	if pinned == "" {
		return nil, nil
	}
	var command protocol.LifecycleCommand
	if err := json.Unmarshal([]byte(pinned), &command); err != nil {
		return nil, fmt.Errorf("decode lifecycle command %s: %w", opID, err)
	}
	return &command, nil
}

// PinLifecycleCommand captures the entire command and relay declarations in
// one transaction. A redelivery uses the stored command, including after hubd
// restarts or the checkout and relay settings change.
func (s *Store) PinLifecycleCommand(ctx context.Context, command protocol.LifecycleCommand, leases []protocol.RelayLeaseDeclaration) (protocol.LifecycleCommand, error) {
	// Delivery-only leaf keys must never enter durable command JSON, even if a
	// caller accidentally hands an already hydrated command back to the store.
	command.RelayTLS = nil
	topicID, opID := command.TopicID, command.OperationID
	requested := command
	return writeValue(ctx, s, "PinLifecycleCommand", func(tx *sql.Tx) (protocol.LifecycleCommand, error) {
		// Go state: the body edits its own copy of the command, reset on each run.
		command := requested
		var pinned string
		var projectID int64
		err := tx.QueryRowContext(ctx, `SELECT o.relay_command_json, COALESCE(t.project_id,0)
		FROM topic_operations o JOIN topics t ON t.id=o.topic_id WHERE o.topic_id=? AND o.id=?`, topicID, opID).
			Scan(&pinned, &projectID)
		if err != nil {
			return protocol.LifecycleCommand{}, fmt.Errorf("read lifecycle command %s: %w", opID, err)
		}
		if pinned != "" {
			var saved protocol.LifecycleCommand
			if err := json.Unmarshal([]byte(pinned), &saved); err != nil {
				return protocol.LifecycleCommand{}, fmt.Errorf("decode lifecycle command %s: %w", opID, err)
			}
			return saved, nil
		}
		if projectID != 0 {
			project, err := scanProject(tx.QueryRowContext(ctx, "SELECT "+projectColumns+" FROM projects WHERE id=?", projectID))
			if err != nil {
				return protocol.LifecycleCommand{}, err
			}
			command.Project = project.Descriptor
			command.Repo = project.Namespace
		}
		// Ad-hoc sandbox custody contains no checkout or provider identity. Reject
		// caller-supplied host paths and sources instead of pinning unsafe commands.
		if projectID == 0 {
			if command.Dir != "" || command.Source != nil || command.Repo != "" || command.Project != (protocol.ProjectDescriptor{}) {
				return protocol.LifecycleCommand{}, errors.New("ad-hoc sandbox command takes no project, source or host directory")
			}
		}
		if command.Kind == protocol.OperationPrepare || command.Kind == protocol.OperationRestart || command.Kind == protocol.OperationRecreate {
			var retained string
			if err := tx.QueryRowContext(ctx, "SELECT repository_source_json FROM topics WHERE id=?", topicID).Scan(&retained); err != nil {
				return protocol.LifecycleCommand{}, fmt.Errorf("read retained source before pinning: %w", err)
			}
			// A missing source can describe an unbound manual topic, never erase an
			// established provider binding, regardless of selected authentication key.
			if command.Source == nil && retained != "" {
				return protocol.LifecycleCommand{}, fmt.Errorf("repository source is required for this provider-bound topic")
			}
			if command.Source != nil {
				// Caller validation: only a stored descriptor authorizes provider
				// endpoints; an unbound manual topic never guesses a provider.
				if projectID == 0 {
					return protocol.LifecycleCommand{}, errors.New("repository source requires a stored project identity")
				}
				if err := command.Source.ValidateProject(command.Project); err != nil {
					return protocol.LifecycleCommand{}, fmt.Errorf("validate retained source: %w", err)
				}
				data, err := json.Marshal(command.Source)
				if err != nil {
					return protocol.LifecycleCommand{}, fmt.Errorf("encode retained source: %w", err)
				}
				if _, err := tx.ExecContext(ctx, "UPDATE topics SET repository_source_json=? WHERE id=?", string(data), topicID); err != nil {
					return protocol.LifecycleCommand{}, fmt.Errorf("retain preparing source: %w", err)
				}
			}
		}
		if command.Kind == protocol.OperationPrepare || command.Kind == protocol.OperationRestart || command.Kind == protocol.OperationRecreate {
			if command.Source != nil {
				var raw string
				if err := tx.QueryRowContext(ctx, "SELECT pending_json FROM topic_ssh WHERE topic_id=?", topicID).Scan(&raw); err != nil {
					return protocol.LifecycleCommand{}, fmt.Errorf("read pending SSH source: %w", err)
				}
				var application sshkeys.Application
				if err := json.Unmarshal([]byte(raw), &application); err != nil {
					return protocol.LifecycleCommand{}, fmt.Errorf("decode pending SSH source: %w", err)
				}
				// Do not attach destinations to a different accepted operation/boot.
				if application.Binding.OperationID != opID || application.Binding.Generation != command.Generation {
					return protocol.LifecycleCommand{}, ErrSSHBinding
				}
				application.Snapshot.Source = command.Source
				project := command.Project
				application.Snapshot.Project = &project
				endpoint, _, err := protocol.SSHRepositoryURL(command.Source.SSHCloneURL)
				if err != nil {
					return protocol.LifecycleCommand{}, fmt.Errorf("parse repository SSH endpoint: %w", err)
				}
				application.Snapshot.RepositoryEndpoint = &endpoint
				if err := sshkeys.ValidateSnapshot(application.Snapshot); err != nil {
					return protocol.LifecycleCommand{}, fmt.Errorf("validate repository SSH snapshot: %w", err)
				}
				data, err := json.Marshal(application)
				if err != nil {
					return protocol.LifecycleCommand{}, fmt.Errorf("encode pending SSH source: %w", err)
				}
				if _, err := tx.ExecContext(ctx, "UPDATE topic_ssh SET pending_json=? WHERE topic_id=?", string(data), topicID); err != nil {
					return protocol.LifecycleCommand{}, fmt.Errorf("pin pending SSH source: %w", err)
				}
			}
			// The topic label is derived from a hub-owned ID; malformed IDs
			// must never become a DNS authority for a declared origin, even when
			// relay is currently disabled and may be enabled on the next boot.
			if len(leases) > 0 {
				if _, err := RelayTopicLabel(topicID); err != nil {
					return protocol.LifecycleCommand{}, err
				}
			}
			if command.Relay != nil {
				if len(leases) > 0 {
					u, err := url.Parse(command.Relay.Scheme + "://" + command.Relay.Authority)
					if err != nil || u.Host != command.Relay.Authority {
						return protocol.LifecycleCommand{}, fmt.Errorf("invalid relay authority %q", command.Relay.Authority)
					}
					publicPort := 443
					if command.Relay.Scheme == "http" {
						publicPort = 80
					}
					if u.Port() != "" {
						publicPort, err = strconv.Atoi(u.Port())
						if err != nil {
							return protocol.LifecycleCommand{}, fmt.Errorf("invalid relay port: %w", err)
						}
					}
					for _, lease := range leases {
						if lease.Port == publicPort {
							return protocol.LifecycleCommand{}, fmt.Errorf("%w: relay.leases key %q port %d", ErrRelayPortClash, lease.Key, lease.Port)
						}
					}
				}
			}
		}
		data, err := json.Marshal(command)
		if err != nil {
			return protocol.LifecycleCommand{}, fmt.Errorf("encode lifecycle command: %w", err)
		}
		result, err := tx.ExecContext(ctx, "UPDATE topic_operations SET relay_command_json=? WHERE topic_id=? AND id=? AND relay_command_json=''", string(data), topicID, opID)
		if err != nil {
			return protocol.LifecycleCommand{}, fmt.Errorf("pin lifecycle command %s: %w", opID, err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return protocol.LifecycleCommand{}, fmt.Errorf("count lifecycle command %s pins: %w", opID, err)
		}
		if count != 1 {
			return protocol.LifecycleCommand{}, fmt.Errorf("lifecycle command %s was replaced while pinning", opID)
		}
		if command.Kind == protocol.OperationPrepare || command.Kind == protocol.OperationRestart || command.Kind == protocol.OperationRecreate {
			declarations, err := json.Marshal(leases)
			if err != nil {
				return protocol.LifecycleCommand{}, fmt.Errorf("encode relay declarations: %w", err)
			}
			if _, err := tx.ExecContext(ctx, "UPDATE topic_lifecycles SET relay_declarations_json=? WHERE topic_id=?", string(declarations), topicID); err != nil {
				return protocol.LifecycleCommand{}, fmt.Errorf("record relay declarations: %w", err)
			}
		}
		return command, nil
	})
}

// RelayTopicLabel is the DNS label shared by every declared lease of a topic.
// Only the hub's real 8-byte-random topic IDs can name this namespace.
func RelayTopicLabel(id string) (string, error) {
	if !strings.HasPrefix(id, "tpc_") || len(id) != len("tpc_")+16 {
		return "", fmt.Errorf("%w: %q", ErrRelayTopicID, id)
	}
	for _, c := range id[len("tpc_"):] {
		if c < '0' || c > '9' {
			if c < 'a' || c > 'f' {
				return "", fmt.Errorf("%w: %q", ErrRelayTopicID, id)
			}
		}
	}
	return "t" + id[len("tpc_"):], nil
}
