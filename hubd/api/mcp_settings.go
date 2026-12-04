package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/mcp"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

type mcpCatalogTool struct {
	mcp.Tool
	Level string `json:"level"`
}

type mcpTopicSettings struct {
	Enabled   bool              `json:"enabled"`
	Overrides map[string]string `json:"overrides"`
}

func (a *API) mcpTopicLevelOverride(ctx context.Context, name, level string) (string, error) {
	tools, err := mcpCatalog()
	if err != nil {
		return "", err
	}
	overrides, err := a.Store.MCPHubOverrides(ctx)
	if err != nil {
		return "", fmt.Errorf("read inherited MCP permissions: %w", err)
	}
	for _, tool := range tools {
		if tool.Name == name {
			baseline := tool.DefaultLevel
			if inherited, ok := overrides[name]; ok {
				baseline = inherited
			}
			if baseline == level {
				return "", nil
			}
			return level, nil
		}
	}
	return "", fmt.Errorf("unknown MCP tool %q", name)
}

func readMCP(w http.ResponseWriter, r *http.Request, target any) bool {
	raw, ok := bodyLimit(w, r, maxBody)
	if !ok {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	// Caller validation: settings and decisions must contain exactly one object.
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' || decoder.Decode(target) != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "MCP request must be a JSON object with valid fields"})
		return false
	}
	var extra json.RawMessage
	if decoder.Decode(&extra) != io.EOF {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "MCP request must contain one JSON object"})
		return false
	}
	return true
}

func (a *API) mcpSettingsFailure(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	message := "Could not access MCP settings"
	switch {
	case errors.Is(err, sql.ErrNoRows):
		status, message = http.StatusNotFound, "Topic not found"
	case errors.Is(err, store.ErrInvalidMCPOverride):
		status, message = http.StatusBadRequest, err.Error()
	default:
		a.log().Error("Could not access MCP settings", "error", err)
	}
	auth.WriteJSON(w, status, auth.Problem{Error: message})
}

func (a *API) showMCPCatalog(w http.ResponseWriter, r *http.Request) {
	tools, err := mcpCatalog()
	if err != nil {
		a.mcpSettingsFailure(w, err)
		return
	}
	overrides, err := a.Store.MCPHubOverrides(r.Context())
	if err != nil {
		a.mcpSettingsFailure(w, err)
		return
	}
	result := make([]mcpCatalogTool, 0, len(tools))
	for _, tool := range tools {
		level := tool.DefaultLevel
		if override, ok := overrides[tool.Name]; ok {
			level = override
		}
		result = append(result, mcpCatalogTool{Tool: tool, Level: level})
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, struct {
		Tools     []mcpCatalogTool  `json:"tools"`
		Overrides map[string]string `json:"overrides"`
	}{result, overrides})
}

func (a *API) mcpSettingTool(w http.ResponseWriter, r *http.Request) (mcp.Tool, bool) {
	tools, err := mcpCatalog()
	if err != nil {
		a.mcpSettingsFailure(w, err)
		return mcp.Tool{}, false
	}
	for _, tool := range tools {
		if tool.Name == r.PathValue("tool") {
			return tool, true
		}
	}
	// Caller validation: unknown names cannot create persistent overrides.
	auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "MCP tool not found"})
	return mcp.Tool{}, false
}

func mcpSettingLevel(w http.ResponseWriter, r *http.Request) (string, bool) {
	var asked struct {
		Level string `json:"level"`
	}
	if !readMCP(w, r, &asked) {
		return "", false
	}
	// Caller validation: empty levels are resets only through DELETE.
	if asked.Level != "allow" && asked.Level != "approval" && asked.Level != "blocked" {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "MCP level must be allow, approval or blocked"})
		return "", false
	}
	return asked.Level, true
}

func (a *API) setMCPHubTool(w http.ResponseWriter, r *http.Request) {
	tool, ok := a.mcpSettingTool(w, r)
	if !ok {
		return
	}
	level, ok := mcpSettingLevel(w, r)
	if !ok {
		return
	}
	if level == tool.DefaultLevel {
		level = ""
	}
	if err := a.Store.SetMCPHubOverride(r.Context(), tool.Name, level); err != nil {
		a.mcpSettingsFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) clearMCPHubTool(w http.ResponseWriter, r *http.Request) {
	tool, ok := a.mcpSettingTool(w, r)
	if !ok {
		return
	}
	if err := a.Store.SetMCPHubOverride(r.Context(), tool.Name, ""); err != nil {
		a.mcpSettingsFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) showMCPTopic(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("topicId")
	settings, err := a.Store.MCPSettings(r.Context(), id)
	if err != nil {
		a.mcpSettingsFailure(w, err)
		return
	}
	overrides, err := a.Store.MCPTopicOverrides(r.Context(), id)
	if err != nil {
		a.mcpSettingsFailure(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	auth.WriteJSON(w, http.StatusOK, mcpTopicSettings{settings.Enabled, overrides})
}

func (a *API) setMCPTopic(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		Enabled *bool `json:"enabled"`
	}
	if !readMCP(w, r, &asked) {
		return
	}
	// Caller validation: omission must not silently disable an integration.
	if asked.Enabled == nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "MCP enabled must be a boolean"})
		return
	}
	if err := a.Store.SetTopicMCPEnabled(r.Context(), r.PathValue("topicId"), *asked.Enabled); err != nil {
		a.mcpSettingsFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) setMCPTopicTool(w http.ResponseWriter, r *http.Request) {
	tool, ok := a.mcpSettingTool(w, r)
	if !ok {
		return
	}
	level, ok := mcpSettingLevel(w, r)
	if !ok {
		return
	}
	level, err := a.mcpTopicLevelOverride(r.Context(), tool.Name, level)
	if err != nil {
		a.mcpSettingsFailure(w, err)
		return
	}
	if err := a.Store.SetMCPTopicOverride(r.Context(), r.PathValue("topicId"), tool.Name, level); err != nil {
		a.mcpSettingsFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) clearMCPTopicTool(w http.ResponseWriter, r *http.Request) {
	tool, ok := a.mcpSettingTool(w, r)
	if !ok {
		return
	}
	if err := a.Store.SetMCPTopicOverride(r.Context(), r.PathValue("topicId"), tool.Name, ""); err != nil {
		a.mcpSettingsFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
