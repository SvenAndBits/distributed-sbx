package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var ErrInvalidMCPOverride = errors.New("invalid MCP tool override")

// MCPSettings contains a topic's durable integration switch, independent of its
// lifecycle. Existing topics start disabled after upgrading.
type MCPSettings struct {
	Enabled bool `json:"enabled"`
}

// MCPSettings returns sql.ErrNoRows for an unknown topic.
func (s *Store) MCPSettings(ctx context.Context, topicID string) (MCPSettings, error) {
	var settings MCPSettings
	if err := s.readers.QueryRowContext(ctx, "SELECT mcp_enabled FROM topics WHERE id = ?", topicID).Scan(&settings.Enabled); err != nil {
		return MCPSettings{}, fmt.Errorf("read topic MCP settings: %w", err)
	}
	return settings, nil
}

// SetTopicMCPEnabled changes the switch without deleting topic overrides.
func (s *Store) SetTopicMCPEnabled(ctx context.Context, topicID string, enabled bool) error {
	return s.inMCPTopic(ctx, "SetTopicMCPEnabled", topicID, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE topics SET mcp_enabled = ? WHERE id = ?", enabled, topicID)
		if err != nil {
			return fmt.Errorf("write topic MCP enablement: %w", err)
		}
		return nil
	})
}

func (s *Store) MCPHubOverrides(ctx context.Context) (map[string]string, error) {
	return readMCPOverrides(ctx, s.readers, "SELECT tool, level FROM mcp_hub_overrides")
}

func (s *Store) MCPTopicOverrides(ctx context.Context, topicID string) (map[string]string, error) {
	return readMCPOverrides(ctx, s.readers, "SELECT tool, level FROM mcp_topic_overrides WHERE topic_id = ?", topicID)
}

// SetMCPHubOverride stores a difference from the catalog default. Empty level
// clears the override. The caller owns catalog membership and default comparison.
func (s *Store) SetMCPHubOverride(ctx context.Context, tool, level string) error {
	if err := validateMCPOverride(tool, level); err != nil {
		return err
	}
	statement := "DELETE FROM mcp_hub_overrides WHERE tool = ?"
	args := []any{tool}
	if level != "" {
		statement = `INSERT INTO mcp_hub_overrides (tool, level) VALUES (?, ?)
		 ON CONFLICT (tool) DO UPDATE SET level = excluded.level`
		args = append(args, level)
	}
	if _, err := s.exec(ctx, "SetMCPHubOverride", statement, args...); err != nil {
		return fmt.Errorf("set hub MCP override: %w", err)
	}
	return nil
}

// SetMCPTopicOverride stores a difference from the inherited hub/catalog level.
// Empty level clears the override. Disabling MCP retains these preferences.
func (s *Store) SetMCPTopicOverride(ctx context.Context, topicID, tool, level string) error {
	if err := validateMCPOverride(tool, level); err != nil {
		return err
	}
	return s.inMCPTopic(ctx, "SetMCPTopicOverride", topicID, func(tx *sql.Tx) error {
		if level == "" {
			_, err := tx.ExecContext(ctx, "DELETE FROM mcp_topic_overrides WHERE topic_id = ? AND tool = ?", topicID, tool)
			if err != nil {
				return fmt.Errorf("clear topic MCP override: %w", err)
			}
			return nil
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO mcp_topic_overrides (topic_id, tool, level) VALUES (?, ?, ?)
		 ON CONFLICT (topic_id, tool) DO UPDATE SET level = excluded.level`, topicID, tool, level)
		if err != nil {
			return fmt.Errorf("write topic MCP override: %w", err)
		}
		return nil
	})
}

func validateMCPOverride(tool, level string) error {
	// Caller validation: an override must name a tool and a supported access level.
	if strings.TrimSpace(tool) == "" || (level != "" && level != "allow" && level != "approval" && level != "blocked") {
		return fmt.Errorf("%w: tool %q, level %q", ErrInvalidMCPOverride, tool, level)
	}
	return nil
}

func (s *Store) inMCPTopic(ctx context.Context, operation, topicID string, write func(*sql.Tx) error) error {
	return s.write(ctx, operation, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM topics WHERE id = ?", topicID).Scan(&exists); err != nil {
			return fmt.Errorf("configure topic MCP: %w", err)
		}
		if err := write(tx); err != nil {
			return fmt.Errorf("configure topic MCP: %w", err)
		}
		return nil
	})
}

func readMCPOverrides(ctx context.Context, q settingsQueryer, query string, args ...any) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read MCP overrides: %w", err)
	}
	defer func() { _ = rows.Close() }()
	levels := map[string]string{}
	for rows.Next() {
		var tool, level string
		if err := rows.Scan(&tool, &level); err != nil {
			return nil, fmt.Errorf("read MCP override: %w", err)
		}
		levels[tool] = level
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read MCP overrides: %w", err)
	}
	return levels, nil
}
