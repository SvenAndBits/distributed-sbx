package store

import (
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestCreateTopicLifecycleRecoversOnlyTheSameCreationPayload(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	topic := Topic{
		ID: "tpc_first", NodeID: "nod_1", CreateRequestID: "req_create", Name: "api",
		ProjectID: testProject(t, s, "acme/api"), Repo: "acme/api", Dir: "/work/api", NameSource: NameUser,
	}
	profile := ExecutionProfile{}
	first, err := s.CreateTopicLifecycle(t.Context(), topic, "op_first", profile)
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	if _, err := s.ApplyLifecycleProgress(t.Context(), first.TopicID, lifecycle.Progress{
		OperationID: "op_first", Generation: 1, Daemon: "daemon_1", Seq: 1,
		Status: lifecycle.StatusSucceeded, Digest: "sha256:resolved",
		Profile: &lifecycle.Profile{Image: "ghcr.io/acme/dev:1", Harnesses: []string{"claude-code"}},
	}, "daemon_1"); err != nil {
		t.Fatalf("advance committed lifecycle before retry: %v", err)
	}
	if renamed, err := s.RenameTopic(t.Context(), first.TopicID, "renamed api", NameUser); err != nil || !renamed {
		t.Fatalf("rename committed topic: renamed %v, err %v", renamed, err)
	}
	topic.ID = "tpc_retry"
	recovered, err := s.CreateTopicLifecycle(t.Context(), topic, "op_retry", profile)
	if err != nil {
		t.Fatalf("recover create: %v", err)
	}
	if recovered.TopicID != first.TopicID || recovered.Op == nil || first.Op == nil || recovered.Op.ID != first.Op.ID {
		t.Fatalf("first = %+v, recovered = %+v", first, recovered)
	}

	topic.Name = "renamed api"
	if _, err := s.CreateTopicLifecycle(t.Context(), topic, "op_conflict", profile); !errors.Is(err, ErrCreateRequestConflict) {
		t.Fatalf("payload matching the renamed topic error = %v, want ErrCreateRequestConflict", err)
	}
}

func TestConcurrentTopicCreationRequestsCreateOneLifecycle(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	const attempts = 8
	type answer struct {
		snapshot LifecycleSnapshot
		err      error
	}
	answers := make(chan answer, attempts)
	var ready sync.WaitGroup
	ready.Add(attempts)
	start := make(chan struct{})
	for attempt := 0; attempt < attempts; attempt++ {
		go func(attempt int) {
			ready.Done()
			<-start
			snapshot, err := s.CreateTopicLifecycle(t.Context(), Topic{
				ID: "tpc_concurrent_" + string(rune('a'+attempt)), NodeID: "nod_1",
				CreateRequestID: "req_concurrent", Name: "api", ProjectID: testProject(t, s, "acme/api"), Repo: "acme/api", Dir: "/work/api",
				NameSource: NameUser,
			}, "op_concurrent_"+string(rune('a'+attempt)), ExecutionProfile{})
			answers <- answer{snapshot: snapshot, err: err}
		}(attempt)
	}
	ready.Wait()
	close(start)

	var topicID, operationID string
	for attempt := 0; attempt < attempts; attempt++ {
		answer := <-answers
		if answer.err != nil {
			t.Fatalf("concurrent create: %v", answer.err)
		}
		if answer.snapshot.Op == nil {
			t.Fatal("concurrent create returned no operation")
		}
		if topicID == "" {
			topicID, operationID = answer.snapshot.TopicID, answer.snapshot.Op.ID
		}
		if answer.snapshot.TopicID != topicID || answer.snapshot.Op.ID != operationID {
			t.Fatalf("concurrent result = %+v, want topic %s operation %s", answer.snapshot, topicID, operationID)
		}
	}
	topics, err := s.Topics(t.Context())
	if err != nil {
		t.Fatalf("list topics: %v", err)
	}
	if len(topics) != 1 {
		t.Fatalf("concurrent create recorded %d topics: %+v", len(topics), topics)
	}
}

func createSandboxTopic(t *testing.T, s *Store, topicID string) LifecycleSnapshot {
	t.Helper()

	snap, err := s.CreateTopicLifecycle(t.Context(), Topic{
		ID: topicID, NodeID: "nod_1", Name: "api", ProjectID: testProject(t, s, "acme/api"), Repo: "acme/api", Dir: "/work/api",
		NameSource: NameDefault,
	}, "op_1", ExecutionProfile{Image: "ghcr.io/acme/dev:1", Harnesses: []string{"claude-code"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return snap
}

func TestAcceptedRecreateRetainsEveryGenerationForExactCleanup(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	ready := makeReady(t, s, createSandboxTopic(t, s, "tpc_recreate_cleanup").TopicID, "op_1")
	accepted, err := s.IntendLifecycle(ctx, "tpc_recreate_cleanup", lifecycle.KindRecreate, "op_2", ready.Revision)
	if err != nil {
		t.Fatalf("accept recreate: %v", err)
	}
	if accepted.Generation != 2 {
		t.Fatalf("accepted generation = %d, want 2", accepted.Generation)
	}
	if _, err := s.ForgetTopic(ctx, "tpc_recreate_cleanup", "nod_1"); err != nil {
		t.Fatalf("forget during recreate: %v", err)
	}
	forget, err := s.Forget(ctx, "tpc_recreate_cleanup")
	if err != nil {
		t.Fatalf("read cleanup errand: %v", err)
	}
	assertCleanupGenerations(t, forget.Manifest, "tpc_recreate_cleanup", []uint64{1, 2})
}

func TestSuccessfulRecreateCollapsesExactCleanupToCurrentGeneration(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	ready := makeReady(t, s, createSandboxTopic(t, s, "tpc_completed_recreate").TopicID, "op_1")
	accepted, err := s.IntendLifecycle(ctx, "tpc_completed_recreate", lifecycle.KindRecreate, "op_2", ready.Revision)
	if err != nil {
		t.Fatalf("accept recreate: %v", err)
	}
	if _, err := s.ApplyLifecycleProgress(ctx, "tpc_completed_recreate", lifecycle.Progress{
		OperationID: "op_2", Generation: accepted.Generation, Daemon: "d1", Seq: 1,
		Status: lifecycle.StatusSucceeded, Digest: "sha256:def", Cleanup: successfulCleanupProof(accepted),
	}, "d1"); err != nil {
		t.Fatalf("complete recreate: %v", err)
	}
	if _, err := s.ForgetTopic(ctx, "tpc_completed_recreate", "nod_1"); err != nil {
		t.Fatalf("forget completed recreate: %v", err)
	}
	forget, err := s.Forget(ctx, "tpc_completed_recreate")
	if err != nil {
		t.Fatalf("read cleanup errand: %v", err)
	}
	assertCleanupGenerations(t, forget.Manifest, "tpc_completed_recreate", []uint64{2})
}

// A restarted node reports the recreate it completed earlier, cleanup proof
// included, as its last-applied evidence. The proof was checked when the
// recreate completed; a later snapshot carrying it again is applied for its
// environment evidence, so a stopped VM moves the ready topic to stopped.
func TestReconcileAfterACompletedRecreateAppliesItsEvidence(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	ready := makeReady(t, s, createSandboxTopic(t, s, "tpc_recreated").TopicID, "op_1")
	accepted, err := s.IntendLifecycle(ctx, "tpc_recreated", lifecycle.KindRecreate, "op_2", ready.Revision)
	if err != nil {
		t.Fatalf("accept recreate: %v", err)
	}
	proof := successfulCleanupProof(accepted)
	completed, err := s.ApplyLifecycleProgress(ctx, "tpc_recreated", lifecycle.Progress{
		OperationID: "op_2", Generation: accepted.Generation, Daemon: "d1", Seq: 1,
		Status: lifecycle.StatusSucceeded, Digest: "sha256:def", Cleanup: proof,
	}, "d1")
	if err != nil || completed.State != lifecycle.StateReady {
		t.Fatalf("complete recreate: %+v err %v", completed.Record, err)
	}

	stopped, err := s.ApplyLifecycleReconcile(ctx, "tpc_recreated", lifecycle.Reconcile{
		Daemon: "d2", Seq: 1, OperationID: "op_2", Generation: accepted.Generation,
		Outcome: lifecycle.StatusSucceeded, Digest: "sha256:def", Cleanup: proof,
		Evidence: lifecycle.EvidenceStopped,
	})
	if err != nil {
		t.Fatalf("reconcile after recreate: %v", err)
	}
	if stopped.State != lifecycle.StateStopped || stopped.Op.Status != lifecycle.StatusSucceeded {
		t.Fatalf("reconciled = %+v op %+v, want stopped with the recreate retained", stopped.Record, stopped.Op)
	}
}

func TestFailedRecreateCarriesEveryOlderGenerationIntoTheNextAttempt(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	ready := makeReady(t, s, createSandboxTopic(t, s, "tpc_recreate_retry").TopicID, "op_1")
	second, err := s.IntendLifecycle(ctx, "tpc_recreate_retry", lifecycle.KindRecreate, "op_2", ready.Revision)
	if err != nil {
		t.Fatalf("accept generation 2: %v", err)
	}
	failed, err := s.ApplyLifecycleProgress(ctx, "tpc_recreate_retry", lifecycle.Progress{
		OperationID: "op_2", Generation: 2, Daemon: "d1", Seq: 1, Status: lifecycle.StatusFailed,
		Failure: &lifecycle.Failure{Category: lifecycle.FailureInfrastructure, Code: "remove_failed", Message: "generation 1 remains"},
	}, "d1")
	if err != nil {
		t.Fatalf("fail generation 2: %v", err)
	}
	third, err := s.IntendLifecycle(ctx, "tpc_recreate_retry", lifecycle.KindRecreate, "op_3", failed.Revision)
	if err != nil {
		t.Fatalf("accept generation 3: %v", err)
	}
	if second.Generation != 2 || third.Generation != 3 {
		t.Fatalf("recreate generations = %d then %d", second.Generation, third.Generation)
	}
	assertCleanupGenerations(t, third.RecreateCleanup, "tpc_recreate_retry", []uint64{1, 2})
}

func TestFailedCleanupProofDoesNotCollapseTheRetainedGeneration(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	ready := makeReady(t, s, createSandboxTopic(t, s, "tpc_failed_cleanup").TopicID, "op_1")
	accepted, err := s.IntendLifecycle(ctx, ready.TopicID, lifecycle.KindRecreate, "op_2", ready.Revision)
	if err != nil {
		t.Fatalf("accept recreate: %v", err)
	}
	proof := successfulCleanupProof(accepted)
	proof.VMs = protocol.CleanupResult{
		Outcome: protocol.CleanupFailed, Code: "remove_failed", Leftovers: slices.Clone(accepted.RecreateCleanup.VMs),
	}
	if _, err := s.ApplyLifecycleProgress(ctx, ready.TopicID, lifecycle.Progress{
		OperationID: "op_2", Generation: 2, Daemon: "d1", Seq: 1,
		Status: lifecycle.StatusSucceeded, Cleanup: proof,
	}, "d1"); !errors.Is(err, lifecycle.ErrInvalidReport) {
		t.Fatalf("failed cleanup proof error = %v, want ErrInvalidReport", err)
	}
	if _, err := s.ForgetTopic(ctx, ready.TopicID, "nod_1"); err != nil {
		t.Fatalf("forget topic: %v", err)
	}
	forget, err := s.Forget(ctx, ready.TopicID)
	if err != nil {
		t.Fatalf("read cleanup errand: %v", err)
	}
	assertCleanupGenerations(t, forget.Manifest, ready.TopicID, []uint64{1, 2})
}

func TestRestartSuccessDoesNotCollapseAnUnrelatedRetainedRange(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	created := createSandboxTopic(t, s, "tpc_restart_range")
	if _, err := s.writer.ExecContext(ctx, `
		UPDATE topic_lifecycles
		SET generation = 3, resource_generation = 1
		WHERE topic_id = ?;
		UPDATE topic_operations
		SET kind = 'restart', generation = 3
		WHERE topic_id = ?`, created.TopicID, created.TopicID); err != nil {
		t.Fatalf("seed retained restart range: %v", err)
	}
	if _, err := s.ApplyLifecycleProgress(ctx, created.TopicID, lifecycle.Progress{
		OperationID: created.Op.ID, Generation: 3, Daemon: "d1", Seq: 1, Status: lifecycle.StatusSucceeded,
	}, "d1"); err != nil {
		t.Fatalf("complete restart: %v", err)
	}
	if _, err := s.ForgetTopic(ctx, created.TopicID, "nod_1"); err != nil {
		t.Fatalf("forget topic: %v", err)
	}
	forget, err := s.Forget(ctx, created.TopicID)
	if err != nil {
		t.Fatalf("read cleanup errand: %v", err)
	}
	assertCleanupGenerations(t, forget.Manifest, created.TopicID, []uint64{1, 2, 3})
}

func assertCleanupGenerations(t *testing.T, manifest protocol.TopicResources, topicID string, generations []uint64) {
	t.Helper()

	wantIdentities := make([]string, 0, len(generations))
	wantVMs := make([]string, 0, len(generations))
	wantSnapshots := make([]string, 0, len(generations))
	for _, generation := range generations {
		wantIdentities = append(wantIdentities, protocol.TopicResourceIdentity(topicID, generation))
		wantVMs = append(wantVMs, protocol.SandboxResourceIdentity(topicID, generation))
		wantSnapshots = append(wantSnapshots, protocol.SandboxResourceIdentity(topicID, generation))
	}
	if !slices.Equal(manifest.VMs, wantVMs) || !slices.Equal(manifest.Snapshots, wantSnapshots) ||
		!slices.Equal(manifest.Prepared, wantIdentities) || !slices.Equal(manifest.Output, wantIdentities) ||
		!slices.Equal(manifest.Signing, wantIdentities) || !slices.Equal(manifest.Sentinels, wantIdentities) ||
		!slices.Equal(manifest.Minted, wantIdentities) {
		t.Fatalf("cleanup manifest = %+v", manifest)
	}
}

func successfulCleanupProof(snapshot LifecycleSnapshot) *protocol.CleanupAck {
	result := func(identities []string) protocol.CleanupResult {
		if len(identities) == 0 {
			return protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
		}
		return protocol.CleanupResult{Outcome: protocol.CleanupRemoved}
	}
	manifest := snapshot.RecreateCleanup
	return &protocol.CleanupAck{
		TopicID: snapshot.TopicID, OperationID: snapshot.Op.ID, Generation: snapshot.Generation,
		CompletedAt: epoch,
		Terminals:   result(manifest.Terminals), VMs: result(manifest.VMs), Snapshots: result(manifest.Snapshots),
		Prepared: result(manifest.Prepared), Output: result(manifest.Output), Signing: result(manifest.Signing),
		Sentinels: result(manifest.Sentinels), Minted: result(manifest.Minted),
		DockerWorking: result(manifest.DockerWorking), DockerVolumes: result(manifest.DockerVolumes),
	}
}

// makeReady finishes the topic's current operation with one success report,
// so a test can start from a ready topic.
func makeReady(t *testing.T, s *Store, topicID, opID string) LifecycleSnapshot {
	t.Helper()

	current, found, err := s.Lifecycle(t.Context(), topicID)
	if err != nil || !found {
		t.Fatalf("read %s: found %v err %v", topicID, found, err)
	}
	done, err := s.ApplyLifecycleProgress(t.Context(), topicID, lifecycle.Progress{
		OperationID: current.Op.ID, Generation: current.Op.Generation, Daemon: "d1",
		Seq: current.Op.ReportSeq + 1, Status: lifecycle.StatusSucceeded, Digest: "sha256:abc",
	}, "d1")
	if err != nil {
		t.Fatalf("finish %s: %v", opID, err)
	}
	return done
}

// The topic, its lifecycle and the initial prepare land in one transaction,
// at revision 1, and the operation waits on the delivery queue.
func TestCreateTopicLifecycleIsAtomicAndDeliverable(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	snap := createSandboxTopic(t, s, "tpc_1")

	if snap.State != lifecycle.StatePreparing || snap.Generation != 1 || snap.Revision != 1 {
		t.Fatalf("snapshot = %+v", snap.Record)
	}
	if snap.Op.ID != "op_1" || snap.Op.Kind != lifecycle.KindPrepare || snap.Op.Status != lifecycle.StatusAccepted {
		t.Fatalf("operation = %+v", snap.Op)
	}

	if _, found, err := s.FindTopic(t.Context(), "tpc_1"); err != nil || !found {
		t.Fatalf("topic: found %v err %v", found, err)
	}

	read, found, err := s.Lifecycle(t.Context(), "tpc_1")
	if err != nil || !found {
		t.Fatalf("read back: found %v err %v", found, err)
	}
	if read.Profile.Image != "ghcr.io/acme/dev:1" || len(read.Profile.Harnesses) != 1 {
		t.Fatalf("profile = %+v", read.Profile)
	}
	if read.State != snap.State || read.Revision != snap.Revision || read.Op.ID != "op_1" {
		t.Fatalf("read back = %+v", read.Record)
	}

	pending, err := s.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v err %v", pending, err)
	}
	if pending[0] != (PendingOperation{
		TopicID: "tpc_1", NodeID: "nod_1", OperationID: "op_1",
		Kind: lifecycle.KindPrepare, Generation: 1,
	}) {
		t.Fatalf("pending[0] = %+v", pending[0])
	}
}

// The revision counts accepted mutations and durable report changes, once
// each, in order — the number a client sorts snapshots by.
func TestRevisionAdvancesOncePerDurableChange(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "tpc_1") // revision 1

	running, err := s.ApplyLifecycleProgress(ctx, "tpc_1", lifecycle.Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1,
		Status: lifecycle.StatusRunning, Phase: "cloning",
	}, "d1")
	if err != nil || running.Revision != 2 {
		t.Fatalf("running: revision %d err %v", running.Revision, err)
	}

	// A later report that changes no durable fact — same status, same phase —
	// is applied without a new revision.
	same, err := s.ApplyLifecycleProgress(ctx, "tpc_1", lifecycle.Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 2,
		Status: lifecycle.StatusRunning, Phase: "cloning",
	}, "d1")
	if err != nil || same.Revision != 2 || same.Op.ReportSeq != 2 {
		t.Fatalf("sequence-only: revision %d seq %d err %v", same.Revision, same.Op.ReportSeq, err)
	}

	ready, err := s.ApplyLifecycleProgress(ctx, "tpc_1", lifecycle.Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 3,
		Status: lifecycle.StatusSucceeded, Digest: "sha256:abc",
	}, "d1")
	if err != nil || ready.Revision != 3 || ready.State != lifecycle.StateReady || ready.Digest != "sha256:abc" {
		t.Fatalf("ready: %+v err %v", ready.Record, err)
	}

	stopped, err := s.ApplyLifecycleIdleStop(ctx, "tpc_1", "d1", "op_1", 1, 1)
	if err != nil || stopped.Revision != 4 || stopped.State != lifecycle.StateStopped {
		t.Fatalf("stopped: %+v err %v", stopped.Record, err)
	}

	restarted, err := s.IntendLifecycle(ctx, "tpc_1", lifecycle.KindRestart, "op_2", 4)
	if err != nil || restarted.Revision != 5 || restarted.Op.ID != "op_2" {
		t.Fatalf("restart: %+v err %v", restarted.Record, err)
	}
}

