package api_test

import (
	"net/http"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The node writes the hub MCP server into the guest-wide harness configuration
// from the lifecycle command, so prepare and restart carry the topic's current
// MCP setting.
func TestLifecycleCommandsCarryTheTopicMCPSetting(t *testing.T) {
	h := newHub(t, "")
	catcher := &commandCatcher{}
	node := h.online("sandbox", catcher)
	var accepted api.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", map[string]any{"requestId": "req_mcp", "nodeId": node.record.ID, "mcp": true}, http.StatusAccepted, &accepted)
	h.awaitLifecycleCommand(accepted.Topic.ID, accepted.Lifecycle.Operation.ID, catcher.caught)
	prepare := catcher.caught()[0]
	if prepare.Kind != protocol.OperationPrepare || !prepare.MCP {
		t.Fatalf("prepare command kind %q mcp %t, want prepare with MCP", prepare.Kind, prepare.MCP)
	}

	ready, err := h.store.ApplyLifecycleProgress(t.Context(), accepted.Topic.ID, lifecycle.Progress{OperationID: prepare.OperationID, Generation: prepare.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Profile: &lifecycle.Profile{}}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodPut, "/api/topics/"+accepted.Topic.ID+"/mcp", map[string]any{"enabled": false}, http.StatusNoContent, nil)
	h.call(http.MethodPost, "/api/topics/"+accepted.Topic.ID+"/reset", map[string]any{"mode": "soft", "expectedRevision": ready.Revision}, http.StatusNoContent, nil)
	state, _, err := h.store.Lifecycle(t.Context(), accepted.Topic.ID)
	if err != nil || state.Op == nil {
		t.Fatalf("restart operation = %+v, %v", state.Op, err)
	}
	h.awaitLifecycleCommand(accepted.Topic.ID, state.Op.ID, catcher.caught)
	commands := catcher.caught()
	restart := commands[len(commands)-1]
	if restart.Kind != protocol.OperationRestart || restart.MCP {
		t.Fatalf("restart command kind %q mcp %t, want restart without MCP", restart.Kind, restart.MCP)
	}
}
