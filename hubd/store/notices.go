package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// What a node wants the operator told about, durably. A notice is a condition
// that failed no operation of its own — an unavailable SSH agent, a login
// the node cannot broker — reported by the node and kept
// here so it is still there when the operator looks. Nothing here expires on
// a timer: a notice goes when the operator dismisses it, when the node says
// the condition cleared, or when the hub knows it cannot hold any more — the
// topic restarted, the node reconnected, the topic went.

// Notice is one stored notice, with the scope the node pinned it to: a topic,
// or — empty — the node itself.
type Notice struct {
	ID      string
	NodeID  string
	TopicID string
	Source  string
	Key     string
	Title   string
	Detail  string
	// Count is how many times the node reported the condition since the
	// notice was first open, including the report that reopened a dismissed
	// one.
	Count     int
	FirstAt   time.Time
	LastAt    time.Time
	Dismissed bool
}

// RecordNotice takes one report. A cleared report closes the notice with the
// same scope and key, whether open or dismissed; any other replaces it, so the
// same condition recurring is one row whose count grows — and one that the
// operator had dismissed is open again, because they dismissed the last
// occurrence, not the condition.
func (s *Store) RecordNotice(ctx context.Context, nodeID string, notice protocol.Notice) error {
	return s.write(ctx, "RecordNotice", func(tx *sql.Tx) error { return s.recordNoticeTx(ctx, tx, nodeID, notice) })
}

func (s *Store) recordNoticeTx(ctx context.Context, tx *sql.Tx, nodeID string, notice protocol.Notice) error {
	if notice.Cleared {
		if _, err := tx.ExecContext(
			ctx,
			`DELETE FROM notices
			 WHERE node_id = ? AND topic_id = ? AND key = ?`,
			nodeID, notice.TopicID, notice.Key,
		); err != nil {
			return fmt.Errorf("clear notice %s on node %s: %w", notice.Key, nodeID, err)
		}

		return nil
	}

	at := notice.At
	if at.IsZero() {
		at = s.now()
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO notices
		   (id, node_id, topic_id, source, key, title, detail, count, first_at, last_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
		 ON CONFLICT (node_id, topic_id, key) DO UPDATE SET
		   source = excluded.source,
		   title = excluded.title,
		   detail = excluded.detail,
		   count = count + 1,
		   last_at = MAX(last_at, excluded.last_at),
		   dismissed_at = NULL`,
		NewID("ntc"), nodeID, notice.TopicID, notice.Source, notice.Key,
		notice.Title, notice.Detail, Stamp(at), Stamp(at),
	); err != nil {
		return fmt.Errorf("record notice %s on node %s: %w", notice.Key, nodeID, err)
	}

	return nil
}

// TopicNotices is everything open that an operator looking at one topic should
// see, freshest first: the topic's own and the node-level ones
// of the node it runs on — a login the node cannot broker is the topic's
// problem too.
func (s *Store) TopicNotices(ctx context.Context, nodeID, topicID string) ([]Notice, error) {
	return s.notices(
		ctx,
		`WHERE dismissed_at IS NULL
		   AND ((node_id = ? AND topic_id = '') OR topic_id = ?)`,
		nodeID, topicID,
	)
}

// NodeNotices is what is open about the node itself, freshest first.
func (s *Store) NodeNotices(ctx context.Context, nodeID string) ([]Notice, error) {
	return s.notices(
		ctx,
		`WHERE dismissed_at IS NULL AND node_id = ? AND topic_id = ''`,
		nodeID,
	)
}

func (s *Store) notices(ctx context.Context, where string, args ...any) ([]Notice, error) {
	rows, err := s.readers.QueryContext(
		ctx,
		`SELECT id, node_id, topic_id, source, key, title, detail, count,
		        first_at, last_at, dismissed_at
		 FROM notices `+where+` ORDER BY last_at DESC, id`,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("read notices: %w", err)
	}
	defer func() { _ = rows.Close() }()

	notices := []Notice{}
	for rows.Next() {
		var n Notice
		var first, last string
		var dismissed sql.NullString
		if err := rows.Scan(
			&n.ID, &n.NodeID, &n.TopicID, &n.Source, &n.Key, &n.Title, &n.Detail,
			&n.Count, &first, &last, &dismissed,
		); err != nil {
			return nil, fmt.Errorf("read notices: %w", err)
		}
		n.FirstAt = Time(first)
		n.LastAt = Time(last)
		n.Dismissed = dismissed.Valid
		notices = append(notices, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read notices: %w", err)
	}

	return notices, nil
}

// NoticeCounts is how many open notices each topic and each node carries, for
// the overview's marks — one query for the whole page. A topic's count is its
// own; a node's is its node-level ones only. Absent means
// none.
func (s *Store) NoticeCounts(ctx context.Context) (topics, nodes map[string]int, err error) {
	rows, err := s.readers.QueryContext(
		ctx,
		`SELECT node_id, topic_id, COUNT(*) FROM notices
		 WHERE dismissed_at IS NULL GROUP BY node_id, topic_id`,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("count notices: %w", err)
	}
	defer func() { _ = rows.Close() }()

	topics, nodes = map[string]int{}, map[string]int{}
	for rows.Next() {
		var node, topic string
		var count int
		if err := rows.Scan(&node, &topic, &count); err != nil {
			return nil, nil, fmt.Errorf("count notices: %w", err)
		}
		if topic == "" {
			nodes[node] += count
		} else {
			topics[topic] += count
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("count notices: %w", err)
	}

	return topics, nodes, nil
}

// ErrUnknownNotice is a dismissal of a notice the hub does not hold.
var ErrUnknownNotice = errors.New("no such notice")

// DismissNotice is the operator saying they have seen this one. The row stays,
// so the same condition reported again reopens it rather than starting a
// count from one.
func (s *Store) DismissNotice(ctx context.Context, id string) error {
	result, err := s.exec(ctx, "DismissNotice", "UPDATE notices SET dismissed_at = ? WHERE id = ? AND dismissed_at IS NULL",
		Stamp(s.now()), id,
	)
	if err != nil {
		return fmt.Errorf("dismiss notice %s: %w", id, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("dismiss notice %s: %w", id, err)
	}
	if changed == 0 {
		return ErrUnknownNotice
	}

	return nil
}

// ClearTopicNotices closes everything about a topic: the
// topic is being restarted or rebuilt, and whatever held in the old VM cannot
// be known to hold in the new one — the node reports it again if it does.
func (s *Store) ClearTopicNotices(ctx context.Context, topicID string) error {
	if _, err := s.exec(ctx, "ClearTopicNotices", "DELETE FROM notices WHERE topic_id = ?", topicID); err != nil {
		return fmt.Errorf("clear topic %s notices: %w", topicID, err)
	}

	return nil
}

// ClearNodeNotices closes a node's node-level notices: the daemon reconnected
// after a restart, and a condition of the daemon — what it can read, what it
// can broker — is one it will report again on the first request that meets
// it. Topic notices stay: a VM survives its node's restart.
func (s *Store) ClearNodeNotices(ctx context.Context, nodeID string) error {
	if _, err := s.exec(ctx, "ClearNodeNotices", "DELETE FROM notices WHERE node_id = ? AND topic_id = ''", nodeID); err != nil {
		return fmt.Errorf("clear node %s notices: %w", nodeID, err)
	}

	return nil
}
