//go:build sandboxvm

// The manager's data-safety paths over fakeRuntime: what reaches the runtime,
// in which order, and what never does. No hypervisor and no guest — the
// assertions are the fake's ledger and the disk identities it tracks, so each
// test here says which runtime call has to precede which for an operator's
// disk to survive (or, for a hard reset, not to).
package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// fakeManager is a manager over a fresh fake runtime.
func fakeManager(t testing.TB) (*Manager, *fakeRuntime) {
	f := newFakeRuntime()
	return managerOn(t, f), f
}

// managerOn is a manager over f, with a log root of the test's own: the
// manager creates each sandbox's log directory before it asks the runtime.
func managerOn(t testing.TB, f *fakeRuntime) *Manager {
	m := newManagerOn(f)
	m.UseLogRoot(t.TempDir())
	return m
}

// unmanaged is a resolved config without managed storage, which the fake does
// not model.
func unmanaged() *sandbox.Config {
	return &sandbox.Config{ResolvedImage: "alpine:3.19"}
}

// resourceNames are the topic's sandbox and snapshot group at generation 1,
// which carry one name.
func resourceNames(t *testing.T, topic string) (sb, snapshot string) {
	t.Helper()
	sb, err := SandboxName(topic, 1)
	if err != nil {
		t.Fatal(err)
	}
	return sb, sb
}

func createFake(t *testing.T, m *Manager, topic string) {
	t.Helper()
	if err := m.Create(t.Context(), topic, 1, unmanaged(), "", nil, nil, nil, nil, nil, protocol.SandboxLogOff); err != nil {
		t.Fatalf("creating the VM of %s: %v", topic, err)
	}
}

func softResetFake(m *Manager, ctx context.Context, topic string, cfg *sandbox.Config) error {
	return m.SoftReset(ctx, topic, 1, cfg, "", nil, nil, nil, nil, protocol.SandboxLogOff, nil)
}

func requireFakeState(t *testing.T, m *Manager, topic string, want State) {
	t.Helper()
	got, err := m.State(t.Context(), topic, 1)
	if err != nil {
		t.Fatalf("state of topic %s: %v", topic, err)
	}
	if got != want {
		t.Fatalf("state of topic %s = %q, want %q", topic, got, want)
	}
}

// requireBefore asserts that both calls are in the ledger and the first comes
// first.
func requireBefore(t *testing.T, ledger []string, first, second string) {
	t.Helper()
	i, j := slices.Index(ledger, first), slices.Index(ledger, second)
	if i < 0 || j < 0 {
		t.Fatalf("want %q before %q, and the ledger lacks one of them:\n%s", first, second, strings.Join(ledger, "\n"))
	}
	if i > j {
		t.Fatalf("%q came after %q:\n%s", first, second, strings.Join(ledger, "\n"))
	}
}

// requireAbsent asserts that no call in the ledger is one of these.
func requireAbsent(t *testing.T, ledger []string, calls ...string) {
	t.Helper()
	for _, call := range calls {
		if slices.Contains(ledger, call) {
			t.Fatalf("the ledger holds %q, which must not have happened:\n%s", call, strings.Join(ledger, "\n"))
		}
	}
}

// archivedAfterRestart is what a restarted node would read the topic as.
func archivedAfterRestart(t *testing.T, m *Manager, topic string) bool {
	t.Helper()
	owned, running, err := m.survey(t.Context())
	if err != nil {
		t.Fatalf("surveying the machine: %v", err)
	}
	entry, found := reconciledTopic(Reconciliation(owned, running), topic)
	return found && entry.Archived
}

// reconciledTopic finds a topic in a reconcile's answer.
func reconciledTopic(topics []Reconciled, topic string) (Reconciled, bool) {
	i := slices.IndexFunc(topics, func(entry Reconciled) bool { return entry.Topic == topic })
	if i < 0 {
		return Reconciled{}, false
	}
	return topics[i], true
}