// Two clients, one revision: the second write is refused with the current
// snapshot and creates no operation — even though the operation the stale
// client saw has already finished.
func TestAStaleRevisionIsRefusedWithTheCurrentSnapshot(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "tpc_1")
	ready := makeReady(t, s, "tpc_1", "op_1") // both clients read this snapshot

	if _, err := s.IntendLifecycle(ctx, "tpc_1", lifecycle.KindRestart, "op_2", ready.Revision); err != nil {
		t.Fatalf("first client: %v", err)
	}
	done, err := s.ApplyLifecycleProgress(ctx, "tpc_1", lifecycle.Progress{
		OperationID: "op_2", Generation: 1, Daemon: "d1", Seq: 1, Status: lifecycle.StatusSucceeded,
	}, "d1")
	if err != nil {
		t.Fatalf("finish restart: %v", err)
	}

	snap, err := s.IntendLifecycle(ctx, "tpc_1", lifecycle.KindRecreate, "op_3", ready.Revision)
	if !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale client: err = %v", err)
	}
	if snap.Revision != done.Revision || snap.Op.ID != "op_2" {
		t.Fatalf("conflict snapshot = %+v", snap.Record)
	}
	current, _, err := s.Lifecycle(ctx, "tpc_1")
	if err != nil || current.Op.ID != "op_2" {
		t.Fatalf("an operation was created: %+v err %v", current.Op, err)
	}
}

