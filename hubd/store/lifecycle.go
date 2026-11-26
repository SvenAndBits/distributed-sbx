package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/protocol"
)

// The store's half of the lifecycle contract: hubd/lifecycle decides what a
// transition or report may do, and this file runs that decision inside one
// write transaction — reading the row, ordering the report sequences,
// screening exact duplicates, advancing the revision when durable facts
// changed, and persisting the result.

var (
	// ErrStaleRevision is a mutation whose expectedRevision is not the current
	// one. It starts no work, even when the operation the stale client saw has
	// already finished; the snapshot is returned beside it for the 409 body.
	ErrStaleRevision = errors.New("stale revision")
	// ErrReportConflict is a report sequence reused with a different payload:
	// a protocol error on the node's side, and it changes no state.
	ErrReportConflict = errors.New("report sequence conflict")
	// ErrNoLifecycle is a lifecycle mutation about a topic that has no record.
	ErrNoLifecycle = errors.New("no lifecycle record")
	// ErrCreateRequestConflict is a creation request id reused for a different
	// accepted payload. It changes no state.
	ErrCreateRequestConflict = errors.New("topic creation request conflict")
)

// ExecutionProfile is what a sandbox was prepared to run, as reported by the
// node. The original combined image could omit its harness list.
type ExecutionProfile struct {
	Image      string   `json:"image,omitempty"`
	Dockerfile string   `json:"dockerfile,omitempty"`
	Harnesses  []string `json:"harnesses,omitempty"`
}

// HarnessInventory reads the applied profile without consulting the registry
// or any newer set of shipped adapters.
func (p ExecutionProfile) HarnessInventory() []string {
	if len(p.Harnesses) == 0 && p.Image == "" && p.Dockerfile == "" {
		return sandbox.BaselineImageHarnesses()
	}
	return p.Harnesses
}

// LifecycleSnapshot is one topic's durable lifecycle as a client reads it.
type LifecycleSnapshot struct {
	TopicID string
	// ImageTag is the topic row's sandbox image pin, joined in so every client
	// reading a lifecycle sees which version the environment is held to.
	ImageTag           string
	ResourceGeneration uint64
	Profile            ExecutionProfile
	RelayDeclarations  []protocol.RelayLeaseDeclaration
	ArmedRelay         RelayArmed
	RecreateCleanup    protocol.TopicResources
	lifecycle.Record
}

// RelayArmed is the non-secret authority and declarations of the last boot.
// Generation pins it to the environment; LeafExpiresAt is filled when the
// guest certificate is installed in a later stage.
type RelayArmed struct {
	Generation    uint64                           `json:"generation,omitempty"`
	Relay         *protocol.RelayAuthority         `json:"relay,omitempty"`
	Leases        []protocol.RelayLeaseDeclaration `json:"leases,omitempty"`
	LeafExpiresAt string                           `json:"leafExpiresAt,omitempty"`
}

// lifecycleRow is the snapshot plus the store's own bookkeeping: the
// per-daemon sequences of the two operation-free report classes, and the last
// applied progress payload the duplicate rule compares against.
type lifecycleRow struct {
	LifecycleSnapshot
	reconcileDaemon  string
	reconcileSeq     uint64
	reconcilePayload string
	idleDaemon       string
	idleSeq          uint64
	idlePayload      string
	lastPayload      string
}

// CreateTopicLifecycle records a project-backed topic together with its
// vault approvals, lifecycle and initial prepare operation, atomically: the
// public 202 is answered from this commit, and node delivery is detached behind it.
func (s *Store) CreateTopicLifecycle(
	ctx context.Context, topic Topic, opID string, profile ExecutionProfile,
) (LifecycleSnapshot, error) {
	createVault, grants, err := topicCreationVault(topic)
	if err != nil {
		return LifecycleSnapshot{}, err
	}
	if topic.CreatedAt == "" {
		topic.CreatedAt = s.stamp()
	}

	record := lifecycle.Create(opID)
	record.Revision = 1

	return writeValue(ctx, s, "CreateTopicLifecycle", func(tx *sql.Tx) (LifecycleSnapshot, error) {
		inserted, err := insertTopic(ctx, tx, topic, createVault)
		if err != nil {
			return LifecycleSnapshot{}, err
		}
		if !inserted {
			existing, err := recoverTopicCreation(ctx, tx, topic, createVault)
			if err != nil {
				return LifecycleSnapshot{}, err
			}
			row, err := s.lifecycleRow(ctx, tx, existing.ID)
			if err != nil {
				return LifecycleSnapshot{}, fmt.Errorf("recover topic creation request %s: %w", topic.CreateRequestID, err)
			}
			return row.LifecycleSnapshot, nil
		}
		if err := initializeTopicVault(ctx, tx, topic, grants, s.stamp()); err != nil {
			return LifecycleSnapshot{}, err
		}
		if err := initializeTopicFleet(ctx, tx, topic); err != nil {
			return LifecycleSnapshot{}, err
		}
		// Before the operation is pinned: the prepare command carries the storage
		// settings this row holds at that moment.
		if err := overrideSandboxDocker(ctx, tx, topic); err != nil {
			return LifecycleSnapshot{}, err
		}

		harnesses, err := marshalHarnesses(profile.Harnesses)
		if err != nil {
			return LifecycleSnapshot{}, err
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO topic_lifecycles
		   (topic_id, state, generation, resource_generation, revision, image, dockerfile, harnesses)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			topic.ID, record.State, record.Generation, record.Generation,
			record.Revision, profile.Image, profile.Dockerfile, harnesses,
		); err != nil {
			return LifecycleSnapshot{}, fmt.Errorf("record topic %s lifecycle: %w", topic.ID, err)
		}
		if err := s.insertOperation(ctx, tx, topic.ID, record.Op); err != nil {
			return LifecycleSnapshot{}, err
		}

		return LifecycleSnapshot{
			TopicID: topic.ID, ImageTag: topic.ImageTag, Profile: profile, Record: record,
			ResourceGeneration: record.Generation,
		}, nil
	})
}

// Lifecycle is one topic's snapshot, and whether it has one at all.
func (s *Store) Lifecycle(ctx context.Context, topicID string) (LifecycleSnapshot, bool, error) {
	row, err := s.lifecycleRow(ctx, s.readers, topicID)
	if errors.Is(err, ErrNoLifecycle) {
		return LifecycleSnapshot{}, false, nil
	}
	if err != nil {
		return LifecycleSnapshot{}, false, err
	}
	return row.LifecycleSnapshot, true, nil
}

