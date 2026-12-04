package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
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

// TestTopicDenialsLeaveClaudeDesktopHostsToTheSwitch: the node opens these
// hosts for the switch, outside the composed allowlist, so a denial of one is
// classified by the switch and offered no project-wide allow rule.
func TestTopicDenialsLeaveClaudeDesktopHostsToTheSwitch(t *testing.T) {
	t.Parallel()

	appliedAt := time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)
	h := newHub(t, "")
	node := h.online("a machine", networkPolicyNode{}).record.ID
	h.sandboxedTopicOn(node, "top_vm", "sandboxed work")
	config, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network: {}\n"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTopicDenials(t.Context(), "top_vm", []protocol.DeniedHost{
		{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "api.anthropic.com", Port: "443", Count: 1, LastSeen: appliedAt},
		{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "new.example.com", Port: "443", Count: 1, LastSeen: appliedAt},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTopicNetworkApplied(t.Context(), "top_vm", protocol.TopicNetworkApplied{
		EnvironmentGeneration: 1, FleetAllow: []string{},
		TopicID: "top_vm", Generation: config.Generation, AppliedAt: appliedAt, Allow: []string{},
	}); err != nil {
		t.Fatal(err)
	}
	read := func() map[string]api.TopicDenialView {
		t.Helper()
		var answer api.TopicDenialsResponse
		h.call(http.MethodGet, "/api/topics/top_vm/denials", nil, http.StatusOK, &answer)
		if !answer.PolicyAvailable {
			t.Fatalf("policy unavailable: %+v", answer)
		}
		byPeer := map[string]api.TopicDenialView{}
		for _, denial := range answer.Denials {
			byPeer[denial.Peer] = denial
		}
		return byPeer
	}

	h.call(http.MethodPut, "/api/topics/top_vm/claude-desktop", map[string]any{"enabled": false}, http.StatusNoContent, nil)
	off := read()
	if got := off["api.anthropic.com"]; got.State != "claude-desktop-off" || got.Allow != "" || got.BatchAllow != "" {
		t.Fatalf("switch host with the switch off = %+v, want claude-desktop-off without an allow rule", got)
	}
	// Precondition: an ordinary denial is still offered its rule.
	if got := off["new.example.com"]; got.State != "denied" || got.Allow == "" {
		t.Fatalf("ordinary denial = %+v, want an actionable denial", got)
	}

	// Turned on, the hosts open at the next boot; this topic never booted
	// with the switch on.
	h.call(http.MethodPut, "/api/topics/top_vm/claude-desktop", map[string]any{"enabled": true}, http.StatusNoContent, nil)
	if got := read()["api.anthropic.com"]; got.State != "pending-restart" || got.Allow != "" {
		t.Fatalf("switch host with the switch on before a boot = %+v, want pending-restart", got)
	}
}

// TestProjectDenialsOfferNoRuleForClaudeDesktopHosts: a project rule would
// open a switch host on every topic, including those whose switch is off.
func TestProjectDenialsOfferNoRuleForClaudeDesktopHosts(t *testing.T) {
	t.Parallel()

	h := newHub(t, "")
	node := h.online("a machine", networkPolicyNode{}).record.ID
	h.sandboxedTopicOn(node, "top_vm", "sandboxed work")
	if err := h.store.RecordTopicDenials(t.Context(), "top_vm", []protocol.DeniedHost{
		{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "downloads.claude.ai", Port: "443", Count: 1, LastSeen: time.Now()},
	}, nil); err != nil {
		t.Fatal(err)
	}
	var answer api.ProjectDenialsResponse
	h.call(http.MethodGet, h.projectPath("/api/project-denials/", "acme/payments-api"), nil, http.StatusOK, &answer)
	if len(answer.Destinations) != 1 {
		t.Fatalf("destinations = %+v, want one", answer.Destinations)
	}
	if got := answer.Destinations[0]; got.Allow != "" || got.BatchAllow != "" || got.Reason != "Opened per topic by the Claude Desktop switch." {
		t.Fatalf("switch host = %+v, want no allow rule and the switch named", got)
	}
}
