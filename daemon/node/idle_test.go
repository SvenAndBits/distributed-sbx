package node_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The idle detector's clock is injected: every test below drives
// SweepIdleSandboxes with times of its own and never sleeps toward a
// threshold.

const idleThreshold = 2 * time.Hour

// errArchiveRefused stands in for a snapshot the runtime would not take.
var errArchiveRefused = errors.New("the runtime refused the snapshot")

// reconciledNode is a node holding one ready sandboxed topic with no open
// terminals — the restart shape, and the simplest topic that can idle.
func reconciledNode(t *testing.T, fake *recordingSandbox, topic string) *node.Node {
	t.Helper()
	return reconciledIdleNode(t, fake, topic, node.Config{})
}

func reconciledIdleNode(t *testing.T, fake *recordingSandbox, topic string, cfg node.Config) *node.Node {
	t.Helper()
	n := nodeWith(t, cfg)
	fake.reconcileTopics = []string{topic}
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	// This topic's preparation finished before the restart, which is what lets
	// reconciliation call it ready rather than unfinished.
	preparedMarks(t, n, topic)
	if err := n.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}
	awaitPrep(t, n, topic, "ready")

	return n
}

func captureIdleStops(t *testing.T, n *node.Node, topic string, generation uint64) <-chan protocol.LifecycleIdleStopReport {
	t.Helper()
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	if err := store.Accept(topic, node.Acceptance{
		OperationID: "opn_ready", Kind: string(protocol.OperationPrepare), Generation: generation,
		Daemon: n.InstanceID(), AcceptedAt: time.Now(),
	}); err != nil {
		t.Fatalf("accept lifecycle: %v", err)
	}
	if err := store.Run(topic, "opn_ready"); err != nil {
		t.Fatalf("run lifecycle: %v", err)
	}
	if err := store.Complete(topic, node.LastApplied{
		OperationID: "opn_ready", Generation: generation,
		Outcome: string(protocol.OperationSucceeded), AppliedAt: time.Now(),
	}); err != nil {
		t.Fatalf("complete lifecycle: %v", err)
	}
	n.UseLifecycleCustody(store, nil)
	reports := make(chan protocol.LifecycleIdleStopReport, 1)
	n.UseLifecycleIdleStopReporting(func(report protocol.LifecycleIdleStopReport) { reports <- report })
	return reports
}

// TestIdleTopicIsArchivedAfterTheThreshold is SBX-17's idle stop: a ready
// topic with nobody in it is stopped and snapshotted once its quiet outlasts
// the threshold — and not a sweep earlier.
func TestIdleTopicIsArchivedAfterTheThreshold(t *testing.T) {
	t.Parallel()

	const topic = "tpc_idle"
	fake := newRecordingSandbox()
	n := reconciledNode(t, fake, topic)
	reports := captureIdleStops(t, n, topic, 4)

	t0 := time.Now()
	// The first sweep stamps the quiet; nothing is archived yet.
	n.SweepIdleSandboxes(t.Context(), t0, idleThreshold)
	assertQuiet(t, fake.archives)

	// Just under the threshold: still nothing.
	n.SweepIdleSandboxes(t.Context(), t0.Add(idleThreshold-time.Minute), idleThreshold)
	assertQuiet(t, fake.archives)

	// At the threshold: stop and snapshot, through the archive seam, and the
	// topic reads archived — never deleted.
	n.SweepIdleSandboxes(t.Context(), t0.Add(idleThreshold), idleThreshold)
	if got := awaitCall(t, fake.archives); got != topic {
		t.Fatalf("archived %q, want %s", got, topic)
	}
	awaitPrep(t, n, topic, "archived")
	select {
	case report := <-reports:
		if report.TopicID != topic || report.Daemon != n.InstanceID() || report.Seq != 1 || report.Generation != 4 ||
			report.ObservedOperationID != "opn_ready" {
			t.Fatalf("idle-stop report = %+v", report)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the successful archive was not reported")
	}
	assertQuiet(t, fake.deletes)
}

func TestCleanupTopicWaitsForRunningIdleStopAndRemovesTheSnapshot(t *testing.T) {
	const topic = "tpc_idle_cleanup_race"
	fake := newRecordingSandbox()
	n := reconciledNode(t, fake, topic)
	seedCleanupResources(t, n, topic, 1)
	captureIdleStops(t, n, topic, 1)
	fake.inventory = []vm.TopicResources{{
		Topic: topic, Generation: 1, Sandbox: protocol.SandboxResourceIdentity(topic, 1),
	}}
	fake.archiveStarted = make(chan string, 1)
	fake.releaseArchive = make(chan struct{})
	fake.onArchive = func(string) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.inventory = []vm.TopicResources{{
			Topic: topic, Generation: 1, Snapshot: protocol.SandboxResourceIdentity(topic, 1),
		}}
	}

	t0 := time.Now()
	n.SweepIdleSandboxes(t.Context(), t0, idleThreshold)
	swept := make(chan struct{})
	go func() {
		n.SweepIdleSandboxes(t.Context(), t0.Add(idleThreshold), idleThreshold)
		close(swept)
	}()
	select {
	case <-fake.archiveStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("idle stop did not reach archive")
	}

	type cleanupResult struct {
		ack protocol.CleanupAck
		err error
	}
	result := make(chan cleanupResult, 1)
	go func() {
		ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
			TopicID: topic, OperationID: "clup_idle", Generation: 1,
			Resources: cleanupRaceResources(topic, 1),
		})
		result <- cleanupResult{ack: ack, err: err}
	}()
	select {
	case early := <-result:
		t.Fatalf("cleanup finished before idle stop: ack %+v err %v", early.ack, early.err)
	case <-time.After(50 * time.Millisecond):
	}
	close(fake.releaseArchive)

	select {
	case got := <-result:
		if got.err != nil {
			t.Fatalf("cleanup topic: %v", got.err)
		}
		assertCleanupTerminal(t, got.ack)
		assertCleanupRemovedSeeded(t, got.ack)
		if got.ack.Snapshots.Outcome != protocol.CleanupRemoved {
			t.Fatalf("snapshot cleanup = %+v, want removed", got.ack.Snapshots)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cleanup did not finish after idle stop")
	}
	select {
	case <-swept:
	case <-time.After(2 * time.Second):
		t.Fatal("idle sweep did not finish")
	}
	if fake.isReady(topic, 1) {
		t.Fatal("idle-stopped generation remained ready after cleanup")
	}
	inventory, err := fake.Inventory(t.Context())
	if err != nil || len(inventory) != 0 {
		t.Fatalf("inventory after cleanup = %+v, err %v", inventory, err)
	}
}

