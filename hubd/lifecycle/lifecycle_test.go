package lifecycle

import (
	"errors"
	"testing"
)

func failure() *Failure {
	return &Failure{Category: FailureInfrastructure, Code: "vm_boot", Message: "the VM did not boot"}
}

// settled returns a record whose retained operation has finished, in the
// given state, so an intent test starts from a settled topic.
func settled(state State) Record {
	status := StatusSucceeded
	var opFailure *Failure
	if state == StateFailed {
		status = StatusFailed
		opFailure = failure()
	}
	return Record{
		State:      state,
		Generation: 1,
		Revision:   3,
		Op: &Operation{
			ID: "op_1", Kind: KindPrepare, Status: status, Generation: 1, Failure: opFailure,
		},
	}
}

// Every legal intent from the transition table, and what it does to the
// record.
func TestEveryLegalIntent(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		from       Record
		kind       Kind
		generation uint64
	}{
		{"sandbox ready restarts", settled(StateReady), KindRestart, 1},
		{"sandbox stopped restarts", settled(StateStopped), KindRestart, 1},
		{"sandbox ready recreates", settled(StateReady), KindRecreate, 2},
		{"sandbox stopped recreates", settled(StateStopped), KindRecreate, 2},
		{"sandbox failed recreates", settled(StateFailed), KindRecreate, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			next, err := Intend(c.from, c.kind, "op_2")
			if err != nil {
				t.Fatalf("Intend: %v", err)
			}
			if next.State != StatePreparing || next.Generation != c.generation {
				t.Fatalf("became %s generation %d", next.State, next.Generation)
			}
			op := next.Op
			if op.ID != "op_2" || op.Kind != c.kind || op.Status != StatusAccepted ||
				op.Origin != c.from.State || op.Generation != c.generation {
				t.Fatalf("operation = %+v", op)
			}
			if next.Failure != nil {
				t.Fatalf("lifecycle failure survived a move to preparing: %+v", next.Failure)
			}
		})
	}
}

// Recreate is the destructive one: the generation advances and the destroyed
// environment's digest goes with it. Restart keeps both.
func TestRecreateFencesAndRestartRetains(t *testing.T) {
	t.Parallel()

	from := settled(StateReady)
	from.Digest = "sha256:abc"

	restarted, err := Intend(from, KindRestart, "op_2")
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if restarted.Digest != "sha256:abc" || restarted.Generation != 1 {
		t.Fatalf("restart kept digest %q generation %d", restarted.Digest, restarted.Generation)
	}

	recreated, err := Intend(from, KindRecreate, "op_2")
	if err != nil {
		t.Fatalf("recreate: %v", err)
	}
	if recreated.Digest != "" || recreated.Generation != 2 {
		t.Fatalf("recreate kept digest %q generation %d", recreated.Digest, recreated.Generation)
	}
}

// Everything the table does not name is refused: wrong verb for the state,
// and any verb at all while an operation is active. The full cross product,
// minus the five legal rows.
func TestEveryOtherIntentIsRefused(t *testing.T) {
	t.Parallel()

	legal := map[string]bool{
		"sandbox/ready/restart":    true,
		"sandbox/stopped/restart":  true,
		"sandbox/ready/recreate":   true,
		"sandbox/stopped/recreate": true,
		"sandbox/failed/recreate":  true,
	}
	for _, state := range []State{StateReady, StateStopped, StateFailed} {
		for _, kind := range []Kind{KindPrepare, KindRestart, KindRecreate} {
			key := "sandbox/" + string(state) + "/" + string(kind)
			if legal[key] {
				continue
			}
			if _, err := Intend(settled(state), kind, "op_2"); !errors.Is(err, ErrIllegalTransition) {
				t.Errorf("%s: err = %v", key, err)
			}
		}
	}
}

func TestAnActiveOperationRefusesEveryIntent(t *testing.T) {
	t.Parallel()

	for _, status := range []Status{StatusAccepted, StatusRunning} {
		rec := Create("op_1")
		rec.Op.Status = status
		for _, kind := range []Kind{KindPrepare, KindRestart, KindRecreate} {
			if _, err := Intend(rec, kind, "op_2"); !errors.Is(err, ErrActiveOperation) {
				t.Errorf("%s while %s: err = %v", kind, status, err)
			}
		}
	}
}

