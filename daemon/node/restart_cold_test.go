package node_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestFailedReplacementCannotRecoverEarlierAppliedStampAfterNodeReopen(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		fenceCleared, legacy bool
	}{
		{name: "replacement fence"},
		{name: "pending receipt after mark cleared fence", fenceCleared: true},
		{name: "older node left only disk mark and failed custody", fenceCleared: true, legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const topic = "tpc_cold_restart"
			fake := newRecordingSandbox()
			fake.guestShell = hostShell{}
			n, timeline, marks, checkout := readyLifecycleNode(t, topic, fake)
			ledger := &node.AcceptanceStore{Dir: t.TempDir()}
			n.UseLifecycleCustody(ledger, timeline.announce)
			applied := testSandboxStamp(t, checkout)
			writeSandboxYAML(t, checkout, "env:\n  vars:\n    MODE: replacement\n")
			command := restartCommand(t, topic, checkout)
			if applied.RuntimeConfigHash == command.EffectiveSandboxConfig.RuntimeConfigHash {
				t.Fatal("replacement declaration must differ")
			}
			// The replacement succeeds, then the real node readiness path fails
			// its applied-network report. Hub Applied consequently remains A.
			n.UseVault(nil, nil, nil, nil, func(context.Context, string, uint64, string, string, []string) error {
				return errors.New("applied network report unavailable")
			})
			if err := n.AcceptLifecycleCommand(command); err != nil {
				t.Fatal(err)
			}
			awaitCall(t, fake.softResets)
			report := awaitCall(t, timeline.terminals)
			if report.Status != protocol.OperationFailed || report.Retained != protocol.LifecycleReady {
				t.Fatalf("post-replacement failure = %+v", report)
			}
			identity := protocol.TopicResourceIdentity(topic, 1)
			if marked, err := marks.Prepared(identity); err != nil || !marked {
				t.Fatalf("original disk mark must survive: %v, %v", marked, err)
			}
			if fenced, err := marks.Fenced(identity); err != nil || !fenced {
				t.Fatalf("replacement must be durably fenced: %v, %v", fenced, err)
			}
			if tc.fenceCleared {
				// Mark clears the fence before receipt publication. A crash
				// in that interval must still fail closed on the pending receipt.
				if err := marks.Unfence(identity); err != nil {
					t.Fatal(err)
				}
			}
			if tc.legacy {
				// Older nodes persisted only the disk mark and failed operation,
				// without a runtime receipt or a general replacement fence.
				if err := os.Remove(filepath.Join(marks.Dir, identity+".boot")); err != nil {
					t.Fatal(err)
				}
			}
			writeSandboxYAML(t, checkout, "# valid config\n")
			if reverted := testSandboxStamp(t, checkout); reverted.RuntimeConfigHash != applied.RuntimeConfigHash {
				t.Fatal("reverted desired runtime must match the earlier Applied declaration")
			}
			if err := n.Close(); err != nil {
				t.Fatal(err)
			}

			// A fresh Node loads actual persisted prepared state and lifecycle
			// custody. Only the manager's surviving VM is the existing harness.
			fake.reconcileFound = []vm.Reconciled{{Topic: topic, Generation: 1, Snapshot: true}}
			reopened := nodeWith(t, node.Config{})
			reopened.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
			reopened.UseSandboxPreparations(&sandbox.PreparedStore{Dir: marks.Dir})
			recoveryTimeline := newLifecycleTimeline()
			reopened.UseLifecycleCustody(&node.AcceptanceStore{Dir: ledger.Dir}, recoveryTimeline.announce)
			if err := reopened.ReconcileSandboxes(t.Context()); err != nil {
				t.Fatal(err)
			}
			if stopped := awaitCall(t, fake.archives); stopped != topic {
				t.Fatalf("stopped = %s", stopped)
			}
			if state, err := fake.State(t.Context(), topic, 1); err != nil || state != vm.StateArchived {
				t.Fatalf("unknown replacement was not preserved stopped: %s, %v", state, err)
			}
			query := protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{{
				TopicID: topic, Generation: 1, Dir: checkout, EffectiveSandboxConfig: applied,
				// Deliberately no expected boot ID: this reproduces the hub's
				// generation-only restoration of its earlier Applied snapshot.
			}}}
			inventory := reopened.LifecycleInventory(t.Context(), query)
			if len(inventory.Reports) != 1 || inventory.Reports[0].Outcome != protocol.OperationFailed || inventory.Reports[0].Evidence != protocol.LifecycleEvidenceStopped {
				t.Fatalf("cold recovery evidence = %+v", inventory)
			}
			if _, err := reopened.OpenTerminal(protocol.TerminalOpenCommand{TopicID: topic, Shells: shellsOf("/bin/sh", "-l")}); err == nil {
				t.Fatal("a terminal opened in the failed replacement after cold recovery")
			}
			// An explicit successful Restart establishes a new proven runtime;
			// the stopped disk is reused, rather than deleted or recreated.
			recovery := restartCommand(t, topic, checkout)
			recovery.OperationID = "opn_recover"
			if err := reopened.AcceptLifecycleCommand(recovery); err != nil {
				t.Fatal(err)
			}
			awaitCall(t, fake.softResets)
			// Local prepReady precedes durable lifecycle completion. Wait for
			// success custody rather than querying inventory while it still runs.
			completed := awaitCall(t, recoveryTimeline.terminals)
			if completed.Status != protocol.OperationSucceeded || completed.OperationID != recovery.OperationID {
				t.Fatalf("recovery completion = %+v", completed)
			}
			if preparation, found := reopened.TopicPreparation(topic); !found || preparation.Status != "ready" {
				t.Fatalf("completed recovery preparation = %+v, %v", preparation, found)
			}
			if fenced, err := marks.Fenced(identity); err != nil || fenced {
				t.Fatalf("successful restart left a fence: %v, %v", fenced, err)
			}
			drainGuestCalls(fake)
			openTopicTerminal(t, reopened, topic)
			if call := awaitGuestCall(t, fake); call.declared["MODE"] != "" {
				t.Fatalf("recovery used the failed replacement runtime: %+v", call.declared)
			}
			assertQuiet(t, fake.deletes)
		})
	}
}

