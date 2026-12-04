package store

import (
	"context"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
)

// HoldCheckoutRead records a potential node lease before sending its GET. Lost
// responses still leave a release obligation. This survives operation replacement;
// topic deletion transfers cleanup to the durable topic-forget backlog instead.
func (s *Store) HoldCheckoutRead(ctx context.Context, topic, operation, node string) error {
	if _, err := s.exec(ctx, "HoldCheckoutRead", `INSERT INTO checkout_reads(topic_id, operation_id, node_id)
 VALUES (?, ?, ?) ON CONFLICT(operation_id) DO NOTHING`, topic, operation, node); err != nil {
		return fmt.Errorf("record checkout read %s: %w", operation, err)
	}
	return nil
}

// ReleaseCheckoutRead settles the obligation only after the node acknowledges DELETE.
func (s *Store) ReleaseCheckoutRead(ctx context.Context, operation string) error {
	if _, err := s.exec(ctx, "ReleaseCheckoutRead", "DELETE FROM checkout_reads WHERE operation_id = ?", operation); err != nil {
		return fmt.Errorf("settle checkout read %s: %w", operation, err)
	}
	return nil
}

type CheckoutReadRelease struct {
	OperationID string
	NodeID      string
}

// PendingCheckoutReadReleases excludes the current active operation, even when
// disconnected. Terminal and replaced operations can no longer need a new read;
// the node defers unlocking any in-flight HTTP read or preparation until it ends.
func (s *Store) PendingCheckoutReadReleases(ctx context.Context) ([]CheckoutReadRelease, error) {
	rows, err := s.readers.QueryContext(ctx, `SELECT r.operation_id, r.node_id FROM checkout_reads r
 LEFT JOIN topic_operations o ON o.topic_id = r.topic_id AND o.id = r.operation_id
 WHERE o.id IS NULL OR o.status NOT IN (?, ?) ORDER BY r.rowid`, lifecycle.StatusAccepted, lifecycle.StatusRunning)
	if err != nil {
		return nil, fmt.Errorf("read checkout release queue: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var pending []CheckoutReadRelease
	for rows.Next() {
		var release CheckoutReadRelease
		if err := rows.Scan(&release.OperationID, &release.NodeID); err != nil {
			return nil, fmt.Errorf("read checkout release: %w", err)
		}
		pending = append(pending, release)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read checkout release queue: %w", err)
	}
	return pending, nil
}
