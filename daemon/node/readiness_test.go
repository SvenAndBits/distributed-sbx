package node_test

import (
	"errors"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// These tests pin the readiness state machine a sandboxed topic moves through:
// absent -> preparing -> ready | failed. Lifecycle commands prepare; terminals
// require ready and never run on the host as a fallback.

// awaitPrep polls the node's own view of a topic's preparation until it reaches
// status, and returns the whole of it.
func awaitPrep(t *testing.T, n *node.Node, topic, status string) node.TopicPreparation {
	t.Helper()

	// The same budget every wait on the fake sandbox has: preparation runs on
	// a goroutine and this suite is parallel, so under a loaded runner the
	// phase the test is about arrives soon but not on any tight schedule.
	deadline := time.Now().Add(callBudget)
	for {
		if p, ok := n.TopicPreparation(topic); ok && p.Status == status {
			return p
		}
		if time.Now().After(deadline) {
			p, _ := n.TopicPreparation(topic)
			// Every goroutine's stack, so a timeout shows where the preparation
			// was blocked rather than only the phase it was in.
			stacks := &strings.Builder{}
			if err := pprof.Lookup("goroutine").WriteTo(stacks, 2); err != nil {
				t.Errorf("write goroutine stacks: %v", err)
			}
			t.Fatalf("preparation never reached %q; last was %+v\ngoroutines:\n%s", status, p, stacks)

			return node.TopicPreparation{}
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func acceptSandboxPreparation(t *testing.T, n *node.Node, topic, checkout string, catalogs ...*sandbox.Catalog) {
	t.Helper()

	serviceCatalog := catalog(t)
	if len(catalogs) == 1 {
		serviceCatalog = catalogs[0]
	}
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: t.TempDir()}, nil)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topic, OperationID: "opn_" + topic, Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "test-profile",
		EffectiveSandboxConfig: testSandboxStampWithCatalog(t, checkout, serviceCatalog),
	}); err != nil {
		t.Fatalf("accept preparation: %v", err)
	}
}

func TestPreparationReachesReadyWithNoTerminal(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.guestShell = hostShell{}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout := sandboxedCheckout(t)
	acceptSandboxPreparation(t, n, "tpc_ready", checkout)

	ready := awaitPrep(t, n, "tpc_ready", "ready")
	if ready.Failure != "" {
		t.Fatalf("a ready topic carries a failure: %q", ready.Failure)
	}

	if got := len(n.Terminals()); got != 0 {
		t.Fatalf("%d terminals, want a ready environment with none", got)
	}
	if got := awaitCall(t, fake.prepared); got != "tpc_ready" {
		t.Fatalf("prepared %q, want tpc_ready", got)
	}
	assertQuiet(t, fake.prepared)
	select {
	case call := <-fake.guest:
		t.Fatalf("preparation launched a process in the guest: %+v", call)
	case <-time.After(200 * time.Millisecond):
	}

	openTopicTerminal(t, n, "tpc_ready")
	if got := len(n.Terminals()); got != 1 {
		t.Fatalf("%d terminals, want the later in-guest terminal", got)
	}
}

// TestPreparationFailsWithTheSpecificError is the strict image contract's
// fail-fast: a preparation that cannot finish marks the topic failed with the
// exact cause the dialog shows.
func TestPreparationFailsWithTheSpecificError(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.prepareErr = errors.New("checking the image: the base image is missing `gh`")
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	acceptSandboxPreparation(t, n, "tpc_badimage", sandboxedCheckout(t))

	failed := awaitPrep(t, n, "tpc_badimage", "failed")
	if !strings.Contains(failed.Failure, "missing `gh`") {
		t.Fatalf("the failure did not name what the image lacks: %q", failed.Failure)
	}
}

// TestMissingPATFailsBeforePrepare: a sandboxed topic whose repo has no stored
// PAT never reaches Prepare and fails naming the repo.
func TestMissingPATFailsBeforePrepare(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	// The hub has no token for this repo.
	n.UseSandbox(fake, catalog(t), tokenFor(""), registryFor("dckr_pat_test"))

	acceptSandboxPreparation(t, n, "tpc_nopat", sandboxedCheckout(t))

	failed := awaitPrep(t, n, "tpc_nopat", "failed")
	if !strings.Contains(failed.Failure, "acme/widgets") {
		t.Fatalf("the failure did not name the repo to add a PAT for: %q", failed.Failure)
	}
	// It failed before a VM was ever asked for.
	assertQuiet(t, fake.prepared)
}

