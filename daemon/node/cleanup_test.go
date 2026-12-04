package node_test

import (
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestCleanupRetriesTerminalProcessCustody(t *testing.T) {
	t.Parallel()

	topic := "tpc_cleanup_processes"
	n, _, _ := topicTerminalNode(t, topic)
	terminal := openTopicTerminal(t, n, topic)

	attempts := 0
	failing := true
	n.UseCleanupProcessEnd(func(process *pty.Process) error {
		attempts++
		if failing {
			return errors.New("process table unavailable")
		}
		return process.End()
	})
	// The manifest the hub sends: the generation's resources. The hub keeps no
	// record of terminals.
	resources := cleanupRaceResources(topic, 1)
	command := protocol.CleanupCommand{
		TopicID: topic, OperationID: "clup_processes", Generation: 1, Resources: resources,
	}
	first, err := n.CleanupTopic(t.Context(), command)
	if err != nil {
		t.Fatalf("first cleanup: %v", err)
	}
	if first.Terminals.Outcome != protocol.CleanupFailed || first.Terminals.Code != "process_end_failed" ||
		!slices.Equal(first.Terminals.Leftovers, []string{terminal.ID}) {
		t.Fatalf("first terminal cleanup = %+v", first.Terminals)
	}
	// The hub records this answer: the terminal id is a leftover it accepts
	// although its manifest names none.
	trusted, err := protocol.ValidateCleanupAck(first, command.Resources)
	if !trusted || err == nil || !strings.Contains(err.Error(), "the node left terminals") {
		t.Fatalf("hub validation of the first cleanup = trusted %v, err %v; want trusted with the terminals leftover", trusted, err)
	}
	if _, err := n.LiveTerminal(terminal.ID); err != nil {
		t.Fatalf("failed cleanup lost terminal custody: %v", err)
	}
	firstAttempts := attempts
	if firstAttempts != 1 {
		t.Fatalf("first cleanup made %d process termination attempts, want the terminal's", firstAttempts)
	}

	failing = false
	second, err := n.CleanupTopic(t.Context(), command)
	if err != nil {
		t.Fatalf("second cleanup: %v", err)
	}
	if second.Terminals.Outcome == protocol.CleanupFailed || len(second.Terminals.Leftovers) != 0 {
		t.Fatalf("second terminal cleanup = %+v", second.Terminals)
	}
	if attempts != firstAttempts+1 {
		t.Fatalf("retry made %d total process termination attempts, want %d", attempts, firstAttempts+1)
	}
	if _, err := n.LiveTerminal(terminal.ID); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("terminal after successful retry: %v, want ErrNotFound", err)
	}

	third, err := n.CleanupTopic(t.Context(), command)
	if err != nil {
		t.Fatalf("third cleanup: %v", err)
	}
	if third.Terminals.Outcome != protocol.CleanupAbsent {
		t.Fatalf("third terminal cleanup = %+v, want absent", third.Terminals)
	}
}

func TestCleanupTopicRemovesExactResourcesAndFencesTheGeneration(t *testing.T) {
	t.Parallel()

	topic := "tpc_cleanup"
	n := newNode(t)
	manager := newRecordingSandbox()
	n.UseSandbox(manager, nil, nil, nil)
	prepared := preparedMarks(t, n)
	output := &oplog.Store{Dir: filepath.Join(t.TempDir(), "output")}
	n.UseOperationOutput(output)
	identity := protocol.TopicResourceIdentity(topic, 2)
	if _, err := prepared.Mark(identity, 0, []string{}, []string{}); err != nil {
		t.Fatalf("mark prepared: %v", err)
	}
	writer, err := output.Start(identity, "op_prepare")
	if err != nil {
		t.Fatalf("start operation output: %v", err)
	}
	if err := writer.Finish(); err != nil {
		t.Fatalf("finish operation output: %v", err)
	}
	custody := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	n.UseLifecycleCustody(custody, nil)

	vmID, err := vm.SandboxName(topic, 2)
	if err != nil {
		t.Fatalf("sandbox name: %v", err)
	}
	snapshotID, err := vm.SandboxName(topic, 2)
	if err != nil {
		t.Fatalf("snapshot name: %v", err)
	}
	manager.markReady(topic, 2)
	manager.inventory = []vm.TopicResources{{Topic: topic, Generation: 2, Sandbox: vmID, Snapshot: snapshotID}}
	command := protocol.CleanupCommand{
		TopicID: topic, OperationID: "op_cleanup", Generation: 2,
		Resources: protocol.TopicResources{
			VMs: []string{vmID}, Snapshots: []string{snapshotID},
			Prepared: []string{identity}, Output: []string{identity},
		},
	}

	ack, err := n.CleanupTopic(t.Context(), command)
	if err != nil {
		t.Fatalf("cleanup topic: %v", err)
	}
	for category, result := range map[string]protocol.CleanupResult{
		"vms": ack.VMs, "snapshots": ack.Snapshots,
		"prepared": ack.Prepared, "output": ack.Output,
	} {
		if result.Outcome != protocol.CleanupRemoved || len(result.Leftovers) != 0 {
			t.Errorf("%s result = %+v, want removed without leftovers", category, result)
		}
	}
	if _, present, err := prepared.Read(identity); err != nil || present {
		t.Fatalf("prepared state after cleanup: present %v err %v", present, err)
	}
	if present, err := output.Present(identity); err != nil || present {
		t.Fatalf("operation output after cleanup: present %v err %v", present, err)
	}

	retry, err := n.CleanupTopic(t.Context(), command)
	if err != nil {
		t.Fatalf("retry cleanup topic: %v", err)
	}
	for category, result := range map[string]protocol.CleanupResult{
		"terminals": retry.Terminals, "vms": retry.VMs, "snapshots": retry.Snapshots,
		"prepared": retry.Prepared, "output": retry.Output,
	} {
		if result.Outcome != protocol.CleanupAbsent || len(result.Leftovers) != 0 {
			t.Errorf("retry %s result = %+v, want absent without leftovers", category, result)
		}
	}

	err = n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topic, OperationID: "opn_late", Kind: protocol.OperationPrepare, Generation: command.Generation,
		EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: []byte("{}\n")},
	})
	if !errors.Is(err, node.ErrStaleCleanup) {
		t.Fatalf("late lifecycle command error = %v, want ErrStaleCleanup", err)
	}
}

