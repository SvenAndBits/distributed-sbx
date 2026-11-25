package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

// The hub serves no agent session operator routes, the MCP catalog offers no
// session tools, and the overview carries no session data.
func TestSessionRoutesAndToolsAreAbsent(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("laptop", nothing()).record
	h.topicOn(node.ID, "top_1", "work")
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/api/topics/top_1/sessions"},
		{http.MethodPost, "/api/topics/top_1/sessions/import"},
		{http.MethodPut, "/api/session-views/ses_1"},
		{http.MethodDelete, "/api/session-labels/ses_1"},
		{http.MethodGet, "/api/session-tags"},
		{http.MethodPost, "/api/session-tags"},
		{http.MethodPatch, "/api/session-tags/stg_1"},
		{http.MethodDelete, "/api/session-tags/stg_1"},
		{http.MethodGet, "/api/session-tag-templates"},
		{http.MethodPost, "/api/session-tag-templates"},
		{http.MethodPatch, "/api/session-tag-templates/stt_1"},
		{http.MethodDelete, "/api/session-tag-templates/stt_1"},
		{http.MethodGet, "/api/session-phases"},
		{http.MethodPost, "/api/session-phases"},
		{http.MethodPatch, "/api/session-phases/sph_1"},
		{http.MethodDelete, "/api/session-phases/sph_1"},
		{http.MethodPost, "/api/sessions/ses_1/move"},
		{http.MethodDelete, "/api/sessions/ses_1"},
		{http.MethodPost, "/api/sessions/ses_1/resume"},
		{http.MethodPost, "/api/sessions/ses_1/attach-ticket"},
	} {
		h.call(route.method, route.path, nil, http.StatusNotFound, nil)
	}

	var catalog operatorMCPCatalog
	h.call(http.MethodGet, "/api/mcp/catalog", nil, http.StatusOK, &catalog)
	removed := map[string]bool{
		"create_session": true, "set_session_completed": true, "clear_session_label": true,
		"list_session_tags": true, "add_session_tag": true, "update_session_tag": true, "remove_session_tag": true,
		"list_session_tag_templates": true, "create_session_tag_template": true,
		"update_session_tag_template": true, "delete_session_tag_template": true,
		"list_session_phases": true, "create_session_phase": true, "update_session_phase": true,
		"delete_session_phase": true, "move_session": true, "delete_session": true, "resume_session": true,
	}
	for _, tool := range catalog.Tools {
		if removed[tool.Name] {
			t.Errorf("MCP catalog still offers %s", tool.Name)
		}
		if tool.Name == "create_topic" {
			if _, found := tool.InputSchema["properties"].(map[string]any)["harness"]; found {
				t.Error("create_topic still takes a harness")
			}
		}
	}

	// Read as raw JSON: a decoder into the Go type would drop a key the type
	// no longer declares, and the absence of the key on the wire is the claim.
	response := h.raw(http.MethodGet, "/api/overview", nil)
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("overview = %d, %v", response.StatusCode, err)
	}
	var overview struct {
		Topics []map[string]json.RawMessage `json:"topics"`
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &overview); err != nil {
		t.Fatal(err)
	}
	if _, found := top["unseen"]; found {
		t.Errorf("overview carries unseen: %s", body)
	}
	if len(overview.Topics) != 1 {
		t.Fatalf("overview topics = %s, want the one topic", body)
	}
	for _, key := range []string{"sessions", "attention", "wants", "firstSessionOwed", "harnesses"} {
		if _, found := overview.Topics[0][key]; found {
			t.Errorf("overview topic carries %s: %s", key, body)
		}
	}
}