// TestEachHalfOfAnInterruptedDeleteRecoversOnTheNextStart is the hard reset
// run because something on the disk must not survive, with the node killed —
// or a call failing — between the delete's halves. No state a crash can leave
// may read as archived, because an archived topic is offered back and boots
// the disk the operator ordered destroyed; and the next start after it boots
// fresh.
func TestEachHalfOfAnInterruptedDeleteRecoversOnTheNextStart(t *testing.T) {
	const topic = "tpc_fake_interrupted_delete"
	sb, snapshot := resourceNames(t, topic)

	// setUp leaves a running VM and a snapshot of its disk, as a soft reset or
	// the idle sweep's archive-and-resume does, and answers that disk.
	setUp := func(t *testing.T) (*Manager, *fakeRuntime, string) {
		m, f := fakeManager(t)
		createFake(t, m, topic)
		if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
			t.Fatalf("soft-resetting %s to leave a snapshot behind: %v", topic, err)
		}
		disk := f.diskOf(sb)
		if disk == "" || f.snapshotDisk(snapshot) != disk {
			t.Fatalf("the VM runs on %q and the snapshot holds %q; want one disk in both", disk, f.snapshotDisk(snapshot))
		}
		return m, f, disk
	}

	// nextStart is a restarted node finishing the hard reset: reconcile, the
	// delete again, and the fresh boot it was for.
	nextStart := func(t *testing.T, f *fakeRuntime, destroyed string) {
		restarted := managerOn(t, f)
		found, err := restarted.Reconcile(t.Context())
		if err != nil {
			t.Fatalf("reconciling after the interruption: %v", err)
		}
		if entry, ok := reconciledTopic(found, topic); ok && entry.Archived {
			t.Fatalf("the restarted node reads %+v: the destroyed disk is offered back", entry)
		}
		if err := restarted.Delete(t.Context(), topic, 1); err != nil {
			t.Fatalf("finishing the delete: %v", err)
		}
		requireFakeState(t, restarted, topic, StateAbsent)
		createFake(t, restarted, topic)
		if disk := f.diskOf(sb); disk == destroyed {
			t.Fatalf("the next start booted %s, the disk the delete destroyed", disk)
		}
	}

	steps := newManagerOn(newFakeRuntime()).deleteSteps()
	for i := range steps {
		t.Run("killed after "+steps[i].what, func(t *testing.T) {
			m, f, disk := setUp(t)
			mark := len(f.ledger())
			for _, step := range m.deleteSteps()[:i+1] {
				if err := step.run(t.Context(), topic, 1); err != nil {
					t.Fatalf("%s: %v", step.what, err)
				}
			}
			if archivedAfterRestart(t, m, topic) {
				t.Fatalf("after %d of %d halves the topic reads archived", i+1, len(steps))
			}
			if i == 0 {
				// The first half is the snapshot and nothing else: a half that
				// stopped the VM first would leave a stopped VM over a snapshot.
				since := f.ledger()[mark:]
				if calls := slices.Concat(callsOf(since, "Stop"), callsOf(since, "handle.Stop"), callsOf(since, "RemoveSandbox")); len(calls) > 0 {
					t.Fatalf("the first half touched the VM: %v", calls)
				}
				requireFakeState(t, m, topic, StateRunning)
			}
			nextStart(t, f, disk)
		})
	}

	for _, op := range []string{"Snapshot.Remove", "RemoveSandbox"} {
		t.Run(op+" fails", func(t *testing.T) {
			m, f, disk := setUp(t)
			mark := len(f.ledger())
			f.fail(op, errors.New("injected runtime failure"))
			if err := m.Delete(t.Context(), topic, 1); err == nil {
				t.Fatalf("a delete whose %s failed succeeded", op)
			}
			if archivedAfterRestart(t, m, topic) {
				t.Fatalf("a delete whose %s failed left the topic archived", op)
			}
			if op == "Snapshot.Remove" {
				requireAbsent(t, f.ledger()[mark:], "Stop "+sb, "RemoveSandbox "+sb)
			}
			nextStart(t, f, disk)
		})
	}
}