func TestCleanupTopicDeletesTheBuiltImageGenerationWhenInventoryIsEmpty(t *testing.T) {
	t.Parallel()

	const topic = "tpc_image_only"
	n := newNode(t)
	manager := newRecordingSandbox()
	n.UseSandbox(manager, nil, nil, nil)
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	vmID := protocol.SandboxResourceIdentity(topic, 2)
	snapshotID := protocol.SandboxResourceIdentity(topic, 2)
	command := protocol.CleanupCommand{
		TopicID: topic, OperationID: "clup_image_only", Generation: 2,
		Resources: protocol.TopicResources{VMs: []string{vmID}, Snapshots: []string{snapshotID}},
	}

	ack, err := n.CleanupTopic(t.Context(), command)
	if err != nil {
		t.Fatalf("cleanup image-only generation: %v", err)
	}
	call := <-manager.deleteCalls
	if call.Topic != topic || call.Generation != 2 {
		t.Fatalf("delete call = %+v, want image-owning generation 2", call)
	}
	if ack.VMs.Outcome != protocol.CleanupAbsent || ack.Snapshots.Outcome != protocol.CleanupAbsent {
		t.Fatalf("image-only cleanup acknowledgement = %+v", ack)
	}
}

func TestCleanupTopicRetriesAnImageOnlyDeleteFailure(t *testing.T) {
	t.Parallel()

	const topic = "tpc_image_retry"
	n := newNode(t)
	manager := newRecordingSandbox()
	manager.deleteErr = errors.New("built image is still in use")
	n.UseSandbox(manager, nil, nil, nil)
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	vmID := protocol.SandboxResourceIdentity(topic, 3)
	snapshotID := protocol.SandboxResourceIdentity(topic, 3)
	command := protocol.CleanupCommand{
		TopicID: topic, OperationID: "clup_image_retry", Generation: 3,
		Resources: protocol.TopicResources{VMs: []string{vmID}, Snapshots: []string{snapshotID}},
	}

	first, err := n.CleanupTopic(t.Context(), command)
	if err != nil {
		t.Fatalf("first cleanup: %v", err)
	}
	if first.VMs.Outcome != protocol.CleanupFailed || first.VMs.Code != "remove_failed" ||
		!slices.Equal(first.VMs.Leftovers, []string{vmID}) {
		t.Fatalf("failed VM cleanup = %+v", first.VMs)
	}
	if first.Snapshots.Outcome != protocol.CleanupFailed || first.Snapshots.Code != "remove_failed" ||
		!slices.Equal(first.Snapshots.Leftovers, []string{snapshotID}) {
		t.Fatalf("failed snapshot cleanup = %+v", first.Snapshots)
	}

	manager.deleteErr = nil
	second, err := n.CleanupTopic(t.Context(), command)
	if err != nil {
		t.Fatalf("retry cleanup: %v", err)
	}
	if second.VMs.Outcome != protocol.CleanupAbsent || second.Snapshots.Outcome != protocol.CleanupAbsent {
		t.Fatalf("successful retry = %+v", second)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		call := <-manager.deleteCalls
		if call.Topic != topic || call.Generation != 3 {
			t.Fatalf("delete attempt %d = %+v", attempt, call)
		}
	}
}

