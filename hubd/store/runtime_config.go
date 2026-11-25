package store

import (
	"context"
	"fmt"
)

func (s *Store) RuntimeConfigHash(ctx context.Context, topic string) (string, error) {
	var hash string
	if err := s.readers.QueryRowContext(ctx, `SELECT built_runtime_config_hash FROM topics WHERE id = ?`, topic).Scan(&hash); err != nil {
		return "", fmt.Errorf("read runtime config hash: %w", err)
	}
	return hash, nil
}
