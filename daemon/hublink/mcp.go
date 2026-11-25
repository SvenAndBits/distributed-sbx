package hublink

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// MCPCallTimeout leaves a minute beyond hubd's five-minute approval window.
const MCPCallTimeout = 6 * time.Minute

func (c *Control) MCP(ctx context.Context, topic, name string, arguments json.RawMessage) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, MCPCallTimeout)
	defer cancel()
	var result json.RawMessage
	if name == "" {
		err := c.send(ctx, c.transfer, http.MethodGet, "/mcp/tools?topicId="+url.QueryEscape(topic), "", nil, http.StatusOK, &result)
		return result, err
	}
	encoded, err := json.Marshal(struct {
		TopicID   string          `json:"topicId"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}{topic, name, arguments})
	if err != nil {
		return nil, fmt.Errorf("encode hub MCP call: %w", err)
	}
	err = c.send(ctx, c.transfer, http.MethodPost, "/mcp/calls", "application/json", bytes.NewReader(encoded), http.StatusOK, &result)
	return result, err
}