func TestCleanupTopicRemovesLegacyGenerationWithoutTouchingCurrentResources(t *testing.T) {
	t.Parallel()

	const topic = "tpc_legacy_cleanup"
	n := newNode(t)
	manager := newRecordingSandbox()
	n.UseSandbox(manager, nil, nil, nil)
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	legacyVM := protocol.SandboxResourceIdentity(topic, 0)
	legacySnapshot := protocol.SandboxResourceIdentity(topic, 0)
	currentVM := protocol.SandboxResourceIdentity(topic, 1)
	currentSnapshot := protocol.SandboxResourceIdentity(topic, 1)
	manager.inventory = []vm.TopicResources{
		{Topic: topic, Generation: 0, Sandbox: legacyVM, Snapshot: legacySnapshot},
		{Topic: topic, Generation: 1, Sandbox: currentVM, Snapshot: currentSnapshot},
	}

	ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
		TopicID: topic, OperationID: "clup_legacy", Generation: 0,
		Resources: protocol.TopicResources{
			VMs: []string{legacyVM}, Snapshots: []string{legacySnapshot},
		},
	})
	if err != nil {
		t.Fatalf("cleanup legacy generation: %v", err)
	}
	if ack.VMs.Outcome != protocol.CleanupRemoved || ack.Snapshots.Outcome != protocol.CleanupRemoved {
		t.Fatalf("legacy cleanup acknowledgement = %+v", ack)
	}
	call := <-manager.deleteCalls
	if call.Topic != topic || call.Generation != 0 {
		t.Fatalf("manager delete = %+v, want generation zero", call)
	}
	if len(manager.inventory) != 1 || manager.inventory[0].Generation != 1 ||
		manager.inventory[0].Sandbox != currentVM || manager.inventory[0].Snapshot != currentSnapshot {
		t.Fatalf("current resources after legacy cleanup = %+v", manager.inventory)
	}
}

func TestCleanupRejectsNoncanonicalGenerationIdentityWithoutDeletingCanonicalResource(t *testing.T) {
	t.Parallel()

	const topic = "tpc_noncanonical"
	malformed := protocol.SandboxResourcePrefix + topic + "-g01"
	if owned := vm.GroupByTopic([]string{malformed}, nil); len(owned) != 0 {
		t.Fatalf("malformed inventory was claimed: %+v", owned)
	}

	n := newNode(t)
	manager := newRecordingSandbox()
	n.UseSandbox(manager, nil, nil, nil)
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
		TopicID: topic, OperationID: "clup_noncanonical", Generation: 1,
		Resources: protocol.TopicResources{VMs: []string{malformed}},
	})
	if err != nil {
		t.Fatalf("cleanup malformed identity: %v", err)
	}
	if ack.VMs.Outcome != protocol.CleanupFailed || ack.VMs.Code != "manifest_mismatch" ||
		!slices.Equal(ack.VMs.Leftovers, []string{malformed}) {
		t.Fatalf("malformed VM cleanup = %+v, want manifest mismatch", ack.VMs)
	}
	select {
	case call := <-manager.deleteCalls:
		t.Fatalf("malformed identity caused canonical deletion: %+v", call)
	default:
	}
}

// TestCleanupRefusesACategoryWhoseStoreIsMissing: a manifest naming prepared
// state, operation output, sentinels or minted credentials on a node with no
// store for them is refused, not answered "absent". A node that cannot look
// cannot say the topic is clean, and the hub reads Absent as done — which
// would drop the topic's record while the credentials stay on disk.
func TestCleanupRefusesACategoryWhoseStoreIsMissing(t *testing.T) {
	t.Parallel()

	const topic = "tpc_no_stores"
	identity := protocol.TopicResourceIdentity(topic, 1)
	for _, tc := range []struct {
		name      string
		resources protocol.TopicResources
		result    func(protocol.CleanupAck) protocol.CleanupResult
	}{
		{"prepared", protocol.TopicResources{Prepared: []string{identity}}, func(a protocol.CleanupAck) protocol.CleanupResult { return a.Prepared }},
		{"output", protocol.TopicResources{Output: []string{identity}}, func(a protocol.CleanupAck) protocol.CleanupResult { return a.Output }},
		{"sentinels", protocol.TopicResources{Sentinels: []string{identity}}, func(a protocol.CleanupAck) protocol.CleanupResult { return a.Sentinels }},
		{"minted", protocol.TopicResources{Minted: []string{identity}}, func(a protocol.CleanupAck) protocol.CleanupResult { return a.Minted }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			n := newNode(t)
			n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
			// The node under test is one with no stores at all, which the test
			// helper otherwise gives every node because a sandbox-capable one
			// always has them. Unwired on purpose: this is about what a node
			// that cannot look answers, not about what one that can does.
			n.UseSandboxOAuth(nil, "", nil, nil)

			ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
				TopicID: topic, OperationID: "clup_" + tc.name, Generation: 1, Resources: tc.resources,
			})
			if err != nil {
				t.Fatalf("cleanup topic: %v", err)
			}
			got := tc.result(ack)
			if got.Outcome != protocol.CleanupFailed || got.Code != "store_unavailable" {
				t.Fatalf("%s cleanup = %+v, want failed with store_unavailable", tc.name, got)
			}
			if !slices.Equal(got.Leftovers, []string{identity}) {
				t.Errorf("%s leftovers = %v, want %v", tc.name, got.Leftovers, []string{identity})
			}
		})
	}
}

