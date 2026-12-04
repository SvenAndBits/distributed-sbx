package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const (
	MoveOriginMoved  = "moved"
	MoveOriginAbsent = "absent"
	MoveOriginKept   = "kept"
)

var (
	ErrUnknownProjectMove = errors.New("no such project move")
	ErrProjectMoveRefused = errors.New("the move is refused")
)

// ProjectMove retains a scoped rename and each node's origin-update result.
// ID identifies the move, not the project: one project can move twice while a
// node still owes its first origin update.
type ProjectMove struct {
	ID               int64                    `json:"id"`
	ProjectID        int64                    `json:"projectId"`
	Provider         projectidentity.Provider `json:"provider"`
	Instance         string                   `json:"instance"`
	Source           *protocol.RepositorySource
	From             string
	To               string
	UpstreamID       int64
	TargetUpstreamID int64
	HeldBy           int64
	DetectedAt       string
	MovedAt          string
	Nodes            []ProjectMoveNode
}

func (m ProjectMove) Refused() bool {
	return (m.TargetUpstreamID != 0 && m.TargetUpstreamID != m.UpstreamID) || m.HeldBy != 0
}

type ProjectMoveNode struct{ NodeID, Outcome string }

func (s *Store) RecordProjectMove(ctx context.Context, id int64, to string, upstreamID int64) error {
	p, err := s.Project(ctx, id)
	// A metadata response can arrive after a completed move deleted its old row.
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	d := p.Descriptor
	d.Namespace = to
	d.UpstreamID = &upstreamID
	if err := d.Validate(); err != nil {
		return fmt.Errorf("validate project move destination: %w", err)
	}
	if p.SameNamespace(to) {
		return nil
	}
	_, err = s.exec(ctx, "RecordProjectMove", `INSERT INTO project_moves(project_id,provider,instance,from_name,to_name,upstream_id,detected_at)
 SELECT id,provider,instance,namespace,?,?,? FROM projects WHERE id=?
 ON CONFLICT(project_id) WHERE moved_at IS NULL DO UPDATE SET to_name=excluded.to_name,upstream_id=excluded.upstream_id`, to, upstreamID, s.stamp(), id)
	if err != nil {
		return fmt.Errorf("record project %d move: %w", id, err)
	}
	return nil
}

func (s *Store) ForgetFoundProjectMove(ctx context.Context, id int64) error {
	_, err := s.exec(ctx, "ForgetFoundProjectMove", "DELETE FROM project_moves WHERE project_id=? AND moved_at IS NULL", id)
	if err != nil {
		return fmt.Errorf("forget pending project %d move: %w", id, err)
	}
	return nil
}

const moveColumns = `SELECT m.id,m.project_id,m.provider,m.instance,m.from_name,m.to_name,m.upstream_id,
 COALESCE((SELECT upstream_id FROM projects p WHERE p.provider=m.provider AND p.instance=m.instance AND ` + moveTargetNamespace + ` AND p.id<>m.project_id ORDER BY (p.upstream_id=m.upstream_id) DESC,p.id LIMIT 1),0),
 COALESCE((SELECT id FROM projects p WHERE p.provider=m.provider AND p.instance=m.instance AND p.upstream_id=m.upstream_id AND p.id<>m.project_id AND NOT (` + moveTargetNamespace + `)),0),
 m.detected_at,COALESCE(m.moved_at,''),m.source_json FROM project_moves m`

const (
	moveTargetNamespace = `((m.provider='github' AND p.namespace=m.to_name COLLATE NOCASE) OR (m.provider='gitlab' AND p.namespace=m.to_name))`
	openPart            = `outcome IN ('','kept')`
)

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Store) ProjectMoves(ctx context.Context) ([]ProjectMove, error) {
	return s.projectMoves(ctx, s.readers, ` WHERE (m.moved_at IS NULL AND EXISTS(SELECT 1 FROM projects WHERE id=m.project_id))
 OR (m.moved_at IS NOT NULL AND EXISTS(SELECT 1 FROM project_move_nodes n WHERE n.move_id=m.id AND n.`+openPart+`)) ORDER BY m.id`)
}

func (s *Store) OwedProjectMoves(ctx context.Context, nodeID string) ([]ProjectMove, error) {
	return s.projectMoves(ctx, s.readers, ` WHERE m.moved_at IS NOT NULL AND EXISTS(SELECT 1 FROM project_move_nodes n WHERE n.move_id=m.id AND n.node_id=? AND n.`+openPart+`) ORDER BY m.id`, nodeID)
}

