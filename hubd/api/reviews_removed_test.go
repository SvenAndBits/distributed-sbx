package api_test

import (
	"net/http"
	"testing"
)

// The hub serves no PR review or forge polling routes, and the MCP catalog
// offers no tools for them.
func TestForgeReviewsAreAbsent(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	for _, path := range []string{"/api/pulls", "/api/pull-reviews/1/7", "/api/pull-reviews/1/7/file"} {
		h.call(http.MethodGet, path, nil, http.StatusNotFound, nil)
	}
	var catalog operatorMCPCatalog
	h.call(http.MethodGet, "/api/mcp/catalog", nil, http.StatusOK, &catalog)
	for _, tool := range catalog.Tools {
		if tool.Name == "get_pulls" {
			t.Errorf("MCP catalog still offers %s", tool.Name)
		}
	}
}