// IntendLifecycle applies an operator intent against the revision the client
// acted on. On ErrStaleRevision the current snapshot is returned beside the
// error.
func (s *Store) IntendLifecycle(
	ctx context.Context, topicID string, kind lifecycle.Kind, opID string, expectedRevision uint64,
) (LifecycleSnapshot, error) {
	return s.intendLifecycle(ctx, "IntendLifecycle", topicID, kind, opID, expectedRevision, "")
}

// IntendLifecycleWithImage is IntendLifecycle that also moves the topic's
// sandbox image pin, which is what a Destroy & recreate naming a version does.
// One transaction: the new pin, the operation that boots it and the operation's
// own pinned copy commit together, so a refused intent moves nothing and a
// later redelivery of this operation still boots the version the operator
// chose.
func (s *Store) IntendLifecycleWithImage(
	ctx context.Context, topicID string, kind lifecycle.Kind, opID string,
	expectedRevision uint64, imageTag string,
) (LifecycleSnapshot, error) {
	return s.intendLifecycle(ctx, "IntendLifecycleWithImage", topicID, kind, opID, expectedRevision, imageTag)
}

func (s *Store) intendLifecycle(
	ctx context.Context, operation, topicID string, kind lifecycle.Kind, opID string,
	expectedRevision uint64, imageTag string,
) (LifecycleSnapshot, error) {
	// Go state: refused holds the snapshot a refused intent returns beside its
	// error, reset on each run.
	var refused LifecycleSnapshot
	snap, err := writeValue(ctx, s, operation, func(tx *sql.Tx) (LifecycleSnapshot, error) {
		refused = LifecycleSnapshot{}
		row, err := s.lifecycleRow(ctx, tx, topicID)
		if err != nil {
			return LifecycleSnapshot{}, err
		}
		if row.Revision != expectedRevision {
			refused = row.LifecycleSnapshot
			return row.LifecycleSnapshot, fmt.Errorf(
				"%w: topic %s is at revision %d, not %d", ErrStaleRevision, topicID, row.Revision, expectedRevision,
			)
		}

		next, err := lifecycle.Intend(row.Record, kind, opID)
		if err != nil {
			refused = row.LifecycleSnapshot
			return row.LifecycleSnapshot, fmt.Errorf("topic %s: %w", topicID, err)
		}
		next.Revision = row.Revision + 1
		if lifecycle.StopsSandbox(kind) {
			if err := deferSandboxCleanup(ctx, tx, topicID, row.RecreateCleanup); err != nil {
				return LifecycleSnapshot{}, err
			}
		}

		if kind == lifecycle.KindRecreate {
			cleanup := row.RecreateCleanup
			deferred, err := deferredSandboxCleanup(ctx, tx, topicID)
			if err != nil {
				return LifecycleSnapshot{}, err
			}
			mergeTopicResources(&cleanup, deferred)
			// Retained volumes are topic custody, never obsolete-generation cleanup.
			cleanup.DockerVolumes = nil
			mergeTopicResources(&cleanup, recreateGenerationResources(
				topicID, row.ResourceGeneration, next.Generation-1,
			))
			row.RecreateCleanup = cleanup

			// Destroy & recreate boots a sandbox, and a stopped or archived
			// topic's sandbox does not run: the recreate unfiles the topic in
			// this commit, as Start and Unarchive do (IDL 0106). Recording the
			// operation below clears the topic's Fleet access, as it does for
			// every operation but a suspend, which is what Unarchive does too;
			// the Vault and SSH epochs Archive advanced stay advanced, as they
			// do on Unarchive, and the recreate's caller ends relay leases.
			if _, err := tx.ExecContext(ctx, "UPDATE topic_views SET stopped = 0, archived = 0 WHERE topic_id = ? AND (stopped = 1 OR archived = 1)", topicID); err != nil {
				return LifecycleSnapshot{}, fmt.Errorf("start topic %s for its recreate: %w", topicID, err)
			}
		}
		if kind == lifecycle.KindSuspend || kind == lifecycle.KindDeleteDockerData {
			storage, err := topicSandboxStorage(ctx, tx, topicID)
			if err != nil {
				return LifecycleSnapshot{}, err
			}
			row.RecreateCleanup = protocol.TopicResources{DockerWorking: []string{storage.WorkingIdentity}}
			if kind == lifecycle.KindDeleteDockerData {
				row.RecreateCleanup.DockerVolumes = []string{storage.VolumeIdentity}
			}
		}

		if imageTag != "" {
			// Before the operation is recorded, because the operation pins its own
			// copy of the topic's current answer.
			if _, err := tx.ExecContext(
				ctx, "UPDATE topics SET image_tag = ? WHERE id = ?", imageTag, topicID,
			); err != nil {
				return LifecycleSnapshot{}, fmt.Errorf("pin topic %s to image %s: %w", topicID, imageTag, err)
			}
			row.ImageTag = imageTag
		}
		if err := s.updateLifecycle(ctx, tx, topicID, next); err != nil {
			return LifecycleSnapshot{}, err
		}
		if err := s.insertOperation(ctx, tx, topicID, next.Op); err != nil {
			return LifecycleSnapshot{}, err
		}
		if kind == lifecycle.KindRecreate || kind == lifecycle.KindSuspend || kind == lifecycle.KindDeleteDockerData {
			if err := s.setOperationCleanup(ctx, tx, topicID, row.RecreateCleanup); err != nil {
				return LifecycleSnapshot{}, err
			}
		}

		snap := row.LifecycleSnapshot
		snap.Record = next
		snap.RecreateCleanup = row.RecreateCleanup
		return snap, nil
	})
	if err != nil {
		return refused, err
	}
	return snap, nil
}

// AbandonLifecycleOperation fails an operation this hub created but could not
// start — the reset handler's undo when the node never took the work. The
// revision advances so every watcher sees the ending.
func (s *Store) AbandonLifecycleOperation(
	ctx context.Context, topicID, opID string, failure lifecycle.Failure,
) (LifecycleSnapshot, error) {
	return writeValue(ctx, s, "AbandonLifecycleOperation", func(tx *sql.Tx) (LifecycleSnapshot, error) {
		row, err := s.lifecycleRow(ctx, tx, topicID)
		if err != nil {
			return LifecycleSnapshot{}, err
		}
		next, err := lifecycle.Abandon(row.Record, opID, failure)
		if err != nil {
			return LifecycleSnapshot{}, fmt.Errorf("topic %s: %w", topicID, err)
		}
		next.Revision = row.Revision + 1

		if err := s.updateLifecycle(ctx, tx, topicID, next); err != nil {
			return LifecycleSnapshot{}, err
		}
		if err := s.updateOperation(ctx, tx, topicID, next.Op, row.lastPayload, false); err != nil {
			return LifecycleSnapshot{}, err
		}
		snap := row.LifecycleSnapshot
		snap.Record = next
		return snap, nil
	})
}