// TestABootFromTheImageRemovesTheSnapshotBeforeItBoots is the invariant the
// restart classification stands on: a snapshot that outlives a boot is only
// ever a snapshot of the disk that boot came from. A rebuild leaving the old
// snapshot behind, interrupted before the node marked it finished, would come
// back archived and hand the next terminal the pre-rebuild disk.
func TestABootFromTheImageRemovesTheSnapshotBeforeItBoots(t *testing.T) {
	const topic = "tpc_fake_rebuild_over_a_snapshot"
	sb, snapshot := resourceNames(t, topic)

	t.Run("over an archived topic", func(t *testing.T) {
		m, f := fakeManager(t)
		createFake(t, m, topic)
		if err := m.Archive(t.Context(), topic, 1); err != nil {
			t.Fatalf("archiving %s: %v", topic, err)
		}
		archived := f.snapshotDisk(snapshot)
		if archived == "" {
			t.Fatal("the archive left no snapshot")
		}
		mark := len(f.ledger())
		createFake(t, m, topic)
		requireBefore(t, f.ledger()[mark:], "Snapshot.Remove "+snapshot, "CreateSandbox "+sb)
		if f.diskOf(sb) == archived {
			t.Fatal("a boot from the image came up on the archived disk")
		}
		if has, err := m.hasSnapshot(t.Context(), topic, 1); err != nil || has {
			t.Fatalf("the abandoned snapshot reads %v, %v; want it gone", has, err)
		}
		if archivedAfterRestart(t, m, topic) {
			t.Fatal("a rebuilt topic reads archived")
		}
	})

	t.Run("not over a running VM", func(t *testing.T) {
		m, f := fakeManager(t)
		createFake(t, m, topic)
		if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
			t.Fatalf("soft-resetting %s: %v", topic, err)
		}
		kept := f.snapshotDisk(snapshot)
		mark := len(f.ledger())
		if err := m.Create(t.Context(), topic, 1, unmanaged(), "", nil, nil, nil, nil, nil, protocol.SandboxLogOff); err == nil {
			t.Fatal("a create over a running VM succeeded")
		}
		// The refusal destroyed nothing on its way.
		requireAbsent(t, f.ledger()[mark:], "Snapshot.Remove "+snapshot, "RemoveSandbox "+sb)
		if f.snapshotDisk(snapshot) != kept {
			t.Fatal("a refused create changed the topic's snapshot")
		}
	})
}

