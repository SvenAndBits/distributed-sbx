package store

import (
	"encoding/json"
	"fmt"
)

// MCPInitialSettings keeps the operator's exact request for idempotency while
// storing only Differences from the inherited hub/catalog levels as live rows.
// The API validates catalog membership and computes Differences before creation.
type MCPInitialSettings struct {
	Enabled     bool
	Overrides   map[string]string
	Differences map[string]string
}

func topicCreationMCP(topic Topic) (string, error) {
	for _, levels := range []map[string]string{topic.MCP.Overrides, topic.MCP.Differences} {
		for tool, level := range levels {
			if err := validateMCPOverride(tool, level); err != nil {
				return "", err
			}
			// Caller validation: creation accepts explicit levels, not reset markers.
			if level == "" {
				return "", fmt.Errorf("%w: tool %q needs an access level", ErrInvalidMCPOverride, tool)
			}
		}
	}
	overrides := topic.MCP.Overrides
	if len(overrides) == 0 {
		overrides = map[string]string{}
	}
	encoded, err := json.Marshal(struct {
		Enabled   bool              `json:"enabled"`
		Overrides map[string]string `json:"overrides"`
	}{topic.MCP.Enabled, overrides})
	if err != nil {
		return "", fmt.Errorf("encode initial MCP settings: %w", err)
	}
	return string(encoded), nil
}
