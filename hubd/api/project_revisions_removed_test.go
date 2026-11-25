package api_test

import (
	"net/http"
	"testing"
)

// The hub serves no project revision listing or resolution route, and the MCP
// catalog offers neither tool.
func TestProjectRevisionRoutesAndToolsAreAbsent(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	path := h.projectPath("/api/project-revisions/", "owner/repo")
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, path + "?kind=branch"},
		{http.MethodPost, path + "/resolve"},
	} {
		h.call(route.method, route.path, nil, http.StatusNotFound, nil)
	}
	var catalog operatorMCPCatalog
	h.call(http.MethodGet, "/api/mcp/catalog", nil, http.StatusOK, &catalog)
	if len(catalog.Tools) == 0 {
		t.Fatal("MCP catalog is empty")
	}
	for _, tool := range catalog.Tools {
		if tool.Name == "list_project_revisions" || tool.Name == "resolve_project_revision" {
			t.Errorf("MCP catalog still offers %s", tool.Name)
		}
	}
}