// TestARebootStoppedVM is the host reboot: every microVM dies, its definition
// and disk stay, and Reconcile attaches running VMs only. The remnant must not
// be a dead end, and where its disk is data it is filed before it goes.
func TestARebootStoppedVM(t *testing.T) {
	const topic = "tpc_fake_reboot"
	sb, snapshot := resourceNames(t, topic)

	t.Run("is removed and the topic boots fresh", func(t *testing.T) {
		first, f := fakeManager(t)
		createFake(t, first, topic)
		disk := f.diskOf(sb)
		f.reboot()
		m := managerOn(t, f)
		if _, err := m.Reconcile(t.Context()); err != nil {
			t.Fatalf("reconciling after the reboot: %v", err)
		}
		requireFakeState(t, m, topic, StateStopped)

		mark := len(f.ledger())
		createFake(t, m, topic)
		since := f.ledger()[mark:]
		requireBefore(t, since, "RemoveSandbox "+sb, "CreateSandbox "+sb)
		// An unmanaged workspace is a disposable clone: nothing is filed.
		requireAbsent(t, since, "Snapshot.Create "+snapshot)
		requireFakeState(t, m, topic, StateRunning)
		if f.diskOf(sb) == disk {
			t.Fatal("the fresh boot came up on the reboot remnant's disk")
		}

		// Only the remnant is replaced: a running VM still refuses.
		mark = len(f.ledger())
		if err := m.Create(t.Context(), topic, 1, unmanaged(), "", nil, nil, nil, nil, nil, protocol.SandboxLogOff); err == nil {
			t.Fatal("a create over a running VM succeeded")
		}
		requireAbsent(t, f.ledger()[mark:], "RemoveSandbox "+sb)
	})

	t.Run("is archived onto a snapshot before its removal", func(t *testing.T) {
		m, f := fakeManager(t)
		disk := f.seed(sb, microsandbox.SandboxStatusStopped)
		if err := m.Archive(t.Context(), topic, 1); err != nil {
			t.Fatalf("archiving the reboot remnant: %v", err)
		}
		requireBefore(t, f.ledger(), "Snapshot.Create "+snapshot, "RemoveSandbox "+sb)
		if f.snapshotDisk(snapshot) != disk {
			t.Fatalf("the snapshot holds %q, want the remnant's disk %q", f.snapshotDisk(snapshot), disk)
		}
		requireFakeState(t, m, topic, StateArchived)
	})

	// Start on a topic the node reports stopped: the soft reset captures the
	// remnant's disk and boots that disk, so the guest's work comes back.
	t.Run("boots its own disk on a soft reset", func(t *testing.T) {
		first, f := fakeManager(t)
		createFake(t, first, topic)
		disk := f.diskOf(sb)
		f.reboot()
		m := managerOn(t, f)
		if _, err := m.Reconcile(t.Context()); err != nil {
			t.Fatalf("reconciling after the reboot: %v", err)
		}
		requireFakeState(t, m, topic, StateStopped)
		if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
			t.Fatalf("soft-resetting the reboot remnant: %v", err)
		}
		requireBefore(t, f.ledger(), "Snapshot.Create "+snapshot, "RemoveSandbox "+sb)
		requireFakeState(t, m, topic, StateRunning)
		if f.snapshotDisk(snapshot) != disk || f.diskOf(sb) != disk {
			t.Fatalf("the VM runs on %q from a snapshot of %q, want the remnant's disk %q", f.diskOf(sb), f.snapshotDisk(snapshot), disk)
		}
	})

	t.Run("with a managed root is snapshotted before its removal", func(t *testing.T) {
		m, f := fakeManager(t)
		disk := f.seed(sb, microsandbox.SandboxStatusStopped)
		cfg := unmanaged()
		// The fake models no managed storage, so this boot is refused after
		// the remnant is dealt with; what is asserted is what came before.
		cfg.ManagedStorage = &protocol.SandboxStorageCommand{}
		if err := m.Create(t.Context(), topic, 1, cfg, "", nil, nil, nil, nil, nil, protocol.SandboxLogOff); err == nil {
			t.Fatal("a managed boot with no storage store succeeded")
		}
		ledger := f.ledger()
		requireBefore(t, ledger, "Snapshot.Create "+snapshot, "RemoveSandbox "+sb)
		requireAbsent(t, ledger, "CreateSandbox "+sb, "Snapshot.Remove "+snapshot)
		if f.snapshotDisk(snapshot) != disk {
			t.Fatalf("the snapshot holds %q, want the remnant's managed root %q", f.snapshotDisk(snapshot), disk)
		}
	})
}

// TestARetriedSoftResetBootsFromTheSnapshotTheFailedOneTook is the soft reset
// whose boot did not happen. It leaves no sandbox and the snapshot it had just
// taken; snapshotting again would fail on the absent sandbox forever, so the
// retry boots the snapshot it has.
func TestARetriedSoftResetBootsFromTheSnapshotTheFailedOneTook(t *testing.T) {
	const topic = "tpc_fake_soft_retry"
	sb, snapshot := resourceNames(t, topic)

	failures := map[string]func(*fakeRuntime) *sandbox.Config{
		"a config the options refuse": func(*fakeRuntime) *sandbox.Config {
			tooMany := 4000
			cfg := unmanaged()
			cfg.CPUs = &tooMany
			return cfg
		},
		"a boot that failed": func(f *fakeRuntime) *sandbox.Config {
			f.fail("CreateSandbox", errors.New("injected boot failure"))
			return unmanaged()
		},
	}
	for name, failure := range failures {
		t.Run(name, func(t *testing.T) {
			m, f := fakeManager(t)
			createFake(t, m, topic)
			disk := f.diskOf(sb)

			if err := softResetFake(m, t.Context(), topic, failure(f)); err == nil {
				t.Fatal("the failing soft reset succeeded")
			}
			if _, err := m.attachedTo(topic, 1); err == nil {
				t.Fatal("the failed soft reset left an attached VM")
			}
			if f.snapshotDisk(snapshot) != disk {
				t.Fatalf("the failed soft reset left snapshot %q, want the disk %q", f.snapshotDisk(snapshot), disk)
			}

			mark := len(f.ledger())
			if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
				t.Fatalf("retrying the soft reset: %v", err)
			}
			since := f.ledger()[mark:]
			requireBefore(t, since, "Snapshot.Head "+snapshot, "CreateSandbox "+sb)
			requireAbsent(t, since, "Snapshot.Create "+snapshot, "Snapshot.Remove "+snapshot)
			requireFakeState(t, m, topic, StateRunning)
			if f.diskOf(sb) != disk {
				t.Fatalf("the retried soft reset runs on %q, want the disk %q", f.diskOf(sb), disk)
			}
		})
	}
}

