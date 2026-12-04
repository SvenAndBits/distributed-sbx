package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// TopicRepositorySource is current checkout provenance, not a boot's immutable
// SSH destination. Provider discovery initializes it; only a preparing command
// or an accepted Move changes an established binding.
func (s *Store) TopicRepositorySource(ctx context.Context, topicID string) (*protocol.RepositorySource, error) {
	var raw string
	if err := s.readers.QueryRowContext(ctx, "SELECT repository_source_json FROM topics WHERE id=?", topicID).Scan(&raw); err != nil {
		return nil, fmt.Errorf("read retained repository source: %w", err)
	}
	if raw == "" {
		return nil, nil
	}
	var source protocol.RepositorySource
	if err := json.Unmarshal([]byte(raw), &source); err != nil {
		return nil, fmt.Errorf("%w: decode retained repository source: %w", ErrInvalidRetainedRepositorySource, err)
	}
	return &source, nil
}

var ErrRepositorySourceConflict = errors.New("topic repository association changed")

// ErrInvalidRetainedRepositorySource identifies unusable retained declaration
// data, not a failed SQL read/write or a changed topic association.
var ErrInvalidRetainedRepositorySource = errors.New("invalid retained repository source")

// InitializeTopicRepositorySource initializes only the checked topic. Existing
// bindings win, and neither boot commands nor SSH history are changed.
func (s *Store) InitializeTopicRepositorySource(ctx context.Context, topicID, nodeID string, project Project, source protocol.RepositorySource) (*protocol.RepositorySource, error) {
	// Caller validation: discovery must supply complete, safe clone endpoints.
	if err := source.ValidateProject(project.Descriptor); err != nil {
		return nil, fmt.Errorf("validate discovered repository source: %w", err)
	}
	return writeValue(ctx, s, "InitializeTopicRepositorySource", func(tx *sql.Tx) (*protocol.RepositorySource, error) {
		// Go state: the body replaces source with a retained binding, so each run starts from the caller's value.
		source := source
		var raw string
		// Caller authority: discovery cannot follow a moved topic or changed provider
		// identity, including a formerly unknown (SQL NULL) identity.
		if err := tx.QueryRowContext(ctx, `SELECT t.repository_source_json FROM topics t JOIN projects p ON p.id=t.project_id
		WHERE t.id=? AND t.node_id=? AND p.id=? AND p.provider=? AND p.instance=? AND p.namespace=? AND p.upstream_id IS NOT DISTINCT FROM ?`, topicID, nodeID, project.ProjectID, project.Provider, project.Instance, project.Namespace, project.UpstreamID).Scan(&raw); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrRepositorySourceConflict, err)
		}
		// Disk integrity: a competing retained binding is authoritative, never the
		// losing discovery candidate; validate it before returning it.
		if raw != "" {
			var retained protocol.RepositorySource
			if err := json.Unmarshal([]byte(raw), &retained); err != nil {
				return nil, fmt.Errorf("%w: decode retained repository source: %w", ErrInvalidRetainedRepositorySource, err)
			}
			if err := retained.ValidateProject(project.Descriptor); err != nil {
				return nil, fmt.Errorf("%w: validate retained repository source: %w", ErrInvalidRetainedRepositorySource, err)
			}
			source = retained
		} else {
			data, err := json.Marshal(source)
			if err != nil {
				return nil, fmt.Errorf("encode discovered repository source: %w", err)
			}
			if _, err := tx.ExecContext(ctx, "UPDATE topics SET repository_source_json=? WHERE id=? AND repository_source_json=''", string(data), topicID); err != nil {
				return nil, fmt.Errorf("retain topic repository source: %w", err)
			}
		}
		return &source, nil
	})
}

// PinProjectMoveSource records public Move authority separately from command
// history. A reconnect uses the same endpoint even if credentials were removed.
func (s *Store) PinProjectMoveSource(ctx context.Context, from int64, source protocol.RepositorySource) (*protocol.RepositorySource, error) {
	return writeValue(ctx, s, "PinProjectMoveSource", func(tx *sql.Tx) (*protocol.RepositorySource, error) {
		// Go state: the body decodes the accepted source into source, so each run starts from the caller's value.
		source := source
		var to, movedAt, raw string
		var project int64
		if err := tx.QueryRowContext(ctx, "SELECT to_name,COALESCE(moved_at,''),source_json,project_id FROM project_moves WHERE id=?", from).Scan(&to, &movedAt, &raw, &project); err != nil {
			return nil, fmt.Errorf("read accepted Move source: %w", err)
		}
		// Provenance cannot follow a merely detected, unaccepted rename.
		if movedAt == "" {
			return nil, fmt.Errorf("project Move %d has not been accepted", from)
		}
		if raw != "" {
			if err := json.Unmarshal([]byte(raw), &source); err != nil {
				return nil, fmt.Errorf("decode accepted Move source: %w", err)
			}
		}
		p, err := scanProject(tx.QueryRowContext(ctx, "SELECT "+projectColumns+" FROM projects WHERE id=?", project))
		if err != nil {
			return nil, err
		}
		if err := source.ValidateProject(p.Descriptor); err != nil {
			return nil, fmt.Errorf("validate accepted Move source: %w", err)
		}
		data, err := json.Marshal(source)
		if err != nil {
			return nil, fmt.Errorf("encode accepted Move source: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE project_moves SET source_json=? WHERE id=?", string(data), from); err != nil {
			return nil, fmt.Errorf("pin accepted Move source: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE topics SET repository_source_json=? WHERE project_id=?`, string(data), project); err != nil {
			return nil, fmt.Errorf("retain moved topic provenance: %w", err)
		}
		return &source, nil
	})
}
