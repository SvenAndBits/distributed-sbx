package node_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// managedDisks is a ManagedSandboxStorage on top of the ordinary fake manager.
// It holds the two disks the way the real store does, so the node's own
// before/after comparison — which is what the cleanup proof is built from — is
// answered by something that actually loses a disk when told to.
type managedDisks struct {
	*recordingSandbox

	mu               sync.Mutex
	working, volumes bool
	unclean, live    bool
	// gone is a runtime home that holds neither the topic's VM nor its
	// snapshot: a node moved to a new data root.
	gone    bool
	command protocol.SandboxStorageCommand
}

// State is the root the disks belong to: running while the VM is live, filed
// otherwise, and absent only when the runtime home lost it.
func (m *managedDisks) State(context.Context, string, uint64) (vm.State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.gone:
		return vm.StateAbsent, nil
	case m.live:
		return vm.StateRunning, nil
	default:
		return vm.StateArchived, nil
	}
}

func (m *managedDisks) SetStoragePreparedHandler(func(context.Context, string, uint64, protocol.SandboxStorageObservation) error) {
}

func (m *managedDisks) ConfigureStorage(_ context.Context, _ string, _, _ uint64, command protocol.SandboxStorageCommand) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.command = command
	return nil
}

func (m *managedDisks) ObserveStorage(_ context.Context, _ string, _ uint64) (protocol.SandboxStorageObservation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at := time.Now().UTC()
	// The identities come from the accepted command, as the real manager's do:
	// hubd refuses an observation of disks it does not own.
	disk := func(identity string, held bool) protocol.SandboxDiskObservation {
		if !held {
			return protocol.SandboxDiskObservation{Identity: identity, MeasuredAt: &at, Unavailable: "Docker disk not provisioned"}
		}
		allocated := int64(4096)
		return protocol.SandboxDiskObservation{Identity: identity, HostAllocatedBytes: &allocated, MeasuredAt: &at}
	}
	return protocol.SandboxStorageObservation{
		At:              at,
		Working:         disk(m.command.WorkingIdentity, m.working),
		Volumes:         disk(m.command.VolumeIdentity, m.volumes),
		UncleanShutdown: m.unclean, NothingRunning: !m.live,
	}, nil
}

func (m *managedDisks) ReclaimDockerWorking(context.Context, string, uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.working, m.live = false, false
	return nil
}

func (m *managedDisks) PurgeDockerData(context.Context, string, uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.working, m.volumes, m.live = false, false, false
	return nil
}

func (m *managedDisks) ForceStop(context.Context, string, uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	// A kill of a live VM is recorded unclean; one that found nothing running
	// records nothing, and says so through the observation instead.
	m.unclean, m.live = m.live, false
	return nil
}

func (m *managedDisks) CleanupDockerStorage(context.Context, string, uint64, []string, []string) (protocol.CleanupResult, protocol.CleanupResult) {
	absent := protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
	return absent, absent
}

// hubWithSandboxTopic is a real hubd store holding one ready sandboxed topic.
func hubWithSandboxTopic(t *testing.T, topicID string) (*store.Store, store.LifecycleSnapshot) {
	t.Helper()
	hub := storetest.Open(t)
	project, err := hub.ResolveProject(t.Context(), testProject("acme/api"))
	if err != nil {
		t.Fatal(err)
	}
	created, err := hub.CreateTopicLifecycle(t.Context(), store.Topic{
		ID: topicID, NodeID: "nod_1", Name: "api", ProjectID: project.ProjectID, Repo: project.Namespace, Dir: "/work/api",
		NameSource: store.NameDefault, ImageTag: testImageTag,
	}, "opn_create", store.ExecutionProfile{Image: "ghcr.io/acme/dev:1", Harnesses: []string{"claude-code"}})
	if err != nil {
		t.Fatal(err)
	}
	if created.Generation != 1 {
		t.Fatalf("sandbox creation generation = %d, want 1", created.Generation)
	}
	ready, err := hub.ApplyLifecycleProgress(t.Context(), topicID, lifecycle.Progress{
		OperationID: created.Op.ID, Generation: created.Generation,
		Daemon: "ins_node", Seq: 1, Status: lifecycle.StatusSucceeded,
	}, "ins_node")
	if err != nil {
		t.Fatal(err)
	}
	return hub, ready
}