// A different intent against an active operation is refused with the
// snapshot; repeating a report is idempotent; reusing a sequence with a
// different payload is a protocol conflict; older reports are stale. None of
// them changes state.
func TestReportOrderingAndConflicts(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "tpc_1")

	if snap, err := s.IntendLifecycle(ctx, "tpc_1", lifecycle.KindRestart, "op_2", 1); !errors.Is(err, lifecycle.ErrActiveOperation) || snap.Op.ID != "op_1" {
		t.Fatalf("intent while active: snap %+v err %v", snap.Op, err)
	}

	report := lifecycle.Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1,
		Status: lifecycle.StatusRunning, Phase: "cloning",
	}
	applied, err := s.ApplyLifecycleProgress(ctx, "tpc_1", report, "d1")
	if err != nil {
		t.Fatalf("apply: %v", err)
	}

	again, err := s.ApplyLifecycleProgress(ctx, "tpc_1", report, "d1")
	if err != nil || again.Revision != applied.Revision {
		t.Fatalf("exact duplicate: %+v err %v", again.Record, err)
	}

	different := report
	different.Phase = "setup"
	if _, err := s.ApplyLifecycleProgress(ctx, "tpc_1", different, "d1"); !errors.Is(err, ErrReportConflict) {
		t.Fatalf("reused sequence: err = %v", err)
	}

	older := report
	older.Seq = 0
	if _, err := s.ApplyLifecycleProgress(ctx, "tpc_1", older, "d1"); !errors.Is(err, lifecycle.ErrInvalidReport) {
		t.Fatalf("sequence zero: err = %v", err)
	}

	second := report
	second.Seq = 2
	if _, err := s.ApplyLifecycleProgress(ctx, "tpc_1", second, "d1"); err != nil {
		t.Fatalf("advance: %v", err)
	}
	late := report
	late.Phase = "late"
	if _, err := s.ApplyLifecycleProgress(ctx, "tpc_1", late, "d1"); !errors.Is(err, lifecycle.ErrStaleReport) {
		t.Fatalf("older sequence: err = %v", err)
	}

	wrongDaemon := second
	wrongDaemon.Seq = 3
	wrongDaemon.Daemon = "d0"
	if _, err := s.ApplyLifecycleProgress(ctx, "tpc_1", wrongDaemon, "d1"); !errors.Is(err, lifecycle.ErrStaleReport) {
		t.Fatalf("old daemon: err = %v", err)
	}

	current, _, err := s.Lifecycle(ctx, "tpc_1")
	if err != nil || current.State != lifecycle.StatePreparing || current.Op.Phase != "cloning" || current.Op.ReportSeq != 2 {
		t.Fatalf("state moved: %+v op %+v err %v", current.Record, current.Op, err)
	}
}