// A topic whose runtime home holds neither its VM nor its snapshot — a node
// moved to a new data root — fails its soft reset naming the sandbox and the
// way back, and boots nothing in its place.
func TestASoftResetOfATopicWithNoVMAndNoSnapshotNamesWhatIsMissing(t *testing.T) {
	const topic = "tpc_fake_gone"
	sb, _ := resourceNames(t, topic)
	m, f := fakeManager(t)

	err := softResetFake(m, t.Context(), topic, unmanaged())
	if err == nil {
		t.Fatal("a soft reset of a topic with nothing on the machine succeeded")
	}
	for _, want := range []string{sb, "runtime home", "Destroy & recreate"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure does not mention %q: %v", want, err)
		}
	}
	requireAbsent(t, f.ledger(), "CreateSandbox "+sb)
	requireFakeState(t, m, topic, StateAbsent)
}

// TestReplacingSecretValuesModifiesTheRunningVM is secrets_modify.go's wiring
// to the runtime: a rotation is one no-restart Modify naming the new value and
// nothing else, and a withdrawal is one naming the secret to remove.
func TestReplacingSecretValuesModifiesTheRunningVM(t *testing.T) {
	const topic, envVar, value = "tpc_fake_minted_rotation", "MINTED_KEY", "minted-value-second"
	sb, _ := resourceNames(t, topic)
	m, f := fakeManager(t)

	if err := m.ReplaceSecretValues(t.Context(), topic, 1, map[string]string{envVar: value}); err == nil {
		t.Fatal("replacing a secret on a topic with no VM succeeded")
	}
	createFake(t, m, topic)
	// The fake's VM has no guest, and Sandbox, which hands out exec, says so.
	if _, err := m.Sandbox(topic, 1); err == nil {
		t.Fatal("Sandbox handed out a fake VM")
	}

	if err := m.ReplaceSecretValues(t.Context(), topic, 1, map[string]string{envVar: value}); err != nil {
		t.Fatalf("replacing the value: %v", err)
	}
	if err := m.RemoveSecrets(t.Context(), topic, 1, []string{envVar}); err != nil {
		t.Fatalf("removing the secret: %v", err)
	}

	if got := callsOf(f.ledger(), "Modify"); !slices.Equal(got, []string{"Modify " + sb, "Modify " + sb}) {
		t.Fatalf("the runtime saw %v, want two modifications of %s", got, sb)
	}
	replace, remove := f.modified[0], f.modified[1]
	if len(replace.Secrets) != 1 || replace.Secrets[envVar].Value != value || len(replace.SecretsRemove) != 0 {
		t.Fatalf("the rotation asked for %+v, want %s's value replaced and nothing else", replace, envVar)
	}
	if !slices.Equal(remove.SecretsRemove, []string{envVar}) || len(remove.Secrets) != 0 {
		t.Fatalf("the withdrawal asked for %+v, want %s removed and nothing else", remove, envVar)
	}
	for _, modification := range f.modified {
		if modification.Policy != microsandbox.ModificationPolicyNoRestart {
			t.Fatalf("a modification ran under %q; the guest must not restart", modification.Policy)
		}
	}
}

