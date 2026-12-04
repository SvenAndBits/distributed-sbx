//go:build sandboxvm

// The topic's snapshot group over fakeRuntime: every capture publishes a new
// member and makes it the head, the members it superseded go only after the
// step that needed the head, and an interruption between any two steps leaves
// the machine in a state reconciliation reads as the topic's newest disk.
package vm

import (
	"errors"
	"testing"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func resumeFake(m *Manager, t *testing.T, topic string) error {
	return m.Resume(t.Context(), topic, 1, unmanaged(), "", nil, nil, nil, nil, protocol.SandboxLogOff)
}

// requireOneSnapshot asserts the group keeps exactly the head, holding disk.
func requireOneSnapshot(t *testing.T, f *fakeRuntime, group, disk string) {
	t.Helper()
	if n := f.members(group); n != 1 {
		t.Fatalf("the snapshot group %s holds %d members, want 1", group, n)
	}
	if got := f.snapshotDisk(group); got != disk {
		t.Fatalf("the snapshot head holds %q, want the disk %q", got, disk)
	}
}

// TestATopicKeepsOneSnapshot runs the lifecycle that captures: soft resets,
// an archive and a resume. Each capture advances the head to the disk the VM
// ran on, and the group is pruned back to that head.
func TestATopicKeepsOneSnapshot(t *testing.T) {
	const topic = "tpc_fake_one_snapshot"
	sb, group := resourceNames(t, topic)
	m, f := fakeManager(t)
	createFake(t, m, topic)
	disk := f.diskOf(sb)

	for range 2 {
		if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
			t.Fatalf("soft reset: %v", err)
		}
		requireOneSnapshot(t, f, group, disk)
		if f.diskOf(sb) != disk {
			t.Fatalf("the soft reset runs on %q, want %q", f.diskOf(sb), disk)
		}
	}
	if err := m.Archive(t.Context(), topic, 1); err != nil {
		t.Fatalf("archive: %v", err)
	}
	requireOneSnapshot(t, f, group, disk)
	requireFakeState(t, m, topic, StateArchived)
	if err := resumeFake(m, t, topic); err != nil {
		t.Fatalf("resume: %v", err)
	}
	requireOneSnapshot(t, f, group, disk)
	requireFakeState(t, m, topic, StateRunning)
	if f.diskOf(sb) != disk {
		t.Fatalf("the resumed VM runs on %q, want %q", f.diskOf(sb), disk)
	}
}

// TestACaptureInterruptedBeforeTheSandboxGoesIsCapturedAgain: an archive whose
// sandbox removal failed leaves the stopped VM beside a group whose head is
// its disk. A restarted node reads the topic as archived, and the resume
// captures the stopped VM again before removing it, because a stopped VM
// beside a group is never older than the group's head.
func TestACaptureInterruptedBeforeTheSandboxGoesIsCapturedAgain(t *testing.T) {
	const topic = "tpc_fake_interrupted_archive"
	sb, group := resourceNames(t, topic)
	m, f := fakeManager(t)
	createFake(t, m, topic)
	if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
		t.Fatalf("soft reset: %v", err)
	}
	disk := f.diskOf(sb)

	f.fail("RemoveSandbox", errors.New("injected crash before the sandbox's removal"))
	if err := m.Archive(t.Context(), topic, 1); err == nil {
		t.Fatal("the interrupted archive succeeded")
	}
	if got := f.snapshotDisk(group); got != disk {
		t.Fatalf("the interrupted archive left the head %q, want the VM's disk %q", got, disk)
	}

	restarted := managerOn(t, f)
	if !archivedAfterRestart(t, restarted, topic) {
		t.Fatal("a restarted node does not read the interrupted archive as archived")
	}
	mark := len(f.ledger())
	if err := resumeFake(restarted, t, topic); err != nil {
		t.Fatalf("resume after the interrupted archive: %v", err)
	}
	since := f.ledger()[mark:]
	requireBefore(t, since, "Snapshot.Create "+sb, "RemoveSandbox "+sb)
	requireBefore(t, since, "RemoveSandbox "+sb, "CreateSandbox "+sb)
	requireOneSnapshot(t, f, group, disk)
	if f.diskOf(sb) != disk {
		t.Fatalf("the resume runs on %q, want %q", f.diskOf(sb), disk)
	}
}