func hubTopicProject(t *testing.T, hub *store.Store, topicID string) store.Project {
	t.Helper()
	topic, found, err := hub.FindTopic(t.Context(), topicID)
	if err != nil || !found || topic.ProjectID == 0 {
		t.Fatalf("repository topic identity = %+v, found %v, error %v", topic, found, err)
	}
	project, err := hub.Project(t.Context(), topic.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	return project
}

// TestManagedLifecycleReportsSettleOnARealHub is the seam the two sides meet
// on: whatever the node announces for a managed operation has to be a report
// hubd accepts. Every one of these was refused — a success carrying retained
// evidence, a stop with no cleanup proof, a force stop with no unclean
// evidence — and no test crossed the two packages to notice.
func TestManagedLifecycleReportsSettleOnARealHub(t *testing.T) {
	t.Parallel()

	for _, want := range []struct {
		name       string
		kind       lifecycle.Kind
		operation  protocol.OperationKind
		state      lifecycle.State
		incarnated bool
		live       bool
	}{
		{"suspend", lifecycle.KindSuspend, protocol.OperationSuspend, lifecycle.StateStopped, false, true},
		{"delete docker data", lifecycle.KindDeleteDockerData, protocol.OperationDeleteDockerData, lifecycle.StateStopped, true, true},
		{"force stop", lifecycle.KindForceStop, protocol.OperationForceStop, lifecycle.StateStopped, false, true},
		{"force stop with nothing running", lifecycle.KindForceStop, protocol.OperationForceStop, lifecycle.StateStopped, false, false},
		// Activation files the topic back as available; it boots no VM, so the
		// state it settles at is stopped.
		{"activate", lifecycle.KindActivate, protocol.OperationActivate, lifecycle.StateStopped, false, true},
	} {
		t.Run(want.name, func(t *testing.T) {
			t.Parallel()
			const topicID = "tpc_managed"
			hub, ready := hubWithSandboxTopic(t, topicID)
			project := hubTopicProject(t, hub, topicID)
			before, err := hub.TopicSandboxStorage(t.Context(), topicID)
			if err != nil {
				t.Fatal(err)
			}
			accepted, err := hub.IntendLifecycle(t.Context(), topicID, want.kind, "opn_managed", ready.Revision)
			if err != nil {
				t.Fatal(err)
			}
			command, err := hub.SandboxStorageCommand(t.Context(), topicID, accepted.Op.ID)
			if err != nil || command == nil {
				t.Fatalf("pinned command = %+v, %v", command, err)
			}

			n, _, sink, dir := boundNode(t)
			// The command is seeded as well as configured: an activation never
			// calls ConfigureStorage, and the real manager reads the same
			// association back off the root's labels.
			disks := &managedDisks{
				recordingSandbox: newRecordingSandbox(),
				working:          true, volumes: true, live: want.live, command: *command,
			}
			n.UseSandbox(disks, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
			if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
				TopicID: topicID, OperationID: accepted.Op.ID, Kind: want.operation,
				Generation: accepted.Generation, Revision: accepted.Revision, ImageTag: testImageTag, SandboxStorage: command, Project: project.Descriptor, Repo: project.Namespace, Dir: dir,
			}); err != nil {
				t.Fatalf("accept: %v", err)
			}
			report := awaitTerminalLifecycleReport(t, sink)
			if report.Status != protocol.OperationSucceeded {
				t.Fatalf("the node failed the operation: %+v", report.Failure)
			}
			// hubd refuses a success that carries one; the retained form is a
			// failure's evidence, not a success's.
			if report.Retained != "" {
				t.Fatalf("a success carried retained evidence: %s", report.Retained)
			}

			// Exactly what hubd's report route does with what the node sent.
			settled, err := hub.ApplyLifecycleProgress(t.Context(), topicID, lifecycle.Progress{
				SandboxStorage: report.SandboxStorage, OperationID: report.OperationID,
				Generation: report.Generation, Daemon: report.Daemon, Seq: report.Seq,
				Status: lifecycle.Status(report.Status), Retained: lifecycle.State(report.Retained),
				Cleanup: report.Cleanup,
			}, report.Daemon)
			if err != nil {
				t.Fatalf("hubd refused the node's %s report: %v", want.name, err)
			}
			if settled.State != want.state || settled.Op.Status != lifecycle.StatusSucceeded {
				t.Fatalf("settled = %s / %s", settled.State, settled.Op.Status)
			}

			after, err := hub.TopicSandboxStorage(t.Context(), topicID)
			if err != nil {
				t.Fatal(err)
			}
			if want.incarnated != (after.VolumeIncarnation > before.VolumeIncarnation) {
				t.Fatalf("volume incarnation %d -> %d", before.VolumeIncarnation, after.VolumeIncarnation)
			}
			if want.incarnated && after.PurgedAt == "" {
				t.Fatal("a deliberate Docker deletion left no purge marker")
			}
			unclean := want.kind == lifecycle.KindForceStop && want.live
			if unclean != (after.UncleanShutdownAt != "") {
				t.Fatalf("unclean shutdown stamp = %q", after.UncleanShutdownAt)
			}
		})
	}
}

