package store

import (
	"context"
	"fmt"
)

// SavedProjectIDs identifies projects with operator-owned state independently of
// discovery. A catalog or review-ledger identity alone does not retain a project
// in pickers after its connection is removed.
func (s *Store) SavedProjectIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.readers.QueryContext(ctx, `SELECT id FROM projects WHERE id IN (
 SELECT project_id FROM project_favorites
 UNION SELECT project_id FROM project_credentials
 UNION SELECT project_id FROM project_configs
 UNION SELECT project_id FROM project_icons
 UNION SELECT project_id FROM project_nodes
 UNION SELECT project_id FROM topics
) ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("read projects with saved state: %w", err)
	}
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read saved project identity: %w", errorsClose(rows, err))
		}
		ids = append(ids, id)
	}
	if err := errorsClose(rows, rows.Err()); err != nil {
		return nil, fmt.Errorf("read projects with saved state: %w", err)
	}
	return ids, nil
}