func (s *Store) projectMoves(ctx context.Context, q queryer, where string, args ...any) ([]ProjectMove, error) {
	rows, err := q.QueryContext(ctx, moveColumns+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read project moves: %w", err)
	}
	moves := []ProjectMove{}
	for rows.Next() {
		var m ProjectMove
		var source string
		if err := rows.Scan(&m.ID, &m.ProjectID, &m.Provider, &m.Instance, &m.From, &m.To, &m.UpstreamID, &m.TargetUpstreamID, &m.HeldBy, &m.DetectedAt, &m.MovedAt, &source); err != nil {
			return nil, errorsClose(rows, err)
		}
		if source != "" {
			if err := json.Unmarshal([]byte(source), &m.Source); err != nil {
				return nil, errorsClose(rows, err)
			}
		}
		m.Nodes = []ProjectMoveNode{}
		moves = append(moves, m)
	}
	if err := errorsClose(rows, rows.Err()); err != nil {
		return nil, err
	}
	for i := range moves {
		parts, err := q.QueryContext(ctx, "SELECT node_id,outcome FROM project_move_nodes WHERE move_id=? ORDER BY node_id", moves[i].ID)
		if err != nil {
			return nil, fmt.Errorf("read project move %d node outcomes: %w", moves[i].ID, err)
		}
		for parts.Next() {
			var part ProjectMoveNode
			if err := parts.Scan(&part.NodeID, &part.Outcome); err != nil {
				return nil, errorsClose(parts, err)
			}
			moves[i].Nodes = append(moves[i].Nodes, part)
		}
		if err := errorsClose(parts, parts.Err()); err != nil {
			return nil, err
		}
	}
	return moves, nil
}

// MoveProject accepts a recorded rename. Destination settings win a merge;
// every association and durable runtime identity is repointed atomically.
func (s *Store) MoveProject(ctx context.Context, id int64, nodeIDs []string, source *protocol.RepositorySource) (ProjectMove, error) {
	return writeValue(ctx, s, "MoveProject", func(tx *sql.Tx) (ProjectMove, error) {
		found, err := s.projectMoves(ctx, tx, " WHERE m.id=?", id)
		if err != nil {
			return ProjectMove{}, err
		}
		if len(found) == 0 {
			return ProjectMove{}, ErrUnknownProjectMove
		}
		m := found[0]
		if m.MovedAt != "" {
			return m, nil
		}
		if m.Refused() {
			return m, ErrProjectMoveRefused
		}
		p, err := scanProject(tx.QueryRowContext(ctx, "SELECT "+projectColumns+" FROM projects WHERE id=?", m.ProjectID))
		if errors.Is(err, sql.ErrNoRows) {
			return m, ErrUnknownProjectMove
		}
		if err != nil {
			return m, err
		}
		// Caller validation: an accepted move cannot change provider, instance or
		// a known upstream identity beneath a concurrent metadata lookup.
		if p.Provider != m.Provider || p.Instance != m.Instance || p.Namespace != m.From || (p.UpstreamID != nil && *p.UpstreamID != m.UpstreamID) {
			return m, ErrProjectMoveRefused
		}
		survivor := m.ProjectID
		target, err := projectMoveTarget(ctx, tx, m)
		switch {
		case err == nil:
			m.To = target.Namespace
			if _, err := tx.ExecContext(ctx, "UPDATE project_moves SET to_name=? WHERE id=?", m.To, m.ID); err != nil {
				return m, fmt.Errorf("save project move destination namespace: %w", err)
			}
			if err := mergeProject(ctx, tx, m.ProjectID, target.ProjectID); err != nil {
				return m, err
			}
			survivor = target.ProjectID
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.ExecContext(ctx, "UPDATE projects SET namespace=? WHERE id=?", m.To, m.ProjectID); err != nil {
				return m, fmt.Errorf("rename moved project namespace: %w", err)
			}
		case err != nil:
			return m, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE projects SET upstream_id=? WHERE id=?", m.UpstreamID, survivor); err != nil {
			return m, fmt.Errorf("save moved project upstream identity: %w", err)
		}
		if source != nil {
			target := p.Descriptor
			target.Namespace = m.To
			if err := source.ValidateProject(target); err != nil {
				return m, fmt.Errorf("validate moved project source: %w", err)
			}
			encoded, err := json.Marshal(source)
			if err != nil {
				return m, fmt.Errorf("encode moved project source: %w", err)
			}
			if _, err := tx.ExecContext(ctx, "UPDATE project_moves SET source_json=? WHERE id=?", string(encoded), id); err != nil {
				return m, fmt.Errorf("save project move source: %w", err)
			}
			if _, err := tx.ExecContext(ctx, "UPDATE topics SET repository_source_json=? WHERE project_id=?", string(encoded), survivor); err != nil {
				return m, fmt.Errorf("save moved topics repository source: %w", err)
			}
			m.Source = source
		} else {
			var bound int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM topics WHERE project_id=? AND repository_source_json<>''", survivor).Scan(&bound); err != nil {
				return m, fmt.Errorf("count source-bound moved topics: %w", err)
			}
			// Integrity: a rename cannot discard existing checkout provenance.
			if bound != 0 {
				return m, errors.New("provider-bound Move requires repository source metadata")
			}
		}
		m.MovedAt = s.stamp()
		if _, err := tx.ExecContext(ctx, "UPDATE project_moves SET moved_at=?,project_id=? WHERE id=?", m.MovedAt, survivor, id); err != nil {
			return m, fmt.Errorf("record completed project move: %w", err)
		}
		m.ProjectID = survivor
		for _, nodeID := range nodeIDs {
			if _, err := tx.ExecContext(ctx, "INSERT INTO project_move_nodes(move_id,node_id) VALUES(?,?)", id, nodeID); err != nil {
				return m, fmt.Errorf("record project move node %s: %w", nodeID, err)
			}
			m.Nodes = append(m.Nodes, ProjectMoveNode{NodeID: nodeID})
		}
		if err := finishProjectMoves(ctx, tx); err != nil {
			return m, err
		}
		return m, nil
	})
}