// Destroy & recreate advances the generation and fences old-generation reports.
func TestRecreateFencesOldReports(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "tpc_1")
	makeReady(t, s, "tpc_1", "op_1")

	current, _, err := s.Lifecycle(ctx, "tpc_1")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	recreated, err := s.IntendLifecycle(ctx, "tpc_1", lifecycle.KindRecreate, "op_2", current.Revision)
	if err != nil || recreated.Generation != 2 || recreated.Digest != "" {
		t.Fatalf("recreate: %+v err %v", recreated.Record, err)
	}

	// A report from the destroyed generation cannot repopulate the new work.
	if _, err := s.ApplyLifecycleProgress(ctx, "tpc_1", lifecycle.Progress{
		OperationID: "op_2", Generation: 1, Daemon: "d1", Seq: 1, Status: lifecycle.StatusRunning,
	}, "d1"); !errors.Is(err, lifecycle.ErrStaleReport) {
		t.Fatalf("old-generation report: err = %v", err)
	}
	if _, err := s.ApplyLifecycleIdleStop(ctx, "tpc_1", "d1", "op_1", 5, 1); !errors.Is(err, lifecycle.ErrStaleReport) {
		t.Fatalf("old-generation idle stop: err = %v", err)
	}
}

// The idle-stop sequence is per daemon: an old daemon's late report is
// refused, the applied sequence again is idempotent, and a restarted daemon
// starts a new sequence.
func TestIdleStopSequencing(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "tpc_1")
	makeReady(t, s, "tpc_1", "op_1")

	stopped, err := s.ApplyLifecycleIdleStop(ctx, "tpc_1", "d1", "op_1", 7, 1)
	if err != nil || stopped.State != lifecycle.StateStopped {
		t.Fatalf("stop: %+v err %v", stopped.Record, err)
	}

	again, err := s.ApplyLifecycleIdleStop(ctx, "tpc_1", "d1", "op_1", 7, 1)
	if err != nil || again.Revision != stopped.Revision {
		t.Fatalf("duplicate: %+v err %v", again.Record, err)
	}
	if _, err := s.ApplyLifecycleIdleStop(ctx, "tpc_1", "d1", "op_1", 6, 1); !errors.Is(err, lifecycle.ErrStaleReport) {
		t.Fatalf("older sequence: err = %v", err)
	}
	// A new daemon's sequence starts fresh — and its evidence is judged on its
	// own: the topic is already stopped, so this one is stale by state.
	if _, err := s.ApplyLifecycleIdleStop(ctx, "tpc_1", "d2", "op_1", 1, 1); !errors.Is(err, lifecycle.ErrStaleReport) {
		t.Fatalf("stopped already: err = %v", err)
	}
}