func TestCreateStartsPreparingWithAnAcceptedPrepare(t *testing.T) {
	t.Parallel()

	rec := Create("op_1")
	if rec.State != StatePreparing || rec.Generation != 1 {
		t.Fatalf("record = %+v", rec)
	}
	if rec.Op.Kind != KindPrepare || rec.Op.Status != StatusAccepted || rec.Op.Generation != 1 {
		t.Fatalf("operation = %+v", rec.Op)
	}
}

func TestProgressRunsSucceedsAndRecordsTheDigest(t *testing.T) {
	t.Parallel()

	rec := Create("op_1")

	running, err := ApplyProgress(rec, Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1,
		Status: StatusRunning, Phase: "cloning",
	}, "d1")
	if err != nil {
		t.Fatalf("running: %v", err)
	}
	if running.State != StatePreparing || running.Op.Status != StatusRunning ||
		running.Op.Phase != "cloning" || running.Op.ReportSeq != 1 || running.Op.Daemon != "d1" {
		t.Fatalf("after running: %+v op %+v", running, running.Op)
	}

	ready, err := ApplyProgress(running, Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 2,
		Status: StatusSucceeded, Digest: "sha256:abc",
	}, "d1")
	if err != nil {
		t.Fatalf("succeeded: %v", err)
	}
	if ready.State != StateReady || ready.Op.Status != StatusSucceeded ||
		ready.Digest != "sha256:abc" || ready.Op.Phase != "" {
		t.Fatalf("after success: %+v op %+v", ready, ready.Op)
	}
}

func TestAFailedPrepareOrRecreateFails(t *testing.T) {
	t.Parallel()

	for _, kind := range []Kind{KindPrepare, KindRecreate} {
		rec := Create("op_1")
		rec.Op.Kind = kind
		failed, err := ApplyProgress(rec, Progress{
			OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1,
			Status: StatusFailed, Failure: failure(),
		}, "d1")
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if failed.State != StateFailed || failed.Op.Status != StatusFailed {
			t.Fatalf("%s: %+v", kind, failed)
		}
		if f := failed.Op.Failure; f.Code != "vm_boot" || f.Generation != 1 || f.ReportSeq != 1 {
			t.Fatalf("%s failure = %+v", kind, f)
		}
	}
}

// Failure never forfeits a valid retained environment: a failed restart whose
// report proves a usable form restores it, and one that proves none fails.
func TestAFailedRestartRestoresWhatTheEvidenceProves(t *testing.T) {
	t.Parallel()

	for _, retained := range []State{StateReady, StateStopped, ""} {
		from := settled(StateStopped)
		rec, err := Intend(from, KindRestart, "op_2")
		if err != nil {
			t.Fatalf("intend: %v", err)
		}
		failed, err := ApplyProgress(rec, Progress{
			OperationID: "op_2", Generation: 1, Daemon: "d1", Seq: 1,
			Status: StatusFailed, Failure: failure(), Retained: retained,
		}, "d1")
		if err != nil {
			t.Fatalf("retained %q: %v", retained, err)
		}
		want := retained
		if want == "" {
			want = StateFailed
		}
		if failed.State != want || failed.Op.Status != StatusFailed {
			t.Fatalf("retained %q: became %s", retained, failed.State)
		}
	}
}

func TestRetainedEvidenceBelongsOnlyToAFailedRestart(t *testing.T) {
	t.Parallel()

	rec := Create("op_1")
	for _, p := range []Progress{
		{OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1, Status: StatusRunning, Retained: StateReady},
		{OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1, Status: StatusSucceeded, Retained: StateReady},
		{OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1, Status: StatusFailed, Failure: failure(), Retained: StateReady},
	} {
		if _, err := ApplyProgress(rec, p, "d1"); !errors.Is(err, ErrInvalidReport) {
			t.Errorf("%s with retained evidence: err = %v", p.Status, err)
		}
	}
}

func TestReportsThatAreNotAboutTheCurrentWorkAreStale(t *testing.T) {
	t.Parallel()

	rec := Create("op_1")
	good := Progress{OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1, Status: StatusRunning}

	wrongOp := good
	wrongOp.OperationID = "op_9"
	wrongGeneration := good
	wrongGeneration.Generation = 2
	wrongDaemon := good
	wrongDaemon.Daemon = "d0"
	noDaemon := good
	noDaemon.Daemon = ""

	for name, p := range map[string]Progress{
		"wrong operation": wrongOp, "wrong generation": wrongGeneration,
		"old daemon": wrongDaemon, "no daemon": noDaemon,
	} {
		if _, err := ApplyProgress(rec, p, "d1"); !errors.Is(err, ErrStaleReport) {
			t.Errorf("%s: err = %v", name, err)
		}
	}

	terminal := settled(StateReady)
	if _, err := ApplyProgress(terminal, good, "d1"); !errors.Is(err, ErrStaleReport) {
		t.Errorf("report on a terminal operation: err = %v", err)
	}
}