func TestIdleStopCapturesTheObservedOperationBeforeArchive(t *testing.T) {
	const topic = "tpc_idle_observation"
	fake := newRecordingSandbox()
	n := reconciledNode(t, fake, topic)
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	if err := store.Accept(topic, node.Acceptance{
		OperationID: "opn_ready", Kind: string(protocol.OperationPrepare), Generation: 4,
		Daemon: n.InstanceID(), AcceptedAt: time.Now(),
	}); err != nil {
		t.Fatalf("accept ready operation: %v", err)
	}
	if err := store.Complete(topic, node.LastApplied{
		OperationID: "opn_ready", Generation: 4,
		Outcome: string(protocol.OperationSucceeded), AppliedAt: time.Now(),
	}); err != nil {
		t.Fatalf("complete ready operation: %v", err)
	}
	reports := make(chan protocol.LifecycleIdleStopReport, 1)
	n.UseLifecycleCustody(store, nil)
	n.UseLifecycleIdleStopReporting(func(report protocol.LifecycleIdleStopReport) { reports <- report })

	// Archive runs after the prep claim releases its locks. Move the
	// store forward at that seam: the report must retain what the claim saw,
	// not read the newer operation after the manager returns.
	fake.onArchive = func(string) {
		if err := store.Accept(topic, node.Acceptance{
			OperationID: "opn_later", Kind: string(protocol.OperationRestart), Generation: 4,
			Daemon: n.InstanceID(), AcceptedAt: time.Now(),
		}); err != nil {
			t.Fatalf("accept later operation: %v", err)
		}
		if err := store.Complete(topic, node.LastApplied{
			OperationID: "opn_later", Generation: 4,
			Outcome: string(protocol.OperationSucceeded), AppliedAt: time.Now(),
		}); err != nil {
			t.Fatalf("complete later operation: %v", err)
		}
	}
	t0 := time.Now()
	n.SweepIdleSandboxes(t.Context(), t0, idleThreshold)
	n.SweepIdleSandboxes(t.Context(), t0.Add(idleThreshold), idleThreshold)

	select {
	case report := <-reports:
		if report.ObservedOperationID != "opn_ready" || report.Generation != 4 {
			t.Fatalf("captured idle-stop observation = %+v", report)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the successful archive was not reported")
	}
}

// TestABusyTopicNeverIdles: an open terminal holds the VM open however long
// the wall clock says, and the quiet clock starts only once the terminal closes.
func TestABusyTopicNeverIdles(t *testing.T) {
	t.Parallel()

	const topic = "tpc_busy"
	fake := newRecordingSandbox()
	fake.guestShell = hostShell{}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, topic, checkout)
	term := openTopicTerminal(t, n, topic)
	awaitPrep(t, n, topic, "ready")

	t0 := time.Now()
	n.SweepIdleSandboxes(t.Context(), t0, idleThreshold)
	n.SweepIdleSandboxes(t.Context(), t0.Add(3*idleThreshold), idleThreshold)
	assertQuiet(t, fake.archives)

	// The terminal closes; the quiet is stamped from the next sweep, not from
	// when the wall clock says the topic was born.
	if err := n.CloseTerminal(term.ID, true); err != nil {
		t.Fatalf("CloseTerminal: %v", err)
	}

	t1 := t0.Add(3 * idleThreshold)
	n.SweepIdleSandboxes(t.Context(), t1, idleThreshold)
	n.SweepIdleSandboxes(t.Context(), t1.Add(idleThreshold-time.Minute), idleThreshold)
	assertQuiet(t, fake.archives)
	n.SweepIdleSandboxes(t.Context(), t1.Add(idleThreshold), idleThreshold)
	if got := awaitCall(t, fake.archives); got != topic {
		t.Fatalf("archived %q, want %s", got, topic)
	}
}

