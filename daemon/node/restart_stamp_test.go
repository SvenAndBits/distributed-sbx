package node_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestRestartEarlyFailureRetainsTheAppliedStampBeforeAndAfterReconnect(t *testing.T) {
	for _, failure := range []string{"git fetch", "config", "clone credential"} {
		t.Run(failure, func(t *testing.T) {
			const topic = "tpc_restart_stamp"
			fake := newRecordingSandbox()
			fake.guestShell = hostShell{}
			n, timeline, _, checkout := readyLifecycleNode(t, topic, fake)
			prior := testSandboxStamp(t, checkout)
			writeSandboxYAML(t, checkout, "env:\n  vars:\n    MODE: candidate\n")
			command := restartCommand(t, topic, checkout)
			candidate := command.EffectiveSandboxConfig
			if prior.RuntimeConfigHash == candidate.RuntimeConfigHash {
				t.Fatal("candidate runtime must differ from the prepared runtime")
			}
			switch failure {
			case "git fetch":
				// This is a real repository with a deliberately unreachable local
				// origin, so git itself fails the operation before any VM work.
				runGit(t, checkout, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing-origin"))
			case "config":
				command.EffectiveSandboxConfig = &protocol.EffectiveSandboxConfig{YAML: []byte("network: [invalid]\n"), RuntimeConfigHash: candidate.RuntimeConfigHash}
			case "clone credential":
				n.UseSandbox(fake, catalog(t), func(context.Context, string) (node.CloneCredential, error) {
					return node.CloneCredential{}, errors.New("clone credential unavailable")
				}, registryFor("dckr_pat_test"))
			}
			if err := n.AcceptLifecycleCommand(command); err != nil {
				t.Fatal(err)
			}
			report := awaitCall(t, timeline.terminals)
			if report.Status != protocol.OperationFailed || report.Retained != protocol.LifecycleReady || report.OperationID != command.OperationID {
				t.Fatalf("failed operation = %+v", report)
			}
			if failure == "git fetch" && (report.Failure == nil || !strings.Contains(report.Failure.Message, "could not fetch the host clone")) {
				t.Fatalf("failure did not come from real git fetch: %+v", report.Failure)
			}
			if state, err := fake.State(t.Context(), topic, 1); err != nil || state != vm.StateRunning {
				t.Fatalf("prior VM did not survive: %s, %v", state, err)
			}
			assertQuiet(t, fake.softResets)
			// Reverting current runtime settings makes the hub's stamp match
			// Applied again. Terminals keep running the earlier runtime.
			writeSandboxYAML(t, checkout, string(prior.YAML))
			for _, stage := range []string{"before", "after"} {
				if stage == "after" {
					inventory := n.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{{
						TopicID: topic, Generation: 1, Dir: checkout, EffectiveSandboxConfig: prior,
					}}})
					if len(inventory.Reports) != 1 || inventory.Reports[0].Outcome != protocol.OperationFailed || inventory.Reports[0].Evidence != protocol.LifecycleEvidenceReady {
						t.Fatalf("reconnect evidence = %+v", inventory)
					}
				}
				drainGuestCalls(fake)
				openTopicTerminal(t, n, topic)
				if call := awaitGuestCall(t, fake); call.declared["MODE"] != "" {
					t.Fatalf("terminal used failed candidate runtime %s reconnect: %+v", stage, call.declared)
				}
			}
		})
	}
}
