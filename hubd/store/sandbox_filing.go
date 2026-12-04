package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// RetrySandboxCustody makes interrupted maintenance deliverable after reconnect.
// Matching terminal inventory can settle it before the delivery worker runs.
func (s *Store) RetrySandboxCustody(ctx context.Context, nodeID string) error {
	if _, err := s.exec(ctx, "RetrySandboxCustody", `UPDATE topic_operations SET node_accepted=0
	 WHERE topic_id IN (SELECT id FROM topics WHERE node_id=?)
	 AND kind IN ('suspend','activate','delete-docker-data','force-stop') AND status IN ('accepted','running')`, nodeID); err != nil {
		return fmt.Errorf("retry sandbox custody: %w", err)
	}
	return nil
}

// fileSandboxLifecycle hands custody to the node in the filing transaction:
// Archive and Stop suspend the sandbox, Unarchive activates it, and Start
// restarts it, because activation does not boot a VM.
func (s *Store) fileSandboxLifecycle(
	ctx context.Context, tx *sql.Tx, nodeID, topicID string, view TopicView, start, wasStopped bool,
) error {
	var exists int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM topics WHERE id=? AND node_id=?`, topicID, nodeID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read filing topic: %w", err)
	}
	row, err := s.lifecycleRow(ctx, tx, topicID)
	if errors.Is(err, ErrNoLifecycle) {
		return nil
	}
	if err != nil {
		return err
	}
	suspending := row.Op != nil && row.Op.Kind == lifecycle.KindSuspend &&
		(row.Op.Status == lifecycle.StatusAccepted || row.Op.Status == lifecycle.StatusRunning)
	var kind lifecycle.Kind
	switch {
	case view.Archived || view.Stopped:
		// Moving between Archive and Stop retains the suspend already intended.
		if row.Op != nil && row.Op.Kind == lifecycle.KindSuspend && row.Op.Status != lifecycle.StatusFailed {
			return nil
		}
		kind = lifecycle.KindSuspend
	case start && suspending:
		// A restart cannot supersede custody; activation fences the suspend
		// still in flight and leaves the topic stopped, for Start to boot.
		kind = lifecycle.KindActivate
	case start && row.State == lifecycle.StateFailed:
		// A failed sandbox is only rebuilt by Destroy & recreate; Start unfiles it.
		return nil
	case start && (wasStopped || row.State == lifecycle.StateStopped):
		kind = lifecycle.KindRestart
	case view.Reactivated:
		kind = lifecycle.KindActivate
	default:
		return nil
	}
	next, err := lifecycle.Intend(row.Record, kind, NewID("opn"))
	if err != nil {
		return fmt.Errorf("file sandbox lifecycle: %w", err)
	}
	next.Revision = row.Revision + 1
	if kind != lifecycle.KindRestart {
		if err := deferSandboxCleanup(ctx, tx, topicID, row.RecreateCleanup); err != nil {
			return err
		}
	}
	if err := s.updateLifecycle(ctx, tx, topicID, next); err != nil {
		return err
	}
	if err := s.insertOperation(ctx, tx, topicID, next.Op); err != nil {
		return err
	}
	if kind == lifecycle.KindSuspend {
		storage, err := topicSandboxStorage(ctx, tx, topicID)
		if err != nil {
			return err
		}
		return s.setOperationCleanup(ctx, tx, topicID, protocol.TopicResources{DockerWorking: []string{storage.WorkingIdentity}})
	}
	return nil
}
