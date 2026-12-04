package store

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestSandboxStorageSuspendDoesNotForgetInterruptedRecreateCustody(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	nodeID := enrol(t, s, "sandbox node").Node.ID
	if _, err := s.CreateTopicLifecycle(ctx, Topic{ID: "storage", NodeID: nodeID, ProjectID: testProject(t, s, "acme/project"), Repo: "acme/project", Dir: "/work"}, "prepare", ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	ready := makeReady(t, s, "storage", "prepare")
	recreate, err := s.IntendLifecycle(ctx, "storage", lifecycle.KindRecreate, "recreate", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	if _, err := s.SetTopicView(ctx, nodeID, "storage", TopicViewPatch{Stopped: &yes}); err != nil {
		t.Fatal(err)
	}
	suspend, _, err := s.Lifecycle(ctx, "storage")
	if err != nil {
		t.Fatal(err)
	}
	if len(suspend.RecreateCleanup.Terminals) != 0 || len(suspend.RecreateCleanup.Snapshots) != 0 || len(suspend.RecreateCleanup.DockerVolumes) != 0 {
		t.Fatalf("suspend would delete retained state: %+v", suspend.RecreateCleanup)
	}
	if _, err := s.SetTopicView(ctx, nodeID, "storage", TopicViewPatch{Stopped: &no}); err != nil {
		t.Fatal(err)
	}
	active, _, err := s.Lifecycle(ctx, "storage")
	if err != nil {
		t.Fatal(err)
	}
	active, err = s.ApplyLifecycleProgress(ctx, "storage", lifecycle.Progress{OperationID: active.Op.ID, Generation: active.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.IntendLifecycle(ctx, "storage", lifecycle.KindRecreate, "next-recreate", active.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(next.RecreateCleanup.Snapshots, protocol.SandboxResourceIdentity("storage", recreate.Generation-1)) || len(next.RecreateCleanup.DockerVolumes) != 0 {
		t.Fatalf("lost deferred custody: %+v", next.RecreateCleanup)
	}
}

func storageReady(t *testing.T, s *Store, id string) LifecycleSnapshot {
	t.Helper()
	created := createSandboxTopic(t, s, id)
	ready, err := s.ApplyLifecycleProgress(t.Context(), id, lifecycle.Progress{OperationID: created.Op.ID, Generation: created.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	return ready
}

func TestSandboxStorageDefaultsSaveAndApplyAreSeparate(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	ready := storageReady(t, s, "storage")
	value, err := s.TopicSandboxStorage(ctx, ready.TopicID)
	if err != nil {
		t.Fatal(err)
	}
	if !value.Desired.Enabled || value.Desired.Capacities != (protocol.SandboxStorageCapacities{RootBytes: 8 << 30, WorkingBytes: 32 << 30, VolumeBytes: 8 << 30}) || value.Applied != nil || value.VolumeIncarnation != 1 {
		t.Fatalf("initial = %+v", value)
	}
	defaults := value.Desired
	defaults.Capacities.RootBytes = 16 << 30
	if err := s.SetSandboxStorageDefaults(ctx, defaults); err != nil {
		t.Fatal(err)
	}
	storageReady(t, s, "future")
	future, err := s.TopicSandboxStorage(ctx, "future")
	if err != nil || future.Desired != defaults {
		t.Fatalf("future = %+v, %v", future, err)
	}
	value, err = s.TopicSandboxStorage(ctx, "storage")
	if err != nil || value.Desired.Capacities.RootBytes != 8<<30 {
		t.Fatalf("existing changed: %+v %v", value, err)
	}
	off := false
	value, err = s.SetTopicSandboxStorage(ctx, "storage", SandboxStoragePatch{ExpectedRevision: ready.Revision, Enabled: &off, Capacities: &defaults.Capacities})
	if err != nil || !value.RestartRequired || value.Applied != nil {
		t.Fatalf("save = %+v %v", value, err)
	}
	if _, err := s.SetTopicSandboxStorage(ctx, "storage", SandboxStoragePatch{ExpectedRevision: ready.Revision, Enabled: &off}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale save = %v", err)
	}
	shrink := defaults.Capacities
	shrink.RootBytes = 8 << 30
	if _, err := s.SetTopicSandboxStorage(ctx, "storage", SandboxStoragePatch{ExpectedRevision: value.Revision, Capacities: &shrink}); !errors.Is(err, ErrSandboxStorage) {
		t.Fatalf("shrink = %v", err)
	}
	restart, err := s.IntendLifecycle(ctx, "storage", lifecycle.KindRestart, "restart", value.Revision)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := s.SandboxStorageCommand(ctx, "storage", restart.Op.ID)
	if err != nil || pinned == nil || pinned.Settings != value.Desired {
		t.Fatalf("pinned = %+v %v", pinned, err)
	}
	if _, err := s.SetTopicSandboxStorage(ctx, "storage", SandboxStoragePatch{ExpectedRevision: restart.Revision, Enabled: &off}); !errors.Is(err, lifecycle.ErrActiveOperation) {
		t.Fatalf("save during restart = %v", err)
	}
	observation := storageObservation(s, "storage", restart.Generation, value.VolumeIncarnation)
	observation.Docker = &protocol.SandboxDockerObservation{Applied: pinned.Settings, Health: "off", At: s.now()}
	if _, err := s.ApplyLifecycleProgress(ctx, "storage", lifecycle.Progress{OperationID: "restart", Generation: restart.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, SandboxStorage: &observation}, "daemon"); err != nil {
		t.Fatal(err)
	}
	value, err = s.TopicSandboxStorage(ctx, "storage")
	if err != nil || value.Applied == nil || *value.Applied != value.Desired || value.RestartRequired {
		t.Fatalf("applied = %+v %v", value, err)
	}
}

func storageObservation(s *Store, id string, generation, incarnation uint64) protocol.SandboxStorageObservation {
	return protocol.SandboxStorageObservation{
		At: s.now(), Root: protocol.SandboxDiskObservation{Identity: protocol.TopicResourceIdentity(id, generation), Unavailable: "not sampled"},
		Working: protocol.SandboxDiskObservation{Identity: protocol.DockerWorkingResourceIdentity(id, generation), Unavailable: "not sampled"},
		Volumes: protocol.SandboxDiskObservation{Identity: protocol.DockerVolumeResourceIdentity(id, incarnation), Unavailable: "not sampled"},
	}
}

func storageCleanup(s *Store, id, op string, generation uint64) *protocol.CleanupAck {
	absent := protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
	return &protocol.CleanupAck{TopicID: id, OperationID: op, Generation: generation, CompletedAt: s.now(), Terminals: absent, VMs: absent, Snapshots: absent, Prepared: absent, Output: absent, Signing: absent, Sentinels: absent, Minted: absent, DockerWorking: absent, DockerVolumes: absent}
}

func TestSandboxStoragePurgeAndRecreateRetainDifferentCustody(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	ready := storageReady(t, s, "storage")
	before, err := s.TopicSandboxStorage(ctx, "storage")
	if err != nil {
		t.Fatal(err)
	}
	recreated, err := s.IntendLifecycle(ctx, "storage", lifecycle.KindRecreate, "recreate", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if len(recreated.RecreateCleanup.DockerVolumes) != 0 || len(recreated.RecreateCleanup.DockerWorking) != 1 {
		t.Fatalf("recreate cleanup = %+v", recreated.RecreateCleanup)
	}
	proof := storageCleanup(s, "storage", "recreate", recreated.Generation)
	recreated, err = s.ApplyLifecycleProgress(ctx, "storage", lifecycle.Progress{OperationID: "recreate", Generation: recreated.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Cleanup: proof}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.TopicSandboxStorage(ctx, "storage")
	if err != nil || after.VolumeIdentity != before.VolumeIdentity {
		t.Fatalf("volume changed during recreate: %+v %v", after, err)
	}
	purge, err := s.IntendLifecycle(ctx, "storage", lifecycle.KindDeleteDockerData, "purge", recreated.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if len(purge.RecreateCleanup.DockerVolumes) != 1 || purge.RecreateCleanup.DockerVolumes[0] != before.VolumeIdentity {
		t.Fatalf("purge cleanup = %+v", purge.RecreateCleanup)
	}
	if _, err := s.ApplyLifecycleProgress(ctx, "storage", lifecycle.Progress{OperationID: "purge", Generation: purge.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon"); !errors.Is(err, lifecycle.ErrInvalidReport) {
		t.Fatalf("unproven purge = %v", err)
	}
	purge, err = s.ApplyLifecycleProgress(ctx, "storage", lifecycle.Progress{OperationID: "purge", Generation: purge.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Cleanup: storageCleanup(s, "storage", "purge", purge.Generation)}, "daemon")
	if err != nil || purge.State != lifecycle.StateStopped {
		t.Fatalf("purge = %+v %v", purge, err)
	}
	after, err = s.TopicSandboxStorage(ctx, "storage")
	if err != nil || after.VolumeIncarnation != 2 || after.PurgedAt == "" || after.Desired != before.Desired {
		t.Fatalf("purged = %+v %v", after, err)
	}
}

// Hubd remembers that a volume store exists from the node's first measured
// capacity, tells every later command so, and forgets only through a purge.
func TestSandboxStorageVolumeExpectationFollowsProvisioningAndPurge(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	ready := storageReady(t, s, "storage")
	first, err := s.SandboxStorageCommand(ctx, "storage", ready.Op.ID)
	if err != nil || first == nil || first.VolumeExpected {
		t.Fatalf("before any measurement = %+v %v", first, err)
	}
	observation := storageObservation(s, "storage", ready.Generation, 1)
	capacity := int64(8 << 30)
	observation.Volumes.CapacityBytes = &capacity
	if err := s.ApplySandboxStorageReport(ctx, "nod_1", "daemon", protocol.SandboxStorageReport{TopicID: "storage", OperationID: ready.Op.ID, Generation: ready.Generation, Daemon: "daemon", Seq: 1, Observation: observation}); err != nil {
		t.Fatal(err)
	}
	ready, _, err = s.Lifecycle(ctx, "storage")
	if err != nil {
		t.Fatal(err)
	}
	recreate, err := s.IntendLifecycle(ctx, "storage", lifecycle.KindRecreate, "recreate", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := s.SandboxStorageCommand(ctx, "storage", "recreate")
	if err != nil || pinned == nil || !pinned.VolumeExpected {
		t.Fatalf("after a measured volume store = %+v %v", pinned, err)
	}
	recreate, err = s.ApplyLifecycleProgress(ctx, "storage", lifecycle.Progress{OperationID: "recreate", Generation: recreate.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Cleanup: storageCleanup(s, "storage", "recreate", recreate.Generation)}, "daemon")
	if err != nil {
		t.Fatal(err)
	}
	purge, err := s.IntendLifecycle(ctx, "storage", lifecycle.KindDeleteDockerData, "purge", recreate.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyLifecycleProgress(ctx, "storage", lifecycle.Progress{OperationID: "purge", Generation: purge.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Cleanup: storageCleanup(s, "storage", "purge", purge.Generation)}, "daemon"); err != nil {
		t.Fatal(err)
	}
	purged, _, err := s.Lifecycle(ctx, "storage")
	if err != nil {
		t.Fatal(err)
	}
	restart, err := s.IntendLifecycle(ctx, "storage", lifecycle.KindRestart, "restart", purged.Revision)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err = s.SandboxStorageCommand(ctx, "storage", restart.Op.ID)
	if err != nil || pinned == nil || pinned.VolumeExpected || pinned.VolumeIncarnation != 2 {
		t.Fatalf("after an acknowledged purge = %+v %v", pinned, err)
	}
}

func TestSandboxStorageFilingIsDurableAndStartFencesAPendingSuspend(t *testing.T) {
	s, _ := open(t)
	enrolFixtureNode(t, s, "nod_1")
	ctx := t.Context()
	ready := storageReady(t, s, "storage")
	yes, no := true, false
	if _, err := s.SetTopicView(ctx, "nod_1", ready.TopicID, TopicViewPatch{Stopped: &yes}); err != nil {
		t.Fatal(err)
	}
	suspend, found, err := s.Lifecycle(ctx, ready.TopicID)
	if err != nil || !found || suspend.Op.Kind != lifecycle.KindSuspend || suspend.State != lifecycle.StateReady {
		t.Fatalf("pending suspend = %+v %v", suspend, err)
	}
	queue, err := s.PendingLifecycleDeliveries(ctx)
	if err != nil || len(queue) != 1 || queue[0].OperationID != suspend.Op.ID {
		t.Fatalf("pending = %+v %v", queue, err)
	}
	if _, err := s.SetTopicView(ctx, "nod_1", ready.TopicID, TopicViewPatch{Stopped: &no}); err != nil {
		t.Fatal(err)
	}
	active, _, err := s.Lifecycle(ctx, ready.TopicID)
	if err != nil || active.Op.Kind != lifecycle.KindActivate {
		t.Fatalf("active fence = %+v %v", active, err)
	}
	if _, err := s.ApplyLifecycleProgress(ctx, ready.TopicID, lifecycle.Progress{OperationID: suspend.Op.ID, Generation: suspend.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Cleanup: storageCleanup(s, ready.TopicID, suspend.Op.ID, suspend.Generation)}, "daemon"); !errors.Is(err, lifecycle.ErrStaleReport) {
		t.Fatalf("stale suspend = %v", err)
	}
	active, err = s.ApplyLifecycleProgress(ctx, ready.TopicID, lifecycle.Progress{OperationID: active.Op.ID, Generation: active.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}, "daemon")
	if err != nil || active.State != lifecycle.StateStopped {
		t.Fatalf("active completion = %+v %v", active, err)
	}
}

func TestStartRestartsAStoppedSandbox(t *testing.T) {
	s, _ := open(t)
	enrolFixtureNode(t, s, "nod_1")
	ctx := t.Context()
	ready := storageReady(t, s, "storage")
	yes, no := true, false
	if _, err := s.SetTopicView(ctx, "nod_1", ready.TopicID, TopicViewPatch{Stopped: &yes}); err != nil {
		t.Fatal(err)
	}
	suspend, _, err := s.Lifecycle(ctx, ready.TopicID)
	if err != nil || suspend.Op.Kind != lifecycle.KindSuspend {
		t.Fatalf("stop = %+v %v", suspend, err)
	}
	stopped, err := s.ApplyLifecycleProgress(ctx, ready.TopicID, lifecycle.Progress{OperationID: suspend.Op.ID, Generation: suspend.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Cleanup: storageCleanup(s, ready.TopicID, suspend.Op.ID, suspend.Generation)}, "daemon")
	if err != nil || stopped.State != lifecycle.StateStopped {
		t.Fatalf("suspended = %+v %v", stopped, err)
	}
	view, err := s.SetTopicView(ctx, "nod_1", ready.TopicID, TopicViewPatch{Stopped: &no})
	if err != nil || view.Stopped {
		t.Fatalf("start = %+v %v", view, err)
	}
	restart, _, err := s.Lifecycle(ctx, ready.TopicID)
	if err != nil || restart.Op.Kind != lifecycle.KindRestart || restart.Op.Status != lifecycle.StatusAccepted || restart.Generation != ready.Generation {
		t.Fatalf("restart = %+v %v", restart, err)
	}
	queue, err := s.PendingLifecycleDeliveries(ctx)
	if err != nil || len(queue) != 1 || queue[0].OperationID != restart.Op.ID || queue[0].Kind != lifecycle.KindRestart {
		t.Fatalf("pending = %+v %v", queue, err)
	}
}

func TestStartRestartsAnIdleStoppedSandboxAndLeavesARunningOneAlone(t *testing.T) {
	s, _ := open(t)
	enrolFixtureNode(t, s, "nod_1")
	ctx := t.Context()
	ready := storageReady(t, s, "storage")
	no := false
	if _, err := s.SetTopicView(ctx, "nod_1", ready.TopicID, TopicViewPatch{Stopped: &no}); err != nil {
		t.Fatal(err)
	}
	running, _, err := s.Lifecycle(ctx, ready.TopicID)
	if err != nil || running.Op.ID != ready.Op.ID || running.Revision != ready.Revision {
		t.Fatalf("a running sandbox was restarted = %+v %v", running, err)
	}
	idle, err := s.ApplyLifecycleIdleStop(ctx, ready.TopicID, "daemon", ready.Op.ID, 1, ready.Generation)
	if err != nil || idle.State != lifecycle.StateStopped {
		t.Fatalf("idle stop = %+v %v", idle, err)
	}
	view, err := s.SetTopicView(ctx, "nod_1", ready.TopicID, TopicViewPatch{Stopped: &no})
	if err != nil || view.Stopped || view.Archived {
		t.Fatalf("start = %+v %v", view, err)
	}
	restart, _, err := s.Lifecycle(ctx, ready.TopicID)
	if err != nil || restart.Op.Kind != lifecycle.KindRestart || restart.Op.Status != lifecycle.StatusAccepted {
		t.Fatalf("restart = %+v %v", restart, err)
	}
}

func TestSandboxStorageObservationRejectsWrongCustodyAndKeepsUnknownMeasurements(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	ready := storageReady(t, s, "storage")
	report := protocol.SandboxStorageReport{TopicID: "storage", OperationID: ready.Op.ID, Generation: ready.Generation, Daemon: "daemon", Seq: 1, Observation: storageObservation(s, "storage", ready.Generation, 1)}
	if err := s.ApplySandboxStorageReport(ctx, "nod_other", "daemon", report); !errors.Is(err, lifecycle.ErrStaleReport) {
		t.Fatalf("wrong owner = %v", err)
	}
	if err := s.ApplySandboxStorageReport(ctx, "nod_1", "new-daemon", report); !errors.Is(err, lifecycle.ErrStaleReport) {
		t.Fatalf("old daemon = %v", err)
	}
	if err := s.ApplySandboxStorageReport(ctx, "nod_1", "daemon", report); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplySandboxStorageReport(ctx, "nod_1", "daemon", report); !errors.Is(err, lifecycle.ErrStaleReport) {
		t.Fatalf("duplicate sample = %v", err)
	}
	value, err := s.TopicSandboxStorage(ctx, "storage")
	if err != nil || value.Observation == nil || value.Observation.Volumes.HostAllocatedBytes != nil {
		t.Fatalf("unknown allocation = %+v %v", value, err)
	}
	report.Seq++
	report.Generation++
	if err := s.ApplySandboxStorageReport(ctx, "nod_1", "daemon", report); !errors.Is(err, lifecycle.ErrStaleReport) {
		t.Fatalf("wrong generation = %v", err)
	}
}

func TestSandboxStorageForceStopEvidenceSurvivesObservationRefreshAndReopen(t *testing.T) {
	path := freshDatabase(t)
	s := openAt(t, path)
	ctx := t.Context()
	ready := storageReady(t, s, "storage")
	force, err := s.IntendLifecycle(ctx, "storage", lifecycle.KindForceStop, "force", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	report := lifecycle.Progress{OperationID: "force", Generation: force.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded}
	if _, err := s.ApplyLifecycleProgress(ctx, "storage", report, "daemon"); !errors.Is(err, lifecycle.ErrInvalidReport) {
		t.Fatalf("unproven force stop = %v", err)
	}
	observation := storageObservation(s, "storage", force.Generation, 1)
	observation.UncleanShutdown = true
	report.SandboxStorage = &observation
	force, err = s.ApplyLifecycleProgress(ctx, "storage", report, "daemon")
	if err != nil || force.State != lifecycle.StateStopped {
		t.Fatalf("force stop = %+v %v", force, err)
	}
	observation.UncleanShutdown = false
	observation.At = observation.At.Add(time.Second)
	if err := s.ApplySandboxStorageReport(ctx, "nod_1", "daemon", protocol.SandboxStorageReport{TopicID: "storage", OperationID: "force", Generation: force.Generation, Daemon: "daemon", Seq: 1, Observation: observation}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openAt(t, path)
	value, err := reopened.TopicSandboxStorage(ctx, "storage")
	if err != nil || value.UncleanShutdownAt == "" || value.Observation == nil || value.Observation.UncleanShutdown || value.VolumeIncarnation != 1 {
		t.Fatalf("retained force stop = %+v %v", value, err)
	}
}

// A restarted node's reconnect report carries the storage observation its
// last operation recorded, which the periodic samples since have superseded.
// The older observation is not stored, and the report's environment evidence
// still applies: a ready topic whose VM stopped with the node becomes stopped.
func TestReconcileAppliesEvidenceBesideAnOlderStorageObservation(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	ready := storageReady(t, s, "storage")
	applied := storageObservation(s, "storage", ready.Generation, 1)
	sample := applied
	sample.At = applied.At.Add(time.Minute)
	if err := s.ApplySandboxStorageReport(ctx, "nod_1", "daemon", protocol.SandboxStorageReport{
		TopicID: "storage", OperationID: ready.Op.ID, Generation: ready.Generation, Daemon: "daemon", Seq: 1, Observation: sample,
	}); err != nil {
		t.Fatalf("periodic sample: %v", err)
	}

	stopped, err := s.ApplyLifecycleReconcile(ctx, "storage", lifecycle.Reconcile{
		Daemon: "restarted", Seq: 1, OperationID: ready.Op.ID, Generation: ready.Generation,
		Outcome: lifecycle.StatusSucceeded, SandboxStorage: &applied, Evidence: lifecycle.EvidenceStopped,
	})
	if err != nil || stopped.State != lifecycle.StateStopped {
		t.Fatalf("reconcile = %+v %v, want stopped", stopped.Record, err)
	}
	value, err := s.TopicSandboxStorage(ctx, "storage")
	if err != nil || value.Observation == nil || !value.Observation.At.Equal(sample.At) {
		t.Fatalf("stored observation = %+v %v, want the newer sample kept", value.Observation, err)
	}
}