// ApplyLifecycleProgress applies one node progress report. An exact duplicate
// — the applied sequence again, with the same canonical payload — returns the
// current snapshot idempotently; the same sequence with a different payload
// is ErrReportConflict; older or mismatched reports are stale. The revision
// advances only when durable facts changed.
func (s *Store) ApplyLifecycleProgress(
	ctx context.Context, topicID string, report lifecycle.Progress, currentDaemon string,
) (LifecycleSnapshot, error) {
	if report.Seq == 0 {
		return LifecycleSnapshot{}, fmt.Errorf(
			"%w: progress sequences start at 1", lifecycle.ErrInvalidReport,
		)
	}
	payload, err := json.Marshal(report)
	if err != nil {
		return LifecycleSnapshot{}, fmt.Errorf("encode progress for topic %s: %w", topicID, err)
	}

	return writeValue(ctx, s, "ApplyLifecycleProgress", func(tx *sql.Tx) (LifecycleSnapshot, error) {
		row, err := s.lifecycleRow(ctx, tx, topicID)
		if err != nil {
			return LifecycleSnapshot{}, err
		}
		if op := row.Op; op != nil && report.Seq <= op.ReportSeq {
			if report.Seq == op.ReportSeq && string(payload) == row.lastPayload {
				return row.LifecycleSnapshot, nil
			}
			if report.Seq == op.ReportSeq && report.OperationID == op.ID {
				return LifecycleSnapshot{}, fmt.Errorf(
					"%w: sequence %d of operation %s reused with a different payload",
					ErrReportConflict, report.Seq, op.ID,
				)
			}
			return LifecycleSnapshot{}, fmt.Errorf(
				"%w: sequence %d is not after %d", lifecycle.ErrStaleReport, report.Seq, op.ReportSeq,
			)
		}

		next, err := lifecycle.ApplyProgress(row.Record, report, currentDaemon)
		if err != nil {
			return LifecycleSnapshot{}, fmt.Errorf("topic %s: %w", topicID, err)
		}
		// A completed boot replaces proxy evidence, including relay being disabled.
		if report.RelayProxy != nil || report.Status == lifecycle.StatusSucceeded && (row.Op.Kind == lifecycle.KindPrepare || row.Op.Kind == lifecycle.KindRestart || row.Op.Kind == lifecycle.KindRecreate) {
			next.RelayProxy = report.RelayProxy
			if report.RelayProxy != nil {
				observed := *report.RelayProxy
				observed.ObservedAt = s.stamp()
				next.RelayProxy = &observed
			}
		}
		if report.Status == lifecycle.StatusSucceeded && (row.Op.Kind == lifecycle.KindRecreate || row.Op.Kind == lifecycle.KindSuspend || row.Op.Kind == lifecycle.KindDeleteDockerData) {
			if err := validateRecreateCleanup(row.RecreateCleanup, report.Cleanup, topicID, row.Op.ID, row.Op.Generation); err != nil {
				return LifecycleSnapshot{}, err
			}
		}
		if err := persistStorageObservation(ctx, tx, topicID, report.Generation, report.SandboxStorage); err != nil {
			return LifecycleSnapshot{}, err
		}
		if report.Status == lifecycle.StatusSucceeded && row.Op.Kind == lifecycle.KindDeleteDockerData {
			if err := completeDockerPurge(ctx, tx, topicID, report.Cleanup.CompletedAt); err != nil {
				return LifecycleSnapshot{}, err
			}
		}
		if report.Status == lifecycle.StatusSucceeded && lifecycle.StopsSandbox(row.Op.Kind) {
			if err := s.setOperationCleanup(ctx, tx, topicID, protocol.TopicResources{}); err != nil {
				return LifecycleSnapshot{}, err
			}
			row.RecreateCleanup = protocol.TopicResources{}
		}
		if durablyChanged(row.Record, next) || report.SandboxStorage != nil {
			next.Revision = row.Revision + 1
		}

		if err := s.updateLifecycle(ctx, tx, topicID, next); err != nil {
			return LifecycleSnapshot{}, err
		}
		if report.Status == lifecycle.StatusSucceeded && row.Op.Kind == lifecycle.KindRecreate {
			if err := s.setResourceGeneration(ctx, tx, topicID, report.Generation); err != nil {
				return LifecycleSnapshot{}, err
			}
			row.ResourceGeneration = report.Generation
			if err := s.setOperationCleanup(ctx, tx, topicID, protocol.TopicResources{}); err != nil {
				return LifecycleSnapshot{}, err
			}
			row.RecreateCleanup = protocol.TopicResources{}
		}
		// A success report carries the declared profile the preparation was built
		// from; the durable copy is what Restart and config drift read.
		//
		// A restart is not one of those. It boots the disk it kept, from the image
		// that disk was already built from, and verifies no harness inside it — so
		// the only profile it could report is whatever `sandbox.yaml` says now,
		// which may name an image the running VM was never built from and harnesses
		// nothing has checked are installed. Applying that would rewrite the record
		// Restart and config drift read into a description of an environment that does not
		// exist. A changed image or harness list is a Destroy & recreate, and
		// only that (SBX-18.3).
		if report.Profile != nil && report.Status == lifecycle.StatusSucceeded &&
			(row.Op.Kind == lifecycle.KindPrepare || row.Op.Kind == lifecycle.KindRecreate) {
			harnesses, err := marshalHarnesses(report.Profile.Harnesses)
			if err != nil {
				return LifecycleSnapshot{}, err
			}
			if _, err := tx.ExecContext(
				ctx,
				"UPDATE topic_lifecycles SET image = ?, dockerfile = ?, harnesses = ? WHERE topic_id = ?",
				report.Profile.Image, report.Profile.Dockerfile, harnesses, topicID,
			); err != nil {
				return LifecycleSnapshot{}, fmt.Errorf("record topic %s profile: %w", topicID, err)
			}
			row.Profile = ExecutionProfile{
				Image:      report.Profile.Image,
				Dockerfile: report.Profile.Dockerfile,
				Harnesses:  report.Profile.Harnesses,
			}
		}
		if report.Status == lifecycle.StatusSucceeded &&
			(row.Op.Kind == lifecycle.KindPrepare || row.Op.Kind == lifecycle.KindRestart || row.Op.Kind == lifecycle.KindRecreate || row.Op.Kind == lifecycle.KindRearmRelay) {
			// Activate files storage settings without booting and must leave the
			// last armed boot values intact.
			if err := armLifecycleRelay(ctx, tx, topicID, row.Op.ID, report.RelayLeafExpiresAt, &row.LifecycleSnapshot); err != nil {
				return LifecycleSnapshot{}, err
			}
		}
		// Any applied report is proof the node holds the operation, so the
		// delivery queue stops asking.
		if err := s.updateOperation(ctx, tx, topicID, next.Op, string(payload), true); err != nil {
			return LifecycleSnapshot{}, err
		}
		if err := promoteAppliedSandboxConfig(ctx, tx, topicID, next.Op, &row.LifecycleSnapshot, false); err != nil {
			return LifecycleSnapshot{}, err
		}

		snap := row.LifecycleSnapshot
		snap.Record = next
		return snap, nil
	})
}

