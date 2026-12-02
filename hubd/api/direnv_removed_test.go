package api_test

import (
	"net/http"
	"testing"
)

// A topic has no direnv setting: a create naming one is refused as an unknown
// field rather than read with the setting silently dropped, and the MCP
// create_topic schema does not offer it.
func TestTopicCreationRefusesADirenvField(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("a node", &machine{})
	const requestID = "req_with_direnv"
	var refusal map[string]string
	h.call(http.MethodPost, "/api/topics", map[string]any{
		"nodeId": node.record.ID, "requestId": requestID,
		"imageTag": "3.0.0", "direnv": true,
	}, http.StatusBadRequest, &refusal)
	if refusal["error"] != `unknown field "direnv"` {
		t.Fatalf("direnv refusal = %v", refusal)
	}
	if _, found, err := h.store.TopicByCreateRequest(t.Context(), requestID); err != nil || found {
		t.Fatalf("refused create recorded a topic = %v, %v", found, err)
	}

	var catalog operatorMCPCatalog
	h.call(http.MethodGet, "/api/mcp/catalog", nil, http.StatusOK, &catalog)
	offered := false
	for _, tool := range catalog.Tools {
		if tool.Name != "create_topic" {
			continue
		}
		offered = true
		if _, found := tool.InputSchema["properties"].(map[string]any)["direnv"]; found {
			t.Error("create_topic still takes a direnv setting")
		}
	}
	if !offered {
		t.Fatal("the MCP catalog offers no create_topic to check")
	}
}
