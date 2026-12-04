package store

import (
	"errors"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestBrowserRequestsKeepFirstAttributionAndHandledReplay(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	node := enrol(t, s, "browser").Node.ID
	createUserTopic(t, s, node, "topic")
	createUserTopic(t, s, node, "other-topic")
	r := protocol.BrowserRequest{ID: "0123456789abcdef0123456789abcdef", URL: "https://example.com/login"}
	ctx := t.Context()
	if err := s.RecordBrowserRequest(ctx, "other", "instance", "topic", r); !errors.Is(err, ErrBrowserRequestTopic) {
		t.Fatalf("foreign first acceptance: %v", err)
	}
	if err := s.RecordBrowserRequest(ctx, node, "instance", "absent", r); !errors.Is(err, ErrBrowserRequestTopic) {
		t.Fatalf("unknown topic: %v", err)
	}
	if err := s.RecordBrowserRequest(ctx, node, "instance", "topic", r); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordBrowserRequest(ctx, "other", "instance", "topic", r); !errors.Is(err, ErrBrowserRequestTopic) {
		t.Fatalf("wrong node: %v", err)
	}
	if err := s.RecordBrowserRequest(ctx, node, "instance", "other-topic", r); !errors.Is(err, ErrBrowserRequestTopic) {
		t.Fatalf("reattributed replay: %v", err)
	}
	changed := r
	changed.URL += "/changed"
	if err := s.RecordBrowserRequest(ctx, node, "instance", "topic", changed); !errors.Is(err, ErrBrowserRequestConflict) {
		t.Fatalf("changed URL: %v", err)
	}
	if err := s.RecordBrowserRequest(ctx, node, "restarted", "topic", r); err != nil {
		t.Fatalf("replay from a restarted node: %v", err)
	}
	pending, err := s.BrowserRequests(ctx)
	if err != nil || len(pending) != 1 || pending[0].TopicID != "topic" || pending[0].URL != r.URL || pending[0].CreatedAt == "" {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	for range 2 {
		if err := s.HandleBrowserRequest(ctx, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecordBrowserRequest(ctx, node, "instance", "topic", r); err != nil {
		t.Fatal(err)
	}
	pending, err = s.BrowserRequests(ctx)
	if err != nil || pending == nil || len(pending) != 0 {
		t.Fatalf("handled pending = %+v, %v", pending, err)
	}
	if _, err := s.ForgetTopic(ctx, "topic", node); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordBrowserRequest(ctx, node, "instance", "topic", r); !errors.Is(err, ErrBrowserRequestTopic) {
		t.Fatalf("deleted topic replay: %v", err)
	}
}

func TestBrowserArchiveRacesCannotLeavePendingPayloads(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	node := enrol(t, s, "browser archive").Node.ID
	createUserTopic(t, s, node, "topic")
	r := protocol.BrowserRequest{ID: "0123456789abcdef0123456789abcdef", URL: "https://example.com"}
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, 3)
	for range 2 {
		wg.Go(func() { <-start; errs <- s.RecordBrowserRequest(t.Context(), node, "instance", "topic", r) })
	}
	wg.Go(func() {
		<-start
		archived := true
		_, err := s.SetTopicView(t.Context(), node, "topic", TopicViewPatch{Archived: &archived})
		errs <- err
	})
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	pending, err := s.BrowserRequests(t.Context())
	if err != nil || len(pending) != 0 {
		t.Fatalf("archived pending = %+v, %v", pending, err)
	}
	var payloads, tombstones int
	if err := s.writer.QueryRowContext(t.Context(), "SELECT count(url),count(*) FROM browser_requests").Scan(&payloads, &tombstones); err != nil {
		t.Fatal(err)
	}
	if payloads != 0 || tombstones != 1 {
		t.Fatalf("payloads=%d tombstones=%d", payloads, tombstones)
	}
	archived := false
	if _, err := s.SetTopicView(t.Context(), node, "topic", TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordBrowserRequest(t.Context(), node, "instance", "topic", r); err != nil {
		t.Fatal(err)
	}
	pending, err = s.BrowserRequests(t.Context())
	if err != nil || len(pending) != 0 {
		t.Fatalf("unarchive replay = %+v, %v", pending, err)
	}
}