// TestIdleStopFailureRetriesAndDeletesNothing: an archive that fails leaves
// the topic ready, deletes nothing, and the next sweep tries again.
func TestIdleStopFailureRetriesAndDeletesNothing(t *testing.T) {
	t.Parallel()

	const topic = "tpc_idle_retry"
	fake := newRecordingSandbox()
	fake.archiveErr = errArchiveRefused
	n := reconciledNode(t, fake, topic)
	reports := captureIdleStops(t, n, topic, 2)

	t0 := time.Now()
	n.SweepIdleSandboxes(t.Context(), t0, idleThreshold)
	n.SweepIdleSandboxes(t.Context(), t0.Add(idleThreshold), idleThreshold)
	assertQuiet(t, fake.archives)
	assertQuiet(t, fake.deletes)
	awaitPrep(t, n, topic, "ready")
	select {
	case report := <-reports:
		t.Fatalf("failed archive reported an idle stop: %+v", report)
	default:
	}

	fake.archiveErr = nil
	n.SweepIdleSandboxes(t.Context(), t0.Add(idleThreshold+time.Minute), idleThreshold)
	if got := awaitCall(t, fake.archives); got != topic {
		t.Fatalf("archived %q, want %s", got, topic)
	}
	awaitPrep(t, n, topic, "archived")
	select {
	case report := <-reports:
		if report.Seq != 1 || report.Generation != 2 || report.ObservedOperationID != "opn_ready" {
			t.Fatalf("retry report = %+v", report)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the successful retry was not reported")
	}
}

func TestIdleStopClaimRefusesTerminalsAndFailureRestoresReady(t *testing.T) {
	const topic = "tpc_idle_claim"
	fake := newRecordingSandbox()
	fake.guestShell = hostShell{}
	fake.archiveErr = errArchiveRefused
	fake.archiveStarted = make(chan string, 1)
	fake.releaseArchive = make(chan struct{})
	n := reconciledNode(t, fake, topic)
	fake.markReady(topic, 1)
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: t.TempDir()}, nil)
	checkout := sandboxedCheckout(t)
	n.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{{TopicID: topic, Generation: 1, Dir: checkout, EffectiveSandboxConfig: testSandboxStamp(t, checkout)}}})

	t0 := time.Now()
	n.SweepIdleSandboxes(t.Context(), t0, idleThreshold)
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.SweepIdleSandboxes(t.Context(), t0.Add(idleThreshold), idleThreshold)
	}()
	if got := awaitCall(t, fake.archiveStarted); got != topic {
		t.Fatalf("archive claim = %q, want %s", got, topic)
	}

	if _, err := n.OpenTerminal(protocol.TerminalOpenCommand{
		TopicID: topic, Shells: shellsOf("/bin/sh", "-l"),
	}); !errors.Is(err, node.ErrInvalid) || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("terminal after idle-stop claim = %v, want not-ready refusal", err)
	}
	if got := len(n.TopicTerminals(topic)); got != 0 {
		t.Fatalf("%d terminals after idle-stop claim, want none", got)
	}

	close(fake.releaseArchive)
	<-done
	awaitPrep(t, n, topic, "ready")
	openTopicTerminal(t, n, topic)
}

