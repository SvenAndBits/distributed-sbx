package vm

import (
	"reflect"
	"testing"
)

// The ownership decision a reset acts on: which of the machine's names are this
// node's, and which topic each belongs to. A sandbox and the snapshot group
// that carries its name are one entry, either can stand alone, and anything
// under another prefix is somebody else's to keep.
func TestGroupByTopicClaimsOnlyThisNodesNames(t *testing.T) {
	owned := GroupByTopic(
		[]string{
			"distributed-topic-tpc_both",
			"distributed-topic-tpc_both-g1",
			"distributed-topic-tpc_live-g1",
			"distributed-topic-tpc_malformed-g0",
			"distributed-topic-tpc_malformed-g01",
			"distributed-topic-tpc_malformed-gx",
			"someone-elses-vm",
		},
		[]string{
			"distributed-topic-tpc_both",
			"distributed-topic-tpc_both-g1",
			"distributed-topic-tpc_malformed-g01",
			"distributed-topic-tpc_archived-g1",
			"some-base-image-snapshot",
		},
	)

	// Ordered by topic id, so a reset's report reads the same way twice.
	want := []TopicResources{
		{Topic: "tpc_archived", Generation: 1, Snapshot: "distributed-topic-tpc_archived-g1"},
		{
			Topic: "tpc_both", Generation: 0,
			Sandbox:  "distributed-topic-tpc_both",
			Snapshot: "distributed-topic-tpc_both",
		},
		{
			Topic: "tpc_both", Generation: 1,
			Sandbox:  "distributed-topic-tpc_both-g1",
			Snapshot: "distributed-topic-tpc_both-g1",
		},
		{Topic: "tpc_live", Generation: 1, Sandbox: "distributed-topic-tpc_live-g1"},
	}
	if !reflect.DeepEqual(owned, want) {
		t.Fatalf("GroupByTopic = %+v, want %+v", owned, want)
	}
}

// What a restarted node can see, which is the whole of this fix: a running VM
// is a topic to reattach to, a snapshot with no VM behind it is an archived
// topic to restore from, and a stopped VM with no snapshot is reported only as
// Stopped — see the remnant case below for what that costs.
func TestReconciliationSeesArchivedTopicsAndNotAbsentOnes(t *testing.T) {
	owned := GroupByTopic(
		[]string{
			"distributed-topic-tpc_live-g1",
			"distributed-topic-tpc_restored-g1",
			"distributed-topic-tpc_rebooted-g1",
			"distributed-topic-tpc_remnant-g1",
		},
		[]string{
			"distributed-topic-tpc_archived-g1",
			"distributed-topic-tpc_remnant-g1",
			"distributed-topic-tpc_restored-g1",
		},
	)
	// Only the live one and the restored one are up. tpc_rebooted is the
	// stopped definition a host reboot leaves behind with no snapshot to its
	// name; tpc_remnant is the same remnant over a topic that had been
	// archived before.
	found := Reconciliation(owned, map[string]bool{
		"distributed-topic-tpc_live-g1":     true,
		"distributed-topic-tpc_restored-g1": true,
	})

	want := []Reconciled{
		// Archived: a snapshot and nothing running.
		{Topic: "tpc_archived", Generation: 1, Archived: true, Snapshot: true},
		{Topic: "tpc_live", Generation: 1},
		// A stopped VM and no snapshot is reported as Stopped only, so the
		// node can name it; it is neither archived nor reattached, and its
		// next create boots fresh over the remnant exactly as it did before.
		//
		// That the work on it is lost is a decision, not a fact about the
		// machine: `stop` leaves the sandbox and its disk behind, so at this
		// moment the guest's work is still there — what destroys it is the
		// next create reaping the remnant. The decision is inherited from the
		// host reboot, where a dead conversation over a disposable clone makes
		// it easy. It is weaker for a crash between the idle sweep's stop and
		// its snapshot, because the sweep is the one place the node picked the
		// moment and knew there was work on the disk. Changing it means
		// reconciliation being able to start a stopped VM in place rather than
		// treat it as a remnant, which is SBX-16 and SBX-19, not this
		// classification.
		{Topic: "tpc_rebooted", Generation: 1, Stopped: true},
		//
		// A stopped VM over a snapshot is archived: the VM can open no
		// terminal, and the snapshot is the disk the restore boots from.
		{Topic: "tpc_remnant", Generation: 1, Archived: true, Snapshot: true},
		// A running VM with a snapshot behind it: not archived — it can open a
		// terminal — but the snapshot is reported, because it is the disk that
		// VM was booted from, and the node needs it to tell a restore this
		// machine did not live to finish from a half-built preparation.
		{Topic: "tpc_restored", Generation: 1, Snapshot: true},
	}
	if !reflect.DeepEqual(found, want) {
		t.Fatalf("Reconciliation = %+v, want %+v", found, want)
	}
}

func TestIdentitiesNameWhatATopicOccupies(t *testing.T) {
	both := TopicResources{
		Topic: "tpc_both", Generation: 1,
		Sandbox:  "distributed-topic-tpc_both-g1",
		Snapshot: "distributed-topic-tpc_both-g1",
	}
	if got, want := both.Identities(), []string{
		"distributed-topic-tpc_both-g1",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("Identities = %v, want %v", got, want)
	}

	archived := TopicResources{Topic: "tpc_a", Generation: 1, Snapshot: "distributed-topic-tpc_a-g1"}
	if got, want := archived.Identities(), []string{"distributed-topic-tpc_a-g1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Identities = %v, want %v", got, want)
	}
}