func cleanupRaceResources(topic string, generations ...uint64) protocol.TopicResources {
	resources := protocol.TopicResources{}
	for _, generation := range generations {
		identity := protocol.TopicResourceIdentity(topic, generation)
		resources.VMs = append(resources.VMs, protocol.SandboxResourceIdentity(topic, generation))
		resources.Snapshots = append(resources.Snapshots, protocol.SandboxResourceIdentity(topic, generation))
		resources.Prepared = append(resources.Prepared, identity)
		resources.Output = append(resources.Output, identity)
		resources.Signing = append(resources.Signing, identity)
		resources.Sentinels = append(resources.Sentinels, identity)
		resources.Minted = append(resources.Minted, identity)
	}
	return resources
}

// seedCleanupResources gives a node the stores the credential-bearing cleanup
// categories live in and puts one resource of each on this topic's disk, for
// every generation the cleanup manifest will name. Without it a "leaves
// nothing" test proves only that a node with no store says nothing is there.
//
// The prepared mark is deliberately not seeded: the preparation these tests
// run clears and rewrites it, so its outcome is the lifecycle's to decide.
func seedCleanupResources(t *testing.T, n *node.Node, topic string, generations ...uint64) {
	t.Helper()

	output, sentinels, minted := sandboxStores(t, n)
	for _, generation := range generations {
		identity := protocol.TopicResourceIdentity(topic, generation)
		writer, err := output.Start(identity, "op_seed")
		if err != nil {
			t.Fatalf("seed operation output: %v", err)
		}
		if err := writer.Finish(); err != nil {
			t.Fatalf("finish seeded operation output: %v", err)
		}
		if _, err := sentinels.For(identity, "anthropic", sandbox.TokenShapeOpaque, oauthgrant.Grant{}); err != nil {
			t.Fatalf("seed sentinel: %v", err)
		}
		if _, err := minted.Mint(identity, "anthropic", "seeded-secret", nil); err != nil {
			t.Fatalf("seed minted credential: %v", err)
		}
	}
}

// assertCleanupTerminal: nothing is left failed or holding leftovers.
func assertCleanupTerminal(t *testing.T, ack protocol.CleanupAck) {
	t.Helper()
	for category, result := range map[string]protocol.CleanupResult{
		"terminals": ack.Terminals, "vms": ack.VMs, "snapshots": ack.Snapshots,
		"prepared": ack.Prepared, "output": ack.Output, "signing": ack.Signing,
		"sentinels": ack.Sentinels, "minted": ack.Minted,
	} {
		if result.Outcome != protocol.CleanupRemoved && result.Outcome != protocol.CleanupAbsent {
			t.Errorf("%s cleanup = %+v, want removed or absent", category, result)
		}
		if len(result.Leftovers) != 0 {
			t.Errorf("%s cleanup left %v", category, result.Leftovers)
		}
	}
}

// assertCleanupRemovedSeeded: the cleanup itself deleted what
// seedCleanupResources put on disk. Absent is the answer a node with no store
// gives, so accepting it would let a cleanup that never looked at the
// credentials pass as one that removed them. Only for a topic whose resources
// nothing else took away first.
func assertCleanupRemovedSeeded(t *testing.T, ack protocol.CleanupAck) {
	t.Helper()
	for category, result := range map[string]protocol.CleanupResult{
		"output": ack.Output, "sentinels": ack.Sentinels, "minted": ack.Minted,
	} {
		if result.Outcome != protocol.CleanupRemoved {
			t.Errorf("%s cleanup = %+v, want removed — the fixture seeded it", category, result)
		}
	}
}

