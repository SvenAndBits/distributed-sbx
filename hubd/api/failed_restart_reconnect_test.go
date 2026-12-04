package api_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"go.yaml.in/yaml/v4"
)

// failedRestartFixture is a topic whose Prepare succeeded and whose later
// Restart failed with Retained=ready. bootedRestart says whether the
// Restart's guest acknowledged its SSH application, which replaces the
// Prepare's as the topic's applied boot.
type failedRestartFixture struct {
	h       *hub
	machine *inventoryNode
	node    *node
	topicID string
	prepare string
	restart lifecycle.Operation
	failure *protocol.LifecycleFailure
}

func newFailedRestartFixture(t *testing.T, ackPrepare, ackRestart bool) failedRestartFixture {
	t.Helper()
	h := newHub(t, "")
	machine := &inventoryNode{}
	node := h.online("failed restart node", machine)
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := sandbox.Compose(nil, []byte("network: {}"), catalog)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := sandbox.RuntimeConfigHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	stamp := &protocol.EffectiveSandboxConfig{YAML: canonical, RuntimeConfigHash: hash}
	project := projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://github.com", Namespace: "acme/payments-api"}
	created, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "failed-restart-topic", NodeID: node.record.ID, Name: "failed restart", ProjectID: h.projectID(t, "acme/payments-api"), Repo: "acme/payments-api", Dir: "/work", ImageTag: fixtureCurrentImage}, "prepare-owner", store.ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	boot := func(state store.LifecycleSnapshot, ack bool, bootID string) {
		t.Helper()
		if _, err := h.store.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{Project: project, TopicID: state.TopicID, OperationID: state.Op.ID, Generation: state.Generation, Kind: protocol.OperationKind(state.Op.Kind), Repo: "acme/payments-api", Dir: "/work", EffectiveSandboxConfig: stamp}, nil); err != nil {
			t.Fatal(err)
		}
		if !ack {
			return
		}
		ssh, err := h.store.TopicSSHState(t.Context(), state.TopicID)
		if err != nil || ssh.Pending == nil || ssh.Pending.Binding.OperationID != state.Op.ID {
			t.Fatalf("pending SSH application = %+v, %v", ssh, err)
		}
		binding := ssh.Pending.Binding
		binding.BootID = bootID
		if _, err := h.store.AcknowledgeTopicSSH(t.Context(), node.record.ID, state.TopicID, binding); err != nil {
			t.Fatal(err)
		}
	}
	boot(created, ackPrepare, "prepare-boot")
	ready, err := h.store.ApplyLifecycleProgress(t.Context(), created.TopicID, lifecycle.Progress{OperationID: created.Op.ID, Generation: created.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	restart, err := h.store.IntendLifecycle(t.Context(), created.TopicID, lifecycle.KindRestart, "restart-failed", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	boot(restart, ackRestart, "restart-boot")
	failure := &lifecycle.Failure{Category: "infrastructure", Code: "setup_failed", Message: "guest setup failed after the VM booted", At: store.Stamp(time.Now().UTC()), Generation: restart.Generation}
	after, err := h.store.ApplyLifecycleProgress(t.Context(), created.TopicID, lifecycle.Progress{OperationID: restart.Op.ID, Generation: restart.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusFailed, Failure: failure, Retained: lifecycle.StateReady}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	// Preconditions: the failed Restart kept the topic Ready, and the applied
	// configuration still names the Prepare.
	if after.State != lifecycle.StateReady {
		t.Fatalf("failed restart state = %s", after.State)
	}
	applied, err := h.store.AppliedSandboxConfig(t.Context(), created.TopicID)
	if err != nil || applied == nil || applied.OperationID != created.Op.ID {
		t.Fatalf("applied configuration = %+v, %v", applied, err)
	}
	ssh, err := h.store.TopicSSHState(t.Context(), created.TopicID)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case ackRestart && (ssh.Applied == nil || ssh.Applied.Binding.OperationID != restart.Op.ID):
		t.Fatalf("restart's guest did not become the applied SSH boot: %+v", ssh)
	case !ackPrepare && !ackRestart && ssh.Applied != nil:
		t.Fatalf("fixture has an applied SSH boot: %+v", ssh)
	}
	at, err := time.Parse(time.RFC3339Nano, failure.At)
	if err != nil {
		t.Fatal(err)
	}
	return failedRestartFixture{
		h: h, machine: machine, node: node, topicID: created.TopicID, prepare: created.Op.ID, restart: *restart.Op,
		failure: &protocol.LifecycleFailure{Category: protocol.FailureInfrastructure, Code: failure.Code, Message: failure.Message, At: at, Generation: restart.Generation},
	}
}

// reconnect answers the inventory with the node's last-applied evidence for
// the failed Restart and the given environment evidence.
func (f failedRestartFixture) reconnect(t *testing.T, evidence protocol.LifecycleEvidence) store.LifecycleSnapshot {
	t.Helper()
	f.machine.mu.Lock()
	f.machine.answer = func(protocol.LifecycleQuery) protocol.LifecycleInventory {
		return protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{TopicID: f.topicID, Daemon: "ins_reborn", Seq: 1, OperationID: f.restart.ID, Generation: f.restart.Generation, Outcome: protocol.OperationFailed, Failure: f.failure, Retained: protocol.LifecycleReady, Evidence: evidence}}}
	}
	f.machine.mu.Unlock()
	select {
	case <-f.h.api.NodeConnected(f.node.connected(), alreadyRegistered()):
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	queries := f.machine.asked()
	if len(queries) != 1 || len(queries[0].Topics) != 1 {
		t.Fatalf("inventory queries = %+v", queries)
	}
	// The failed Restart cannot claim the applied configuration's ownership.
	if queries[0].Topics[0].ExpectedBootOperationID != f.prepare {
		t.Fatalf("inventory boot owner = %q, want %q", queries[0].Topics[0].ExpectedBootOperationID, f.prepare)
	}
	state, _, err := f.h.store.Lifecycle(t.Context(), f.topicID)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestReconnectKeepsTopicUsableAfterRestartFailedWithRetainedReady(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stopped  bool
		evidence protocol.LifecycleEvidence
		want     lifecycle.State
	}{
		{name: "ready", evidence: protocol.LifecycleEvidenceReady, want: lifecycle.StateReady},
		// The orderly node stop reported the topic stopped between the failed
		// Restart and the reconnect.
		{name: "stopped by node shutdown", stopped: true, evidence: protocol.LifecycleEvidenceStopped, want: lifecycle.StateStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFailedRestartFixture(t, true, true)
			if tc.stopped {
				if _, err := f.h.store.ApplyLifecycleIdleStop(t.Context(), f.topicID, "daemon", f.restart.ID, 1, f.restart.Generation); err != nil {
					t.Fatal(err)
				}
			}
			state := f.reconnect(t, tc.evidence)
			if state.State != tc.want || state.Failure != nil {
				t.Fatalf("after reconnect state = %s, failure = %+v; want %s", state.State, state.Failure, tc.want)
			}
			// Restart, and Start of a stopped topic, are offered only outside Failed.
			if _, err := lifecycle.Intend(state.Record, lifecycle.KindRestart, "next-restart"); err != nil {
				t.Fatalf("Restart refused after reconnect: %v", err)
			}
		})
	}
}

