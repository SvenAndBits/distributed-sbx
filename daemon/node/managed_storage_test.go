package node

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestManagedActivationFenceSurvivesRestartAndRejectsDelayedStop(t *testing.T) {
	t.Parallel()
	store := acceptanceStore(t)
	suspend := anAcceptance("op_stop")
	suspend.Kind, suspend.Revision = string(protocol.OperationSuspend), 12
	if err := store.Accept("tpc_1", suspend); err != nil {
		t.Fatal(err)
	}
	if err := store.Run("tpc_1", suspend.OperationID); err != nil {
		t.Fatal(err)
	}
	if err := store.FenceActivation("tpc_1", 1, 13); err != nil {
		t.Fatal(err)
	}
	// Crash after fencing, before the old suspend is joined or activation accepted.
	restarted := &AcceptanceStore{Dir: store.Dir}
	if err := restarted.Accept("tpc_1", suspend); !errors.Is(err, ErrStaleCleanup) {
		t.Fatalf("delayed stop after durable activation fence: %v", err)
	}
	activate := anAcceptance("op_active")
	activate.Kind, activate.Revision = string(protocol.OperationActivate), 13
	if err := restarted.Accept("tpc_1", activate); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Run("tpc_1", activate.OperationID); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Complete("tpc_1", LastApplied{OperationID: activate.OperationID, Generation: 1, Outcome: "succeeded", Retained: "stopped"}); err != nil {
		t.Fatal(err)
	}
	if err := (&AcceptanceStore{Dir: store.Dir}).Accept("tpc_1", suspend); !errors.Is(err, ErrStaleCleanup) {
		t.Fatalf("late stop after completed activation: %v", err)
	}
}

func TestManagedActivationCannotSupersedeGrowthOrDeletedGeneration(t *testing.T) {
	t.Parallel()
	store := acceptanceStore(t)
	restart := anAcceptance("op_grow")
	restart.Kind, restart.Revision = string(protocol.OperationRestart), 20
	if err := store.Accept("tpc_1", restart); err != nil {
		t.Fatal(err)
	}
	if err := store.Run("tpc_1", restart.OperationID); err != nil {
		t.Fatal(err)
	}
	if err := store.FenceActivation("tpc_1", 1, 21); !errors.Is(err, ErrCommandHeld) {
		t.Fatalf("activation interrupted growth: %v", err)
	}
	record, _, err := store.Read("tpc_1")
	if err != nil || record.FenceRevision != 0 || record.Current.OperationID != restart.OperationID {
		t.Fatalf("refused activation changed custody: %+v %v", record, err)
	}
	if err := store.FenceCleanup("tpc_1", DeletionFence{OperationID: "op_delete", Generation: 1}); err != nil {
		t.Fatal(err)
	}
	if err := store.FenceActivation("tpc_1", 1, 22); !errors.Is(err, ErrStaleCleanup) {
		t.Fatalf("activation reopened deletion: %v", err)
	}
}

func TestManagedSettingsRedeliveryCannotChangeAppliedAuthority(t *testing.T) {
	t.Parallel()
	for _, change := range []struct {
		name   string
		mutate func(*Acceptance)
	}{
		{"toggle", func(a *Acceptance) { a.SandboxStorage.Settings.Enabled = false }},
		{"capacity", func(a *Acceptance) { a.SandboxStorage.Settings.Capacities.VolumeBytes *= 2 }},
		{"volume identity", func(a *Acceptance) { a.SandboxStorage.VolumeIdentity = "another-volume" }},
		{"reserve", func(a *Acceptance) { a.SandboxStorage.HostReserveBytes = 0 }},
		{"revision", func(a *Acceptance) { a.Revision++ }},
	} {
		t.Run(change.name, func(t *testing.T) {
			store := acceptanceStore(t)
			accepted := anAcceptance("op_managed")
			accepted.Revision = 3
			accepted.SandboxStorage = &protocol.SandboxStorageCommand{
				Settings:        protocol.SandboxDockerSettings{Enabled: true, Capacities: protocol.SandboxStorageCapacities{RootBytes: 8 << 30, WorkingBytes: 32 << 30, VolumeBytes: 8 << 30}},
				WorkingIdentity: "working-1", VolumeIdentity: "volumes-1", VolumeIncarnation: 1, HostReserveBytes: 5 << 30,
			}
			if err := store.Accept("tpc_1", accepted); err != nil {
				t.Fatal(err)
			}
			before, _, err := store.Read("tpc_1")
			if err != nil {
				t.Fatal(err)
			}
			change.mutate(&accepted)
			if err := store.Accept("tpc_1", accepted); err == nil {
				t.Fatal("changed command accepted as idempotent redelivery")
			}
			after, _, err := (&AcceptanceStore{Dir: store.Dir}).Read("tpc_1")
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("rejected redelivery changed stored intent: %v", err)
			}
		})
	}
}