func TestIdleStopClaimRefusesATerminalResolvedBeforeTheClaim(t *testing.T) {
	const topic = "tpc_idle_terminal_claim"
	fake := newRecordingSandbox()
	fake.guestShell = hostShell{}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, topic, checkout)
	awaitPrep(t, n, topic, "ready")
	drainPreparation(t, fake)
	<-fake.prepared

	// Pause after the manager resolves a runnable guest command but before the
	// node's final readiness fence. The topic is idle while the terminal open
	// is in that gap.
	fake.guestArgvStarted = make(chan struct{})
	fake.releaseGuestArgv = make(chan struct{})
	opened := make(chan error, 1)
	go func() {
		_, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: topic, Shells: shellsOf("/bin/sh", "-l")})
		opened <- err
	}()
	<-fake.guestArgvStarted

	fake.archiveStarted = make(chan string, 1)
	fake.releaseArchive = make(chan struct{})
	t0 := time.Now()
	n.SweepIdleSandboxes(t.Context(), t0, idleThreshold)
	archived := make(chan struct{})
	go func() {
		defer close(archived)
		n.SweepIdleSandboxes(t.Context(), t0.Add(idleThreshold), idleThreshold)
	}()
	if got := awaitCall(t, fake.archiveStarted); got != topic {
		t.Fatalf("archive claim = %q, want %s", got, topic)
	}

	close(fake.releaseGuestArgv)
	if err := <-opened; !errors.Is(err, node.ErrInvalid) || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("terminal after idle-stop claim = %v, want not-ready refusal", err)
	}

	close(fake.releaseArchive)
	<-archived
	awaitPrep(t, n, topic, "archived")
}

// A terminal cannot restore an archived environment. The hub must send an
// explicit lifecycle command before the next terminal can open.
func TestNextAttachRefusesAnIdleStoppedTopic(t *testing.T) {
	t.Parallel()

	const topic = "tpc_idle_restore"
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout, _ := gitSandboxCheckout(t, "# the config the topic was born with\n")
	prepareSandboxLifecycle(t, n, topic, checkout)
	awaitPrep(t, n, topic, "ready")
	drainPreparation(t, fake)
	<-fake.prepared
	n.UseSandboxDiagnostics(loggingAt(protocol.SandboxLogTrace))

	t0 := time.Now()
	n.SweepIdleSandboxes(t.Context(), t0, idleThreshold)
	n.SweepIdleSandboxes(t.Context(), t0.Add(idleThreshold), idleThreshold)
	if got := awaitCall(t, fake.archives); got != topic {
		t.Fatalf("archived %q, want %s", got, topic)
	}
	awaitPrep(t, n, topic, "archived")

	_, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: topic, Shells: shellsOf("/bin/sh", "-l")})
	if !errors.Is(err, node.ErrInvalid) || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("OpenTerminal = %v, want the archived environment refused as not ready", err)
	}
	awaitPrep(t, n, topic, "archived")
	assertQuiet(t, fake.softResets)
	assertQuiet(t, fake.prepared)
	assertQuiet(t, fake.deletes)
}

// An archived topic remains archived across a daemon restart. Opening a
// terminal cannot consume the snapshot or prepare a replacement.
//
// The topic's prepared mark survives the archive too: it describes the disk the
// snapshot holds, and the archive did not touch that disk.
func TestAnArchivedTopicSurvivesARestartAndStillRefusesAttach(t *testing.T) {
	t.Parallel()

	const topic = "tpc_idle_restart"
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	marks := preparedMarks(t, n)

	checkout, _ := gitSandboxCheckout(t, "# the config the topic was born with\n")
	prepareSandboxLifecycle(t, n, topic, checkout)
	awaitPrep(t, n, topic, "ready")
	drainPreparation(t, fake)
	<-fake.prepared
	if marked, err := marks.Prepared(protocol.TopicResourceIdentity(topic, 1)); err != nil || !marked {
		t.Fatalf("the finished preparation is marked = %v, %v; want true", marked, err)
	}

	t0 := time.Now()
	n.SweepIdleSandboxes(t.Context(), t0, idleThreshold)
	n.SweepIdleSandboxes(t.Context(), t0.Add(idleThreshold), idleThreshold)
	if got := awaitCall(t, fake.archives); got != topic {
		t.Fatalf("archived %q, want %s", got, topic)
	}
	awaitPrep(t, n, topic, "archived")
	// The archive stopped the VM and wrote its disk to the snapshot. The mark
	// describes that disk, so it stands.
	if marked, err := marks.Prepared(protocol.TopicResourceIdentity(topic, 1)); err != nil || !marked {
		t.Fatalf("after the archive the mark reads %v, %v; want it still standing", marked, err)
	}

	// The daemon restarts. All the machine holds for this topic is the
	// snapshot, and that is what the manager reports.
	restarted := nodeWith(t, node.Config{})
	fake.reconcileArchived = []string{topic}
	restarted.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	restarted.UseSandboxPreparations(marks)
	if err := restarted.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}
	awaitPrep(t, restarted, topic, "archived")

	_, err := restarted.OpenTerminal(protocol.TerminalOpenCommand{TopicID: topic, Shells: shellsOf("/bin/sh", "-l")})
	if !errors.Is(err, node.ErrInvalid) || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("OpenTerminal = %v, want the archived environment refused as not ready", err)
	}
	awaitPrep(t, restarted, topic, "archived")
	assertQuiet(t, fake.softResets)
	assertQuiet(t, fake.prepared)
	assertQuiet(t, fake.deletes)
}

