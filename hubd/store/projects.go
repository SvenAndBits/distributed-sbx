package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

// Project is the hub-local identity. Namespace is display data, not a foreign key.
type Project struct {
	ProjectID int64 `json:"projectId"`
	projectidentity.Descriptor
}

var ErrProjectIdentityConflict = errors.New("project identity requires an explicit move")

var ErrAmbiguousProjectIdentity = errors.New("project namespace matches multiple identities")

const (
	topicProject   = `COALESCE((SELECT namespace FROM projects WHERE projects.id = topics.project_id), '')`
	projectColumns = `id, provider, instance, namespace, upstream_id`
)

func scanProject(row scanner) (Project, error) {
	var p Project
	if err := row.Scan(&p.ProjectID, &p.Provider, &p.Instance, &p.Namespace, &p.UpstreamID); err != nil {
		return Project{}, fmt.Errorf("read project: %w", err)
	}
	return p, nil
}

func (s *Store) Project(ctx context.Context, id int64) (Project, error) {
	return scanProject(s.readers.QueryRowContext(ctx, "SELECT "+projectColumns+" FROM projects WHERE id=?", id))
}

func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	rows, err := s.readers.QueryContext(ctx, "SELECT "+projectColumns+" FROM projects ORDER BY provider, instance, namespace, id")
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	projects := []Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, errorsClose(rows, err)
		}
		projects = append(projects, p)
	}
	if err := errorsClose(rows, rows.Err()); err != nil {
		return nil, fmt.Errorf("list project identities: %w", err)
	}
	return projects, nil
}

// ResolveProject learns a verified identity without accepting a rename or rebind.
func (s *Store) ResolveProject(ctx context.Context, d projectidentity.Descriptor) (Project, error) {
	if err := d.Validate(); err != nil {
		return Project{}, fmt.Errorf("validate project identity: %w", err)
	}
	return writeValue(ctx, s, "ResolveProject", func(tx *sql.Tx) (Project, error) {
		p, err := resolveProject(ctx, tx, d)
		if err != nil {
			return Project{}, err
		}
		return p, nil
	})
}

func resolveProject(ctx context.Context, tx *sql.Tx, d projectidentity.Descriptor) (Project, error) {
	if d.UpstreamID != nil {
		p, err := scanProject(tx.QueryRowContext(ctx, "SELECT "+projectColumns+" FROM projects WHERE provider=? AND instance=? AND upstream_id=?", d.Provider, d.Instance, *d.UpstreamID))
		if err == nil {
			if !p.SameNamespace(d.Namespace) {
				return Project{}, ErrProjectIdentityConflict
			}
			return p, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Project{}, err
		}
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+projectColumns+" FROM projects WHERE provider=? AND instance=? AND namespace=? ORDER BY id", d.Provider, d.Instance, d.Namespace)
	if err != nil {
		return Project{}, fmt.Errorf("read project namespace candidates: %w", err)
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
	if d.UpstreamID == nil {
		// Caller validation: a namespace without verified upstream evidence
		// cannot select one of several historical occupants.
		if len(candidates) > 1 {
			return Project{}, ErrAmbiguousProjectIdentity
		}
		if len(candidates) == 1 {
			return candidates[0], nil
		}
	} else {
		for _, p := range candidates {
			if p.UpstreamID != nil {
				continue
			}
			// Disk identity: adopt an unresolved legacy row only when no other
			// local identity makes its historical namespace ambiguous.
			if len(candidates) != 1 {
				return Project{}, ErrAmbiguousProjectIdentity
			}
			if _, err := tx.ExecContext(ctx, "UPDATE projects SET upstream_id=? WHERE id=?", *d.UpstreamID, p.ProjectID); err != nil {
				return Project{}, fmt.Errorf("record upstream project ID: %w", err)
			}
			p.UpstreamID = d.UpstreamID
			return p, nil
		}
	}
	// A verified, different upstream ID is a new project, not a rebind of an
	// older occupant of this mutable namespace.
	return scanProject(tx.QueryRowContext(ctx, "INSERT INTO projects(provider,instance,namespace,upstream_id) VALUES(?,?,?,?) RETURNING "+projectColumns, d.Provider, d.Instance, d.Namespace, d.UpstreamID))
}

func (s *Store) RecordUpstreamID(ctx context.Context, id, upstreamID int64) error {
	// Caller validation: zero is absence, never an upstream identity.
	if upstreamID <= 0 {
		return errors.New("upstream project ID must be positive")
	}
	return s.inProject(ctx, "RecordUpstreamID", id, func(tx *sql.Tx, _ int64) error {
		p, err := scanProject(tx.QueryRowContext(ctx, "SELECT "+projectColumns+" FROM projects WHERE id=?", id))
		if err != nil {
			return err
		}
		// Caller validation: verified lookup never replaces a known identity.
		if p.UpstreamID != nil && *p.UpstreamID != upstreamID {
			return ErrProjectIdentityConflict
		}
		if p.UpstreamID == nil {
			var others int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM projects WHERE provider=? AND instance=? AND namespace=? AND id<>?", p.Provider, p.Instance, p.Namespace, id).Scan(&others); err != nil {
				return fmt.Errorf("count competing project namespace identities: %w", err)
			}
			// Disk identity: namespace evidence cannot distinguish a nullable
			// legacy row from other occupants of the same namespace.
			if others != 0 {
				return ErrAmbiguousProjectIdentity
			}
		}
		var holder int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM projects WHERE provider=? AND instance=? AND upstream_id=? AND id<>?", p.Provider, p.Instance, upstreamID, id).Scan(&holder); err != nil {
			return fmt.Errorf("count existing upstream project identities: %w", err)
		}
		if holder != 0 {
			return ErrProjectIdentityConflict
		}
		if _, err := tx.ExecContext(ctx, "UPDATE projects SET upstream_id=? WHERE id=?", upstreamID, id); err != nil {
			return fmt.Errorf("record upstream project ID: %w", err)
		}
		return nil
	})
}

// projectID validates an application foreign key; it never resolves a name.
func projectID(ctx context.Context, q querier, id int64) (int64, error) {
	var found int64
	if err := q.QueryRowContext(ctx, "SELECT id FROM projects WHERE id=?", id).Scan(&found); err != nil {
		return 0, fmt.Errorf("read project %d: %w", id, err)
	}
	return found, nil
}

func optionalProjectID(ctx context.Context, q querier, id int64) (sql.NullInt64, error) {
	// Optional association: zero explicitly means no project.
	if id == 0 {
		return sql.NullInt64{}, nil
	}
	found, err := projectID(ctx, q, id)
	return sql.NullInt64{Int64: found, Valid: err == nil}, err
}

// inProject runs write in a write transaction once the project id names a
// project. operation names the exported Store method (transaction.go).
func (s *Store) inProject(ctx context.Context, operation string, id int64, write func(tx *sql.Tx, project int64) error) error {
	return s.write(ctx, operation, func(tx *sql.Tx) error {
		project, err := projectID(ctx, tx, id)
		if err != nil {
			return err
		}
		return write(tx, project)
	})
}

// errorsClose preserves iteration and close failures without leaving the sole
// database connection occupied before subsequent writes.
func errorsClose(rows *sql.Rows, err error) error {
	return errors.Join(err, rows.Close())
}