// TestAPruneThatFailedIsFinishedByTheNextCapture: a soft reset whose boot
// succeeded and whose prune did not leaves a running VM over a group with the
// old member beside the head. The VM runs on the head, and the next capture
// prunes the group back to one.
func TestAPruneThatFailedIsFinishedByTheNextCapture(t *testing.T) {
	const topic = "tpc_fake_interrupted_prune"
	sb, group := resourceNames(t, topic)
	m, f := fakeManager(t)
	createFake(t, m, topic)
	if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
		t.Fatalf("soft reset: %v", err)
	}
	disk := f.diskOf(sb)

	f.fail("Snapshot.Remove", errors.New("injected crash before the prune"))
	if err := softResetFake(m, t.Context(), topic, unmanaged()); err == nil {
		t.Fatal("the soft reset whose prune failed succeeded")
	}
	requireFakeState(t, m, topic, StateRunning)
	if f.members(group) != 2 || f.snapshotDisk(group) != disk || f.diskOf(sb) != disk {
		t.Fatalf("after the failed prune: %d members, head %q, VM %q; want 2 members on %q",
			f.members(group), f.snapshotDisk(group), f.diskOf(sb), disk)
	}

	if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
		t.Fatalf("the next soft reset: %v", err)
	}
	requireOneSnapshot(t, f, group, disk)
}

func TestArchivePruneFailureIsFinishedByStopRetry(t *testing.T) {
	const topic = "tpc_fake_archive_prune_retry"
	sb, group := resourceNames(t, topic)
	m, f := fakeManager(t)
	createFake(t, m, topic)
	if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
		t.Fatal(err)
	}
	disk := f.diskOf(sb)
	f.fail("Snapshot.Remove", errors.New("injected archive prune failure"))
	if err := m.Archive(t.Context(), topic, 1); err == nil {
		t.Fatal("archive succeeded despite failed pruning")
	}
	if f.members(group) != 2 || f.diskOf(sb) != "" || f.snapshotDisk(group) != disk {
		t.Fatalf("after archive failure: members=%d VM=%q head=%q", f.members(group), f.diskOf(sb), f.snapshotDisk(group))
	}
	mark := len(f.ledger())
	if err := m.ReclaimDockerWorking(t.Context(), topic, 1); err != nil {
		t.Fatalf("Stop retry: %v", err)
	}
	requireOneSnapshot(t, f, group, disk)
	requireAbsent(t, f.ledger()[mark:], "Snapshot.Create "+sb, "RemoveSandbox "+sb)
}

func TestReconcileFinishesPruneAfterCompletedDependency(t *testing.T) {
	for _, dependency := range []string{"boot", "archive"} {
		t.Run(dependency, func(t *testing.T) {
			topic := "tpc_fake_reconcile_prune_" + dependency
			sb, group := resourceNames(t, topic)
			m, f := fakeManager(t)
			createFake(t, m, topic)
			if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
				t.Fatal(err)
			}
			disk := f.diskOf(sb)
			f.fail("Snapshot.Remove", errors.New("injected crash before pruning"))
			var err error
			if dependency == "boot" {
				err = softResetFake(m, t.Context(), topic, unmanaged())
			} else {
				err = m.Archive(t.Context(), topic, 1)
			}
			if err == nil || f.members(group) != 2 {
				t.Fatalf("interrupted transition: err=%v members=%d, want prune failure and 2 members", err, f.members(group))
			}
			if dependency == "boot" && f.diskOf(sb) != disk || dependency == "archive" && f.diskOf(sb) != "" {
				t.Fatalf("dependency did not complete: VM disk=%q", f.diskOf(sb))
			}
			restarted := managerOn(t, f)
			mark := len(f.ledger())
			found, err := restarted.Reconcile(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			entry, ok := reconciledTopic(found, topic)
			if !ok || entry.Archived != (dependency == "archive") {
				t.Fatalf("reconciled topic = %+v, found=%v", entry, ok)
			}
			requireOneSnapshot(t, f, group, disk)
			requireAbsent(t, f.ledger()[mark:], "Snapshot.Create "+sb, "RemoveSandbox "+sb)
			if dependency == "boot" {
				requireBefore(t, f.ledger()[mark:], "handle.Connect "+sb, "Snapshot.Remove "+group)
			}
		})
	}
}