func TestCleanupTopicFencesAcceptedLifecycleBeforeSideEffects(t *testing.T) {
	for _, tc := range []struct {
		name        string
		kind        protocol.OperationKind
		generation  uint64
		generations []uint64
	}{
		{name: "prepare", kind: protocol.OperationPrepare, generation: 1, generations: []uint64{1}},
		{name: "restart", kind: protocol.OperationRestart, generation: 1, generations: []uint64{1}},
		{name: "recreate", kind: protocol.OperationRecreate, generation: 2, generations: []uint64{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			topic := "tpc_accepted_" + tc.name
			manager := newRecordingSandbox()
			manager.prepareStarted = make(chan struct{})
			manager.releasePrepare = make(chan struct{})
			manager.softStarted = make(chan struct{})
			manager.releaseSoft = make(chan struct{})
			n := newNode(t)
			n.UseSandbox(manager, catalog(t), tokenFor("clone-token"), registryFor("registry-token"))
			preparedMarks(t, n)
			seedCleanupResources(t, n, topic, tc.generations...)
			store := &injectedLifecycleStore{
				AcceptanceStore: &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")},
				runErr:          errors.New("injected running transition failure"),
			}
			n.UseLifecycleCustody(store, nil)
			checkout := sandboxedCheckout(t)
			command := protocol.LifecycleCommand{
				TopicID: topic, OperationID: "op_" + tc.name, Kind: tc.kind,
				Generation: tc.generation, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets",
				Dir: checkout, ProfileHash: "profile", EffectiveSandboxConfig: testSandboxStamp(t, checkout),
			}
			if tc.kind == protocol.OperationRecreate {
				command.Cleanup = cleanupRaceResources(topic, 1)
			}
			if err := n.AcceptLifecycleCommand(command); err == nil {
				t.Fatal("accepted command unexpectedly reached running")
			}
			record, _, err := store.Read(topic)
			if err != nil || record.Current == nil || record.Current.Status != node.AcceptanceAccepted {
				t.Fatalf("accepted precondition = %+v, err %v", record, err)
			}

			ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
				TopicID: topic, OperationID: "clup_" + tc.name, Generation: tc.generation,
				Resources: cleanupRaceResources(topic, tc.generations...),
			})
			if err != nil {
				t.Fatalf("cleanup accepted command: %v", err)
			}
			assertCleanupTerminal(t, ack)
			assertCleanupRemovedSeeded(t, ack)
			for _, generation := range tc.generations {
				call := <-manager.deleteCalls
				if call.Topic != topic || call.Generation != generation {
					t.Fatalf("cleanup delete = %+v, want %s generation %d", call, topic, generation)
				}
			}

			select {
			case <-manager.prepareStarted:
				t.Fatal("fenced command reached prepare")
			case <-manager.softStarted:
				t.Fatal("fenced command reached restart")
			default:
			}
		})
	}
}

func TestCleanupTopicWaitsForRunningLifecycleAndLeavesNothing(t *testing.T) {
	for _, tc := range []struct {
		name        string
		kind        protocol.OperationKind
		generation  uint64
		generations []uint64
	}{
		{name: "prepare", kind: protocol.OperationPrepare, generation: 1, generations: []uint64{1}},
		{name: "restart", kind: protocol.OperationRestart, generation: 1, generations: []uint64{1}},
		{name: "recreate", kind: protocol.OperationRecreate, generation: 2, generations: []uint64{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			topic := "tpc_running_" + tc.name
			manager := newRecordingSandbox()
			n := newNode(t)
			n.UseSandbox(manager, catalog(t), tokenFor("clone-token"), registryFor("registry-token"))
			checkout, _ := gitSandboxCheckout(t, "# valid config\n")
			prepared := preparedMarks(t, n)
			// Wired, not seeded: the lifecycle operation this test waits for
			// runs its own cleanupSandbox on the way out, so anything seeded
			// here would be gone before the cleanup command inspects it.
			sandboxStores(t, n)
			if tc.kind != protocol.OperationPrepare {
				identity := protocol.TopicResourceIdentity(topic, 1)
				if _, err := prepared.Mark(identity, 0, []string{}, []string{}); err != nil {
					t.Fatalf("mark initial preparation: %v", err)
				}
				manager.reconcileTopics = []string{topic}
				if err := n.ReconcileSandboxes(t.Context()); err != nil {
					t.Fatalf("reconcile initial sandbox: %v", err)
				}
				awaitPrep(t, n, topic, "ready")
				manager.inventory = []vm.TopicResources{{
					Topic: topic, Generation: 1, Sandbox: protocol.SandboxResourceIdentity(topic, 1),
				}}
			}
			manager.onPrepare = func(topic string, generation uint64) {
				manager.mu.Lock()
				defer manager.mu.Unlock()
				manager.inventory = append(manager.inventory, vm.TopicResources{
					Topic: topic, Generation: generation, Sandbox: protocol.SandboxResourceIdentity(topic, generation),
				})
			}
			manager.prepareStarted = make(chan struct{})
			manager.releasePrepare = make(chan struct{})
			manager.softStarted = make(chan struct{})
			manager.releaseSoft = make(chan struct{})
			n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
			command := protocol.LifecycleCommand{
				TopicID: topic, OperationID: "op_" + tc.name, Kind: tc.kind,
				Generation: tc.generation, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets",
				Dir: checkout, ProfileHash: "profile", EffectiveSandboxConfig: testSandboxStamp(t, checkout),
			}
			if tc.kind == protocol.OperationRecreate {
				command.Cleanup = cleanupRaceResources(topic, 1)
			}
			if err := n.AcceptLifecycleCommand(command); err != nil {
				t.Fatalf("accept lifecycle command: %v", err)
			}
			var release chan struct{}
			if tc.kind == protocol.OperationRestart {
				<-manager.softStarted
				release = manager.releaseSoft
			} else {
				<-manager.prepareStarted
				release = manager.releasePrepare
			}

			type cleanupResult struct {
				ack protocol.CleanupAck
				err error
			}
			result := make(chan cleanupResult, 1)
			go func() {
				ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
					TopicID: topic, OperationID: "clup_" + tc.name, Generation: tc.generation,
					Resources: cleanupRaceResources(topic, tc.generations...),
				})
				result <- cleanupResult{ack: ack, err: err}
			}()
			select {
			case early := <-result:
				t.Fatalf("cleanup finished before running lifecycle: ack %+v err %v", early.ack, early.err)
			case <-time.After(50 * time.Millisecond):
			}
			close(release)

			select {
			case got := <-result:
				if got.err != nil {
					t.Fatalf("cleanup topic: %v", got.err)
				}
				assertCleanupTerminal(t, got.ack)
			case <-time.After(2 * time.Second):
				// Capture Go stacks only, not subprocess arguments or environments.
				const stackBufferSize = 1 << 20
				stacks := make([]byte, stackBufferSize)
				stacks = stacks[:runtime.Stack(stacks, true)]
				t.Fatalf("cleanup did not finish after lifecycle operation\n%s", stacks)
			}
			for _, generation := range tc.generations {
				if manager.isReady(topic, generation) {
					t.Errorf("generation %d remained ready", generation)
				}
			}
			inventory, err := manager.Inventory(t.Context())
			if err != nil || len(inventory) != 0 {
				t.Fatalf("inventory after cleanup = %+v, err %v", inventory, err)
			}
		})
	}
}