func TestAFailedReportNamesItsFailure(t *testing.T) {
	t.Parallel()

	rec := Create("op_1")
	missing := Progress{OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1, Status: StatusFailed}
	if _, err := ApplyProgress(rec, missing, "d1"); !errors.Is(err, ErrInvalidReport) {
		t.Errorf("no failure: err = %v", err)
	}
	wrong := missing
	wrong.Failure = &Failure{Category: "transport", Code: "away"}
	if _, err := ApplyProgress(rec, wrong, "d1"); !errors.Is(err, ErrInvalidReport) {
		t.Errorf("transport as a terminal category: err = %v", err)
	}
}

func TestIdleStopMovesOnlyASandboxReadyToStopped(t *testing.T) {
	t.Parallel()

	ready := settled(StateReady)
	stopped, err := ApplyIdleStop(ready, 1, ready.Op.ID)
	if err != nil {
		t.Fatalf("idle stop: %v", err)
	}
	if stopped.State != StateStopped || stopped.Op.Status != StatusSucceeded {
		t.Fatalf("after idle stop: %s op %+v", stopped.State, stopped.Op)
	}

	if _, err := ApplyIdleStop(ready, 2, ready.Op.ID); !errors.Is(err, ErrStaleReport) {
		t.Errorf("wrong generation: err = %v", err)
	}
	if _, err := ApplyIdleStop(ready, 1, "op_older"); !errors.Is(err, ErrStaleReport) {
		t.Errorf("wrong observed operation: err = %v", err)
	}
	if _, err := ApplyIdleStop(ready, 1, ""); !errors.Is(err, ErrInvalidReport) {
		t.Errorf("missing observed operation: err = %v", err)
	}
	for _, rec := range []Record{
		settled(StateStopped), settled(StateFailed), Create("op_1"),
	} {
		if _, err := ApplyIdleStop(rec, rec.Generation, "op_1"); !errors.Is(err, ErrStaleReport) {
			t.Errorf("%s: err = %v", rec.State, err)
		}
	}
}

// A snapshot carrying the node's last-applied terminal evidence completes an
// operation interrupted by daemon loss — from a different daemon instance
// than the one that started it, which is the whole point.
func TestReconcileCompletesAnInterruptedOperation(t *testing.T) {
	t.Parallel()

	rec := Create("op_1")
	rec.Op.Status = StatusRunning
	rec.Op.Daemon = "d1"
	rec.Op.ReportSeq = 4

	done, changed, err := ApplyReconcile(rec, Reconcile{
		Daemon: "d2", Seq: 1, OperationID: "op_1", Generation: 1,
		Outcome: StatusSucceeded, Digest: "sha256:abc", Evidence: EvidenceReady,
	})
	if err != nil || !changed {
		t.Fatalf("changed %v err %v", changed, err)
	}
	if done.State != StateReady || done.Op.Status != StatusSucceeded || done.Digest != "sha256:abc" {
		t.Fatalf("completed = %+v op %+v", done, done.Op)
	}

	failed, changed, err := ApplyReconcile(rec, Reconcile{
		Daemon: "d2", Seq: 1, OperationID: "op_1", Generation: 1,
		Outcome: StatusFailed, Failure: failure(), Evidence: EvidenceContradictory,
	})
	if err != nil || !changed {
		t.Fatalf("changed %v err %v", changed, err)
	}
	if failed.State != StateFailed || failed.Op.Status != StatusFailed {
		t.Fatalf("failed = %+v op %+v", failed, failed.Op)
	}
}