// TestArchiveAndResumeRefuseAnAbsentTopic pins the two documented failures,
// which are the runtime's own not-found rather than a check of the same
// state, and which destroy nothing on their way.
func TestArchiveAndResumeRefuseAnAbsentTopic(t *testing.T) {
	const topic = "tpc_fake_nothing"
	m, f := fakeManager(t)
	requireFakeState(t, m, topic, StateAbsent)

	if err := m.Archive(t.Context(), topic, 1); !microsandbox.IsKind(err, microsandbox.ErrSandboxNotFound) {
		t.Fatalf("archiving a topic with no VM answered %v, want the runtime's sandbox-not-found", err)
	}
	if err := m.Resume(t.Context(), topic, 1, unmanaged(), "", nil, nil, nil, nil, protocol.SandboxLogOff); !microsandbox.IsKind(err, microsandbox.ErrSnapshotNotFound) {
		t.Fatalf("resuming a topic with no snapshot answered %v, want the runtime's snapshot-not-found", err)
	}
	ledger := f.ledger()
	for _, op := range []string{"Snapshot.Create", "Snapshot.Remove", "RemoveSandbox", "Stop", "handle.Stop"} {
		if calls := callsOf(ledger, op); len(calls) > 0 {
			t.Fatalf("a refused archive or resume reached %v", calls)
		}
	}
	requireFakeState(t, m, topic, StateAbsent)
}

// TestCreateRefusesAnEscapingExposedPathBeforeTheRuntime holds the allowlist
// to the real filesystem, where a symlink can point anywhere: the exposed
// paths are mounts, resolved before there is a VM, so a config naming a path
// outside the checkout never reaches a boot — nor the discard of the topic's
// snapshot that precedes one.
func TestCreateRefusesAnEscapingExposedPathBeforeTheRuntime(t *testing.T) {
	const topic = "tpc_fake_create_escape"
	sb, snapshot := resourceNames(t, topic)
	m, f := fakeManager(t)

	checkout := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.key")
	if err := os.WriteFile(outside, []byte("not the guest's"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(checkout, "escape.key")); err != nil {
		t.Fatal(err)
	}
	target, err := filepath.EvalSymlinks(outside)
	if err != nil {
		t.Fatal(err)
	}

	cfg := unmanaged()
	cfg.Host.Expose = []string{"escape.key"}
	err = m.Create(t.Context(), topic, 1, cfg, checkout, nil, nil, nil, nil, nil, protocol.SandboxLogOff)
	if err == nil {
		t.Fatal("creating a VM exposing a path outside the checkout succeeded")
	}
	if !strings.Contains(err.Error(), "escape.key") || !strings.Contains(err.Error(), target) {
		t.Fatalf("the error %q does not name the entry and where it pointed", err)
	}
	requireAbsent(t, f.ledger(), "CreateSandbox "+sb, "Snapshot.Remove "+snapshot)
	requireFakeState(t, m, topic, StateAbsent)
}

// TestASecondOperationOnATopicWaitsForTheFirst holds one soft reset inside the
// runtime — between its stop and its boot, where an interleaved operation
// would snapshot a sandbox the other is replacing — and asks for a second on
// the same topic. It must not reach the runtime until the first is done.
func TestASecondOperationOnATopicWaitsForTheFirst(t *testing.T) {
	const topic = "tpc_fake_serial"
	sb, _ := resourceNames(t, topic)
	m, f := fakeManager(t)
	createFake(t, m, topic)
	disk := f.diskOf(sb)

	// Only the first Snapshot.Create is held; a later one — which only a
	// second operation past the lock could make — passes straight through.
	entered, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	var held atomic.Bool
	f.enter = func(call fakeCall) {
		if call.op == "Snapshot.Create" && held.CompareAndSwap(false, true) {
			close(entered)
			<-resume
		}
	}
	first := make(chan error, 1)
	go func() { first <- softResetFake(m, t.Context(), topic, unmanaged()) }()
	select {
	case <-entered:
	case err := <-first:
		t.Fatalf("the first soft reset returned before it snapshotted: %v", err)
	}

	// A caller that will not wait gets the topic lock's refusal, and only a
	// caller that got past the lock could have reached the runtime.
	mark := len(f.ledger())
	gaveUp, cancel := context.WithCancel(t.Context())
	cancel()
	if err := softResetFake(m, gaveUp, topic, unmanaged()); !errors.Is(err, context.Canceled) {
		t.Fatalf("a second soft reset while the first ran answered %v, want the wait refused", err)
	}
	if since := f.ledger()[mark:]; len(since) > 0 {
		t.Fatalf("the second soft reset reached the runtime while the first held the topic: %v", since)
	}

	release()
	if err := <-first; err != nil {
		t.Fatalf("the first soft reset: %v", err)
	}
	if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
		t.Fatalf("the second soft reset, after the first: %v", err)
	}
	requireFakeState(t, m, topic, StateRunning)
	if f.diskOf(sb) != disk {
		t.Fatalf("after two soft resets the VM runs on %q, want the disk %q", f.diskOf(sb), disk)
	}
}

