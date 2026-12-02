package store

import (
	"context"
	"database/sql"
	"fmt"
)

// TopicClaudeDesktop is the topic's Claude Desktop switch (IDL 0114): whether
// its sandbox opens the catalog's claude-desktop hosts at the next boot.
// Returns sql.ErrNoRows for an unknown topic.
func (s *Store) TopicClaudeDesktop(ctx context.Context, topicID string) (bool, error) {
	var enabled bool
	if err := s.readers.QueryRowContext(ctx, "SELECT claude_desktop FROM topics WHERE id = ?", topicID).Scan(&enabled); err != nil {
		return false, fmt.Errorf("read topic Claude Desktop switch: %w", err)
	}
	return enabled, nil
}

// SetTopicClaudeDesktop changes the switch. A running sandbox keeps its
// network policy until its next restart. Returns sql.ErrNoRows for an
// unknown topic.
func (s *Store) SetTopicClaudeDesktop(ctx context.Context, topicID string, enabled bool) error {
	result, err := s.exec(ctx, "SetTopicClaudeDesktop", "UPDATE topics SET claude_desktop = ? WHERE id = ?", enabled, topicID)
	if err != nil {
		return fmt.Errorf("write topic Claude Desktop switch: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("write topic Claude Desktop switch: %w", err)
	}
	if changed == 0 {
		return fmt.Errorf("write topic Claude Desktop switch: %w", sql.ErrNoRows)
	}
	return nil
}

// ClaudeDesktopRestartPending is whether the topic's switch differs from the
// one its last successful boot applied. A topic that never booted owes no
// restart: its first boot applies the switch.
func (s *Store) ClaudeDesktopRestartPending(ctx context.Context, topicID string) (bool, error) {
	desired, err := s.TopicClaudeDesktop(ctx, topicID)
	if err != nil {
		return false, err
	}
	applied, err := s.AppliedSandboxConfig(ctx, topicID)
	if err != nil {
		return false, err
	}
	return applied != nil && applied.ClaudeDesktop != desired, nil
}