// Evidence about some other operation cannot complete the active one, and
// silence never turns undelivered intent into failure: the record is
// untouched either way.
func TestReconcileWithoutMatchingEvidenceLeavesTheOperationAlone(t *testing.T) {
	t.Parallel()

	rec := Create("op_1")
	for name, r := range map[string]Reconcile{
		"older operation": {Daemon: "d2", Seq: 1, OperationID: "op_0", Generation: 1, Outcome: StatusSucceeded, Evidence: EvidenceReady},
		"no evidence":     {Daemon: "d2", Seq: 1, Evidence: EvidenceNone},
		"old generation":  {Daemon: "d2", Seq: 1, OperationID: "op_1", Generation: 0, Outcome: StatusSucceeded, Evidence: EvidenceReady},
	} {
		next, changed, err := ApplyReconcile(rec, r)
		if err != nil || changed {
			t.Fatalf("%s: changed %v err %v", name, changed, err)
		}
		if next.Op.Status != StatusAccepted || next.State != StatePreparing {
			t.Fatalf("%s: %+v", name, next)
		}
	}
}

func TestLateCompletionSettlesAnAcceptedOperation(t *testing.T) {
	t.Parallel()

	rec := Create("op_1")
	done, err := ApplyProgress(rec, Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d1", Seq: 1,
		Status: StatusSucceeded, Digest: "sha256:late",
	}, "d1")
	if err != nil {
		t.Fatalf("late completion: %v", err)
	}
	if done.State != StateReady || done.Op.Status != StatusSucceeded || done.Digest != "sha256:late" {
		t.Fatalf("completed = %+v", done)
	}

	if _, err := ApplyProgress(rec, Progress{
		OperationID: "op_1", Generation: 2, Daemon: "d1", Seq: 1, Status: StatusSucceeded,
	}, "d1"); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("wrong-generation completion = %v, want stale", err)
	}
	if _, err := ApplyProgress(rec, Progress{
		OperationID: "op_1", Generation: 1, Daemon: "d0", Seq: 1, Status: StatusSucceeded,
	}, "d1"); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("old-daemon completion = %v, want stale", err)
	}
}

// Contradictory evidence fails established state, and the latest terminal
// operation remains unchanged — the failure is the record's own.
func TestReconcileFailsEstablishedStateOnContradictoryEvidence(t *testing.T) {
	t.Parallel()

	for _, state := range []State{StateReady, StateStopped} {
		rec := settled(state)
		next, changed, err := ApplyReconcile(rec, Reconcile{
			Daemon: "d2", Seq: 1, Evidence: EvidenceContradictory,
			Failure: &Failure{Category: FailurePlacement, Code: "vm_missing", Message: "no VM and no snapshot"},
		})
		if err != nil || !changed {
			t.Fatalf("%s: changed %v err %v", state, changed, err)
		}
		if next.State != StateFailed || next.Failure == nil || next.Failure.Code != "vm_missing" {
			t.Fatalf("%s: %+v", state, next)
		}
		if next.Op.Status != StatusSucceeded || next.Op.Failure != nil {
			t.Fatalf("%s rewrote the retained operation: %+v", state, next.Op)
		}
	}
}

func TestReconcileThatConfirmsTheRecordChangesNothing(t *testing.T) {
	t.Parallel()

	for _, state := range []State{StateReady, StateStopped} {
		rec := settled(state)
		next, changed, err := ApplyReconcile(rec, Reconcile{
			Daemon: "d2", Seq: 1, Evidence: Evidence(state),
		})
		if err != nil || changed {
			t.Fatalf("%s: changed %v err %v", state, changed, err)
		}
		if next.State != state {
			t.Fatalf("%s became %s", state, next.State)
		}
	}

	failed := settled(StateFailed)
	next, changed, err := ApplyReconcile(failed, Reconcile{Daemon: "d2", Seq: 1, Evidence: EvidenceNone})
	if err != nil || changed || next.State != StateFailed {
		t.Fatalf("failed: changed %v err %v state %s", changed, err, next.State)
	}
}