func TestCleanupTopicDiscoversAnUnknownCategoryBeforeRemovingIt(t *testing.T) {
	t.Parallel()

	topic := "tpc_cleanup_discovery"
	n := newNode(t)
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	output := &oplog.Store{Dir: filepath.Join(t.TempDir(), "output")}
	n.UseOperationOutput(output)
	identity := protocol.TopicResourceIdentity(topic, 1)
	writer, err := output.Start(identity, "op_prepare")
	if err != nil {
		t.Fatalf("start operation output: %v", err)
	}
	if err := writer.Finish(); err != nil {
		t.Fatalf("finish operation output: %v", err)
	}
	command := protocol.CleanupCommand{TopicID: topic, OperationID: "op_cleanup", Generation: 1}

	discovery, err := n.CleanupTopic(t.Context(), command)
	if err != nil {
		t.Fatalf("discover cleanup resources: %v", err)
	}
	if discovery.Output.Outcome != protocol.CleanupFailed || discovery.Output.Code != "manifest_incomplete" ||
		!slices.Equal(discovery.Output.Leftovers, []string{identity}) {
		t.Fatalf("output discovery = %+v", discovery.Output)
	}
	if present, err := output.Present(identity); err != nil || !present {
		t.Fatalf("discovered output was removed: present %v err %v", present, err)
	}

	command.Resources.Output = slices.Clone(discovery.Output.Leftovers)
	removed, err := n.CleanupTopic(t.Context(), command)
	if err != nil {
		t.Fatalf("cleanup discovered resources: %v", err)
	}
	if removed.Output.Outcome != protocol.CleanupRemoved || len(removed.Output.Leftovers) != 0 {
		t.Fatalf("output cleanup = %+v", removed.Output)
	}
}

func TestCleanupTopicRefusesAStaleGenerationWithoutTouchingResources(t *testing.T) {
	t.Parallel()

	topic := "tpc_cleanup_stale"
	n := newNode(t)
	manager := newRecordingSandbox()
	n.UseSandbox(manager, nil, nil, nil)
	custody := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	n.UseLifecycleCustody(custody, nil)
	if err := custody.Accept(topic, node.Acceptance{
		OperationID: "op_current", Kind: string(protocol.OperationPrepare), Generation: 2,
	}); err != nil {
		t.Fatalf("accept current generation: %v", err)
	}
	vmID, err := vm.SandboxName(topic, 2)
	if err != nil {
		t.Fatalf("sandbox name: %v", err)
	}
	manager.markReady(topic, 2)
	manager.inventory = []vm.TopicResources{{Topic: topic, Generation: 2, Sandbox: vmID}}

	_, err = n.CleanupTopic(t.Context(), protocol.CleanupCommand{
		TopicID: topic, OperationID: "op_stale_cleanup", Generation: 1,
		Resources: protocol.TopicResources{VMs: []string{vmID}},
	})
	if !errors.Is(err, node.ErrStaleCleanup) {
		t.Fatalf("stale cleanup error = %v, want ErrStaleCleanup", err)
	}
	if !manager.isReady(topic, 2) {
		t.Fatal("stale cleanup touched the current VM")
	}
	select {
	case deleted := <-manager.deletes:
		t.Fatalf("stale cleanup deleted %q", deleted)
	default:
	}
}