// Activate, Stop, Force stop and Delete Docker data each leave the topic's root
// running or filed. Over a runtime home that holds neither — a node moved to a
// new data root — none of them reports success, and none stops or reclaims
// anything first: the hub would file a topic whose data is gone as available.
func TestAManagedOperationOnATopicTheRuntimeHomeLostFailsByName(t *testing.T) {
	t.Parallel()

	for _, want := range []struct {
		kind      lifecycle.Kind
		operation protocol.OperationKind
	}{
		{lifecycle.KindActivate, protocol.OperationActivate},
		{lifecycle.KindSuspend, protocol.OperationSuspend},
		{lifecycle.KindForceStop, protocol.OperationForceStop},
		{lifecycle.KindDeleteDockerData, protocol.OperationDeleteDockerData},
	} {
		t.Run(string(want.operation), func(t *testing.T) {
			t.Parallel()
			const topicID = "tpc_managed"
			hub, ready := hubWithSandboxTopic(t, topicID)
			project := hubTopicProject(t, hub, topicID)
			accepted, err := hub.IntendLifecycle(t.Context(), topicID, want.kind, "opn_managed", ready.Revision)
			if err != nil {
				t.Fatal(err)
			}
			command, err := hub.SandboxStorageCommand(t.Context(), topicID, accepted.Op.ID)
			if err != nil || command == nil {
				t.Fatalf("pinned command = %+v, %v", command, err)
			}

			n, _, sink, dir := boundNode(t)
			disks := &managedDisks{recordingSandbox: newRecordingSandbox(), gone: true, working: true, volumes: true, command: *command}
			n.UseSandbox(disks, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
			// Built: its preparation finished, and the mark outlived the move.
			if accepted.Generation != 1 {
				t.Fatalf("generation %d, want the fixture's first", accepted.Generation)
			}
			preparedMarks(t, n, topicID)
			if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
				TopicID: topicID, OperationID: accepted.Op.ID, Kind: want.operation,
				Generation: accepted.Generation, Revision: accepted.Revision, ImageTag: testImageTag, SandboxStorage: command, Project: project.Descriptor, Repo: project.Namespace, Dir: dir,
			}); err != nil {
				t.Fatalf("accept: %v", err)
			}
			report := awaitTerminalLifecycleReport(t, sink)
			if report.Status != protocol.OperationFailed || report.Failure == nil {
				t.Fatalf("the node reported %s over a lost root: %+v", report.Status, report.Failure)
			}
			for _, wanted := range []string{protocol.SandboxResourceIdentity(topicID, accepted.Generation), "runtime home", "Destroy & recreate"} {
				if !strings.Contains(report.Failure.Message, wanted) {
					t.Errorf("failure %q does not mention %q", report.Failure.Message, wanted)
				}
			}
			disks.mu.Lock()
			defer disks.mu.Unlock()
			if !disks.working || !disks.volumes {
				t.Errorf("the refused %s reclaimed disks: working %v, volumes %v", want.operation, disks.working, disks.volumes)
			}
		})
	}
}

// A topic whose first preparation failed before a VM existed was never built:
// Stop files it as before rather than reporting data that never existed as
// lost.
func TestStopOfATopicNeverBuiltStillSucceeds(t *testing.T) {
	t.Parallel()
	const topicID = "tpc_managed"
	hub, ready := hubWithSandboxTopic(t, topicID)
	project := hubTopicProject(t, hub, topicID)
	accepted, err := hub.IntendLifecycle(t.Context(), topicID, lifecycle.KindSuspend, "opn_managed", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	command, err := hub.SandboxStorageCommand(t.Context(), topicID, accepted.Op.ID)
	if err != nil || command == nil {
		t.Fatalf("pinned command = %+v, %v", command, err)
	}

	n, _, sink, dir := boundNode(t)
	disks := &managedDisks{recordingSandbox: newRecordingSandbox(), gone: true, working: true, command: *command}
	n.UseSandbox(disks, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topicID, OperationID: accepted.Op.ID, Kind: protocol.OperationSuspend,
		Generation: accepted.Generation, Revision: accepted.Revision, ImageTag: testImageTag, SandboxStorage: command, Project: project.Descriptor, Repo: project.Namespace, Dir: dir,
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if report := awaitTerminalLifecycleReport(t, sink); report.Status != protocol.OperationSucceeded {
		t.Fatalf("Stop of a never-built topic failed: %+v", report.Failure)
	}
	disks.mu.Lock()
	defer disks.mu.Unlock()
	if disks.working {
		t.Error("Stop of a never-built topic left its working disk")
	}
}
