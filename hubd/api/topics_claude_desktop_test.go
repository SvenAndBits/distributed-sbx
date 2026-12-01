package api_test

import (
	"net/http"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/protocol"
)

// TestNewTopicClaudeDesktopSwitchDefaultsOnAndReachesItsBoot: a create that
// omits the switch opens the destinations, one that turns it off closes them,
// and the prepare command carries the topic's answer to its node.
func TestNewTopicClaudeDesktopSwitchDefaultsOnAndReachesItsBoot(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/api", 71)
	machine := &inventoryNode{}
	node := h.online("Claude Desktop node", machine)
	for _, tc := range []struct {
		name string
		send any
		want bool
	}{
		{"omitted", nil, true},
		{"on", true, true},
		{"off", false, false},
	} {
		body := map[string]any{
			"requestId": "req_claude_desktop_" + tc.name, "nodeId": node.record.ID,
			"projectId": h.projectID(t, "acme/api"), "dir": "/srv/projects/api",
		}
		if tc.send != nil {
			body["claudeDesktop"] = tc.send
		}
		accepted := h.createTopic(body)
		if on, err := h.store.TopicClaudeDesktop(t.Context(), accepted.Topic.ID); err != nil || on != tc.want {
			t.Fatalf("%s: stored switch = %t, %v; want %t", tc.name, on, err, tc.want)
		}
		var shown struct {
			Enabled bool `json:"enabled"`
		}
		h.call(http.MethodGet, "/api/topics/"+accepted.Topic.ID+"/claude-desktop", nil, http.StatusOK, &shown)
		if shown.Enabled != tc.want {
			t.Fatalf("%s: GET enabled = %t, want %t", tc.name, shown.Enabled, tc.want)
		}
		h.awaitLifecycleCommand(accepted.Topic.ID, accepted.Lifecycle.Operation.ID, machine.caught)
		var command *protocol.LifecycleCommand
		for _, caught := range machine.caught() {
			if caught.OperationID == accepted.Lifecycle.Operation.ID {
				command = &caught
			}
		}
		if command == nil || command.ClaudeDesktop != tc.want {
			t.Fatalf("%s: prepare command = %+v, want claudeDesktop %t", tc.name, command, tc.want)
		}
		// A retry that answers the switch differently is another request.
		body["claudeDesktop"] = !tc.want
		h.call(http.MethodPost, "/api/topics", body, http.StatusConflict, nil)
	}
}

// TestTopicClaudeDesktopChangeIsOwedARestart: the switch saved on a booted
// topic differs from the one its boot applied until the next boot.
func TestTopicClaudeDesktopChangeIsOwedARestart(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	h.useProjectMetadata(t, "acme/api", 71)
	machine := &inventoryNode{}
	node := h.online("Claude Desktop node", machine)
	accepted := h.createTopic(map[string]any{
		"requestId": "req_claude_desktop_restart", "nodeId": node.record.ID,
		"projectId": h.projectID(t, "acme/api"), "dir": "/srv/projects/api",
	})
	topicID := accepted.Topic.ID
	h.awaitLifecycleCommand(topicID, accepted.Lifecycle.Operation.ID, machine.caught)
	h.settle(node.record.ID, topicID, accepted.Lifecycle.Operation.ID, accepted.Lifecycle.Operation.Generation)
	pending := func(want bool) {
		t.Helper()
		var shown struct {
			Enabled        bool `json:"enabled"`
			RestartPending bool `json:"restartPending"`
		}
		h.call(http.MethodGet, "/api/topics/"+topicID+"/claude-desktop", nil, http.StatusOK, &shown)
		if shown.RestartPending != want {
			t.Fatalf("restart pending = %+v; want %t", shown, want)
		}
	}
	pending(false)

	h.call(http.MethodPut, "/api/topics/"+topicID+"/claude-desktop", map[string]any{"enabled": false}, http.StatusNoContent, nil)
	pending(true)
	h.call(http.MethodPut, "/api/topics/"+topicID+"/claude-desktop", map[string]any{"enabled": true}, http.StatusNoContent, nil)
	pending(false)

	h.call(http.MethodPut, "/api/topics/"+topicID+"/claude-desktop", map[string]any{}, http.StatusBadRequest, nil)
	h.call(http.MethodPut, "/api/topics/"+topicID+"/claude-desktop", map[string]any{"enabled": true, "other": 1}, http.StatusBadRequest, nil)
	h.call(http.MethodPut, "/api/topics/tpc_missing/claude-desktop", map[string]any{"enabled": true}, http.StatusNotFound, nil)
	h.call(http.MethodGet, "/api/topics/tpc_missing/claude-desktop", nil, http.StatusNotFound, nil)
}
