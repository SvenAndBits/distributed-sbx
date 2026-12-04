package node

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

func TestSSHReconcileCancellationAbandonsOperationLock(t *testing.T) {
	p := &sandboxPrep{generation: 7, status: prepReady}
	n := &Node{prep: map[string]*sandboxPrep{"topic": p}}
	operation := n.topicOperation("topic")
	operation.Lock()
	defer operation.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); n.ReconcileSSH(ctx) }()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SSH reconciliation waited for setup after cancellation")
	}
}

func TestSSHReattachPreservesBootAcrossRelayMaintenance(t *testing.T) {
	for _, outcome := range []string{"succeeded", "failed", "interrupted"} {
		t.Run(outcome, func(t *testing.T) {
			dir := t.TempDir()
			custody := &AcceptanceStore{Dir: dir}
			if err := custody.Accept("topic", Acceptance{OperationID: "boot", Kind: "prepare", Generation: 7, Revision: 1, Daemon: "old-node"}); err != nil {
				t.Fatal(err)
			}
			if err := custody.Complete("topic", LastApplied{OperationID: "boot", Generation: 7, Revision: 1, Outcome: "succeeded"}); err != nil {
				t.Fatal(err)
			}
			if err := custody.Accept("topic", Acceptance{OperationID: "maintenance", Kind: "rearm-relay", Generation: 7, Revision: 2, Daemon: "old-node"}); err != nil {
				t.Fatal(err)
			}
			if err := custody.Run("topic", "maintenance"); err != nil {
				t.Fatal(err)
			}
			if outcome != "interrupted" {
				last := LastApplied{OperationID: "maintenance", Generation: 7, Revision: 2, Outcome: outcome}
				if outcome == "failed" {
					last.Retained = "ready"
				}
				if err := custody.Complete("topic", last); err != nil {
					t.Fatal(err)
				}
			}
			// A replacement node reads the real custody file, then passes the
			// retained operation into the production SSH application selector.
			restarted := &Node{lifecycle: &lifecycleCustody{store: &AcceptanceStore{Dir: dir}}}
			operation, err := restarted.sshReconcileOperation("topic", 7)
			if err != nil || operation != "boot" {
				t.Fatalf("boot lost after %s maintenance: %q, %v", outcome, operation, err)
			}
			state := sshkeys.TopicState{Epoch: 1, Applied: &sshkeys.Application{Binding: sshkeys.Binding{OperationID: "boot", Generation: 7, Epoch: 1, Revision: 1, BootID: "guest-boot"}, Snapshot: sshkeys.Snapshot{Revision: 1, Keys: []sshkeys.Key{}, KnownHosts: sshkeys.BundledKnownHosts()}}}
			if _, err := selectSSHApplication(state, 7, operation, true); err != nil {
				t.Fatalf("SSH reattachment refused: %v", err)
			}
			state.Applied.Binding.OperationID = "another-boot"
			if _, err := selectSSHApplication(state, 7, operation, true); err == nil {
				t.Fatal("maintenance granted a different boot")
			}
		})
	}
}

func TestSSHReconcileCancellationAbandonsOuterLock(t *testing.T) {
	n := &Node{}
	n.sshReconcileMu.Lock()
	defer n.sshReconcileMu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); n.ReconcileSSH(ctx) }()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled SSH pass waited for another pass")
	}
}

func TestBeginShutdownCancelsSetupBeforeWorkerJoin(t *testing.T) {
	setup, cancelSetup := context.WithCancel(t.Context())
	defer cancelSetup()
	lifecycle, cancelLifecycle := context.WithCancel(t.Context())
	defer cancelLifecycle()
	n := &Node{
		cancelLifecycle: cancelLifecycle,
		prep:            map[string]*sandboxPrep{"topic": {generation: 7, status: prepReady, cancel: cancelSetup}},
	}
	operation := n.topicOperation("topic")
	operation.Lock()
	setupDone := make(chan struct{})
	go func() { <-setup.Done(); operation.Unlock(); close(setupDone) }()
	worker, cancelWorker := context.WithCancel(t.Context())
	defer cancelWorker()
	workerDone := make(chan struct{})
	go func() { defer close(workerDone); n.ReconcileSSH(worker) }()
	n.BeginShutdown()
	cancelWorker()
	for _, done := range []<-chan struct{}{setupDone, workerDone} {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("shutdown joined a dependent worker before cancelling its preparation")
		}
	}
	if lifecycle.Err() == nil || !n.sshClosed {
		t.Fatal("shutdown left lifecycle or SSH authority live")
	}
}

func TestSSHReattachRequiresSuccessfulDurableCustody(t *testing.T) {
	for _, outcome := range []string{"succeeded", "failed", "interrupted"} {
		t.Run(outcome, func(t *testing.T) {
			marks := &sandbox.PreparedStore{Dir: filepath.Join(t.TempDir(), "prepared")}
			if _, err := marks.Mark("topic-g7", 0, []string{}, []string{}); err != nil {
				t.Fatal(err)
			}
			if failure := unfinishedPreparation(marks, "topic", 7); failure != "" {
				t.Fatal("test requires a retained ready disk mark")
			}
			store := &AcceptanceStore{Dir: filepath.Join(t.TempDir(), "custody")}
			if err := store.Accept("topic", Acceptance{OperationID: "operation", Generation: 7, Daemon: "old-node", Kind: "restart", ProfileHash: "profile"}); err != nil {
				t.Fatal(err)
			}
			if err := store.Run("topic", "operation"); err != nil {
				t.Fatal(err)
			}
			if outcome != "interrupted" {
				last := LastApplied{OperationID: "operation", Generation: 7, Outcome: outcome}
				if outcome == "failed" {
					last.Retained = "ready"
				}
				if err := store.Complete("topic", last); err != nil {
					t.Fatal(err)
				}
			}
			n := &Node{lifecycle: &lifecycleCustody{store: store}}
			operation, err := n.sshReconcileOperation("topic", 7)
			if outcome == "succeeded" {
				if err != nil || operation != "operation" {
					t.Fatalf("successful custody refused: %v", err)
				}
			} else if err == nil {
				t.Fatal("ready evidence revived failed or interrupted SSH preparation")
			}
		})
	}
}
