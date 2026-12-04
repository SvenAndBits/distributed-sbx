package store

import (
	"context"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

type NetworkSilenceMatch struct {
	Rule   string `json:"rule"`
	Source string `json:"source"`
}

type NetworkSilenceSnapshot struct {
	TopicID string   `json:"topicId"`
	NodeID  string   `json:"nodeId"`
	Rules   []string `json:"rules"`
	Error   string   `json:"error,omitempty"`
}

type NetworkSilenceRules struct {
	Global   []string                 `json:"global"`
	Projects []NetworkSilenceSnapshot `json:"projects"`
}

func (s *Store) GlobalNetworkSilence(ctx context.Context) ([]string, error) {
	rows, err := s.readers.QueryContext(ctx, `SELECT rule FROM network_silence ORDER BY rule`)
	if err != nil {
		return nil, fmt.Errorf("read global silence: %w", err)
	}
	defer func() { _ = rows.Close() }()
	rules := []string{}
	for rows.Next() {
		var rule string
		if err := rows.Scan(&rule); err != nil {
			return nil, fmt.Errorf("read silence rule: %w", err)
		}
		rules = append(rules, rule)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read silence rules: %w", err)
	}
	return rules, nil
}

func (s *Store) ChangeNetworkSilence(ctx context.Context, rule string, remove bool) error {
	rule, err := vault.NormalizeNetworkRule(rule)
	if err != nil {
		return fmt.Errorf("silence rule: %w", err)
	}
	query := `INSERT INTO network_silence(rule) VALUES (?) ON CONFLICT DO NOTHING`
	if remove {
		query = `DELETE FROM network_silence WHERE rule = ?`
	}
	if _, err := s.exec(ctx, "ChangeNetworkSilence", query, rule); err != nil {
		return fmt.Errorf("change silence: %w", err)
	}
	return nil
}

// NetworkSilence returns global rules. Project rules are composed by the API
// from the checkout file and the hub layer, never from old observation rows.
func (s *Store) NetworkSilence(ctx context.Context, projectID int64) (NetworkSilenceRules, error) {
	global, err := s.GlobalNetworkSilence(ctx)
	if err != nil {
		return NetworkSilenceRules{}, err
	}
	result := NetworkSilenceRules{Global: global, Projects: []NetworkSilenceSnapshot{}}
	return result, nil
}
