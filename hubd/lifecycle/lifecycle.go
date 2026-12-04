// Package lifecycle is the durable topic lifecycle state machine: the states,
// operations and report classes ARCHITECTURE.md describes under "Topic
// lifecycle", as one pure reducer.
//
// The reducer decides legality — which intents a state accepts, what a report
// may change — and nothing else. Persistence, revision counting, report
// sequences and duplicate detection live in hubd/store, which calls this
// package inside the write transaction. Keeping the machine pure keeps every
// transition testable without SQLite and keeps the transition table in exactly
// one place.
package lifecycle

import (
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// State is where a project-backed topic's environment durably sits.
type State string

const (
	StatePreparing State = "preparing"
	StateReady     State = "ready"
	StateStopped   State = "stopped"
	StateFailed    State = "failed"
)

// Kind is what an operation was asked to do. Operator names differ — the
// interface says Restart and Destroy & recreate — but the wire and the store
// keep these.
type Kind string

const (
	KindPrepare          Kind = "prepare"
	KindRestart          Kind = "restart"
	KindRecreate         Kind = "recreate"
	KindSuspend          Kind = "suspend"
	KindActivate         Kind = "activate"
	KindDeleteDockerData Kind = "delete-docker-data"
	KindForceStop        Kind = "force-stop"
	KindRearmRelay       Kind = "rearm-relay"
)

// Status is how far the retained operation got.
type Status string

// StopsSandbox names lifecycle operations which succeed without execution.
func StopsSandbox(kind Kind) bool {
	return kind == KindSuspend || kind == KindActivate || kind == KindDeleteDockerData || kind == KindForceStop
}

const (
	StatusAccepted  Status = "accepted"
	StatusRunning   Status = "running"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
)

// The failure categories a terminal operation may store. transport keeps
// intent pending, conflict refuses another intent and cleanup belongs to the
// cleanup errand, so none of the three is ever written here.
const (
	FailureValidation     = "validation"
	FailurePlacement      = "placement"
	FailureConfiguration  = "configuration"
	FailureInfrastructure = "infrastructure"
)

// Failure is terminal evidence: why an operation or a reconciliation ended
// badly. Facts, never UI prose — suggested actions are derived in the client.
type Failure struct {
	Category   string `json:"category"`
	Code       string `json:"code"`
	Message    string `json:"message"`
	Phase      string `json:"phase,omitempty"`
	Retryable  bool   `json:"retryable"`
	At         string `json:"at"`
	Generation uint64 `json:"generation"`
	ReportSeq  uint64 `json:"reportSeq,omitempty"`
}

// Operation is the retained current-or-latest lifecycle operation. There is no
// history: a terminal record is replaced when the next legal intent is
// accepted.
type Operation struct {
	ID   string
	Kind Kind
	// Origin is the state the operation left, recorded so the record says what
	// was risked — restart-failure recovery uses the report's evidence, not
	// this.
	Origin     State
	Status     Status
	Generation uint64
	Phase      string
	// ReportSeq is the last applied per-operation progress sequence.
	ReportSeq uint64
	// Daemon is the daemon instance whose reports have been applied.
	Daemon  string
	Failure *Failure
	// Warnings are operator-facing facts this operation is proceeding despite
	// — what the node declined to do, and why somebody should look at the
	// project. They accumulate no history: each report replaces them, because
	// the node recomputes the whole set from the config every time it reads
	// it, and a warning that has been fixed must stop being shown.
	Warnings []string
}

// Record is one topic's durable lifecycle: state, generation, revision and the
// retained operation. A topic with no record has no lifecycle — migration
// absence is not a state.
type Record struct {
	RelayProxy *protocol.RelayProxyStatus
	State      State
	Generation uint64
	// Revision is the Hub-issued monotonic counter clients order snapshots by.
	// The reducer never touches it; the store advances it once per accepted
	// intent and once per applied report that changes durable facts.
	Revision uint64
	// Digest is the resolved image digest of the last Sandbox preparation.
	Digest string
	// BaseVersion is the distributed-sbx base version the guest reported on the
	// last preparation. Empty is nobody has said — a topic prepared before the
	// guest was asked, or a node that could not read it.
	BaseVersion string
	Op          *Operation
	// Failure is operation-free evidence from reconciliation or autonomous
	// reports. Writing preparing or ready clears it; it never rewrites the
	// retained operation's own failure.
	Failure *Failure
}

var (
	// ErrActiveOperation refuses a different intent while an operation is
	// accepted or running: conflict, answered with the current snapshot.
	ErrActiveOperation = errors.New("an operation is active")
	// ErrIllegalTransition refuses an intent the current state does not
	// accept: validation, refused before any operation is created.
	ErrIllegalTransition = errors.New("illegal transition")
	// ErrStaleReport is a report about an operation, generation or daemon
	// instance that is not the current one. It changes no state.
	ErrStaleReport = errors.New("stale report")
	// ErrInvalidReport is a report whose shape is wrong — a failure without a
	// category, retained evidence on a non-restart. It changes no state.
	ErrInvalidReport = errors.New("invalid report")
)

// Create is the record a new topic starts with: preparing, generation 1, an
// accepted prepare. The store persists it in the same transaction as the topic
// itself, at revision 1.
func Create(opID string) Record {
	return Record{
		State:      StatePreparing,
		Generation: 1,
		Op: &Operation{
			ID:         opID,
			Kind:       KindPrepare,
			Origin:     "",
			Status:     StatusAccepted,
			Generation: 1,
		},
	}
}

// Intend applies an operator intent. Preparation and reset serialize with
// maintenance. Sandbox filing may supersede an operation; activation supersedes
// suspension. The replacement revision requires the node to fence older work.
func Intend(rec Record, kind Kind, opID string) (Record, error) {
	supersedes := kind == KindSuspend || kind == KindActivate && rec.Op != nil && rec.Op.Kind == KindSuspend
	if rec.Op != nil && (rec.Op.Status == StatusAccepted || rec.Op.Status == StatusRunning) &&
		!supersedes {
		return Record{}, fmt.Errorf("%w: %s %s", ErrActiveOperation, rec.Op.Kind, rec.Op.ID)
	}

	next := rec
	switch {
	case kind == KindRearmRelay && rec.State == StateReady:
		// Relay maintenance changes neither the VM nor its environment generation.
	case kind == KindSuspend || kind == KindActivate || kind == KindDeleteDockerData || kind == KindForceStop:
		// Filing can supersede custody; the node serializes and fences the old
		// operation before touching disks. These operations never boot a VM.
	case kind == KindRestart &&
		(rec.State == StateReady || rec.State == StateStopped):
		// Retained disk and config, re-read.
	case kind == KindRecreate &&
		(rec.State == StateReady || rec.State == StateStopped || rec.State == StateFailed):
		// Destructive: a new generation fences every old report and resource,
		// and the digest of the destroyed environment goes with it.
		next.Generation++
		next.Digest = ""
		next.BaseVersion = ""
	default:
		return Record{}, fmt.Errorf("%w: %s from %s",
			ErrIllegalTransition, kind, rec.State)
	}

	next.State = StatePreparing
	if StopsSandbox(kind) || kind == KindRearmRelay {
		// Pending shutdown is not evidence that the environment stopped.
		next.State = rec.State
	}
	next.Failure = nil
	next.Op = &Operation{
		ID:         opID,
		Kind:       kind,
		Origin:     rec.State,
		Status:     StatusAccepted,
		Generation: next.Generation,
	}
	if kind == KindRearmRelay && rec.Op != nil {
		next.Op.Warnings = rec.Op.Warnings
	}

	return next, nil
}

// Abandon fails an operation the hub created that no report will ever finish:
// custody never reached the node, the node refused the work, or the terminal
// evidence it sent back could not be applied — the ending arrived and was
// invalid, and a node re-sends the same evidence on every reconnect. A
// terminal operation is not abandoned; its ending already stands. A restart
// abandons back to its origin, because the retained environment is exactly
// what it was; anything else lands failed, with the hard reset as the way out.
func Abandon(rec Record, opID string, failure Failure) (Record, error) {
	if rec.Op == nil || rec.Op.ID != opID {
		return Record{}, fmt.Errorf("%w: operation %s is not current", ErrInvalidReport, opID)
	}
	if rec.Op.Status != StatusAccepted && rec.Op.Status != StatusRunning {
		return Record{}, fmt.Errorf(
			"%w: operation %s is %s, not accepted or running", ErrInvalidReport, opID, rec.Op.Status,
		)
	}

	next := rec
	op := *rec.Op
	op.Status = StatusFailed
	failure.Generation = op.Generation
	op.Failure = &failure
	next.Op = &op
	if op.Kind == KindRestart || op.Kind == KindRearmRelay || StopsSandbox(op.Kind) {
		next.State = op.Origin
	} else {
		next.State = StateFailed
		next.Failure = &failure
	}

	return next, nil
}

// Progress is one node report about the active operation. Durable phase and
// status facts, never output bytes.
type Progress struct {
	RelayProxy         *protocol.RelayProxyStatus          `json:"relayProxy,omitempty"`
	RelayLeafExpiresAt string                              `json:"relayLeafExpiresAt,omitempty"`
	SandboxStorage     *protocol.SandboxStorageObservation `json:"sandboxStorage,omitempty"`
	OperationID        string                              `json:"operationId"`
	Generation         uint64                              `json:"generation"`
	Daemon             string                              `json:"daemon"`
	Seq                uint64                              `json:"seq"`
	Status             Status                              `json:"status"`
	Phase              string                              `json:"phase,omitempty"`
	Failure            *Failure                            `json:"failure,omitempty"`
	// Retained is a failed restart's evidence of what survived: the state the
	// environment provably still holds, ready or stopped. Empty otherwise.
	Retained State `json:"retained,omitempty"`
	// Digest is the resolved image digest, on the report that resolved it.
	Digest string `json:"digest,omitempty"`
	// BaseVersion is what the guest said its distributed-sbx base version is, on
	// the report that booted it. Empty leaves the record's answer alone.
	BaseVersion string `json:"baseVersion,omitempty"`
	// Profile is the declared execution profile, on the success report only.
	// The reducer's transitions ignore it; the store persists it.
	Profile *Profile `json:"profile,omitempty"`
	// Cleanup is operation-bound proof that a recreate removed its exact
	// older-generation manifest. The store validates the identities.
	Cleanup *protocol.CleanupAck `json:"cleanup,omitempty"`
	// Warnings are the operator-facing facts the node is proceeding despite.
	// Never a failure, and never a reason to refuse a report.
	Warnings []string `json:"warnings,omitempty"`
}

// Profile is a topic's declared execution profile as the store keeps it.
type Profile struct {
	Image      string   `json:"image,omitempty"`
	Dockerfile string   `json:"dockerfile,omitempty"`
	Harnesses  []string `json:"harnesses,omitempty"`
}

// ApplyProgress applies one to the record. The caller has already ordered the
// sequence and screened exact duplicates; currentDaemon is the node's current
// daemon instance, which is the only one whose reports are applied.
func ApplyProgress(rec Record, p Progress, currentDaemon string) (Record, error) {
	op := rec.Op
	if op == nil || p.OperationID != op.ID || p.Generation != op.Generation {
		return Record{}, fmt.Errorf("%w: report about %s generation %d", ErrStaleReport, p.OperationID, p.Generation)
	}
	if op.Status == StatusSucceeded || op.Status == StatusFailed {
		return Record{}, fmt.Errorf("%w: operation %s is already terminal", ErrStaleReport, op.ID)
	}
	if p.Daemon == "" || p.Daemon != currentDaemon {
		return Record{}, fmt.Errorf("%w: daemon %q is not the current instance", ErrStaleReport, p.Daemon)
	}

	next := rec
	applied := *op
	applied.Daemon = p.Daemon
	applied.Phase = p.Phase
	applied.ReportSeq = p.Seq
	applied.Warnings = p.Warnings
	if op.Kind == KindRearmRelay {
		applied.Warnings = op.Warnings
	}

	switch p.Status {
	case StatusRunning:
		if p.Retained != "" || p.Cleanup != nil {
			return Record{}, fmt.Errorf("%w: retained evidence on a running report", ErrInvalidReport)
		}
		applied.Status = StatusRunning
	case StatusSucceeded:
		if p.Retained != "" {
			return Record{}, fmt.Errorf("%w: retained evidence on a success", ErrInvalidReport)
		}
		if (op.Kind == KindRecreate || op.Kind == KindSuspend || op.Kind == KindDeleteDockerData) && p.Cleanup == nil {
			return Record{}, fmt.Errorf("%w: recreate success has no cleanup proof", ErrInvalidReport)
		}
		if op.Kind != KindRecreate && op.Kind != KindSuspend && op.Kind != KindDeleteDockerData && p.Cleanup != nil {
			return Record{}, fmt.Errorf("%w: cleanup proof on a successful %s", ErrInvalidReport, op.Kind)
		}
		applied.Status = StatusSucceeded
		applied.Phase = ""
		next.State = StateReady
		if StopsSandbox(op.Kind) {
			next.State = StateStopped
		}
		// A force stop proves it killed something, or that there was nothing to
		// kill. The runtime has no way to relabel a retained snapshot, so a
		// topic whose VM is already gone records no unclean shutdown and says
		// so instead; the store stamps unclean_shutdown_at only for the first.
		if op.Kind == KindForceStop &&
			(p.SandboxStorage == nil || !p.SandboxStorage.UncleanShutdown && !p.SandboxStorage.NothingRunning) {
			return Record{}, fmt.Errorf("%w: force stop requires unclean shutdown evidence", ErrInvalidReport)
		}
		next.Failure = nil
		// A restart's digest is refused for the reason its profile is
		// (SBX-18.3): it booted the disk it kept, from the image that disk was
		// already built from, so the only digest it could name is one it read
		// somewhere else. The recorded digest has to stay the identity of the
		// bytes that are actually running.
		if p.Digest != "" && op.Kind != KindRestart {
			next.Digest = p.Digest
		}
		// The guest's own base version travels with the digest and is refused
		// on the same terms: a restart booted the disk it kept, so the version
		// it would name is the one already recorded.
		if p.BaseVersion != "" && op.Kind != KindRestart {
			next.BaseVersion = p.BaseVersion
		}
	case StatusFailed:
		if p.Cleanup != nil {
			return Record{}, fmt.Errorf("%w: cleanup proof on a failed report", ErrInvalidReport)
		}
		failure, err := terminalFailure(p.Failure, op.Generation, p.Seq)
		if err != nil {
			return Record{}, err
		}
		applied.Status = StatusFailed
		applied.Failure = failure
		switch {
		case (op.Kind == KindRestart || op.Kind == KindRearmRelay || StopsSandbox(op.Kind)) && (p.Retained == StateReady || p.Retained == StateStopped):
			// Failure never forfeits a valid retained environment: the report
			// proves which usable form survived, and the record returns to it.
			next.State = p.Retained
		case p.Retained != "":
			return Record{}, fmt.Errorf("%w: retained evidence on a failed %s", ErrInvalidReport, op.Kind)
		default:
			next.State = StateFailed
		}
	default:
		return Record{}, fmt.Errorf("%w: status %q", ErrInvalidReport, p.Status)
	}

	next.Op = &applied
	return next, nil
}

func terminalFailure(reported *Failure, generation, seq uint64) (*Failure, error) {
	if reported == nil {
		return nil, fmt.Errorf("%w: a failed report carries its failure", ErrInvalidReport)
	}
	switch reported.Category {
	case FailureValidation, FailurePlacement, FailureConfiguration, FailureInfrastructure:
	default:
		return nil, fmt.Errorf("%w: failure category %q", ErrInvalidReport, reported.Category)
	}
	failure := *reported
	failure.Generation = generation
	failure.ReportSeq = seq
	return &failure, nil
}

// ApplyIdleStop applies autonomous idle-stop evidence, which may move only a
// Sandbox ready to stopped; the latest terminal operation is unchanged. The
// caller has already ordered the per-daemon state sequence.
func ApplyIdleStop(rec Record, generation uint64, observedOperationID string) (Record, error) {
	if observedOperationID == "" {
		return Record{}, fmt.Errorf("%w: idle stop has no observed operation", ErrInvalidReport)
	}
	if rec.State != StateReady {
		return Record{}, fmt.Errorf("%w: idle stop of a %s topic",
			ErrStaleReport, rec.State)
	}
	if generation != rec.Generation {
		return Record{}, fmt.Errorf("%w: idle stop for generation %d", ErrStaleReport, generation)
	}
	if rec.Op == nil || rec.Op.ID != observedOperationID ||
		(rec.Op.Status != StatusSucceeded && rec.Op.Status != StatusFailed) {
		return Record{}, fmt.Errorf("%w: idle stop observed operation %s", ErrStaleReport, observedOperationID)
	}

	next := rec
	next.State = StateStopped
	return next, nil
}

// Evidence is what a reconnect inventory snapshot proved about a topic's
// environment.
type Evidence string

const (
	// EvidenceReady is a running VM plus matching prepared record.
	EvidenceReady Evidence = "ready"
	// EvidenceStopped is a matching prepared record and no running VM: the
	// disk is a snapshot, a stopped VM, or both, and Start boots it again.
	EvidenceStopped Evidence = "stopped"
	// EvidenceContradictory is named evidence that proves neither usable form.
	EvidenceContradictory Evidence = "contradictory"
	// EvidenceNone is no named resources at all, which establishes nothing.
	EvidenceNone Evidence = "none"
	// EvidenceLegacy is a named legacy VM, snapshot or prepared mark: proof
	// that some preparation happened, and of nothing else.
	EvidenceLegacy Evidence = "legacy"
)

// Reconcile is a Hub-requested inventory snapshot from the node's current
// daemon instance.
type Reconcile struct {
	RelayProxy         *protocol.RelayProxyStatus          `json:"relayProxy,omitempty"`
	RelayLeafExpiresAt string                              `json:"relayLeafExpiresAt,omitempty"`
	SandboxStorage     *protocol.SandboxStorageObservation `json:"sandboxStorage,omitempty"`
	Daemon             string                              `json:"daemon"`
	Seq                uint64                              `json:"seq"`
	// OperationID is the node's persisted acceptance or last-applied operation
	// id, when either exists. Empty for migration or autonomous evidence.
	OperationID string `json:"operationId,omitempty"`
	// Outcome is terminal evidence for that operation — an operation
	// interrupted by daemon loss completes or fails from it. Empty when the
	// node holds none.
	Outcome  Status               `json:"outcome,omitempty"`
	Failure  *Failure             `json:"failure,omitempty"`
	Retained State                `json:"retained,omitempty"`
	Digest   string               `json:"digest,omitempty"`
	Cleanup  *protocol.CleanupAck `json:"cleanup,omitempty"`
	// Evidence is what the environment itself proved, and Generation which
	// lifecycle generation the named resources carry.
	Evidence   Evidence `json:"evidence"`
	Generation uint64   `json:"generation"`
}

// ApplyReconcile applies a snapshot to an existing record. Reconciliation
// never creates work: it may complete or fail the active operation from
// matching last-applied evidence, or move established ready or stopped state
// to failed on contradictory evidence — nothing else changes.
//
// The bool says whether durable facts changed; an applied snapshot that
// confirms what the record already says advances only the sequence.
func ApplyReconcile(rec Record, r Reconcile) (Record, bool, error) {
	op := rec.Op
	if op != nil && (op.Status == StatusAccepted || op.Status == StatusRunning) {
		if r.OperationID == op.ID && r.Generation == op.Generation &&
			(r.Outcome == StatusSucceeded || r.Outcome == StatusFailed) {
			// The operation's own sequence is left where the daemon that died
			// put it: a synthetic step would collide with a late genuine
			// report, and after completion the terminal check answers those.
			next, err := ApplyProgress(rec, Progress{
				OperationID:    op.ID,
				Generation:     op.Generation,
				Daemon:         r.Daemon,
				Seq:            op.ReportSeq,
				Status:         r.Outcome,
				Failure:        r.Failure,
				Retained:       r.Retained,
				Cleanup:        r.Cleanup,
				Digest:         r.Digest,
				SandboxStorage: r.SandboxStorage,
			}, r.Daemon)
			if err != nil {
				return Record{}, false, err
			}
			return next, true, nil
		}
		// No matching terminal evidence. The operation stays as it is: the
		// store's delivery queue decides whether intent is redelivered, and
		// silence never turns undelivered intent into failure.
		return rec, false, nil
	}

	switch rec.State {
	case StateReady, StateStopped:
		if r.Evidence == Evidence(rec.State) {
			return rec, false, nil
		}
		// A snapshot may carry autonomous evidence: a valid snapshot and no
		// VM under a ready record is an idle stop the hub missed, not a loss.
		// Failure never forfeits a usable retained form.
		if rec.State == StateReady && r.Evidence == EvidenceStopped &&
			r.Generation == rec.Generation {
			next := rec
			next.State = StateStopped
			return next, true, nil
		}
		// Established state the environment no longer backs — contradictory,
		// missing, or proving a form this state cannot reach — fails the
		// lifecycle. The latest terminal operation remains unchanged, and the
		// failure is the node's where it named one.
		next := rec
		next.State = StateFailed
		next.Failure = reconcileFailure(r, rec.Generation)
		return next, true, nil
	default:
		// failed already says so; there is nothing a snapshot may improve
		// without an operation.
		return rec, false, nil
	}
}

// reconcileFailure is the operation-free failure a mismatching snapshot
// establishes: the node's own, when it named one that fits a terminal
// category, otherwise a placement failure synthesized from the evidence — a
// node reporting "nothing found" owes no failure struct.
func reconcileFailure(r Reconcile, generation uint64) *Failure {
	if reported, err := terminalFailure(r.Failure, generation, r.Seq); err == nil {
		return reported
	}
	code := "environment_contradictory"
	if r.Evidence == EvidenceNone {
		code = "environment_missing"
	}
	return &Failure{
		Category:   FailurePlacement,
		Code:       code,
		Message:    "reconnect evidence no longer backs the recorded state",
		Generation: generation,
		ReportSeq:  r.Seq,
	}
}