// A snapshot may carry autonomous evidence: a valid snapshot and no VM under
// a ready record is an idle stop the hub missed, and the usable form is kept
// rather than forfeited. The reverse mismatch still fails.
func TestReconcileTreatsStoppedEvidenceUnderReadyAsAnIdleStop(t *testing.T) {
	t.Parallel()

	ready := settled(StateReady)
	stopped, changed, err := ApplyReconcile(ready, Reconcile{
		Daemon: "d2", Seq: 1, Evidence: EvidenceStopped, Generation: 1,
	})
	if err != nil || !changed {
		t.Fatalf("changed %v err %v", changed, err)
	}
	if stopped.State != StateStopped || stopped.Failure != nil || stopped.Op.Status != StatusSucceeded {
		t.Fatalf("became %+v", stopped)
	}

	// An old generation's snapshot proves nothing about this environment.
	wrongGeneration, changed, err := ApplyReconcile(ready, Reconcile{
		Daemon: "d2", Seq: 1, Evidence: EvidenceStopped, Generation: 0,
	})
	if err != nil || !changed || wrongGeneration.State != StateFailed {
		t.Fatalf("old generation: %+v changed %v err %v", wrongGeneration.State, changed, err)
	}

	running, changed, err := ApplyReconcile(settled(StateStopped), Reconcile{
		Daemon: "d2", Seq: 1, Evidence: EvidenceReady, Generation: 1,
	})
	if err != nil || !changed || running.State != StateFailed {
		t.Fatalf("ready under stopped: %+v changed %v err %v", running.State, changed, err)
	}
}

// A node reporting "nothing found" owes no failure struct: the mismatch
// synthesizes a placement failure that names the evidence.
func TestReconcileMismatchWithoutAFailureSynthesizesOne(t *testing.T) {
	t.Parallel()

	next, changed, err := ApplyReconcile(settled(StateReady), Reconcile{
		Daemon: "d2", Seq: 3, Evidence: EvidenceNone,
	})
	if err != nil || !changed || next.State != StateFailed {
		t.Fatalf("%+v changed %v err %v", next.State, changed, err)
	}
	f := next.Failure
	if f == nil || f.Category != FailurePlacement || f.Code != "environment_missing" || f.ReportSeq != 3 {
		t.Fatalf("failure = %+v", f)
	}
}

// Abandon is the hub's own undo for an operation it created but could not
// start: only an accepted operation qualifies, a restart goes back where it
// stood, and everything else lands failed with the way out being the hard
// reset.
func TestAbandonEndsAnOperationThatNeverStarted(t *testing.T) {
	t.Parallel()

	restart := settled(StateStopped)
	intended, err := Intend(restart, KindRestart, "op_2")
	if err != nil {
		t.Fatalf("intend: %v", err)
	}
	back, err := Abandon(intended, "op_2", *failure())
	if err != nil {
		t.Fatalf("abandon: %v", err)
	}
	if back.State != StateStopped || back.Failure != nil {
		t.Fatalf("an abandoned restart = %+v, want stopped with no record failure", back)
	}
	if back.Op.Status != StatusFailed || back.Op.Failure == nil {
		t.Fatalf("op = %+v, want failed with the failure", back.Op)
	}

	recreate := settled(StateReady)
	intended, err = Intend(recreate, KindRecreate, "op_2")
	if err != nil {
		t.Fatalf("intend: %v", err)
	}
	down, err := Abandon(intended, "op_2", *failure())
	if err != nil {
		t.Fatalf("abandon: %v", err)
	}
	if down.State != StateFailed || down.Failure == nil {
		t.Fatalf("an abandoned recreate = %+v, want failed", down)
	}
	// And the ending is a legal starting point again: the retry the failed
	// state exists for is not blocked by the abandoned operation.
	if _, err := Intend(down, KindRecreate, "op_3"); err != nil {
		t.Fatalf("a hard reset after an abandon: %v", err)
	}
}

func TestAbandonRefusesWhatIsNotItsToEnd(t *testing.T) {
	t.Parallel()

	intended, err := Intend(settled(StateReady), KindRecreate, "op_2")
	if err != nil {
		t.Fatalf("intend: %v", err)
	}

	if _, err := Abandon(intended, "op_other", *failure()); !errors.Is(err, ErrInvalidReport) {
		t.Fatalf("abandoning a non-current operation: %v", err)
	}

	// A running operation is abandonable — its node may have sent terminal
	// evidence the hub cannot apply — but a terminal one is not: its ending
	// already stands.
	running := intended
	op := *running.Op
	op.Status = StatusRunning
	running.Op = &op
	if _, err := Abandon(running, "op_2", *failure()); err != nil {
		t.Fatalf("abandoning a running operation: %v", err)
	}
	done := intended
	op = *done.Op
	op.Status = StatusSucceeded
	done.Op = &op
	if _, err := Abandon(done, "op_2", *failure()); !errors.Is(err, ErrInvalidReport) {
		t.Fatalf("abandoning a finished operation: %v", err)
	}
}
