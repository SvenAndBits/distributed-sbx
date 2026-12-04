package api_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestNewTopicMCPSettingsAreCommittedWithTheTopic(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/api", 71)
	machine := &inventoryNode{}
	node := h.online("MCP node", machine)
	if err := h.store.SetMCPHubOverride(t.Context(), "list_nodes", "approval"); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetMCPHubOverride(t.Context(), "delete_topic", "approval"); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{
		"requestId": "req_initial_mcp", "nodeId": node.record.ID, "projectId": h.projectID(t, "acme/api"),
		"dir": "/srv/projects/api", "mcp": true,
		"mcpOverrides": map[string]string{"list_nodes": "approval", "delete_topic": "blocked"},
	}
	accepted := h.createTopic(body)
	settings, err := h.store.MCPSettings(t.Context(), accepted.Topic.ID)
	if err != nil || !settings.Enabled {
		t.Fatalf("committed enablement = %+v, %v", settings, err)
	}
	overrides, err := h.store.MCPTopicOverrides(t.Context(), accepted.Topic.ID)
	if err != nil || !reflect.DeepEqual(overrides, map[string]string{"delete_topic": "blocked"}) {
		t.Fatalf("normalized initial overrides = %v, %v", overrides, err)
	}
	h.awaitLifecycleCommand(accepted.Topic.ID, accepted.Lifecycle.Operation.ID, machine.caught)
	if err := h.store.SetTopicMCPEnabled(t.Context(), accepted.Topic.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetMCPHubOverride(t.Context(), "list_nodes", "blocked"); err != nil {
		t.Fatal(err)
	}
	var recovered protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", body, http.StatusAccepted, &recovered)
	if recovered.Topic.ID != accepted.Topic.ID {
		t.Fatalf("retry created %s, want %s", recovered.Topic.ID, accepted.Topic.ID)
	}
	body["mcp"] = false
	h.call(http.MethodPost, "/api/topics", body, http.StatusConflict, nil)
	body["mcp"] = true
	body["mcpOverrides"] = map[string]string{"delete_topic": "blocked"}
	h.call(http.MethodPost, "/api/topics", body, http.StatusConflict, nil)
}

func TestNewTopicMCPRejectsInvalidSettingsBeforeSideEffects(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("MCP node", nothing())
	// Invalid requests must fail before querying this unavailable registry.
	h.api.RegistryOrigins = sandboxImageOrigins("http://127.0.0.1:1")
	for _, settings := range []struct {
		enabled   bool
		overrides map[string]string
	}{
		{true, map[string]string{"missing_tool": "allow"}},
		{false, map[string]string{"list_nodes": "invalid"}},
		{true, map[string]string{"list_nodes": ""}},
	} {
		h.call(http.MethodPost, "/api/topics", map[string]any{
			"requestId": "req_invalid_mcp", "nodeId": node.record.ID, "projectId": h.projectID(t, "acme/api"), "dir": "/srv/api",
			"mcp": settings.enabled, "mcpOverrides": settings.overrides,
		}, http.StatusBadRequest, nil)
	}
	if topics := h.overview().Topics; len(topics) != 0 {
		t.Fatalf("invalid MCP requests created topics: %+v", topics)
	}
}

func TestNewTopicMCPDefaultsOffAndRetainsDisabledPreferences(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("MCP node", nothing())
	for _, configured := range []bool{false, true} {
		body := map[string]any{
			"nodeId": node.record.ID, "projectId": h.projectID(t, "acme/api"), "dir": "/srv/api",
		}
		if configured {
			body["mcpOverrides"] = map[string]string{"list_nodes": "allow", "delete_topic": "approval"}
		}
		accepted := h.createTopic(body)
		settings, err := h.store.MCPSettings(t.Context(), accepted.Topic.ID)
		if err != nil || settings.Enabled {
			t.Fatalf("default enablement = %+v, %v", settings, err)
		}
		overrides, err := h.store.MCPTopicOverrides(t.Context(), accepted.Topic.ID)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{}
		if configured {
			want["delete_topic"] = "approval"
		}
		if !reflect.DeepEqual(overrides, want) {
			t.Fatalf("disabled overrides = %v, want %v", overrides, want)
		}
	}
}