func TestManagedStorageTerminalObservationSurvivesNodeRestart(t *testing.T) {
	t.Parallel()
	store := acceptanceStore(t)
	accepted := anAcceptance("op_suspend")
	accepted.Kind, accepted.Revision = string(protocol.OperationSuspend), 7
	if err := store.Accept("tpc_1", accepted); err != nil {
		t.Fatal(err)
	}
	allocated := int64(4096)
	at := time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC)
	observation := &protocol.SandboxStorageObservation{At: at, Volumes: protocol.SandboxDiskObservation{Identity: "volumes-1", HostAllocatedBytes: &allocated, MeasuredAt: &at}, UncleanShutdown: true}
	if err := store.Complete("tpc_1", LastApplied{OperationID: accepted.OperationID, Generation: 1, Outcome: "succeeded", Retained: "stopped", SandboxStorage: observation}); err != nil {
		t.Fatal(err)
	}
	record, found, err := (&AcceptanceStore{Dir: store.Dir}).Read("tpc_1")
	if err != nil || !found || !reflect.DeepEqual(record.LastApplied.SandboxStorage, observation) {
		t.Fatalf("terminal observation lost: %+v %v", record, err)
	}
	if record.LastApplied.SandboxStorage.Working.HostAllocatedBytes != nil {
		t.Fatal("unavailable working allocation became a measured zero")
	}
}

func TestManagedDelayedSuspendCannotStopALaterRestart(t *testing.T) {
	t.Parallel()
	store := acceptanceStore(t)
	restart := anAcceptance("op_restart")
	restart.Kind, restart.Revision = string(protocol.OperationRestart), 40
	if err := store.Accept("tpc_1", restart); err != nil {
		t.Fatal(err)
	}
	if err := store.Complete("tpc_1", LastApplied{OperationID: restart.OperationID, Generation: 1, Revision: 40, Outcome: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	delayed := anAcceptance("op_old_stop")
	delayed.Kind, delayed.Revision = string(protocol.OperationSuspend), 39
	if err := (&AcceptanceStore{Dir: store.Dir}).Accept("tpc_1", delayed); !errors.Is(err, ErrStaleCleanup) {
		t.Fatalf("old suspend accepted after newer same-generation restart: %v", err)
	}
}

func TestManagedProcessStopEndsOnlyTheTopicsTerminals(t *testing.T) {
	n := internalNode(t)
	start := func(id, topic string) *pty.Process {
		t.Helper()
		shell, err := pty.Start(pty.Spec{Argv: []string{"bash", "--noprofile", "--norc"}, Cols: 80, Rows: 24})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = shell.End() })
		n.mu.Lock()
		n.terminals[id] = &terminal{Terminal: protocol.Terminal{ID: id, TopicID: topic}, live: shell}
		n.mu.Unlock()
		return shell
	}
	owned := start("trm_owned", "tpc_owned")
	other := start("trm_other", "tpc_other")
	if err := n.stopManagedTopicProcesses("tpc_owned"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-owned.Exited():
	default:
		t.Fatal("topic terminal survived acknowledged stop")
	}
	select {
	case <-other.Exited():
		t.Fatal("another topic was stopped")
	default:
	}
}
