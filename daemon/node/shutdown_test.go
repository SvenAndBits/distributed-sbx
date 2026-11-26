package node_test

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/protocol"
)

// shutdownSandbox is the recording fake with an Archive that waits until
// every topic's Archive has begun, which only a parallel stop reaches, and a
// set of topics whose guest never shuts down.
type shutdownSandbox struct {
	*recordingSandbox
	begun sync.WaitGroup
	hangs map[string]bool
}

func (s *shutdownSandbox) Archive(ctx context.Context, topic string, generation uint64) error {
	s.begun.Done()
	if s.hangs[topic] {
		<-ctx.Done()
		return ctx.Err()
	}
	waited := make(chan struct{})
	go func() {
		s.begun.Wait()
		close(waited)
	}()
	select {
	case <-waited:
	case <-ctx.Done():
		return errors.New("the other topics' stops never began: the stop is not parallel")
	}
	return s.recordingSandbox.Archive(ctx, topic, generation)
}

// shutdownNode is a restarted node holding topics ready, with lifecycle
// custody for each and its idle-stop reports captured.
func shutdownNode(t *testing.T, cfg node.Config, fake *shutdownSandbox, topics []string) (*node.Node, chan protocol.LifecycleIdleStopReport) {
	t.Helper()
	n := nodeWith(t, cfg)
	fake.reconcileTopics = topics
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, n, topics...)
	if err := n.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	for _, topic := range topics {
		awaitPrep(t, n, topic, "ready")
		operation := "opn_ready_" + topic
		if err := store.Accept(topic, node.Acceptance{
			OperationID: operation, Kind: string(protocol.OperationPrepare), Generation: 1,
			Daemon: n.InstanceID(), AcceptedAt: time.Now(),
		}); err != nil {
			t.Fatalf("accept lifecycle: %v", err)
		}
		if err := store.Run(topic, operation); err != nil {
			t.Fatalf("run lifecycle: %v", err)
		}
		if err := store.Complete(topic, node.LastApplied{
			OperationID: operation, Generation: 1,
			Outcome: string(protocol.OperationSucceeded), AppliedAt: time.Now(),
		}); err != nil {
			t.Fatalf("complete lifecycle: %v", err)
		}
	}
	n.UseLifecycleCustody(store, nil)
	reports := make(chan protocol.LifecycleIdleStopReport, len(topics))
	n.UseLifecycleIdleStopReporting(func(report protocol.LifecycleIdleStopReport) { reports <- report })
	return n, reports
}

// TestStopSandboxesStopsAndReportsEveryReadyTopicInParallel is the node's
// service stop: every ready VM is stopped and snapshotted through the archive
// seam, all at once, and each topic is reported stopped to the hub, which
// shows it with Start.
func TestStopSandboxesStopsAndReportsEveryReadyTopicInParallel(t *testing.T) {
	t.Parallel()

	topics := []string{"tpc_shutdown_a", "tpc_shutdown_b", "tpc_shutdown_c"}
	fake := &shutdownSandbox{recordingSandbox: newRecordingSandbox()}
	fake.begun.Add(len(topics))
	n, reports := shutdownNode(t, node.Config{}, fake, topics)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	n.StopSandboxes(ctx)
	if err := ctx.Err(); err != nil {
		t.Fatalf("StopSandboxes ran out its budget: %v", err)
	}

	var reported []string
	for range topics {
		select {
		case report := <-reports:
			if report.Generation != 1 || report.ObservedOperationID != "opn_ready_"+report.TopicID || report.Daemon != n.InstanceID() {
				t.Fatalf("idle-stop report = %+v", report)
			}
			reported = append(reported, report.TopicID)
		default:
			t.Fatalf("reported %v of %v", reported, topics)
		}
	}
	slices.Sort(reported)
	if !slices.Equal(reported, topics) {
		t.Fatalf("reported %v, want %v", reported, topics)
	}
	for _, topic := range topics {
		if preparation, ok := n.TopicPreparation(topic); !ok || preparation.Status != "archived" {
			t.Fatalf("%s is %+v after the stop, want archived", topic, preparation)
		}
	}
	assertQuiet(t, fake.deletes)
}

// TestStopSandboxesLeavesAVMThatDoesNotStopInTime is the guest that does not
// shut down within the budget: the node gives up on it when the budget ends,
// reports nothing for it, and the other topics are stopped as usual. The
// service manager kills the VM; the next start reports it stopped from its
// prepared mark (TestReconcileReportsAPreparedStoppedVMAsStopped).
func TestStopSandboxesLeavesAVMThatDoesNotStopInTime(t *testing.T) {
	t.Parallel()

	topics := []string{"tpc_stops", "tpc_hangs"}
	fake := &shutdownSandbox{recordingSandbox: newRecordingSandbox(), hangs: map[string]bool{"tpc_hangs": true}}
	fake.begun.Add(len(topics))
	said := &logSink{}
	n, reports := shutdownNode(t, node.Config{Logger: slog.New(slog.NewTextHandler(said, nil))}, fake, topics)

	const budget = 200 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()
	started := time.Now()
	n.StopSandboxes(ctx)
	if took := time.Since(started); took > 10*budget {
		t.Fatalf("StopSandboxes took %v with a budget of %v", took, budget)
	}

	select {
	case report := <-reports:
		if report.TopicID != "tpc_stops" {
			t.Fatalf("reported %+v, want only tpc_stops", report)
		}
	default:
		t.Fatal("the topic that stopped was not reported")
	}
	assertQuiet(t, reports)
	if preparation, ok := n.TopicPreparation("tpc_stops"); !ok || preparation.Status != "archived" {
		t.Fatalf("tpc_stops is %+v, want archived", preparation)
	}
	if preparation, ok := n.TopicPreparation("tpc_hangs"); !ok || preparation.Status != "ready" {
		t.Fatalf("tpc_hangs is %+v, want ready: nothing proved it stopped", preparation)
	}
	// The summary counts what the stop did, not what it attempted.
	if logged := said.String(); !strings.Contains(logged, "stopped=1 left=1") || strings.Contains(logged, "sandbox VMs stopped before the node exits") {
		t.Fatalf("stop summary does not say one VM stopped and one was left:\n%s", logged)
	}
}