// TestALiveTerminalBlocksIdleStop: the terminal alone holds the VM open. Only
// once the terminal closes does the quiet clock run.
func TestALiveTerminalBlocksIdleStop(t *testing.T) {
	t.Parallel()

	const topic = "tpc_terminal_holds"
	fake := newRecordingSandbox()
	fake.guestShell = hostShell{}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, topic, checkout)
	awaitPrep(t, n, topic, "ready")

	term, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: topic, Shells: shellsOf("/bin/sh", "-l")})
	if err != nil {
		t.Fatalf("OpenTerminal: %v", err)
	}

	t0 := time.Now()
	n.SweepIdleSandboxes(t.Context(), t0, idleThreshold)
	n.SweepIdleSandboxes(t.Context(), t0.Add(3*idleThreshold), idleThreshold)
	assertQuiet(t, fake.archives)
	awaitPrep(t, n, topic, "ready")

	// The shell closes; from the next sweep the quiet is real, and the
	// threshold later the topic archives.
	if err := n.CloseTerminal(term.ID, true); err != nil {
		t.Fatalf("CloseTerminal: %v", err)
	}
	t1 := t0.Add(3 * idleThreshold)
	n.SweepIdleSandboxes(t.Context(), t1, idleThreshold)
	assertQuiet(t, fake.archives)
	n.SweepIdleSandboxes(t.Context(), t1.Add(idleThreshold), idleThreshold)
	if got := awaitCall(t, fake.archives); got != topic {
		t.Fatalf("archived %q, want %s", got, topic)
	}
}

// TestATerminalArrivingBetweenStampAndArchiveWinsTheRace: the sweep computes
// what is due, releases the locks, and only then stops VMs — so a terminal
// opened in a due topic in that window must be seen by the last-word recheck
// and the stop skipped. The first topic's archive is gated to hold
// the sweep exactly in that window.
func TestATerminalArrivingBetweenStampAndArchiveWinsTheRace(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.guestShell = hostShell{}
	fake.archiveStarted = make(chan string, 1)
	fake.releaseArchive = make(chan struct{})
	fake.wrap = func(_ string, argv []string, _ string) ([]string, bool) { return argv, true }

	n := nodeWith(t, node.Config{})
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: t.TempDir()}, nil)
	topics := []string{"tpc_race_a", "tpc_race_b"}
	fake.reconcileTopics = topics
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	// Both preparations finished before the restart: only a ready topic idles,
	// and only a marked one comes back ready.
	preparedMarks(t, n, topics...)
	if err := n.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}

	checkout := sandboxedCheckout(t)
	for _, topic := range topics {
		n.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{{TopicID: topic, Generation: 1, Dir: checkout, EffectiveSandboxConfig: testSandboxStamp(t, checkout)}}})
	}

	t0 := time.Now()
	n.SweepIdleSandboxes(t.Context(), t0, idleThreshold)

	swept := make(chan struct{})
	go func() {
		defer close(swept)
		n.SweepIdleSandboxes(t.Context(), t0.Add(idleThreshold), idleThreshold)
	}()

	// The sweep is now stopped inside the first topic's archive, its locks
	// released — exactly the window the recheck exists for. A terminal opens
	// in the other topic before the sweep reaches it.
	first := awaitCall(t, fake.archiveStarted)
	var other string
	for _, topic := range topics {
		if topic != first {
			other = topic
		}
	}
	openTopicTerminal(t, n, other)
	close(fake.releaseArchive)
	<-swept

	// The first topic archived; the re-attached one was skipped, is still
	// ready, and its quiet clock starts over — another threshold of silence
	// would be needed even if the terminal closed now.
	if got := awaitCall(t, fake.archives); got != first {
		t.Fatalf("archived %q, want %s", got, first)
	}
	assertQuiet(t, fake.archives)
	awaitPrep(t, n, other, "ready")
}
