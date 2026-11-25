package api_test

import (
	"net/http"
	"testing"
)

// Every topic is sandboxed: the hub serves no host preparation retry and the
// MCP catalog offers no tool for it.
func TestHostPreparationRouteAndToolAreAbsent(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("a node", nothing())
	h.sandboxedTopicOn(node.record.ID, "top_vm", "sandboxed work")
	h.call(http.MethodPost, "/api/topics/top_vm/prepare", map[string]any{"expectedRevision": 1}, http.StatusNotFound, nil)
	var catalog operatorMCPCatalog
	h.call(http.MethodGet, "/api/mcp/catalog", nil, http.StatusOK, &catalog)
	if len(catalog.Tools) == 0 {
		t.Fatal("MCP catalog is empty")
	}
	for _, tool := range catalog.Tools {
		if tool.Name == "prepare_host_topic" {
			t.Errorf("MCP catalog still offers %s", tool.Name)
		}
	}
}

// A request for host placement is refused rather than quietly sandboxed.
func TestCreatingATopicWithHostPlacementIsRefused(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("a node", nothing())
	for _, field := range []map[string]any{{"sandboxed": false}, {"placement": "host"}} {
		request := map[string]any{"requestId": "host-placement", "nodeId": node.record.ID, "name": "host topic"}
		for key, value := range field {
			request[key] = value
		}
		h.call(http.MethodPost, "/api/topics", request, http.StatusBadRequest, nil)
	}
}
