package api_test

import (
	"net/http"
	"testing"
)

// The hub serves no harness setup or per-harness launch settings routes, and
// the MCP catalog offers no tools for them.
func TestHarnessSetupAndLaunchSettingsAreAbsent(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	// A node that serves no harness-setup route either: the generic node
	// proxy forwards these paths and gets nothing.
	node := h.online("laptop", http.NotFoundHandler()).record
	for _, route := range []struct{ method, path string }{
		{http.MethodPatch, "/api/settings/harnesses/claude-code"},
		{http.MethodPut, "/api/settings/harness-setup/files/claude-md"},
		{http.MethodPut, "/api/settings/harness-setup/github-token"},
		{http.MethodDelete, "/api/settings/harness-setup/github-token"},
		{http.MethodPost, "/api/settings/harness-setup/npm-tokens"},
		{http.MethodPut, "/api/settings/harness-setup/npm-tokens/1"},
		{http.MethodDelete, "/api/settings/harness-setup/npm-tokens/1"},
		{http.MethodPut, "/api/settings/harness-setup/hosts"},
		{http.MethodPost, "/api/nodes/" + node.ID + "/harness-setup-plans"},
		{http.MethodPost, "/api/nodes/" + node.ID + "/harness-setup-runs"},
		{http.MethodGet, "/api/nodes/" + node.ID + "/harness-setup-runs/run"},
	} {
		h.call(route.method, route.path, nil, http.StatusNotFound, nil)
	}
	var catalog operatorMCPCatalog
	h.call(http.MethodGet, "/api/mcp/catalog", nil, http.StatusOK, &catalog)
	removed := map[string]bool{
		"set_harness_settings": true, "set_harness_setup_file": true, "set_harness_setup_github_token": true,
		"clear_harness_setup_github_token": true, "add_npm_token": true, "replace_npm_token": true,
		"remove_npm_token": true, "set_harness_setup_hosts": true, "plan_harness_setup": true,
	}
	for _, tool := range catalog.Tools {
		if removed[tool.Name] {
			t.Errorf("MCP catalog still offers %s", tool.Name)
		}
	}
}