func TestDelayedIdleStopCannotCrossASameGenerationRestart(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "tpc_1")
	ready := makeReady(t, s, "tpc_1", "op_1")

	// The archive reached the machine while its autonomous report was delayed.
	// Reconciliation observes the stopped disk first.
	stopped, err := s.ApplyLifecycleReconcile(ctx, "tpc_1", lifecycle.Reconcile{
		Daemon: "d1", Seq: 1, Generation: 1, Evidence: lifecycle.EvidenceStopped,
	})
	if err != nil || stopped.State != lifecycle.StateStopped {
		t.Fatalf("reconcile stopped: %+v err %v", stopped.Record, err)
	}
	restarting, err := s.IntendLifecycle(ctx, "tpc_1", lifecycle.KindRestart, "op_2", stopped.Revision)
	if err != nil {
		t.Fatalf("intend restart: %v", err)
	}
	restarted := makeReady(t, s, "tpc_1", "op_2")
	if restarted.Generation != ready.Generation || restarted.Op.ID != "op_2" {
		t.Fatalf("same-generation restart = %+v", restarted.Record)
	}

	if _, err := s.ApplyLifecycleIdleStop(ctx, "tpc_1", "d1", "op_1", 1, 1); !errors.Is(err, lifecycle.ErrStaleReport) {
		t.Fatalf("delayed idle stop after restart: err = %v", err)
	}
	current, _, err := s.Lifecycle(ctx, "tpc_1")
	if err != nil || current.State != lifecycle.StateReady || current.Op.ID != restarting.Op.ID {
		t.Fatalf("delayed idle stop regressed restart: %+v err %v", current.Record, err)
	}
}

func TestDelayedIdleStopStillAppliesBeforeAnyLaterOperation(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	createSandboxTopic(t, s, "tpc_1")
	makeReady(t, s, "tpc_1", "op_1")

	// A temporary delivery failure changes no lifecycle fact. The retry still
	// describes the latest terminal operation and therefore applies normally.
	stopped, err := s.ApplyLifecycleIdleStop(t.Context(), "tpc_1", "d1", "op_1", 1, 1)
	if err != nil || stopped.State != lifecycle.StateStopped {
		t.Fatalf("retried idle stop: %+v err %v", stopped.Record, err)
	}
}

// Contradictory reconnect evidence fails established state; matching evidence
// changes nothing; and a snapshot carrying the node's last-applied terminal
// evidence completes an operation a dead daemon left running.
func TestReconcileAgainstAnExistingRecord(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "tpc_1")
	ready := makeReady(t, s, "tpc_1", "op_1")

	same, err := s.ApplyLifecycleReconcile(ctx, "tpc_1", lifecycle.Reconcile{
		Daemon: "d2", Seq: 1, Evidence: lifecycle.EvidenceReady,
	})
	if err != nil || same.Revision != ready.Revision || same.State != lifecycle.StateReady {
		t.Fatalf("confirming snapshot: %+v err %v", same.Record, err)
	}

	failed, err := s.ApplyLifecycleReconcile(ctx, "tpc_1", lifecycle.Reconcile{
		Daemon: "d2", Seq: 2, Evidence: lifecycle.EvidenceContradictory,
		Failure: &lifecycle.Failure{
			Category: lifecycle.FailurePlacement, Code: "vm_missing", Message: "no VM and no snapshot",
		},
	})
	if err != nil || failed.State != lifecycle.StateFailed || failed.Failure.Code != "vm_missing" {
		t.Fatalf("contradicted: %+v err %v", failed.Record, err)
	}
	if failed.Op.Status != lifecycle.StatusSucceeded || failed.Op.Failure != nil {
		t.Fatalf("the retained operation was rewritten: %+v", failed.Op)
	}
	if _, err := s.ApplyLifecycleReconcile(ctx, "tpc_1", lifecycle.Reconcile{
		Daemon: "d2", Seq: 1, Evidence: lifecycle.EvidenceReady,
	}); !errors.Is(err, lifecycle.ErrStaleReport) {
		t.Fatalf("older snapshot sequence: err = %v", err)
	}

	// An interrupted operation: recreate accepted, daemon lost, the next
	// daemon's snapshot carries the terminal evidence.
	current, _, _ := s.Lifecycle(ctx, "tpc_1")
	recreating, err := s.IntendLifecycle(ctx, "tpc_1", lifecycle.KindRecreate, "op_2", current.Revision)
	if err != nil {
		t.Fatalf("recreate: %v", err)
	}
	completed, err := s.ApplyLifecycleReconcile(ctx, "tpc_1", lifecycle.Reconcile{
		Daemon: "d3", Seq: 1, OperationID: "op_2", Generation: 2,
		Outcome: lifecycle.StatusSucceeded, Digest: "sha256:def", Evidence: lifecycle.EvidenceReady,
		Cleanup: successfulCleanupProof(recreating),
	})
	if err != nil || completed.State != lifecycle.StateReady ||
		completed.Op.Status != lifecycle.StatusSucceeded || completed.Digest != "sha256:def" {
		t.Fatalf("completed = %+v op %+v err %v", completed.Record, completed.Op, err)
	}
	if pending, err := s.PendingLifecycleDeliveries(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("a completed operation is still deliverable: %+v err %v", pending, err)
	}
}

// The delivery queue holds an operation until the node answers, and either
// answer — the 202 or a first report — releases it.
func TestDeliveryQueueDrainsOnAcceptanceOrEvidence(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "tpc_1")
	createSandboxTopic(t, s, "tpc_2")

	if err := s.MarkLifecycleAccepted(ctx, "tpc_1", "op_1"); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if _, err := s.ApplyLifecycleProgress(ctx, "tpc_2", lifecycle.Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1, Status: lifecycle.StatusRunning,
	}, "d1"); err != nil {
		t.Fatalf("report: %v", err)
	}

	pending, err := s.PendingLifecycleDeliveries(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending = %+v err %v", pending, err)
	}

	// A stale acknowledgement — an id the topic's operation does not carry —
	// releases nothing still owed.
	createSandboxTopic(t, s, "tpc_3")
	if err := s.MarkLifecycleAccepted(ctx, "tpc_3", "op_9"); err != nil {
		t.Fatalf("stale acknowledgement: %v", err)
	}
	pending, err = s.PendingLifecycleDeliveries(ctx)
	if err != nil || len(pending) != 1 || pending[0].TopicID != "tpc_3" {
		t.Fatalf("a stale acknowledgement released the delivery: %+v err %v", pending, err)
	}
}

