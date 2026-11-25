package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

var ErrFleetSelection = errors.New("fleet selection must contain unique nonempty machine IDs")

func marshalFleetSelection(ids []string) (string, error) {
	ordered := append([]string{}, ids...)
	slices.Sort(ordered)
	for i, id := range ordered {
		// Caller validation: duplicate/empty IDs are not multiple grants or defaults.
		if id == "" || i > 0 && ordered[i-1] == id {
			return "", ErrFleetSelection
		}
	}
	encoded, err := json.Marshal(ordered)
	if err != nil {
		return "", fmt.Errorf("encode Fleet selection: %w", err)
	}
	return string(encoded), nil
}

// initializeTopicFleet runs in the topic creation transaction. There is never a
// created topic with only some of the requested machine shares.
func initializeTopicFleet(ctx context.Context, tx *sql.Tx, topic Topic) error {
	for _, machineID := range topic.Fleet {
		var exists, eligible bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM fleet_machines WHERE id=?),
EXISTS(SELECT 1 FROM fleet_machine_nodes WHERE machine_id=? AND node_id=?)`, machineID, machineID, topic.NodeID).Scan(&exists, &eligible); err != nil {
			return fmt.Errorf("read initial Fleet eligibility: %w", err)
		}
		// Caller validation: recheck inventory and node eligibility inside the commit.
		if !exists {
			return ErrFleetNotFound
		}
		if !eligible {
			return ErrFleetTopicAccess
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO topic_fleet_shares (topic_id,machine_id,policy) VALUES (?,?,'approval')", topic.ID, machineID); err != nil {
			return fmt.Errorf("write initial Fleet share: %w", err)
		}
	}
	if len(topic.Fleet) > 0 {
		var revision uint64
		if err := tx.QueryRowContext(ctx, "SELECT revision FROM fleet_settings WHERE id=1").Scan(&revision); err != nil {
			return fmt.Errorf("read initial Fleet revision: %w", err)
		}
		if err := advanceFleetRevision(ctx, tx, revision); err != nil {
			return err
		}
	}
	return nil
}