// ApplyLifecycleIdleStop applies autonomous idle-stop evidence, ordered by
// the reporting daemon's own state sequence: a restarted daemon starts a new
// sequence, an old daemon's late report is refused, and the applied sequence
// again is idempotent.
func (s *Store) ApplyLifecycleIdleStop(
	ctx context.Context, topicID, daemon, observedOperationID string, seq, generation uint64,
) (LifecycleSnapshot, error) {
	if seq == 0 {
		return LifecycleSnapshot{}, fmt.Errorf(
			"%w: idle sequences start at 1", lifecycle.ErrInvalidReport,
		)
	}
	payload := fmt.Sprintf(
		`{"daemon":%q,"seq":%d,"generation":%d,"observedOperationId":%q}`,
		daemon, seq, generation, observedOperationID,
	)

	return writeValue(ctx, s, "ApplyLifecycleIdleStop", func(tx *sql.Tx) (LifecycleSnapshot, error) {
		row, err := s.lifecycleRow(ctx, tx, topicID)
		if err != nil {
			return LifecycleSnapshot{}, err
		}
		if daemon == row.idleDaemon && seq <= row.idleSeq {
			if seq == row.idleSeq && payload == row.idlePayload {
				return row.LifecycleSnapshot, nil
			}
			if seq == row.idleSeq {
				return LifecycleSnapshot{}, fmt.Errorf(
					"%w: idle sequence %d reused with a different payload", ErrReportConflict, seq,
				)
			}
			return LifecycleSnapshot{}, fmt.Errorf(
				"%w: idle sequence %d is not after %d", lifecycle.ErrStaleReport, seq, row.idleSeq,
			)
		}

		next, err := lifecycle.ApplyIdleStop(row.Record, generation, observedOperationID)
		if err != nil {
			return LifecycleSnapshot{}, fmt.Errorf("topic %s: %w", topicID, err)
		}
		next.Revision = row.Revision + 1

		if err := s.updateLifecycle(ctx, tx, topicID, next); err != nil {
			return LifecycleSnapshot{}, err
		}
		if _, err := tx.ExecContext(
			ctx, "UPDATE topic_lifecycles SET idle_daemon = ?, idle_seq = ?, idle_payload = ? WHERE topic_id = ?",
			daemon, seq, payload, topicID,
		); err != nil {
			return LifecycleSnapshot{}, fmt.Errorf("order idle stop for topic %s: %w", topicID, err)
		}

		snap := row.LifecycleSnapshot
		snap.Record = next
		return snap, nil
	})
}

// ApplyLifecycleReconcile applies a reconnect inventory snapshot to the
// topic's record. Ordered per daemon like idle stops, on the snapshot's own
// sequence.
func (s *Store) ApplyLifecycleReconcile(
	ctx context.Context, topicID string, report lifecycle.Reconcile,
) (LifecycleSnapshot, error) {
	if report.Seq == 0 {
		return LifecycleSnapshot{}, fmt.Errorf(
			"%w: snapshot sequences start at 1", lifecycle.ErrInvalidReport,
		)
	}
	payload, err := json.Marshal(report)
	if err != nil {
		return LifecycleSnapshot{}, fmt.Errorf("encode snapshot for topic %s: %w", topicID, err)
	}

	return writeValue(ctx, s, "ApplyLifecycleReconcile", func(tx *sql.Tx) (LifecycleSnapshot, error) {
		row, err := s.lifecycleRow(ctx, tx, topicID)
		if err != nil {
			return LifecycleSnapshot{}, err
		}

		if report.Daemon == row.reconcileDaemon && report.Seq <= row.reconcileSeq {
			if report.Seq == row.reconcileSeq && string(payload) == row.reconcilePayload {
				return row.LifecycleSnapshot, nil
			}
			if report.Seq == row.reconcileSeq {
				return LifecycleSnapshot{}, fmt.Errorf(
					"%w: snapshot sequence %d reused with a different payload", ErrReportConflict, report.Seq,
				)
			}
			return LifecycleSnapshot{}, fmt.Errorf(
				"%w: snapshot sequence %d is not after %d", lifecycle.ErrStaleReport, report.Seq, row.reconcileSeq,
			)
		}

		// Caller validation: the cleanup proof is checked against the manifest
		// only while the report can complete the operation. Completion clears
		// the manifest, and a restarted node keeps reporting the completed
		// operation's proof as its last-applied evidence; checking that copy
		// again would drop the whole report, environment evidence included.
		if report.Outcome == lifecycle.StatusSucceeded && row.Op != nil && (row.Op.Kind == lifecycle.KindRecreate || row.Op.Kind == lifecycle.KindSuspend || row.Op.Kind == lifecycle.KindDeleteDockerData) &&
			(row.Op.Status == lifecycle.StatusAccepted || row.Op.Status == lifecycle.StatusRunning) &&
			report.OperationID == row.Op.ID && report.Generation == row.Op.Generation {
			if err := validateRecreateCleanup(
				row.RecreateCleanup, report.Cleanup, topicID, row.Op.ID, row.Op.Generation,
			); err != nil {
				return LifecycleSnapshot{}, err
			}
		}
		next, changed, err := lifecycle.ApplyReconcile(row.Record, report)
		if err != nil {
			return LifecycleSnapshot{}, fmt.Errorf("topic %s: %w", topicID, err)
		}
		if report.SandboxStorage != nil {
			// Node observations on reconnect still require exact current custody.
			if row.Op == nil || report.OperationID != row.Op.ID || report.Generation != row.Generation {
				return LifecycleSnapshot{}, lifecycle.ErrStaleReport
			}
			// A restarted node reports the observation its last operation
			// recorded, which periodic samples have usually superseded. Only the
			// observation is history then; the report's evidence still applies.
			switch err := persistStorageObservation(ctx, tx, topicID, report.Generation, report.SandboxStorage); {
			case err == nil:
				changed = true
			case errors.Is(err, lifecycle.ErrStaleReport):
			default:
				return LifecycleSnapshot{}, err
			}
		}
		if row.Op != nil && next.Op != nil && row.Op.Status != next.Op.Status && next.Op.Status == lifecycle.StatusSucceeded && next.Op.Kind == lifecycle.KindDeleteDockerData {
			if err := completeDockerPurge(ctx, tx, topicID, report.Cleanup.CompletedAt); err != nil {
				return LifecycleSnapshot{}, err
			}
		}
		if row.Op != nil && next.Op != nil && row.Op.Status != next.Op.Status && next.Op.Status == lifecycle.StatusSucceeded && lifecycle.StopsSandbox(next.Op.Kind) {
			if err := s.setOperationCleanup(ctx, tx, topicID, protocol.TopicResources{}); err != nil {
				return LifecycleSnapshot{}, err
			}
			row.RecreateCleanup = protocol.TopicResources{}
		}
		if report.RelayProxy != nil && (next.RelayProxy == nil || *next.RelayProxy != *report.RelayProxy) {
			observed := *report.RelayProxy
			observed.ObservedAt = s.stamp()
			next.RelayProxy = &observed
			changed = true
		}
		// A recovered successful boot can also prove there is no declared proxy.
		if report.RelayProxy == nil && next.Op != nil && row.Op != nil && next.Op.Status != row.Op.Status && next.Op.Status == lifecycle.StatusSucceeded && (next.Op.Kind == lifecycle.KindPrepare || next.Op.Kind == lifecycle.KindRestart || next.Op.Kind == lifecycle.KindRecreate) {
			next.RelayProxy = nil
		}
		if changed {
			next.Revision = row.Revision + 1
			if err := s.updateLifecycle(ctx, tx, topicID, next); err != nil {
				return LifecycleSnapshot{}, err
			}
			if next.Op != nil && row.Op != nil && next.Op.Status != row.Op.Status {
				if next.Op.Status == lifecycle.StatusSucceeded &&
					(next.Op.Kind == lifecycle.KindPrepare || next.Op.Kind == lifecycle.KindRestart || next.Op.Kind == lifecycle.KindRecreate || next.Op.Kind == lifecycle.KindRearmRelay) {
					if err := armLifecycleRelay(ctx, tx, topicID, next.Op.ID, report.RelayLeafExpiresAt, &row.LifecycleSnapshot); err != nil {
						return LifecycleSnapshot{}, err
					}
				}
				if err := s.updateOperation(ctx, tx, topicID, next.Op, row.lastPayload, true); err != nil {
					return LifecycleSnapshot{}, err
				}
				if next.Op.Status == lifecycle.StatusSucceeded && next.Op.Kind == lifecycle.KindRecreate {
					if err := s.setResourceGeneration(ctx, tx, topicID, next.Op.Generation); err != nil {
						return LifecycleSnapshot{}, err
					}
					row.ResourceGeneration = next.Op.Generation
					if err := s.setOperationCleanup(ctx, tx, topicID, protocol.TopicResources{}); err != nil {
						return LifecycleSnapshot{}, err
					}
					row.RecreateCleanup = protocol.TopicResources{}
				}
				if err := promoteAppliedSandboxConfig(ctx, tx, topicID, next.Op, &row.LifecycleSnapshot, true); err != nil {
					return LifecycleSnapshot{}, err
				}
			}
		}
		if _, err := tx.ExecContext(
			ctx,
			"UPDATE topic_lifecycles SET reconcile_daemon = ?, reconcile_seq = ?, reconcile_payload = ? WHERE topic_id = ?",
			report.Daemon, report.Seq, string(payload), topicID,
		); err != nil {
			return LifecycleSnapshot{}, fmt.Errorf("order reconciliation for topic %s: %w", topicID, err)
		}

		snap := row.LifecycleSnapshot
		snap.Record = next
		return snap, nil
	})
}