func TestReconcileKeepsStoppedDiskUntilNewCapture(t *testing.T) {
	const topic = "tpc_fake_reconcile_stopped_disk"
	sb, group := resourceNames(t, topic)
	m, f := fakeManager(t)
	createFake(t, m, topic)
	if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
		t.Fatal(err)
	}
	f.fail("CreateSandbox", errors.New("injected boot failure"))
	if err := softResetFake(m, t.Context(), topic, unmanaged()); err == nil || f.members(group) != 2 {
		t.Fatalf("failed boot left err=%v members=%d, want failure and 2 members", err, f.members(group))
	}
	// A surviving stopped VM can contain writes absent from either snapshot.
	newerDisk := f.seed(sb, microsandbox.SandboxStatusStopped)
	restarted := managerOn(t, f)
	mark := len(f.ledger())
	if _, err := restarted.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.members(group) != 2 || f.diskOf(sb) != newerDisk {
		t.Fatalf("reconciliation changed stopped storage: members=%d VM=%q", f.members(group), f.diskOf(sb))
	}
	requireAbsent(t, f.ledger()[mark:], "Snapshot.Remove "+group, "RemoveSandbox "+sb)
	if err := resumeFake(restarted, t, topic); err != nil {
		t.Fatal(err)
	}
	requireBefore(t, f.ledger()[mark:], "Snapshot.Create "+sb, "RemoveSandbox "+sb)
	requireOneSnapshot(t, f, group, newerDisk)
	if f.diskOf(sb) != newerDisk {
		t.Fatalf("resumed VM disk=%q, want newer disk %q", f.diskOf(sb), newerDisk)
	}
}

// TestACaptureTheRuntimeDidNotAdvanceToIsSelected: a group whose head is not
// the VM's ancestor — the VM booted from the image beside it — keeps its head
// on capture, and the manager selects the new member explicitly, so the head
// is always the disk just captured.
func TestACaptureTheRuntimeDidNotAdvanceToIsSelected(t *testing.T) {
	const topic = "tpc_fake_diverged_capture"
	sb, group := resourceNames(t, topic)
	m, f := fakeManager(t)
	createFake(t, m, topic)
	disk := f.diskOf(sb)

	f.mu.Lock()
	f.groups[group] = &fakeGroup{head: "stale", members: map[string]fakeSnapshot{"stale": {disk: "disk-stale"}}}
	f.mu.Unlock()

	mark := len(f.ledger())
	if err := m.Archive(t.Context(), topic, 1); err != nil {
		t.Fatalf("archive: %v", err)
	}
	since := f.ledger()[mark:]
	requireBefore(t, since, "Snapshot.Create "+sb, "Snapshot.Head "+group+":snap-1")
	requireOneSnapshot(t, f, group, disk)
}

// TestDeleteTakesEveryMemberHeadLast: a group still holding a superseded
// member beside its head is emptied, which the runtime allows only with the
// head removed last.
func TestDeleteTakesEveryMemberHeadLast(t *testing.T) {
	const topic = "tpc_fake_delete_members"
	sb, group := resourceNames(t, topic)
	m, f := fakeManager(t)
	createFake(t, m, topic)
	if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
		t.Fatalf("soft reset: %v", err)
	}
	f.fail("Snapshot.Remove", errors.New("injected crash before the prune"))
	if err := softResetFake(m, t.Context(), topic, unmanaged()); err == nil {
		t.Fatal("the soft reset whose prune failed succeeded")
	}
	if f.members(group) != 2 {
		t.Fatalf("set-up left %d members, want 2", f.members(group))
	}

	if err := m.Delete(t.Context(), topic, 1); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if n := f.members(group); n != 0 {
		t.Fatalf("delete left %d snapshot members", n)
	}
	if f.diskOf(sb) != "" {
		t.Fatal("delete left the sandbox")
	}
	requireFakeState(t, m, topic, StateAbsent)
}
