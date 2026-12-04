package api_test

import (
	"net/http"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/mcp"
)

type operatorMCPCatalog struct {
	Tools []struct {
		mcp.Tool
		Level string `json:"level"`
	} `json:"tools"`
	Overrides map[string]string `json:"overrides"`
}

type operatorMCPTopic struct {
	Enabled   bool              `json:"enabled"`
	Overrides map[string]string `json:"overrides"`
}

func TestMCPOperatorSettingsStoreOnlyDifferences(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.enroll("MCP settings")
	h.sandboxedTopicOn(node.ID, "tpc_mcp", "MCP")
	var catalog operatorMCPCatalog
	h.call(http.MethodGet, "/api/mcp/catalog", nil, http.StatusOK, &catalog)
	if len(catalog.Tools) == 0 || len(catalog.Overrides) != 0 {
		t.Fatalf("initial catalog = %+v", catalog)
	}
	tool := catalog.Tools[0]
	if tool.Level != tool.DefaultLevel {
		t.Fatalf("initial level = %s, default = %s", tool.Level, tool.DefaultLevel)
	}
	changed := "approval"
	if changed == tool.DefaultLevel {
		changed = "blocked"
	}
	toolPath := "/api/mcp/tools/" + tool.Name
	topicPath := "/api/topics/tpc_mcp/mcp"
	topicToolPath := topicPath + "/tools/" + tool.Name
	h.call(http.MethodPut, toolPath, map[string]string{"level": changed}, http.StatusNoContent, nil)
	h.call(http.MethodGet, "/api/mcp/catalog", nil, http.StatusOK, &catalog)
	if catalog.Overrides[tool.Name] != changed {
		t.Fatalf("hub overrides = %v", catalog.Overrides)
	}
	for _, row := range catalog.Tools {
		if row.Name == tool.Name && (row.Level != changed || row.DefaultLevel != tool.DefaultLevel) {
			t.Fatalf("changed catalog row = %+v", row)
		}
	}
	// The topic's baseline is the hub override, not the built-in default.
	h.call(http.MethodPut, topicToolPath, map[string]string{"level": changed}, http.StatusNoContent, nil)
	var topic operatorMCPTopic
	h.call(http.MethodGet, topicPath, nil, http.StatusOK, &topic)
	if topic.Enabled || len(topic.Overrides) != 0 {
		t.Fatalf("inherited settings = %+v", topic)
	}
	h.call(http.MethodPut, topicToolPath, map[string]string{"level": tool.DefaultLevel}, http.StatusNoContent, nil)
	h.call(http.MethodPut, topicPath, map[string]bool{"enabled": true}, http.StatusNoContent, nil)
	h.call(http.MethodGet, topicPath, nil, http.StatusOK, &topic)
	if !topic.Enabled || topic.Overrides[tool.Name] != tool.DefaultLevel {
		t.Fatalf("enabled settings = %+v", topic)
	}
	h.call(http.MethodPut, topicPath, map[string]bool{"enabled": false}, http.StatusNoContent, nil)
	h.call(http.MethodGet, topicPath, nil, http.StatusOK, &topic)
	if topic.Enabled || topic.Overrides[tool.Name] != tool.DefaultLevel {
		t.Fatalf("disable lost overrides = %+v", topic)
	}
	h.call(http.MethodDelete, topicToolPath, nil, http.StatusNoContent, nil)
	h.call(http.MethodDelete, toolPath, nil, http.StatusNoContent, nil)
	topic = operatorMCPTopic{}
	h.call(http.MethodGet, topicPath, nil, http.StatusOK, &topic)
	if len(topic.Overrides) != 0 {
		t.Fatalf("topic reset = %+v", topic)
	}
	catalog = operatorMCPCatalog{}
	h.call(http.MethodGet, "/api/mcp/catalog", nil, http.StatusOK, &catalog)
	if len(catalog.Overrides) != 0 {
		t.Fatalf("hub reset = %+v", catalog)
	}
	h.call(http.MethodPut, toolPath, map[string]string{"level": tool.DefaultLevel}, http.StatusNoContent, nil)
	overrides, err := h.store.MCPHubOverrides(t.Context())
	if err != nil || len(overrides) != 0 {
		t.Fatalf("default value stored as override: %v, %v", overrides, err)
	}
}

func TestMCPOperatorSettingsRejectInvalidRequests(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.enroll("MCP validation")
	h.sandboxedTopicOn(node.ID, "tpc_mcp", "MCP")
	var catalog operatorMCPCatalog
	h.call(http.MethodGet, "/api/mcp/catalog", nil, http.StatusOK, &catalog)
	if len(catalog.Tools) == 0 {
		t.Fatal("empty catalog")
	}
	tool := catalog.Tools[0].Name
	for _, tc := range []struct {
		method, path string
		body         any
		status       int
	}{
		{http.MethodPut, "/api/mcp/tools/unknown", map[string]string{"level": "allow"}, http.StatusNotFound},
		{http.MethodDelete, "/api/mcp/tools/unknown", nil, http.StatusNotFound},
		{http.MethodPut, "/api/mcp/tools/" + tool, map[string]string{"level": "invalid"}, http.StatusBadRequest},
		{http.MethodPut, "/api/mcp/tools/" + tool, map[string]string{"level": ""}, http.StatusBadRequest},
		{http.MethodPut, "/api/mcp/tools/" + tool, map[string]string{"level": "allow", "extra": "field"}, http.StatusBadRequest},
		{http.MethodGet, "/api/topics/missing/mcp", nil, http.StatusNotFound},
		{http.MethodPut, "/api/topics/missing/mcp", map[string]bool{"enabled": true}, http.StatusNotFound},
		{http.MethodPut, "/api/topics/tpc_mcp/mcp", map[string]string{}, http.StatusBadRequest},
		{http.MethodPut, "/api/topics/tpc_mcp/mcp", map[string]string{"enabled": "yes"}, http.StatusBadRequest},
		{http.MethodPut, "/api/topics/tpc_mcp/mcp/tools/unknown", map[string]string{"level": "allow"}, http.StatusNotFound},
		{http.MethodDelete, "/api/topics/tpc_mcp/mcp/tools/unknown", nil, http.StatusNotFound},
		{http.MethodPut, "/api/topics/missing/mcp/tools/" + tool, map[string]string{"level": "allow"}, http.StatusNotFound},
		{http.MethodPost, "/api/mcp/approvals/missing/decision", map[string]string{"decision": "topic"}, http.StatusBadRequest},
	} {
		h.call(tc.method, tc.path, tc.body, tc.status, nil)
	}
	hub, err := h.store.MCPHubOverrides(t.Context())
	if err != nil || len(hub) != 0 {
		t.Fatalf("invalid hub override persisted: %v, %v", hub, err)
	}
	topic, err := h.store.MCPTopicOverrides(t.Context(), "tpc_mcp")
	if err != nil || len(topic) != 0 {
		t.Fatalf("invalid topic override persisted: %v, %v", topic, err)
	}
}