func TestReconnectFailsRunningTopicWithoutAnyKnownBoot(t *testing.T) {
	// Neither the Prepare nor the failed Restart left an applied SSH boot, so
	// no recorded boot of this generation explains the running VM.
	f := newFailedRestartFixture(t, false, false)
	state := f.reconnect(t, protocol.LifecycleEvidenceReady)
	if state.State != lifecycle.StateFailed || state.Failure == nil || state.Failure.Code != "repository_source_unavailable" {
		t.Fatalf("unexplained running VM: state = %s, failure = %+v", state.State, state.Failure)
	}
}

// TestReconnectAcceptsOnlyTheRunningBootsAppliedSSHRecord exercises the
// fallback's own guards. The failed Restart's guest acknowledged its SSH
// application and the Prepare's did not, so only the applied SSH record can
// name the running boot. It stands in only when it is of the topic's resource
// generation and carries the guest's BootID; otherwise the running VM stays
// unexplained and the topic fails. A record naming the Prepare's operation
// fails too, because the first lookup's failure repeats, not because the
// fallback rejects it.
func TestReconnectAcceptsOnlyTheRunningBootsAppliedSSHRecord(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(f failedRestartFixture, binding *sshkeys.Binding)
		want   lifecycle.State
	}{
		{name: "the failed Restart's acknowledged boot", change: func(failedRestartFixture, *sshkeys.Binding) {}, want: lifecycle.StateReady},
		{name: "from another resource generation", change: func(_ failedRestartFixture, binding *sshkeys.Binding) { binding.Generation++ }, want: lifecycle.StateFailed},
		{name: "without a BootID", change: func(_ failedRestartFixture, binding *sshkeys.Binding) { binding.BootID = "" }, want: lifecycle.StateFailed},
		{name: "naming the applied configuration's operation", change: func(f failedRestartFixture, binding *sshkeys.Binding) { binding.OperationID = f.prepare }, want: lifecycle.StateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFailedRestartFixture(t, false, true)
			ssh, err := f.h.store.TopicSSHState(t.Context(), f.topicID)
			if err != nil || ssh.Applied == nil || ssh.Applied.Binding.OperationID != f.restart.ID || ssh.Applied.Binding.BootID == "" {
				t.Fatalf("applied SSH record = %+v, %v; want the failed Restart's acknowledged boot", ssh, err)
			}
			applied := *ssh.Applied
			tc.change(f, &applied.Binding)
			data, err := json.Marshal(applied)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.h.database.Raw(t).ExecContext(t.Context(), "UPDATE topic_ssh SET applied_json = ? WHERE topic_id = ?", string(data), f.topicID); err != nil {
				t.Fatal(err)
			}
			state := f.reconnect(t, protocol.LifecycleEvidenceReady)
			if state.State != tc.want {
				t.Fatalf("after reconnect state = %s, failure = %+v; want %s", state.State, state.Failure, tc.want)
			}
			if tc.want == lifecycle.StateFailed && (state.Failure == nil || state.Failure.Code != "repository_source_unavailable") {
				t.Fatalf("unexplained running VM failure = %+v, want repository_source_unavailable", state.Failure)
			}
		})
	}
}