// TestTheRunningCapRefusesBeforeTheRuntimeIsTouched is SBX-17's refusal: with
// a cap of 1 the second topic's boot is refused with the cap named, before it
// boots anything or discards the snapshot it would have replaced, and
// archiving the first frees the slot.
func TestTheRunningCapRefusesBeforeTheRuntimeIsTouched(t *testing.T) {
	const first, second = "tpc_fake_cap_first", "tpc_fake_cap_second"
	secondSB, secondSnapshot := resourceNames(t, second)
	m, f := fakeManager(t)
	m.SetRunningCap(1)
	createFake(t, m, first)

	mark := len(f.ledger())
	err := m.Create(t.Context(), second, 1, unmanaged(), "", nil, nil, nil, nil, nil, protocol.SandboxLogOff)
	if err == nil {
		t.Fatal("a second VM was started past a cap of 1")
	}
	if !strings.Contains(err.Error(), "at most 1 sandboxes") || !strings.Contains(err.Error(), "--sandbox-max-vms") {
		t.Fatalf("the refusal does not identify the cap: %v", err)
	}
	requireAbsent(t, f.ledger()[mark:], "CreateSandbox "+secondSB, "Snapshot.Remove "+secondSnapshot)
	requireFakeState(t, m, first, StateRunning)
	requireFakeState(t, m, second, StateAbsent)

	if err := m.Archive(t.Context(), first, 1); err != nil {
		t.Fatalf("archiving %s: %v", first, err)
	}
	createFake(t, m, second)
	requireFakeState(t, m, second, StateRunning)
}

