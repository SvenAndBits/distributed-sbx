//go:build sandboxvm

package smoke

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	sshproof "github.com/SvenAndBits/distributed-sbx/v2/e2e/ssh"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Exercise Fill directly on the smoke's existing guest rather than booting
// another VM for one assertion. With no source it must reinstall the tools and
// run setup in the guest home, never enter the clone phase.
func stepAdhocFill(t *testing.T, s *smoke) {
	s.must(t, "rm /usr/local/bin/distributed-fleet")
	var progress recorder
	cfg := &sandbox.Config{Setup: []string{`test "$PWD" = "$HOME"`}}
	if err := vm.Fill(s.ctx, s.sandbox(t), cfg, vm.Source{}, nil, false, false, progress.report); err != nil {
		t.Fatal("Fill without a repository:", err)
	}
	for _, phase := range progress.phases() {
		if phase == vm.PhaseCloning {
			t.Fatal("Fill without a repository ran the clone phase")
		}
	}
	for _, command := range []string{"distributed-fleet"} {
		if got := strings.TrimSpace(s.must(t, "readlink /usr/local/bin/"+command)); got != vm.LayerMount+"/bin/"+command {
			t.Fatalf("%s link = %q", command, got)
		}
	}
	s.must(t, "test -x "+vm.LayerMCP)
}

// The lifecycle fixture has already proved the guest's home and
// helper tools. Restart must apply the hub-wide config while
// preserving the guest disk, which a topic terminal opened through the hub
// observes; deletion must finish through the ordinary drain.
func proveAdhocRestartAndDelete(t *testing.T, ctx context.Context, hub *sshproof.Hub, n *node.Node, manager *snapshotManager, source *snapshotSource, topic string) {
	t.Helper()
	config, err := hub.Store.AdhocSandboxConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !config.Present || !strings.Contains(config.YAML, "ADHOC_CONFIG_REVISION: first") {
		t.Fatalf("initial ad-hoc config = %+v", config)
	}
	config.YAML = strings.Replace(config.YAML, "ADHOC_CONFIG_REVISION: first", "ADHOC_CONFIG_REVISION: second", 1)
	// The API accepts only editable fields, not the read response's present flag.
	body, err := json.Marshal(struct {
		YAML       string `json:"yaml"`
		Generation int64  `json:"generation"`
	}{config.YAML, config.Generation})
	if err != nil {
		t.Fatal(err)
	}
	hub.Request(t, ctx, http.MethodPut, "/api/adhoc-sandbox-config", body, http.StatusOK)
	state, found, err := hub.Store.Lifecycle(ctx, topic)
	if err != nil || !found || state.Op == nil {
		t.Fatalf("lifecycle before Restart = %+v, %v, %v", state, found, err)
	}
	body, err = json.Marshal(api.ResetTopicRequest{Mode: "soft", ExpectedRevision: state.Revision})
	if err != nil {
		t.Fatal(err)
	}
	hub.Request(t, ctx, http.MethodPost, "/api/topics/"+topic+"/reset", body, http.StatusNoContent)
	restarting, found, err := hub.Store.Lifecycle(ctx, topic)
	if err != nil || !found || restarting.Op == nil || restarting.Op.ID == state.Op.ID {
		t.Fatalf("Restart did not create a new operation: %+v, %v, %v", restarting, found, err)
	}
	for {
		select {
		case report := <-hub.Progress:
			if report.TopicID != topic || report.OperationID != restarting.Op.ID {
				continue
			}
			if report.Status != protocol.OperationSucceeded {
				t.Fatalf("ad-hoc Restart failed: %+v", report)
			}
		case <-ctx.Done():
			t.Fatal("ad-hoc Restart did not finish:", ctx.Err())
		}
		break
	}
	// After Restart the operator opens a terminal on the topic through the hub,
	// and sees the restarted config and the retained disk.
	if err := hub.Store.SetShellList(ctx, shOnly()); err != nil {
		t.Fatal(err)
	}
	var opened protocol.TerminalCreationResult
	if err := json.Unmarshal(hub.Request(t, ctx, http.MethodPost, "/api/topics/"+topic+"/terminals", nil, http.StatusCreated), &opened); err != nil {
		t.Fatal(err)
	}
	if opened.ID == "" || opened.TopicID != topic {
		t.Fatalf("hub terminal result = %+v", opened)
	}
	var listed []protocol.Terminal
	if err := json.Unmarshal(hub.Request(t, ctx, http.MethodGet, "/api/topics/"+topic+"/terminals", nil, http.StatusOK), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ID != opened.ID {
		t.Fatalf("hub terminals = %+v, want the one opened", listed)
	}
	process, err := n.LiveTerminal(opened.ID)
	if err != nil {
		t.Fatal(err)
	}
	writeSnapshotCommand(t, process, `test "$ADHOC_CONFIG_REVISION" = second && test "$(cat "$HOME/adhoc-retained")" = retained && curl --fail --silent --show-error -X POST --data "pid=$$" '`+source.guestURL+`/proof/restarted-config'`)
	awaitSnapshotProof(t, ctx, source, "restarted-config", process)
	hub.Request(t, ctx, http.MethodDelete, "/api/topics/"+topic+"/terminals/"+opened.ID+"?force=true", nil, http.StatusNoContent)
	select {
	case <-process.Exited():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	hub.Request(t, ctx, http.MethodDelete, "/api/topics/"+topic, nil, http.StatusNoContent)
	if _, found, err := hub.Store.FindTopic(ctx, topic); err != nil || found {
		t.Fatalf("deleted ad-hoc topic remains: found=%v, err=%v", found, err)
	}
	tick := time.NewTicker(snapshotPollInterval)
	defer tick.Stop()
	for {
		inventory, err := manager.Inventory(ctx)
		if err != nil {
			t.Fatal(err)
		}
		pending, err := hub.Store.UnfinishedForgets(ctx)
		if err != nil {
			t.Fatal(err)
		}
		remaining := false
		for _, resource := range inventory {
			remaining = remaining || resource.Topic == topic
		}
		for _, forget := range pending {
			remaining = remaining || forget.TopicID == topic
		}
		if !remaining {
			break
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("ad-hoc topic cleanup did not finish:", ctx.Err())
		}
	}
	t.Logf("ad-hoc sandbox %s: home cwd, distributed-sbx tools, Restart config and disk retention, and deletion verified", topic)
}