// TestTerminalsInAReadyTopicRunInGuestWithoutReprepare: once a topic is ready,
// every terminal in it runs inside the same VM immediately — no second
// preparation, and never on the host.
func TestTerminalsInAReadyTopicRunInGuestWithoutReprepare(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.guestShell = hostShell{}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout := sandboxedCheckout(t)
	completed := make(chan protocol.LifecycleProgressReport, 1)
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: t.TempDir()}, func(report protocol.LifecycleProgressReport) {
		if report.Status == protocol.OperationSucceeded || report.Status == protocol.OperationFailed {
			completed <- report
		}
	})
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_two", OperationID: "opn_tpc_two", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "test-profile",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept preparation: %v", err)
	}
	// Local prepReady precedes durable lifecycle completion; inventory
	// deliberately omits running operations. The terminal callback is published
	// only after custody completes.
	select {
	case report := <-completed:
		if report.TopicID != "tpc_two" || report.OperationID != "opn_tpc_two" || report.Generation != 1 || report.Status != protocol.OperationSucceeded {
			t.Fatalf("preparation completion = %+v", report)
		}
	case <-time.After(callBudget):
		t.Fatal("preparation did not publish a terminal lifecycle report")
	}
	if preparation, found := n.TopicPreparation("tpc_two"); !found || preparation.Status != "ready" || preparation.Failure != "" {
		t.Fatalf("completed preparation = %+v, found %v", preparation, found)
	}
	inventory := n.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{{TopicID: "tpc_two"}}})
	if len(inventory.Reports) != 1 || inventory.Reports[0].Generation != 1 || inventory.Reports[0].Outcome != protocol.OperationSucceeded || inventory.Reports[0].Evidence != protocol.LifecycleEvidenceReady {
		t.Fatalf("completed preparation inventory = %+v", inventory)
	}
	if got := len(n.Terminals()); got != 0 {
		t.Fatalf("%d terminals before any was opened, want none", got)
	}
	if got := awaitCall(t, fake.prepared); got != "tpc_two" {
		t.Fatalf("prepared %q, want tpc_two", got)
	}
	drainGuestCalls(fake)

	for range 2 {
		openTopicTerminal(t, n, "tpc_two")
		// Each went straight into the guest.
		select {
		case call := <-fake.guest:
			if call.topic != "tpc_two" {
				t.Fatalf("terminal guest wrapper topic %q, want tpc_two", call.topic)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("the terminal did not go through the guest wrapper")
		}
	}

	// No re-preparation: the VM is a topic's.
	assertQuiet(t, fake.prepared)
	if got := len(n.Terminals()); got != 2 {
		t.Fatalf("%d terminals, want both in-guest terminals", got)
	}
}

func TestTerminalFinalFenceRejectsARecreatedGeneration(t *testing.T) {
	fake := newRecordingSandbox()
	fake.guestShell = hostShell{}
	fake.guestArgvStarted = make(chan struct{})
	fake.releaseGuestArgv = make(chan struct{})
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, n)
	sandboxStores(t, n)
	checkout := sandboxedCheckout(t)
	acceptSandboxPreparation(t, n, "tpc_race", checkout)
	awaitPrep(t, n, "tpc_race", "ready")

	drainGuestCalls(fake)
	created := make(chan error, 1)
	go func() {
		_, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_race", Shells: shellsOf("/bin/sh", "-l")})
		created <- err
	}()
	<-fake.guestArgvStarted
	if err := n.HardResetTopic(hardResetCommand(t, "tpc_race", checkout)); err != nil {
		t.Fatalf("replace the environment: %v", err)
	}
	close(fake.releaseGuestArgv)
	if err := <-created; err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("terminal crossing recreate = %v, want a readiness refusal", err)
	}
	if len(n.Terminals()) != 0 {
		t.Fatal("the delayed old-generation terminal was published")
	}
}