// TestRelayCleanupErrorLeavesTheLifecycleWhole injects a relay connection
// whose remote cleanup is unknown into each lifecycle operation. The
// diagnostic is logged with the exact resource and cause, and the operation's
// runtime calls all happen and it succeeds: a relay's trouble is not evidence
// that the VM's lifecycle failed.
func TestRelayCleanupErrorLeavesTheLifecycleWhole(t *testing.T) {
	for _, operation := range []string{"archive", "reset", "delete"} {
		t.Run(operation, func(t *testing.T) {
			topic := "tpc_fake_relay_cleanup_" + operation
			sb, snapshot := resourceNames(t, topic)
			m, f := fakeManager(t)
			var logged bytes.Buffer
			m.SetDenyHandler(nil, slog.New(slog.NewJSONHandler(&logged, nil)))
			createFake(t, m, topic)
			disk := f.diskOf(sb)

			target, ok := m.GuestRelay(topic, 1)
			if !ok {
				t.Fatal("running VM has no relay target")
			}
			closeErr := &RemoteCleanupUnknown{Cause: errors.New("injected relay transport loss")}
			conn := &tcpConn{conn: fakeTCPRelease{
				close: func() error { return closeErr },
				abort: func() error { return closeErr },
			}}
			target.(*guestRelay).connections[conn] = struct{}{}

			mark := len(f.ledger())
			var err error
			var want State
			var calls []string
			switch operation {
			case "archive":
				err, want = m.Archive(t.Context(), topic, 1), StateArchived
				calls = []string{"Stop " + sb, "Snapshot.Create " + snapshot, "RemoveSandbox " + sb}
			case "reset":
				err, want = softResetFake(m, t.Context(), topic, unmanaged()), StateRunning
				calls = []string{"Stop " + sb, "Snapshot.Create " + snapshot, "RemoveSandbox " + sb, "CreateSandbox " + sb}
			case "delete":
				err, want = m.Delete(t.Context(), topic, 1), StateAbsent
				calls = []string{"Snapshot.List ", "Stop " + sb, "RemoveSandbox " + sb}
			}
			if err != nil {
				t.Fatalf("relay diagnostic changed successful %s into failure: %v", operation, err)
			}
			since := f.ledger()[mark:]
			for i := 1; i < len(calls); i++ {
				requireBefore(t, since, calls[i-1], calls[i])
			}

			var warning struct {
				Level, Topic, Sandbox, Error string
				Generation                   uint64
				RemoteCleanup                string `json:"remote_cleanup"`
			}
			if err := json.Unmarshal(logged.Bytes(), &warning); err != nil {
				t.Fatalf("reading the diagnostic %q: %v", logged.String(), err)
			}
			if warning.Level != "WARN" || warning.Topic != topic || warning.Generation != 1 || warning.Sandbox != sb || warning.Error != closeErr.Error() || warning.RemoteCleanup != "unknown" {
				t.Fatalf("missing structured relay diagnostic: %+v", warning)
			}
			requireFakeState(t, m, topic, want)
			switch operation {
			case "reset":
				if f.diskOf(sb) != disk {
					t.Fatalf("the reset runs on %q, want the snapshot's disk %q", f.diskOf(sb), disk)
				}
			case "archive":
				if f.snapshotDisk(snapshot) != disk {
					t.Fatalf("the archive holds %q, want the disk %q", f.snapshotDisk(snapshot), disk)
				}
			}
		})
	}
}

// Every boot names the sandbox's directory under the log root, which the
// manager has created by then: a create, a soft reset's boot from its
// snapshot, and a resume from an archive. A manager without a log root
// refuses before the runtime is asked.
func TestEveryBootWritesItsLogsUnderTheLogRoot(t *testing.T) {
	t.Parallel()

	const topic = "tpc_logs"
	f := newFakeRuntime()
	root := t.TempDir()
	m := newManagerOn(f)
	m.UseLogRoot(root)
	name, _ := resourceNames(t, topic)
	want := LogDir(root, name)
	requireLogDir := func(boot string) {
		t.Helper()
		f.mu.Lock()
		vm, ok := f.sandboxes[name]
		got := ""
		if ok {
			got = vm.logDir
		}
		f.mu.Unlock()
		if got != want {
			t.Fatalf("%s named log directory %q, want %q", boot, got, want)
		}
		if info, err := os.Stat(want); err != nil || !info.IsDir() {
			t.Fatalf("%s: the log directory was not created: %v", boot, err)
		}
	}

	createFake(t, m, topic)
	requireLogDir("the create")
	if err := softResetFake(m, t.Context(), topic, unmanaged()); err != nil {
		t.Fatalf("soft reset: %v", err)
	}
	requireLogDir("the soft reset")
	if err := m.Archive(t.Context(), topic, 1); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if err := m.Resume(t.Context(), topic, 1, unmanaged(), "", nil, nil, nil, nil, protocol.SandboxLogOff); err != nil {
		t.Fatalf("resume: %v", err)
	}
	requireLogDir("the resume")

	unlogged := newFakeRuntime()
	bare := newManagerOn(unlogged)
	if err := bare.Create(t.Context(), "tpc_unlogged", 1, unmanaged(), "", nil, nil, nil, nil, nil, protocol.SandboxLogOff); err == nil || !strings.Contains(err.Error(), "no sandbox log directory") {
		t.Fatalf("a manager without a log root created a VM: %v", err)
	}
	if created := callsOf(unlogged.ledger(), "CreateSandbox"); len(created) != 0 {
		t.Fatalf("a manager without a log root asked the runtime to create: %v", created)
	}
}