// TestLifecycleCommandsAreNotTakenWhileSandboxesStop pins the refusal that
// keeps an exiting node from booting a VM: a command that arrives after the
// stop began gets ErrStopping, which the API turns into no answer, so the hub
// delivers it again after the node is back.
func TestLifecycleCommandsAreNotTakenWhileSandboxesStop(t *testing.T) {
	t.Parallel()

	fake := &shutdownSandbox{recordingSandbox: newRecordingSandbox()}
	n, _ := shutdownNode(t, node.Config{}, fake, nil)
	n.StopSandboxes(t.Context())

	err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_late", OperationID: "opn_late", Kind: protocol.OperationRestart, Generation: 1,
	})
	if !errors.Is(err, node.ErrStopping) {
		t.Fatalf("AcceptLifecycleCommand during shutdown = %v, want ErrStopping", err)
	}
}

// TestStopSandboxesStopsATopicThatBecomesReadyWhileItRuns is a Restart in
// flight when the node starts stopping: the topic is not ready when the stop
// begins, and its VM boots while the stop runs. The stop waits for the
// Restart, then stops and snapshots the VM it booted, instead of leaving it
// for the service manager to kill.
func TestStopSandboxesStopsATopicThatBecomesReadyWhileItRuns(t *testing.T) {
	t.Parallel()

	const topic = "tpc_restarting"
	fake := newRecordingSandbox()
	n, timeline, _, checkout := readyLifecycleNode(t, topic, fake)
	fake.softStarted = make(chan struct{})
	fake.releaseSoft = make(chan struct{})
	if err := n.AcceptLifecycleCommand(restartCommand(t, topic, checkout)); err != nil {
		t.Fatalf("AcceptLifecycleCommand: %v", err)
	}
	<-fake.softStarted
	if preparation, ok := n.TopicPreparation(topic); !ok || preparation.Status == "ready" {
		t.Fatalf("%s is %+v while its Restart boots, want not ready", topic, preparation)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		n.StopSandboxes(ctx)
		close(stopped)
	}()
	// The Restart that was accepted before the stop began still finishes.
	close(fake.releaseSoft)
	if report := awaitCall(t, timeline.terminals); report.Status != protocol.OperationSucceeded {
		t.Fatalf("restart = %+v, want succeeded", report)
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatalf("StopSandboxes ran out its budget: %v", ctx.Err())
	}
	if archived := awaitCall(t, fake.archives); archived != topic {
		t.Fatalf("archived %s, want %s", archived, topic)
	}
	if preparation, ok := n.TopicPreparation(topic); !ok || preparation.Status != "archived" {
		t.Fatalf("%s is %+v after the stop, want archived", topic, preparation)
	}
}

// TestStopSandboxesWaitsForACommandThatHasNotTakenItsOperationLock is a
// Restart the node registered before the stop began but whose goroutine has
// not yet taken the topic's operation lock. The stop must not take the lock
// first, archive the still-ready VM and leave: the Restart would then boot a
// VM that nothing stops. It waits for the Restart, then stops the VM the
// Restart booted.
func TestStopSandboxesWaitsForACommandThatHasNotTakenItsOperationLock(t *testing.T) {
	t.Parallel()

	const topic = "tpc_registered"
	fake := newRecordingSandbox()
	n, timeline, _, checkout := readyLifecycleNode(t, topic, fake)
	beforeLock := make(chan struct{})
	proceed := make(chan struct{})
	waiting := make(chan struct{}, 1)
	n.SetLifecycleSeams(func(string) {
		close(beforeLock)
		<-proceed
	}, func(string) {
		select {
		case waiting <- struct{}{}:
		default:
		}
	})
	if err := n.AcceptLifecycleCommand(restartCommand(t, topic, checkout)); err != nil {
		t.Fatalf("AcceptLifecycleCommand: %v", err)
	}
	<-beforeLock

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		n.StopSandboxes(ctx)
		close(stopped)
	}()
	// The stop either waits for the registered Restart or, without that
	// wait, returns before the Restart takes its lock.
	select {
	case <-waiting:
	case <-stopped:
	case <-ctx.Done():
		t.Fatalf("StopSandboxes neither waited nor returned: %v", ctx.Err())
	}
	close(proceed)
	if report := awaitCall(t, timeline.terminals); report.Status != protocol.OperationSucceeded {
		t.Fatalf("restart = %+v, want succeeded", report)
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatalf("StopSandboxes ran out its budget: %v", ctx.Err())
	}
	select {
	case reset := <-fake.softResets:
		if reset != topic {
			t.Fatalf("soft reset %s, want %s", reset, topic)
		}
	default:
		t.Fatal("the Restart had not replaced the VM when StopSandboxes returned")
	}
	if archived := awaitCall(t, fake.archives); archived != topic {
		t.Fatalf("archived %s, want %s", archived, topic)
	}
	if preparation, ok := n.TopicPreparation(topic); !ok || preparation.Status != "archived" {
		t.Fatalf("%s is %+v after the stop, want archived: the VM the Restart booted was left running", topic, preparation)
	}
}