func TestCleanupTopicDoesNotDeleteAnUnmanifestedVMIdentity(t *testing.T) {
	t.Parallel()

	topic := "tpc_cleanup_identity"
	n := newNode(t)
	manager := newRecordingSandbox()
	n.UseSandbox(manager, nil, nil, nil)
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	wantVM, err := vm.SandboxName(topic, 1)
	if err != nil {
		t.Fatalf("sandbox name: %v", err)
	}
	actualVM := wantVM + "-other"
	manager.inventory = []vm.TopicResources{{Topic: topic, Generation: 1, Sandbox: actualVM}}

	ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
		TopicID: topic, OperationID: "op_cleanup", Generation: 1,
		Resources: protocol.TopicResources{VMs: []string{wantVM}},
	})
	if err != nil {
		t.Fatalf("cleanup topic: %v", err)
	}
	if ack.VMs.Outcome != protocol.CleanupFailed || ack.VMs.Code != "identity_mismatch" ||
		!slices.Equal(ack.VMs.Leftovers, []string{actualVM}) {
		t.Fatalf("VM cleanup = %+v", ack.VMs)
	}
	select {
	case deleted := <-manager.deletes:
		t.Fatalf("cleanup deleted unmanifested VM %q", deleted)
	default:
	}
}

func TestCleanupTopicReportsRuntimeUnavailableAndSucceedsAfterRestart(t *testing.T) {
	t.Parallel()

	topic := "tpc_runtime_restart"
	stateDir := t.TempDir()
	custody := &node.AcceptanceStore{Dir: filepath.Join(stateDir, "lifecycle")}
	vmID, err := vm.SandboxName(topic, 1)
	if err != nil {
		t.Fatal(err)
	}
	snapshotID, err := vm.SandboxName(topic, 1)
	if err != nil {
		t.Fatal(err)
	}
	command := protocol.CleanupCommand{
		TopicID: topic, OperationID: "clup_runtime_restart", Generation: 1,
		Resources: protocol.TopicResources{VMs: []string{vmID}, Snapshots: []string{snapshotID}},
	}

	withoutRuntime := newNode(t)
	withoutRuntime.UseLifecycleCustody(custody, nil)
	first, err := withoutRuntime.CleanupTopic(t.Context(), command)
	if err != nil {
		t.Fatalf("cleanup without runtime: %v", err)
	}
	if first.VMs.Outcome != protocol.CleanupFailed || first.VMs.Code != "runtime_unavailable" ||
		!slices.Equal(first.VMs.Leftovers, []string{vmID}) {
		t.Fatalf("VM result without runtime = %+v", first.VMs)
	}
	if first.Snapshots.Outcome != protocol.CleanupFailed || first.Snapshots.Code != "runtime_unavailable" ||
		!slices.Equal(first.Snapshots.Leftovers, []string{snapshotID}) {
		t.Fatalf("snapshot result without runtime = %+v", first.Snapshots)
	}

	brokenManager := newRecordingSandbox()
	brokenManager.inventoryErr = errors.New("the runtime inventory is unavailable")
	withBrokenRuntime := newNode(t)
	withBrokenRuntime.UseLifecycleCustody(custody, nil)
	withBrokenRuntime.UseSandbox(brokenManager, nil, nil, nil)
	second, err := withBrokenRuntime.CleanupTopic(t.Context(), command)
	if err != nil {
		t.Fatalf("cleanup with failed inventory: %v", err)
	}
	if second.VMs.Code != "inventory_failed" || !slices.Equal(second.VMs.Leftovers, []string{vmID}) ||
		second.Snapshots.Code != "inventory_failed" || !slices.Equal(second.Snapshots.Leftovers, []string{snapshotID}) {
		t.Fatalf("cleanup with failed inventory = %+v", second)
	}

	manager := newRecordingSandbox()
	manager.inventory = []vm.TopicResources{{
		Topic: topic, Generation: 1, Sandbox: vmID, Snapshot: snapshotID,
	}}
	restarted := newNode(t)
	restarted.UseLifecycleCustody(custody, nil)
	restarted.UseSandbox(manager, nil, nil, nil)
	third, err := restarted.CleanupTopic(t.Context(), command)
	if err != nil {
		t.Fatalf("cleanup after restart: %v", err)
	}
	if third.VMs.Outcome != protocol.CleanupRemoved || third.Snapshots.Outcome != protocol.CleanupRemoved {
		t.Fatalf("cleanup after restart = %+v", third)
	}
	if deleted := <-manager.deletes; deleted != topic {
		t.Fatalf("deleted topic = %q, want %q", deleted, topic)
	}
}

