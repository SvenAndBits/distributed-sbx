package api_test

import (
	"net/http"
	"testing"
)

// The hub serves no usage meter or provider connection routes, and the MCP
// catalog offers no tools for them.
func TestUsageMetersAndProviderConnectionsAreAbsent(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/usage"},
		{http.MethodGet, "/api/go-connections"},
		{http.MethodPost, "/api/go-connections"},
		{http.MethodGet, "/api/meta-connections"},
		{http.MethodPost, "/api/meta-connections/discover"},
	} {
		h.call(route.method, route.path, nil, http.StatusNotFound, nil)
	}
	var catalog operatorMCPCatalog
	h.call(http.MethodGet, "/api/mcp/catalog", nil, http.StatusOK, &catalog)
	removed := map[string]bool{
		"get_usage": true, "list_go_connections": true, "list_meta_connections": true,
		"discover_meta_session": true, "add_meta_connection": true, "replace_meta_connection": true,
		"rename_meta_connection": true, "remove_meta_connection": true, "check_meta_connection": true,
		"list_meta_teams": true, "select_meta_team": true, "add_go_connection": true,
		"replace_go_connection": true, "rename_go_connection": true, "remove_go_connection": true,
		"check_go_connection": true,
	}
	for _, tool := range catalog.Tools {
		if removed[tool.Name] {
			t.Errorf("MCP catalog still offers %s", tool.Name)
		}
	}
}
