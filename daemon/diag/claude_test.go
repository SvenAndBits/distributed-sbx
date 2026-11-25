package diag

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestClaudeObservationDoesNotAccumulateOrReuseLateSuccess(t *testing.T) {
	var observation ClaudeObservation
	var calls atomic.Int32
	started, release, completed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	read := func() ClaudeAccess {
		calls.Add(1)
		close(started)
		<-release
		close(completed)
		return ClaudeAccess{Outcome: "readable", ReadAccess: true}
	}
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan ClaudeAccess, 1)
	go func() { result <- observation.Observe(ctx, "profile", read) }()
	<-started
	cancel()
	if got := <-result; got.Outcome != "unknown" || got.Context != "daemon" || got.ReadAccess {
		t.Fatalf("unfinished read: %+v", got)
	}
	for range 5 {
		if got := observation.Observe(t.Context(), "profile", read); got.Outcome != "unknown" {
			t.Fatalf("in flight: %+v", got)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("accumulated native reads")
	}
	close(release)
	<-completed
	// Drain the completion under the same lock as Observe. This explicit
	// barrier avoids treating goroutine scheduling as a native deadline.
	observation.mu.Lock()
	late := <-observation.pending
	observation.pending <- late
	observation.mu.Unlock()
	got := observation.Observe(t.Context(), "profile", func() ClaudeAccess { return ClaudeAccess{Outcome: "locked"} })
	if got.Outcome != "locked" || got.ReadAccess {
		t.Fatalf("late success reused: %+v", got)
	}
}

func TestClaudeObservationResponseDeadline(t *testing.T) {
	var observation ClaudeObservation
	release := make(chan struct{})
	defer close(release)
	started := time.Now()
	got := observation.Observe(t.Context(), "profile", func() ClaudeAccess { <-release; return ClaudeAccess{Outcome: "readable"} })
	if got.Outcome != "unknown" || time.Since(started) > 3*ClaudeObservationTimeout {
		t.Fatalf("deadline: %+v", got)
	}
}
