package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/mcp"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

type mcpTestResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	IsError bool `json:"isError"`
}

func TestMCPListsRetainedProjectsAcrossProviders(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("machine", http.NotFoundHandler())
	h.sandboxedTopicOn(node.record.ID, "top_mcp", "MCP caller")
	if err := h.store.SetTopicMCPEnabled(t.Context(), "top_mcp", true); err != nil {
		t.Fatal(err)
	}
	githubID := h.projectID(t, "team/app")
	gitlab, err := h.store.ResolveProject(t.Context(), projectidentity.Descriptor{
		Provider: projectidentity.GitLab, Instance: "https://gitlab.example/deploy", Namespace: "team/app",
	})
	if err != nil {
		t.Fatal(err)
	}
	if githubID == gitlab.ProjectID {
		t.Fatal("provider-specific projects share an ID")
	}
	// Both retained identities must remain visible without connected provider accounts.
	server := h.reports(node.record.ID)
	var result mcpTestResult
	nodeCall(t, server.URL, http.MethodPost, "/mcp/calls", map[string]any{
		"topicId": "top_mcp", "name": "list_projects", "arguments": map[string]any{},
	}, http.StatusOK, &result)
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("list_projects result = %+v", result)
	}
	var response struct {
		Projects []api.APIProject `json:"projects"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].Text), &response); err != nil {
		t.Fatal(err)
	}
	found := map[int64]projectidentity.Descriptor{}
	for _, project := range response.Projects {
		found[project.ProjectID] = project.Descriptor
	}
	if found[githubID].Provider != projectidentity.GitHub || found[githubID].Namespace != "team/app" || found[gitlab.ProjectID] != gitlab.Descriptor {
		t.Fatalf("listed project identities = %+v", found)
	}
}

func TestMCPCallerAuthenticationAndRevocation(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("machine", http.NotFoundHandler())
	h.sandboxedTopicOn(node.record.ID, "top_mcp", "MCP topic")
	h.topicOn(node.record.ID, "top_unrecorded", "Topic without a lifecycle record")
	server := h.reports(node.record.ID)
	var list struct {
		Tools []mcp.Tool `json:"tools"`
	}
	nodeCall(t, server.URL, http.MethodGet, "/mcp/tools?topicId=top_mcp", nil, http.StatusForbidden, nil)
	if err := h.store.SetTopicMCPEnabled(t.Context(), "top_mcp", true); err != nil {
		t.Fatal(err)
	}
	nodeCall(t, server.URL, http.MethodGet, "/mcp/tools?topicId=top_mcp", nil, http.StatusOK, &list)
	if len(list.Tools) == 0 {
		t.Fatal("enabled topic has no tools")
	}
	for _, tool := range list.Tools {
		if tool.Name == "delete_topic" {
			t.Fatal("blocked delete_topic was listed")
		}
	}
	nodeCall(t, server.URL, http.MethodGet, "/mcp/tools?topicId=top_unrecorded", nil, http.StatusForbidden, nil)
	nodeCall(t, server.URL, http.MethodGet, "/mcp/tools?topicId=missing", nil, http.StatusForbidden, nil)
	other := h.online("other machine", http.NotFoundHandler())
	otherServer := h.reports(other.record.ID)
	nodeCall(t, otherServer.URL, http.MethodGet, "/mcp/tools?topicId=top_mcp", nil, http.StatusForbidden, nil)
	offTunnel := httptest.NewServer(h.api.Reports())
	t.Cleanup(offTunnel.Close)
	nodeCall(t, offTunnel.URL, http.MethodGet, "/mcp/tools?topicId=top_mcp", nil, http.StatusForbidden, nil)
	if err := h.store.SetTopicMCPEnabled(t.Context(), "top_mcp", false); err != nil {
		t.Fatal(err)
	}
	nodeCall(t, server.URL, http.MethodPost, "/mcp/calls", map[string]any{
		"topicId": "top_mcp", "name": "get_hub", "arguments": map[string]any{},
	}, http.StatusForbidden, nil)
}

func TestMCPDispatchUsesRealHandlersAndCurrentPermissions(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.online("machine", http.NotFoundHandler())
	h.sandboxedTopicOn(node.record.ID, "top_mcp", "Before")
	if err := h.store.SetTopicMCPEnabled(t.Context(), "top_mcp", true); err != nil {
		t.Fatal(err)
	}
	server := h.reports(node.record.ID)
	call := func(name string, args map[string]any) mcpTestResult {
		t.Helper()
		var result mcpTestResult
		nodeCall(t, server.URL, http.MethodPost, "/mcp/calls", map[string]any{
			"topicId": "top_mcp", "name": name, "arguments": args,
		}, http.StatusOK, &result)
		if len(result.Content) != 1 || result.Content[0].Type != "text" {
			t.Fatalf("tool result = %+v", result)
		}
		return result
	}
	result := call("get_hub", map[string]any{})
	if result.IsError || !json.Valid([]byte(result.Content[0].Text)) {
		t.Fatalf("get_hub result = %+v", result)
	}
	result = call("rename_topic", map[string]any{"name": "After"})
	if result.IsError {
		t.Fatalf("rename_topic result = %+v", result)
	}
	topic, found, err := h.store.FindTopic(t.Context(), "top_mcp")
	if err != nil || !found || topic.Name != "After" {
		t.Fatalf("topic after rename = %+v, found %v, error %v", topic, found, err)
	}
	if err := h.store.SetMCPHubOverride(t.Context(), "rename_topic", "blocked"); err != nil {
		t.Fatal(err)
	}
	result = call("rename_topic", map[string]any{"name": "Blocked"})
	if !result.IsError || !strings.Contains(result.Content[0].Text, "blocked") {
		t.Fatalf("blocked result = %+v", result)
	}
	if err := h.store.SetMCPTopicOverride(t.Context(), "top_mcp", "rename_topic", "allow"); err != nil {
		t.Fatal(err)
	}
	if result := call("rename_topic", map[string]any{"name": "Override"}); result.IsError {
		t.Fatalf("topic override result = %+v", result)
	}
	result = call("delete_topic", map[string]any{})
	if !result.IsError || !strings.Contains(result.Content[0].Text, "blocked") {
		t.Fatalf("delete_topic result = %+v", result)
	}
	result = call("not_a_tool", map[string]any{})
	if !result.IsError || !strings.Contains(result.Content[0].Text, "unknown MCP tool") {
		t.Fatalf("unknown tool result = %+v", result)
	}
}

func TestMCPMutationWakesPendingFleetChecks(t *testing.T) {
	t.Parallel()
	f := newFleetAgentFixture(t)
	if err := f.h.store.SetTopicMCPEnabled(t.Context(), f.open.TopicID, true); err != nil {
		t.Fatal(err)
	}
	if err := f.h.store.SetMCPTopicOverride(t.Context(), f.open.TopicID, "set_topic_fleet", "allow"); err != nil {
		t.Fatal(err)
	}
	socket := f.socket(t)
	answer := f.sign(t, socket)
	f.wait(t)
	if pending := f.requests(); len(pending) != 1 {
		t.Fatalf("pending Fleet requests = %+v, want one", pending)
	}
	inventory, err := f.h.store.FleetInventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var result mcpTestResult
	nodeCall(t, f.server.URL, http.MethodPost, "/mcp/calls", map[string]any{
		"topicId": f.open.TopicID, "name": "set_topic_fleet", "arguments": map[string]any{
			"machineId": f.machine.ID, "revision": inventory.Revision, "policy": "deny",
		},
	}, http.StatusOK, &result)
	if result.IsError {
		t.Fatalf("Fleet mutation = %+v", result)
	}
	f.answer(t, answer, http.StatusForbidden)
}