func projectMoveTarget(ctx context.Context, tx *sql.Tx, m ProjectMove) (Project, error) {
	rows, err := tx.QueryContext(ctx, `SELECT p.id,p.provider,p.instance,p.namespace,p.upstream_id FROM projects p JOIN project_moves m ON m.id=? WHERE p.provider=m.provider AND p.instance=m.instance AND `+moveTargetNamespace+` AND p.id<>m.project_id ORDER BY p.id`, m.ID)
	if err != nil {
		return Project{}, fmt.Errorf("read project move destination candidates: %w", err)
	}
	candidates := []Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return Project{}, errorsClose(rows, err)
		}
		candidates = append(candidates, p)
	}
	if err := errorsClose(rows, rows.Err()); err != nil {
		return Project{}, err
	}
	for _, p := range candidates {
		if p.UpstreamID != nil && *p.UpstreamID == m.UpstreamID {
			return p, nil
		}
	}
	for _, p := range candidates {
		// Caller validation: explicit Move cannot merge or retarget onto a
		// namespace already associated with a different known repository.
		if p.UpstreamID != nil {
			return Project{}, ErrProjectMoveRefused
		}
	}
	for _, p := range candidates {
		if p.UpstreamID != nil {
			continue
		}
		// Caller validation: a legacy destination is mergeable only when its
		// namespace has no competing historical identities.
		if len(candidates) != 1 {
			return Project{}, ErrAmbiguousProjectIdentity
		}
		return p, nil
	}
	return Project{}, sql.ErrNoRows
}

func (s *Store) RecordProjectMoveNode(ctx context.Context, id int64, nodeID, outcome string) error {
	return s.write(ctx, "RecordProjectMoveNode", func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE project_move_nodes SET outcome=? WHERE move_id=? AND node_id=?", outcome, id, nodeID); err != nil {
			return fmt.Errorf("save project move node outcome: %w", err)
		}
		if err := finishProjectMoves(ctx, tx); err != nil {
			return err
		}
		return nil
	})
}

func finishProjectMoves(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM project_moves WHERE moved_at IS NOT NULL AND NOT EXISTS(SELECT 1 FROM project_move_nodes n WHERE n.move_id=project_moves.id AND n.`+openPart+`)`)
	if err != nil {
		return fmt.Errorf("delete settled project moves: %w", err)
	}
	return nil
}

var projectSettings = []string{"project_nodes", "project_icons", "project_favorites", "project_credentials", "project_configs"}

func mergeProject(ctx context.Context, tx *sql.Tx, old, survivor int64) error {
	for _, table := range projectSettings {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE project_id=?1 AND EXISTS(SELECT 1 FROM "+table+" WHERE project_id=?2)", old, survivor); err != nil {
			return fmt.Errorf("resolve merged %s settings: %w", table, err)
		}
	}
	for _, table := range append([]string{"topics"}, projectSettings...) {
		if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET project_id=? WHERE project_id=?", survivor, old); err != nil {
			return fmt.Errorf("move %s: %w", table, err)
		}
	}
	if err := repointProjectJSON(ctx, tx, old, survivor); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE topics SET create_project_id=? WHERE create_project_id=?", survivor, old); err != nil {
		return fmt.Errorf("merge initial topic project identities: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM projects WHERE id=?", old); err != nil {
		return fmt.Errorf("delete merged project identity: %w", err)
	}
	return nil
}

func repointProjectJSON(ctx context.Context, tx *sql.Tx, old, survivor int64) error {
	if _, err := tx.ExecContext(ctx, "UPDATE project_moves SET project_id=? WHERE project_id=? AND moved_at IS NOT NULL", survivor, old); err != nil {
		return fmt.Errorf("repoint completed project moves: %w", err)
	}
	return nil
}
