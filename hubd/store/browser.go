package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

var ErrBrowserRequestConflict = errors.New("browser request ID reused with another payload")

var ErrBrowserRequestTopic = errors.New("no such topic on this node")

// BrowserRequest is a pending URL with immutable first-acceptance attribution
// to the topic whose guest asked for it.
type BrowserRequest struct {
	ID        string `json:"id"`
	TopicID   string `json:"topicId"`
	URL       string `json:"url"`
	CreatedAt string `json:"createdAt"`
}

// RecordBrowserRequest commits an independent event attributed to a topic of
// the reporting node. Topic deletion removes it. Archive suppresses new events
// and clears payloads in the same transaction as its view change.
func (s *Store) RecordBrowserRequest(ctx context.Context, nodeID, instanceID, topicID string, request protocol.BrowserRequest) error {
	return s.write(ctx, "RecordBrowserRequest", func(tx *sql.Tx) error {
		digest := sha256.Sum256([]byte(request.URL))
		hash := hex.EncodeToString(digest[:])
		var previousTopic, previousNode, previousHash string
		err := tx.QueryRowContext(ctx, "SELECT topic_id, node_id, url_digest FROM browser_requests WHERE id=?", request.ID).Scan(&previousTopic, &previousNode, &previousHash)
		if err == nil {
			// A replay cannot change the caller, payload, or original attribution.
			if previousNode != nodeID || previousTopic != topicID {
				return ErrBrowserRequestTopic
			}
			if previousHash != hash {
				return ErrBrowserRequestConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read browser replay: %w", err)
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO browser_requests(id,topic_id,node_id,instance_id,url,url_digest,created_at,handled)
 SELECT ?,t.id,?,?,?,?,?,COALESCE(v.archived,0)
 FROM topics t LEFT JOIN topic_views v ON v.topic_id=t.id AND v.node_id=t.node_id
 WHERE t.id=? AND t.node_id=?`, request.ID, nodeID, instanceID, request.URL, hash, s.stamp(), topicID, nodeID)
		if err != nil {
			return fmt.Errorf("record browser request: %w", err)
		}
		if inserted, err := result.RowsAffected(); err != nil {
			return fmt.Errorf("record browser request: %w", err)
		} else if inserted == 0 { // A node can attribute requests only to its own existing topics.
			return ErrBrowserRequestTopic
		}
		// Archive fences URL payloads even for events first delivered after archive.
		if _, err := tx.ExecContext(ctx, "UPDATE browser_requests SET url=NULL WHERE id=? AND handled=1", request.ID); err != nil {
			return fmt.Errorf("clear archived browser payload: %w", err)
		}
		return nil
	})
}

func (s *Store) BrowserRequests(ctx context.Context) ([]BrowserRequest, error) {
	rows, err := s.readers.QueryContext(ctx, "SELECT id,topic_id,url,created_at FROM browser_requests WHERE handled=0 ORDER BY created_at,id")
	if err != nil {
		return nil, fmt.Errorf("list browser requests: %w", err)
	}
	defer func() { _ = rows.Close() }()
	requests := []BrowserRequest{}
	for rows.Next() {
		var request BrowserRequest
		if err := rows.Scan(&request.ID, &request.TopicID, &request.URL, &request.CreatedAt); err != nil {
			return nil, fmt.Errorf("read browser request: %w", err)
		}
		requests = append(requests, request)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read browser requests: %w", err)
	}
	return requests, nil
}

func (s *Store) HandleBrowserRequest(ctx context.Context, id string) error {
	_, err := s.exec(ctx, "HandleBrowserRequest", "UPDATE browser_requests SET handled=1,url=NULL WHERE id=?", id)
	if err != nil {
		return fmt.Errorf("handle browser request: %w", err)
	}
	return nil
}