// The exact-duplicate rule applies to the operation-free classes too: the
// applied sequence again with the same payload is idempotent, with a
// different one it is a protocol conflict, and sequence zero is invalid.
func TestIdleStopAndReconcileDuplicateRule(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "tpc_1")
	makeReady(t, s, "tpc_1", "op_1")

	if _, err := s.ApplyLifecycleIdleStop(ctx, "tpc_1", "d1", "op_1", 0, 1); !errors.Is(err, lifecycle.ErrInvalidReport) {
		t.Fatalf("idle sequence zero: err = %v", err)
	}
	stopped, err := s.ApplyLifecycleIdleStop(ctx, "tpc_1", "d1", "op_1", 1, 1)
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if again, err := s.ApplyLifecycleIdleStop(ctx, "tpc_1", "d1", "op_1", 1, 1); err != nil || again.Revision != stopped.Revision {
		t.Fatalf("exact duplicate: %+v err %v", again.Record, err)
	}
	if _, err := s.ApplyLifecycleIdleStop(ctx, "tpc_1", "d1", "op_1", 1, 2); !errors.Is(err, ErrReportConflict) {
		t.Fatalf("idle sequence reused with another generation: err = %v", err)
	}

	if _, err := s.ApplyLifecycleReconcile(ctx, "tpc_1", lifecycle.Reconcile{
		Daemon: "d2", Seq: 0, Evidence: lifecycle.EvidenceStopped, Generation: 1,
	}); !errors.Is(err, lifecycle.ErrInvalidReport) {
		t.Fatalf("snapshot sequence zero: err = %v", err)
	}
	confirm := lifecycle.Reconcile{Daemon: "d2", Seq: 1, Evidence: lifecycle.EvidenceStopped, Generation: 1}
	if _, err := s.ApplyLifecycleReconcile(ctx, "tpc_1", confirm); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if _, err := s.ApplyLifecycleReconcile(ctx, "tpc_1", confirm); err != nil {
		t.Fatalf("exact duplicate snapshot: %v", err)
	}
	different := confirm
	different.Evidence = lifecycle.EvidenceContradictory
	if _, err := s.ApplyLifecycleReconcile(ctx, "tpc_1", different); !errors.Is(err, ErrReportConflict) {
		t.Fatalf("snapshot sequence reused with different evidence: err = %v", err)
	}
}

// A success report's declared profile becomes the durable copy — what the
// hub's later commands read — and non-terminal reports change nothing.
func TestASuccessReportRecordsTheDeclaredProfile(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "tpc_1")

	withProfile := lifecycle.Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1,
		Status: lifecycle.StatusRunning, Phase: "cloning",
		Profile: &lifecycle.Profile{Image: "ignored-on-running"},
	}
	if _, err := s.ApplyLifecycleProgress(ctx, "tpc_1", withProfile, "d1"); err != nil {
		t.Fatalf("running: %v", err)
	}
	middle, _, err := s.Lifecycle(ctx, "tpc_1")
	if err != nil || middle.Profile.Image != "ghcr.io/acme/dev:1" {
		t.Fatalf("a running report rewrote the profile: %+v err %v", middle.Profile, err)
	}

	done, err := s.ApplyLifecycleProgress(ctx, "tpc_1", lifecycle.Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 2,
		Status:  lifecycle.StatusSucceeded,
		Profile: &lifecycle.Profile{Image: "ghcr.io/acme/built:2", Harnesses: []string{"opencode"}},
	}, "d1")
	if err != nil {
		t.Fatalf("success: %v", err)
	}
	if done.Profile.Image != "ghcr.io/acme/built:2" || len(done.Profile.Harnesses) != 1 {
		t.Fatalf("returned profile = %+v", done.Profile)
	}
	read, _, err := s.Lifecycle(ctx, "tpc_1")
	if err != nil || read.Profile.Image != "ghcr.io/acme/built:2" ||
		len(read.Profile.Harnesses) != 1 || read.Profile.Harnesses[0] != "opencode" {
		t.Fatalf("stored profile = %+v err %v", read.Profile, err)
	}
}