func TestCleanupGenerationCannotDeleteTheNextGeneration(t *testing.T) {
	t.Parallel()

	topic := "tpc_cleanup_generations"
	n := newNode(t)
	manager := newRecordingSandbox()
	n.UseSandbox(manager, nil, nil, nil)
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	prepared := preparedMarks(t, n)
	output := &oplog.Store{Dir: filepath.Join(t.TempDir(), "output")}
	n.UseOperationOutput(output)

	identity1 := protocol.TopicResourceIdentity(topic, 1)
	identity2 := protocol.TopicResourceIdentity(topic, 2)
	vm1, err := vm.SandboxName(topic, 1)
	if err != nil {
		t.Fatal(err)
	}
	vm2, err := vm.SandboxName(topic, 2)
	if err != nil {
		t.Fatal(err)
	}
	manager.inventory = []vm.TopicResources{
		{Topic: topic, Generation: 1, Sandbox: vm1},
		{Topic: topic, Generation: 2, Sandbox: vm2},
	}
	for _, identity := range []string{identity1, identity2} {
		if _, err := prepared.Mark(identity, 0, []string{}, []string{}); err != nil {
			t.Fatalf("mark %s prepared: %v", identity, err)
		}
		writer, err := output.Start(identity, "op_"+identity)
		if err != nil {
			t.Fatalf("start %s output: %v", identity, err)
		}
		if err := writer.Finish(); err != nil {
			t.Fatalf("finish %s output: %v", identity, err)
		}
	}

	ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
		TopicID: topic, OperationID: "clup_generation_1", Generation: 1,
		Resources: protocol.TopicResources{
			VMs: []string{vm1}, Prepared: []string{identity1}, Output: []string{identity1},
		},
	})
	if err != nil {
		t.Fatalf("cleanup generation 1: %v", err)
	}
	if ack.VMs.Outcome != protocol.CleanupRemoved || ack.Prepared.Outcome != protocol.CleanupRemoved || ack.Output.Outcome != protocol.CleanupRemoved {
		t.Fatalf("generation 1 cleanup = %+v", ack)
	}
	if len(manager.inventory) != 1 || manager.inventory[0].Generation != 2 || manager.inventory[0].Sandbox != vm2 {
		t.Fatalf("inventory after generation 1 cleanup = %+v, want generation 2", manager.inventory)
	}
	if marked, err := prepared.Prepared(identity2); err != nil || !marked {
		t.Fatalf("generation 2 prepared state: marked %v err %v", marked, err)
	}
	if present, err := output.Present(identity2); err != nil || !present {
		t.Fatalf("generation 2 output: present %v err %v", present, err)
	}
}

// Deleting a topic mid-preparation cancels the preparation rather than queueing
// behind it.
//
// The topic's operation lock is held for the whole of a preparation, and a
// preparation includes the project image build — bounded in twenty minutes, not
// in seconds. A deletion that only took that lock would sit through the build of
// an environment nobody will ever use, and the operator who pressed Delete would
// watch a row that is already gone from the Hub go on occupying the machine.
//
// The proof is that the preparation is cancelled while it is still holding the
// lock: nothing here releases it first. That cleanup does not acknowledge until
// the preparation has finished unwinding is SBX-16.9, proven by the case above
// and not restated here — a second negative assertion about it could only be a
// wall clock, which proves nothing under load.
func TestCleanupTopicCancelsARunningPreparationRatherThanWaitingForIt(t *testing.T) {
	t.Parallel()

	topic := "tpc_deleted_mid_build"
	manager := newRecordingSandbox()
	n := newNode(t)
	n.UseSandbox(manager, catalog(t), tokenFor("clone-token"), registryFor("registry-token"))
	checkout, _ := gitSandboxCheckout(t, "# valid config\n")
	preparedMarks(t, n)
	sandboxStores(t, n)
	manager.prepareStarted = make(chan struct{})
	manager.releasePrepare = make(chan struct{})
	manager.prepareCancelled = make(chan struct{})
	releasePrepare := sync.OnceFunc(func() { close(manager.releasePrepare) })
	t.Cleanup(releasePrepare)
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)

	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topic, OperationID: "op_prepare", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets",
		Dir: checkout, ProfileHash: "profile",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept lifecycle command: %v", err)
	}
	<-manager.prepareStarted

	type cleanupResult struct {
		ack protocol.CleanupAck
		err error
	}
	result := make(chan cleanupResult, 1)
	go func() {
		ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
			TopicID: topic, OperationID: "clup_mid_build", Generation: 1,
			Resources: cleanupRaceResources(topic, 1),
		})
		result <- cleanupResult{ack: ack, err: err}
	}()

	// The whole change: the preparation hears the cancellation while it is
	// still holding the topic's operation lock, without anything releasing it.
	select {
	case <-manager.prepareCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("the deletion waited for the preparation instead of cancelling it")
	}

	releasePrepare()

	select {
	case got := <-result:
		if got.err != nil {
			t.Fatalf("cleanup topic: %v", got.err)
		}
		assertCleanupTerminal(t, got.ack)
	case <-time.After(2 * time.Second):
		t.Fatal("cleanup did not finish after the preparation ended")
	}
	if _, held := n.TopicPreparation(topic); held {
		t.Error("the deleted topic still has a preparation on this node")
	}
}