func TestColdRecoveryAttachesOnlyTheProvenRuntimeDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		earlyFailure, legacy bool
	}{
		{name: "successful replacement with earlier hub Applied"},
		{name: "fetch failure preserves earlier runtime", earlyFailure: true},
		{name: "older successful boot requires Applied operation identity", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			earlyFailure := tc.earlyFailure
			const topic = "tpc_proven_runtime"
			fake := newRecordingSandbox()
			fake.guestShell = hostShell{}
			n, timeline, marks, checkout := readyLifecycleNode(t, topic, fake)
			ledger := &node.AcceptanceStore{Dir: t.TempDir()}
			n.UseLifecycleCustody(ledger, timeline.announce)
			applied := testSandboxStamp(t, checkout)
			writeSandboxYAML(t, checkout, "env:\n  vars:\n    MODE: replacement\n")
			command := restartCommand(t, topic, checkout)
			if earlyFailure {
				runGit(t, checkout, "remote", "set-url", "origin", t.TempDir())
			}
			if err := n.AcceptLifecycleCommand(command); err != nil {
				t.Fatal(err)
			}
			report := awaitCall(t, timeline.terminals)
			if earlyFailure {
				if report.Status != protocol.OperationFailed || report.Retained != protocol.LifecycleReady {
					t.Fatalf("early failure = %+v", report)
				}
			} else {
				if report.Status != protocol.OperationSucceeded {
					t.Fatalf("replacement = %+v", report)
				}
				awaitCall(t, fake.softResets)
			}
			if err := n.Close(); err != nil {
				t.Fatal(err)
			}
			if tc.legacy {
				if err := os.Remove(filepath.Join(marks.Dir, protocol.TopicResourceIdentity(topic, 1)+".boot")); err != nil {
					t.Fatal(err)
				}
				record, found, err := ledger.Read(topic)
				if err != nil || !found || record.Current != nil || record.LastApplied == nil || record.LastApplied.OperationID != command.OperationID || record.LastApplied.Outcome != string(protocol.OperationSucceeded) {
					t.Fatalf("receiptless cold fixture must retain only successful boot custody, without a full command: %+v, %v", record, err)
				}
			}
			fake.reconcileFound = []vm.Reconciled{{Topic: topic, Generation: 1, Snapshot: !earlyFailure}}
			reopened := nodeWith(t, node.Config{})
			reopened.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
			reopened.UseSandboxPreparations(&sandbox.PreparedStore{Dir: marks.Dir})
			reopened.UseLifecycleCustody(&node.AcceptanceStore{Dir: ledger.Dir}, nil)
			if err := reopened.ReconcileSandboxes(t.Context()); err != nil {
				t.Fatal(err)
			}
			query := protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{{TopicID: topic, Generation: 1, Dir: checkout, EffectiveSandboxConfig: applied}}}
			inventory := reopened.LifecycleInventory(t.Context(), query)
			if len(inventory.Reports) != 1 || inventory.Reports[0].Evidence != protocol.LifecycleEvidenceReady {
				t.Fatalf("proven runtime = %+v", inventory)
			}
			correct := command.EffectiveSandboxConfig
			if earlyFailure {
				correct = applied
			}
			query.Topics[0].EffectiveSandboxConfig = correct
			if tc.legacy {
				// A fresh Node with no runtime receipt attaches the declaration
				// only with its successful boot ID.
				query.Topics[0].ExpectedBootOperationID = command.OperationID
			}
			reopened.LifecycleInventory(t.Context(), query)
			drainGuestCalls(fake)
			openTopicTerminal(t, reopened, topic)
			mode := "replacement"
			if earlyFailure {
				mode = ""
			}
			if call := awaitGuestCall(t, fake); call.declared["MODE"] != mode {
				t.Fatalf("recovered environment = %+v, want MODE=%q", call.declared, mode)
			}
			assertQuiet(t, fake.archives)
			assertQuiet(t, fake.deletes)
		})
	}
}