// armLifecycleRelay applies the first-delivery boot authority in the same
// transaction as either form of terminal success evidence.
func armLifecycleRelay(ctx context.Context, tx *sql.Tx, topicID, opID, leafExpiry string, snap *LifecycleSnapshot) error {
	var pinned string
	if err := tx.QueryRowContext(ctx, "SELECT relay_command_json FROM topic_operations WHERE topic_id = ? AND id = ?", topicID, opID).Scan(&pinned); err != nil {
		return fmt.Errorf("read topic %s lifecycle command: %w", topicID, err)
	}
	if pinned == "" {
		return nil
	}
	var command protocol.LifecycleCommand
	if err := json.Unmarshal([]byte(pinned), &command); err != nil {
		return fmt.Errorf("decode topic %s lifecycle command: %w", topicID, err)
	}
	needsLeaf := command.Relay != nil && command.Relay.Scheme == "https" && len(command.RelayLeases) > 0
	// Only terminal evidence of the leaf actually installed by the node may
	// schedule renewal; a freshly signed but ignored redelivery is not evidence.
	if needsLeaf {
		if _, err := time.Parse(time.RFC3339Nano, leafExpiry); err != nil {
			return fmt.Errorf("%w: guest relay leaf expiry is missing or invalid", lifecycle.ErrInvalidReport)
		}
	} else if leafExpiry != "" {
		return fmt.Errorf("%w: guest relay expiry without an HTTPS declared relay", lifecycle.ErrInvalidReport)
	}
	armed := RelayArmed{Generation: command.Generation, Relay: command.Relay, LeafExpiresAt: leafExpiry}
	if command.Relay != nil {
		armed.Leases = snap.RelayDeclarations
	}
	if command.Kind == protocol.OperationRearmRelay {
		// Re-arm rotates a leaf, never the boot's authority or declarations.
		armed = snap.ArmedRelay
		armed.LeafExpiresAt = leafExpiry
	}
	encoded, err := json.Marshal(armed)
	if err != nil {
		return fmt.Errorf("encode topic %s armed relay: %w", topicID, err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE topic_lifecycles SET relay_armed_json = ? WHERE topic_id = ?", string(encoded), topicID); err != nil {
		return fmt.Errorf("record topic %s armed relay: %w", topicID, err)
	}
	snap.ArmedRelay = armed
	return nil
}

// PendingOperation is an accepted operation its node has not answered, with
// what delivery needs.
type PendingOperation struct {
	TopicID     string
	NodeID      string
	OperationID string
	Kind        lifecycle.Kind
	Generation  uint64
}

// PendingLifecycleDeliveries is every operation the dispatch worker still
// owes a node: scanned after commit, at hub startup and on node reconnect,
// and delivered at least once until acceptance or terminal evidence — node
// idempotency makes repeats safe.
func (s *Store) PendingLifecycleDeliveries(ctx context.Context) ([]PendingOperation, error) {
	rows, err := s.readers.QueryContext(
		ctx,
		`SELECT o.topic_id, t.node_id, o.id, o.kind, o.generation
		 FROM topic_operations o JOIN topics t ON t.id = o.topic_id
		 WHERE o.node_accepted = 0 AND o.status IN (?, ?)
		 ORDER BY o.created_at, o.rowid`,
		lifecycle.StatusAccepted, lifecycle.StatusRunning,
	)
	if err != nil {
		return nil, fmt.Errorf("read the delivery queue: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var pending []PendingOperation
	for rows.Next() {
		var p PendingOperation
		if err := rows.Scan(&p.TopicID, &p.NodeID, &p.OperationID, &p.Kind, &p.Generation); err != nil {
			return nil, fmt.Errorf("read the delivery queue: %w", err)
		}
		pending = append(pending, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the delivery queue: %w", err)
	}
	return pending, nil
}

// MarkLifecycleAccepted records the node's 202 for an operation, which is
// what takes it off the delivery queue. A stale acknowledgement — some other
// operation's — changes nothing.
func (s *Store) MarkLifecycleAccepted(ctx context.Context, topicID, opID string) error {
	if _, err := s.exec(
		ctx, "MarkLifecycleAccepted", "UPDATE topic_operations SET node_accepted = 1 WHERE topic_id = ? AND id = ?",
		topicID, opID,
	); err != nil {
		return fmt.Errorf("record node acceptance of %s: %w", opID, err)
	}
	return nil
}

// durablyChanged is whether an applied report changed durable phase, status,
// state, failure or resolved digest — the facts the revision counts. A report
// that advanced only its sequence is applied without a new revision.
func durablyChanged(before, after lifecycle.Record) bool {
	if before.State != after.State || before.Digest != after.Digest ||
		before.BaseVersion != after.BaseVersion {
		return true
	}
	beforeFailure, _ := marshalFailure(before.Failure)
	afterFailure, _ := marshalFailure(after.Failure)
	if beforeFailure != afterFailure {
		return true
	}
	if (before.Op == nil) != (after.Op == nil) {
		return true
	}
	if before.Op == nil {
		return false
	}
	// Warnings are a durable operator-facing fact: a client that only re-reads
	// on a new revision would otherwise never see one appear or clear.
	if !slices.Equal(before.Op.Warnings, after.Op.Warnings) {
		return true
	}
	return before.Op.Status != after.Op.Status || before.Op.Phase != after.Op.Phase
}

// querier is the one seam these readers need: a transaction mid-decision, or
// the pool for a plain read.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Store) lifecycleRow(ctx context.Context, q querier, topicID string) (lifecycleRow, error) {
	var (
		row                                lifecycleRow
		harnesses                          string
		declarations, armedJSON, proxyJSON string
		failure                            string
		op                                 struct {
			id, kind, origin, status, phase, daemon, payload, failure, cleanup, warnings sql.NullString
			generation, reportSeq                                                        sql.NullInt64
		}
	)
	err := q.QueryRowContext(
		ctx,
		`SELECT l.state, l.generation, l.resource_generation, l.revision, l.image, l.dockerfile, l.harnesses, l.digest,
		        l.base_version, l.failure, l.relay_declarations_json, l.relay_armed_json, l.relay_proxy_json, l.reconcile_daemon, l.reconcile_seq, l.reconcile_payload,
		        l.idle_daemon, l.idle_seq, l.idle_payload, t.image_tag,
		        o.id, o.kind, o.origin, o.status, o.generation, o.phase, o.report_seq, o.daemon,
		        o.last_payload, o.failure, o.cleanup, o.warnings
		 FROM topic_lifecycles l
		 JOIN topics t ON t.id = l.topic_id
		 LEFT JOIN topic_operations o ON o.topic_id = l.topic_id
		 WHERE l.topic_id = ?`,
		topicID,
	).Scan(
		&row.State, &row.Generation, &row.ResourceGeneration, &row.Revision, &row.Profile.Image, &row.Profile.Dockerfile,
		&harnesses, &row.Digest, &row.BaseVersion, &failure, &declarations, &armedJSON, &proxyJSON, &row.reconcileDaemon, &row.reconcileSeq,
		&row.reconcilePayload, &row.idleDaemon, &row.idleSeq, &row.idlePayload,
		&row.ImageTag,
		&op.id, &op.kind, &op.origin, &op.status, &op.generation, &op.phase, &op.reportSeq,
		&op.daemon, &op.payload, &op.failure, &op.cleanup, &op.warnings,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return lifecycleRow{}, fmt.Errorf("%w: topic %s", ErrNoLifecycle, topicID)
	}
	if err != nil {
		return lifecycleRow{}, fmt.Errorf("read topic %s lifecycle: %w", topicID, err)
	}

	row.TopicID = topicID
	if err := json.Unmarshal([]byte(proxyJSON), &row.RelayProxy); err != nil {
		return lifecycleRow{}, fmt.Errorf("read topic %s relay proxy: %w", topicID, err)
	}
	if err := json.Unmarshal([]byte(declarations), &row.RelayDeclarations); err != nil {
		return lifecycleRow{}, fmt.Errorf("read topic %s relay declarations: %w", topicID, err)
	}
	if err := json.Unmarshal([]byte(armedJSON), &row.ArmedRelay); err != nil {
		return lifecycleRow{}, fmt.Errorf("read topic %s armed relay: %w", topicID, err)
	}
	if row.Profile.Harnesses, err = unmarshalHarnesses(harnesses); err != nil {
		return lifecycleRow{}, fmt.Errorf("read topic %s lifecycle: %w", topicID, err)
	}
	if row.Failure, err = unmarshalFailure(failure); err != nil {
		return lifecycleRow{}, fmt.Errorf("read topic %s lifecycle: %w", topicID, err)
	}
	if op.id.Valid {
		opFailure, err := unmarshalFailure(op.failure.String)
		if err != nil {
			return lifecycleRow{}, fmt.Errorf("read topic %s operation: %w", topicID, err)
		}
		row.Op = &lifecycle.Operation{
			ID:         op.id.String,
			Kind:       lifecycle.Kind(op.kind.String),
			Origin:     lifecycle.State(op.origin.String),
			Status:     lifecycle.Status(op.status.String),
			Generation: uint64(op.generation.Int64),
			Phase:      op.phase.String,
			ReportSeq:  uint64(op.reportSeq.Int64),
			Daemon:     op.daemon.String,
			Failure:    opFailure,
		}
		if row.Op.Warnings, err = unmarshalWarnings(op.warnings.String); err != nil {
			return lifecycleRow{}, fmt.Errorf("read topic %s operation: %w", topicID, err)
		}
		row.lastPayload = op.payload.String
		if op.cleanup.String != "" {
			if err := json.Unmarshal([]byte(op.cleanup.String), &row.RecreateCleanup); err != nil {
				return lifecycleRow{}, fmt.Errorf("read topic %s recreate cleanup: %w", topicID, err)
			}
		}
	}
	return row, nil
}

func (s *Store) updateLifecycle(
	ctx context.Context, tx *sql.Tx, topicID string, next lifecycle.Record,
) error {
	var previousState lifecycle.State
	var previousRevision uint64
	if err := tx.QueryRowContext(ctx, "SELECT state, revision FROM topic_lifecycles WHERE topic_id=?", topicID).Scan(&previousState, &previousRevision); err != nil {
		return fmt.Errorf("read Fleet lifecycle state: %w", err)
	}
	// Lifecycle changes retire approvals, but never shares.
	// Duplicate or sequence-only reports must not cancel newly granted permits.
	if previousState != next.State || previousRevision != next.Revision {
		if err := clearLifecycleFleetAccess(ctx, tx, topicID, next.Op); err != nil {
			return err
		}
	}
	failure, err := marshalFailure(next.Failure)
	if err != nil {
		return err
	}
	proxy, err := json.Marshal(next.RelayProxy)
	if err != nil {
		return fmt.Errorf("encode relay proxy state: %w", err)
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE topic_lifecycles SET state = ?, generation = ?, revision = ?, digest = ?,
		        base_version = ?, failure = ?, relay_proxy_json = ?
		 WHERE topic_id = ?`,
		next.State, next.Generation, next.Revision, next.Digest, next.BaseVersion,
		failure, string(proxy), topicID,
	); err != nil {
		return fmt.Errorf("write topic %s lifecycle: %w", topicID, err)
	}
	// A failed preparation cannot revive its SSH boot. Failed relay maintenance
	// changes no boot authority while the VM remains ready.
	if next.State == lifecycle.StateStopped || next.State == lifecycle.StateFailed || next.Op != nil && next.Op.Status == lifecycle.StatusFailed && next.Op.Kind != lifecycle.KindRearmRelay {
		if err := retireTopicSSH(ctx, tx, topicID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) setResourceGeneration(ctx context.Context, tx *sql.Tx, topicID string, generation uint64) error {
	if _, err := tx.ExecContext(
		ctx, "UPDATE topic_lifecycles SET resource_generation = ? WHERE topic_id = ?", generation, topicID,
	); err != nil {
		return fmt.Errorf("settle topic %s resource generation: %w", topicID, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE topic_sandbox_storage SET deferred_cleanup_json='{}' WHERE topic_id=?`, topicID); err != nil {
		return fmt.Errorf("settle deferred cleanup: %w", err)
	}
	return nil
}

func (s *Store) setOperationCleanup(
	ctx context.Context, tx *sql.Tx, topicID string, cleanup protocol.TopicResources,
) error {
	encoded := ""
	if !topicResourcesEmpty(cleanup) {
		data, err := json.Marshal(cleanup)
		if err != nil {
			return fmt.Errorf("encode topic %s recreate cleanup: %w", topicID, err)
		}
		encoded = string(data)
	}
	if _, err := tx.ExecContext(
		ctx, "UPDATE topic_operations SET cleanup = ? WHERE topic_id = ?", encoded, topicID,
	); err != nil {
		return fmt.Errorf("record topic %s recreate cleanup: %w", topicID, err)
	}
	return nil
}

func validateRecreateCleanup(
	expected protocol.TopicResources, proof *protocol.CleanupAck, topicID, operationID string, generation uint64,
) error {
	if proof == nil || proof.TopicID != topicID || proof.OperationID != operationID ||
		proof.Generation != generation || proof.CompletedAt.IsZero() {
		return fmt.Errorf("%w: recreate success has no matching cleanup proof", lifecycle.ErrInvalidReport)
	}
	results := []struct {
		name     string
		expected []string
		result   protocol.CleanupResult
	}{
		{"terminals", expected.Terminals, proof.Terminals},
		{"VMs", expected.VMs, proof.VMs},
		{"snapshots", expected.Snapshots, proof.Snapshots},
		{"prepared state", expected.Prepared, proof.Prepared},
		{"operation output", expected.Output, proof.Output},
		{"signing material", expected.Signing, proof.Signing},
		{"sentinels", expected.Sentinels, proof.Sentinels},
		{"minted credentials", expected.Minted, proof.Minted},
		{"Docker working disks", expected.DockerWorking, proof.DockerWorking},
		{"Docker volume disks", expected.DockerVolumes, proof.DockerVolumes},
	}
	for _, category := range results {
		if len(category.result.Leftovers) != 0 ||
			(category.result.Outcome != protocol.CleanupRemoved && category.result.Outcome != protocol.CleanupAbsent) {
			return fmt.Errorf("%w: recreate cleanup did not finish %s", lifecycle.ErrInvalidReport, category.name)
		}
		if len(category.expected) == 0 && category.result.Outcome != protocol.CleanupAbsent {
			return fmt.Errorf("%w: recreate cleanup claimed unrequested %s", lifecycle.ErrInvalidReport, category.name)
		}
	}
	return nil
}

// insertOperation replaces the retained operation with a fresh one — what
// accepting an intent does.
func (s *Store) insertOperation(
	ctx context.Context, tx *sql.Tx, topicID string, op *lifecycle.Operation,
) error {
	// Every accepted lifecycle operation except Stop's suspend clears approvals,
	// including maintenance. Shares remain independent of execution custody.
	if err := clearLifecycleFleetAccess(ctx, tx, topicID, op); err != nil {
		return err
	}
	now := s.stamp()
	// A delete and a fresh insert, not an upsert: the new row lists after every
	// row with the same creation time (PendingLifecycleDeliveries orders by
	// rowid after created_at), and every column the insert leaves out returns to
	// its default instead of keeping the replaced operation's report state.
	if _, err := tx.ExecContext(ctx, "DELETE FROM topic_operations WHERE topic_id=?", topicID); err != nil {
		return fmt.Errorf("replace the operation of %s: %w", topicID, err)
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO topic_operations
		   (topic_id, id, kind, origin, status, generation, created_at, updated_at,
		    command_revision, image_tag)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?,
		   (SELECT revision FROM topic_lifecycles WHERE topic_id=?),
		   (SELECT image_tag FROM topics WHERE id=?))`,
		topicID, op.ID, op.Kind, op.Origin, op.Status, op.Generation, now, now, topicID, topicID,
	); err != nil {
		return fmt.Errorf("record operation %s: %w", op.ID, err)
	}
	// Proxy maintenance must not rotate SSH execution custody or storage intent
	// underneath the applications which continue running in this boot.
	if op.Kind == lifecycle.KindRearmRelay {
		return nil
	}
	if err := pinSandboxStorage(ctx, tx, topicID, op); err != nil {
		return err
	}
	// Shutdown custody revokes SSH execution; it never captures a new boot binding.
	if lifecycle.StopsSandbox(op.Kind) {
		return retireTopicSSH(ctx, tx, topicID)
	}
	return captureTopicSSH(ctx, tx, topicID, op)
}

// updateOperation advances the retained operation in place — what applying a
// report does.
func (s *Store) updateOperation(
	ctx context.Context, tx *sql.Tx, topicID string, op *lifecycle.Operation,
	payload string, nodeAccepted bool,
) error {
	failure, err := marshalFailure(op.Failure)
	if err != nil {
		return err
	}
	warnings, err := marshalWarnings(op.Warnings)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE topic_operations
		 SET status = ?, phase = ?, report_seq = ?, daemon = ?, last_payload = ?, failure = ?,
		     warnings = ?, node_accepted = ?, updated_at = ?
		 WHERE topic_id = ? AND id = ?`,
		op.Status, op.Phase, op.ReportSeq, op.Daemon, payload, failure,
		warnings, nodeAccepted, s.stamp(), topicID, op.ID,
	); err != nil {
		return fmt.Errorf("advance operation %s: %w", op.ID, err)
	}
	return nil
}

func marshalFailure(f *lifecycle.Failure) (string, error) {
	if f == nil {
		return "", nil
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return "", fmt.Errorf("encode failure: %w", err)
	}
	return string(raw), nil
}

// marshalWarnings stores the set as JSON, and no warnings as the empty string
// the column defaults to — so a row written before this column existed and a
// row whose operation warned about nothing read back the same way.
func marshalWarnings(w []string) (string, error) {
	if len(w) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(w)
	if err != nil {
		return "", fmt.Errorf("encode warnings: %w", err)
	}
	return string(raw), nil
}

func unmarshalWarnings(stored string) ([]string, error) {
	if stored == "" {
		return nil, nil
	}
	var w []string
	if err := json.Unmarshal([]byte(stored), &w); err != nil {
		return nil, fmt.Errorf("decode warnings: %w", err)
	}
	return w, nil
}

func unmarshalFailure(stored string) (*lifecycle.Failure, error) {
	if stored == "" {
		return nil, nil
	}
	var f lifecycle.Failure
	if err := json.Unmarshal([]byte(stored), &f); err != nil {
		return nil, fmt.Errorf("decode failure: %w", err)
	}
	return &f, nil
}

// LifecycleRecords is every project-backed topic's durable lifecycle, for the
// overview — one query for the whole page rather than one lifecycle read per
// row. A topic with no record is
// absent, which is what migration absence means: no state, not a state.
//
// The record alone, not the whole snapshot: the overview draws a fleet row from
// state and the retained operation, and everything richer belongs to the detail
// route the dashboard opens for one topic at a time. The columns this does not
// read are left at their zero values and are not answers — `Digest` on the
// record, `ReportSeq` and `Daemon` on the operation. Read one topic with
// Lifecycle when any of those is the question.
func (s *Store) LifecycleRecords(ctx context.Context) (map[string]lifecycle.Record, error) {
	rows, err := s.readers.QueryContext(
		ctx,
		`SELECT l.topic_id, l.state, l.generation, l.revision, l.failure,
		        o.id, o.kind, o.origin, o.status, o.generation, o.phase, o.failure
		 FROM topic_lifecycles l
		 JOIN topics t ON t.id = l.topic_id
		 LEFT JOIN topic_operations o ON o.topic_id = l.topic_id`,
	)
	if err != nil {
		return nil, fmt.Errorf("read the topics' lifecycles: %w", err)
	}
	defer func() { _ = rows.Close() }()

	records := map[string]lifecycle.Record{}
	for rows.Next() {
		var (
			topicID string
			record  lifecycle.Record
			failure string
			op      struct {
				id, kind, origin, status, phase, failure sql.NullString
				generation                               sql.NullInt64
			}
		)
		if err := rows.Scan(
			&topicID, &record.State, &record.Generation, &record.Revision, &failure,
			&op.id, &op.kind, &op.origin, &op.status, &op.generation,
			&op.phase, &op.failure,
		); err != nil {
			return nil, fmt.Errorf("read the topics' lifecycles: %w", err)
		}
		if record.Failure, err = unmarshalFailure(failure); err != nil {
			return nil, fmt.Errorf("topic %s: %w", topicID, err)
		}
		if op.id.Valid {
			opFailure, err := unmarshalFailure(op.failure.String)
			if err != nil {
				return nil, fmt.Errorf("topic %s operation: %w", topicID, err)
			}
			record.Op = &lifecycle.Operation{
				ID:         op.id.String,
				Kind:       lifecycle.Kind(op.kind.String),
				Origin:     lifecycle.State(op.origin.String),
				Status:     lifecycle.Status(op.status.String),
				Generation: uint64(op.generation.Int64),
				Phase:      op.phase.String,
				Failure:    opFailure,
			}
		}
		records[topicID] = record
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the topics' lifecycles: %w", err)
	}

	return records, nil
}

func marshalHarnesses(harnesses []string) (string, error) {
	if len(harnesses) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(harnesses)
	if err != nil {
		return "", fmt.Errorf("encode harnesses: %w", err)
	}
	return string(raw), nil
}

func unmarshalHarnesses(stored string) ([]string, error) {
	if stored == "" {
		return nil, nil
	}
	var harnesses []string
	if err := json.Unmarshal([]byte(stored), &harnesses); err != nil {
		return nil, fmt.Errorf("decode harnesses: %w", err)
	}
	return harnesses, nil
}

// ErrEnvironmentNotReady is a topic whose project environment cannot be used
// now: not prepared, failed, busy with an operation, or put away.
var ErrEnvironmentNotReady = errors.New("the topic's project environment is not ready")

// CheckEnvironmentReady returns ErrEnvironmentNotReady unless the topic's
// environment is ready at a known generation with no operation in flight.
func (s *Store) CheckEnvironmentReady(ctx context.Context, topicID string) error {
	var repo string
	var state sql.NullString
	var generation sql.NullInt64
	var blocked bool
	if err := s.readers.QueryRowContext(ctx, `
		SELECT `+topicProject+`, topic_lifecycles.state, topic_lifecycles.generation,
		 EXISTS(SELECT 1 FROM topic_operations o WHERE o.topic_id=topics.id AND o.status IN ('accepted','running'))
		 OR EXISTS(SELECT 1 FROM topic_views v WHERE v.topic_id=topics.id AND (v.stopped=1 OR v.archived=1))
		FROM topics
		LEFT JOIN topic_lifecycles ON topic_lifecycles.topic_id = topics.id
		WHERE topics.id = ?`, topicID).Scan(&repo, &state, &generation, &blocked); err != nil {
		return fmt.Errorf("read topic %s environment: %w", topicID, err)
	}
	// Caller validation: in-flight custody is not ready, even when the last observed VM is.
	if blocked || !state.Valid || state.String != "ready" || !generation.Valid {
		return ErrEnvironmentNotReady
	}
	return nil
}