// The overview's one read of every durable lifecycle. It has to agree with the
// per-topic reader on every field it shares, including the two encoded ones —
// the record's operation-free failure and the operation's own — which no
// happy-path record ever exercises.
func TestLifecycleRecordsReadEveryTopicAtOnceIncludingItsFailures(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()

	// A topic mid-prepare: accepted operation, no failure anywhere.
	createSandboxTopic(t, s, "tpc_preparing")

	// A topic whose operation failed at a named phase, so the operation's own
	// failure is encoded on the row.
	createSandboxTopic(t, s, "tpc_failed")
	if _, err := s.ApplyLifecycleProgress(ctx, "tpc_failed", lifecycle.Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1,
		Status: lifecycle.StatusFailed, Phase: "cloning",
		Failure: &lifecycle.Failure{
			Category: lifecycle.FailureInfrastructure, Code: "preparation_failed",
			Message: "git clone: repository not found", Phase: "cloning", Generation: 1,
		},
	}, "d1"); err != nil {
		t.Fatalf("fail the prepare: %v", err)
	}

	// A ready topic whose reconciliation then contradicted it: the record's own
	// failure is encoded while the succeeded operation stands unchanged.
	createSandboxTopic(t, s, "tpc_contradicted")
	makeReady(t, s, "tpc_contradicted", "op_1")
	if _, err := s.ApplyLifecycleReconcile(ctx, "tpc_contradicted", lifecycle.Reconcile{
		Daemon: "d1", Seq: 1, Generation: 1, Evidence: lifecycle.EvidenceContradictory,
	}); err != nil {
		t.Fatalf("contradict the record: %v", err)
	}

	records, err := s.LifecycleRecords(ctx)
	if err != nil {
		t.Fatalf("LifecycleRecords: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("read %d records, want the three topics: %+v", len(records), records)
	}

	// Every field the batch read shares with the per-topic read says the same
	// thing, which is the only way the two stay one answer.
	for topicID, batched := range records {
		single, found, err := s.Lifecycle(ctx, topicID)
		if err != nil || !found {
			t.Fatalf("read %s on its own: found %v err %v", topicID, found, err)
		}
		if batched.State != single.State || batched.Generation != single.Generation ||
			batched.Revision != single.Revision {
			t.Errorf("%s: batch %+v, single %+v", topicID, batched, single.Record)
		}
		if !reflect.DeepEqual(batched.Failure, single.Failure) {
			t.Errorf("%s failure: batch %+v, single %+v", topicID, batched.Failure, single.Failure)
		}
		if (batched.Op == nil) != (single.Op == nil) {
			t.Fatalf("%s operation: batch %+v, single %+v", topicID, batched.Op, single.Op)
		}
		if batched.Op == nil {
			continue
		}
		if batched.Op.ID != single.Op.ID || batched.Op.Kind != single.Op.Kind ||
			batched.Op.Origin != single.Op.Origin || batched.Op.Status != single.Op.Status ||
			batched.Op.Generation != single.Op.Generation || batched.Op.Phase != single.Op.Phase {
			t.Errorf("%s operation: batch %+v, single %+v", topicID, batched.Op, single.Op)
		}
		if !reflect.DeepEqual(batched.Op.Failure, single.Op.Failure) {
			t.Errorf("%s operation failure: batch %+v, single %+v",
				topicID, batched.Op.Failure, single.Op.Failure)
		}
	}

	// And the three shapes are the three this test set up, so an agreement
	// above is an agreement about something.
	if records["tpc_failed"].Op.Failure == nil ||
		records["tpc_failed"].Op.Failure.Message != "git clone: repository not found" ||
		records["tpc_failed"].Op.Phase != "cloning" {
		t.Errorf("the failed operation = %+v", records["tpc_failed"].Op)
	}
	if records["tpc_contradicted"].Failure == nil ||
		records["tpc_contradicted"].Op.Status != lifecycle.StatusSucceeded {
		t.Errorf("the contradicted record = %+v", records["tpc_contradicted"])
	}
	if records["tpc_preparing"].Failure != nil || records["tpc_preparing"].Op.Failure != nil {
		t.Errorf("the preparing record invented a failure: %+v", records["tpc_preparing"])
	}

	// A topic with no lifecycle record at all is absent, not a zero value:
	// migration absence is no record, and this read must not turn it into one.
	if _, invented := records["tpc_nothing"]; invented {
		t.Error("a topic with no record was read as one")
	}
}

// SBX-18.3: a restart cannot change what a topic is allowed to run, and a
// recreate claims no digest before the node has resolved one.
//
// A restart boots the disk it kept, from the image that disk was built from,
// and checks no harness inside it. The declaration it re-read on the way past
// describes what a Destroy & recreate would build; applying it would rewrite
// the record later commands read into a description of an environment that
// is not running. A recreate is the operation that may change both, and it
// starts by giving up the digest it had, because the node has not resolved the
// new one yet.
func TestARestartCannotChangeImageOrHarnessAuthority(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "tpc_authority")
	ready := makeReady(t, s, "tpc_authority", "op_1")
	if ready.Profile.Image != "ghcr.io/acme/dev:1" ||
		!slices.Equal(ready.Profile.Harnesses, []string{"claude-code"}) ||
		ready.Digest != "sha256:abc" {
		t.Fatalf("the prepared profile = %+v, digest %q", ready.Profile, ready.Digest)
	}

	restarting, err := s.IntendLifecycle(ctx, "tpc_authority", lifecycle.KindRestart, "op_2", ready.Revision)
	if err != nil {
		t.Fatalf("intend restart: %v", err)
	}
	// The intent keeps both: a restart risks nothing about either.
	if restarting.Digest != "sha256:abc" || restarting.Profile.Image != "ghcr.io/acme/dev:1" {
		t.Fatalf("the restart intent moved the profile or the digest: %+v", restarting)
	}

	// The node reports success carrying a profile the project has since been
	// edited to declare. It is refused: the running VM was never built from it.
	restarted, err := s.ApplyLifecycleProgress(ctx, "tpc_authority", lifecycle.Progress{
		OperationID: "op_2", Generation: 1, Daemon: "d1", Seq: 1,
		Status: lifecycle.StatusSucceeded,
		Profile: &lifecycle.Profile{
			Image: "ghcr.io/acme/dev:2", Harnesses: []string{"claude-code", "opencode"},
		},
		Digest: "sha256:def",
	}, "d1")
	if err != nil {
		t.Fatalf("apply the restart's success: %v", err)
	}
	if restarted.Profile.Image != "ghcr.io/acme/dev:1" ||
		!slices.Equal(restarted.Profile.Harnesses, []string{"claude-code"}) {
		t.Errorf("a restart rewrote the profile later commands read: %+v", restarted.Profile)
	}
	// Both halves of the authority, not one: the digest is the image's own
	// identity, and a restart names one it read somewhere else.
	if restarted.Digest != "sha256:abc" {
		t.Errorf("a restart rewrote the recorded digest: %q", restarted.Digest)
	}
	// Read back, so this is the durable record and not the returned copy.
	stored, found, err := s.Lifecycle(ctx, "tpc_authority")
	if err != nil || !found {
		t.Fatalf("read back: found %v err %v", found, err)
	}
	if stored.Profile.Image != "ghcr.io/acme/dev:1" ||
		!slices.Equal(stored.Profile.Harnesses, []string{"claude-code"}) ||
		stored.Digest != "sha256:abc" {
		t.Errorf("the stored profile after a restart = %+v, digest %q", stored.Profile, stored.Digest)
	}

	// A recreate is the operation that may change them, and it gives up the
	// digest at once: the node has not resolved the new image yet, and a digest
	// left standing would name an image nothing is running.
	recreating, err := s.IntendLifecycle(ctx, "tpc_authority", lifecycle.KindRecreate, "op_3", stored.Revision)
	if err != nil {
		t.Fatalf("intend recreate: %v", err)
	}
	if recreating.Digest != "" {
		t.Errorf("a recreate kept the old digest before the node resolved one: %q", recreating.Digest)
	}
	if recreating.Generation != stored.Generation+1 {
		t.Errorf("recreate generation = %d, want %d", recreating.Generation, stored.Generation+1)
	}

	rebuilt, err := s.ApplyLifecycleProgress(ctx, "tpc_authority", lifecycle.Progress{
		OperationID: "op_3", Generation: recreating.Generation, Daemon: "d1", Seq: 1,
		Status: lifecycle.StatusSucceeded,
		Profile: &lifecycle.Profile{
			Image: "ghcr.io/acme/dev:2", Harnesses: []string{"claude-code", "opencode"},
		},
		Digest:  "sha256:def",
		Cleanup: successfulCleanupProof(recreating),
	}, "d1")
	if err != nil {
		t.Fatalf("apply the recreate's success: %v", err)
	}
	if rebuilt.Profile.Image != "ghcr.io/acme/dev:2" ||
		!slices.Equal(rebuilt.Profile.Harnesses, []string{"claude-code", "opencode"}) ||
		rebuilt.Digest != "sha256:def" {
		t.Errorf("a recreate did not take the profile it built: %+v digest %q",
			rebuilt.Profile, rebuilt.Digest)
	}
}

// SBX-04.9: a warning is a durable operator-facing fact, so it survives the
// write, counts as a durable change for the revision a client re-reads on, and
// clears when the node stops reporting it.
//
// The node recomputes the whole set from the project's config on every read,
// so each report replaces the last. A set that only grew would keep showing a
// warning about a project the operator had already fixed.
func TestAnOperationsWarningsAreDurableAndReplacedByEachReport(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "tpc_warned")
	undeclared := "PERSONAL_KEY is in this project's secret sources but not in secrets.allow, so it was not injected"

	warned, err := s.ApplyLifecycleProgress(ctx, "tpc_warned", lifecycle.Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1,
		Status: lifecycle.StatusRunning, Phase: "cloning",
		Warnings: []string{undeclared},
	}, "d1")
	if err != nil {
		t.Fatalf("apply the warning: %v", err)
	}
	if !slices.Equal(warned.Op.Warnings, []string{undeclared}) {
		t.Fatalf("warnings = %v, want the one the report carried", warned.Op.Warnings)
	}

	// Read back through the store rather than trusting the returned snapshot:
	// the column is what a second client and a restarted hub see.
	reread, found, err := s.Lifecycle(ctx, "tpc_warned")
	if err != nil || !found {
		t.Fatalf("re-read: found %v err %v", found, err)
	}
	if !slices.Equal(reread.Op.Warnings, []string{undeclared}) {
		t.Errorf("re-read warnings = %v, want the stored one", reread.Op.Warnings)
	}

	// A warning appearing is a durable change: a client that only re-reads on
	// a new revision would otherwise never learn about it.
	sameFacts, err := s.ApplyLifecycleProgress(ctx, "tpc_warned", lifecycle.Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 2,
		Status: lifecycle.StatusRunning, Phase: "cloning",
		Warnings: []string{undeclared},
	}, "d1")
	if err != nil || sameFacts.Revision != warned.Revision {
		t.Errorf("an unchanged warning moved the revision: %d then %d (err %v)",
			warned.Revision, sameFacts.Revision, err)
	}

	// The operator fixes the project, so the next preparation reports none —
	// and the record stops claiming it, at a revision that says so.
	cleared, err := s.ApplyLifecycleProgress(ctx, "tpc_warned", lifecycle.Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 3,
		Status: lifecycle.StatusRunning, Phase: "cloning",
	}, "d1")
	if err != nil {
		t.Fatalf("apply the cleared report: %v", err)
	}
	if len(cleared.Op.Warnings) != 0 {
		t.Errorf("warnings = %v, want none once the node stopped reporting one", cleared.Op.Warnings)
	}
	if cleared.Revision == sameFacts.Revision {
		t.Errorf("clearing a warning did not advance the revision: still %d", cleared.Revision)
	}
}

// Accepting an operation replaces the topic's retained operation row: the new
// row lists after every other row with the same creation time, as a newly
// inserted row does, and starts with no report state from the operation it
// replaces.
func TestAcceptingAnOperationReplacesTheRetainedRow(t *testing.T) {
	t.Parallel()

	s, _ := open(t)
	ctx := t.Context()
	createSandboxTopic(t, s, "tpc_a")
	createSandboxTopic(t, s, "tpc_b")
	order := func() []string {
		t.Helper()
		pending, err := s.PendingLifecycleDeliveries(ctx)
		if err != nil {
			t.Fatalf("pending: %v", err)
		}
		topics := []string{}
		for _, p := range pending {
			topics = append(topics, p.TopicID)
		}
		return topics
	}
	if got := order(); !slices.Equal(got, []string{"tpc_a", "tpc_b"}) {
		t.Fatalf("pending before = %v, want insertion order", got)
	}
	if _, err := s.ApplyLifecycleProgress(ctx, "tpc_a", lifecycle.Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1,
		Status: lifecycle.StatusRunning, Phase: "cloning", Warnings: []string{"a warning"},
	}, "d1"); err != nil {
		t.Fatalf("report: %v", err)
	}
	ready := makeReady(t, s, "tpc_a", "op_1")
	if _, err := s.writer.ExecContext(ctx, `UPDATE topic_operations
		SET golden_check_sent=1, relay_command_json='{"retained":true}' WHERE topic_id='tpc_a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IntendLifecycle(ctx, "tpc_a", lifecycle.KindRecreate, "op_2", ready.Revision); err != nil {
		t.Fatalf("recreate: %v", err)
	}

	// Precondition: the frozen clock gives both rows one creation time, so
	// only the row order separates them.
	var times int
	if err := s.writer.QueryRowContext(ctx, "SELECT count(DISTINCT created_at) FROM topic_operations").Scan(&times); err != nil || times != 1 {
		t.Fatalf("distinct creation times = %d, %v; want 1", times, err)
	}
	if got := order(); !slices.Equal(got, []string{"tpc_b", "tpc_a"}) {
		t.Fatalf("pending after = %v, want the replaced row last", got)
	}
	var id, phase, daemon, payload, failure, warnings, relay string
	var seq, accepted, golden int
	if err := s.writer.QueryRowContext(ctx, `SELECT id, phase, report_seq, daemon, last_payload, failure,
		node_accepted, warnings, golden_check_sent, relay_command_json FROM topic_operations WHERE topic_id='tpc_a'`).
		Scan(&id, &phase, &seq, &daemon, &payload, &failure, &accepted, &warnings, &golden, &relay); err != nil {
		t.Fatal(err)
	}
	if id != "op_2" || phase != "" || seq != 0 || daemon != "" || payload != "" || failure != "" ||
		accepted != 0 || warnings != "" || golden != 0 || relay != "" {
		t.Fatalf("replaced row = id %q phase %q seq %d daemon %q payload %q failure %q accepted %d warnings %q golden %d relay %q; want op_2 with defaults",
			id, phase, seq, daemon, payload, failure, accepted, warnings, golden, relay)
	}
}
