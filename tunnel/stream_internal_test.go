package tunnel

import (
	"testing"
	"time"
)

// What one stream's queue does when it is asked to hold more than it likes.
//
// Tested here rather than through a socket because the judgement is about time
// and neither side of a tunnel can be made to wait reliably in a unit test. What
// a stream does with a full queue is the whole policy; what a tunnel does with a
// dropped stream is tested where the sockets are.

// Queues that many bytes, in the chunks a real transfer arrives in.
func fill(t *testing.T, s *stream, bytes int) {
	t.Helper()

	chunk := make([]byte, readChunk)
	for sent := 0; sent < bytes; sent += len(chunk) {
		if !s.offer(chunk) {
			t.Fatalf("the queue refused a payload after %d bytes, before it was meant to", sent)
		}
	}
}

// The case that used to cost a response body. A drain that is taking payloads is
// making progress, and a queue over its bound is a transfer going faster than
// the drain — not a connection that has stopped.
func TestAQueueThatIsDrainingIsNotDropped(t *testing.T) {
	t.Parallel()

	s := newStream()

	// Well past the bound, which on its own used to be the end of the stream.
	fill(t, s, 4*backlog)

	// And it keeps being accepted for as long as the drain keeps taking, however
	// far behind it is: `took` moves, so the clock never starts.
	for range 100 {
		if _, ok := s.next(); !ok {
			t.Fatal("the drain found nothing to take")
		}
		if !s.offer(make([]byte, readChunk)) {
			t.Fatal("a queue whose drain is taking payloads was dropped")
		}
	}
}

// The property the bound exists for, which the change must not have cost: a
// drain that takes nothing at all is stuck, and a stuck stream is dropped rather
// than held forever.
func TestAQueueThatIsNotDrainingAtAllIsDropped(t *testing.T) {
	t.Parallel()

	s := newStream()

	fill(t, s, 2*backlog)

	// Nothing has been taken since before the tunnel's patience ran out, which
	// is what "stuck" means. Written rather than waited for: the alternative is
	// a test that sleeps for as long as the production timeout.
	s.mu.Lock()
	s.took = time.Now().Add(-2 * stall)
	s.mu.Unlock()

	if s.offer(make([]byte, readChunk)) {
		t.Error("a queue whose drain has taken nothing for longer than the timeout was kept")
	}
}

// A drain that has taken nothing is not stuck if there was nothing to take.
// Under the bound, silence is an idle connection rather than a failing one —
// which is every stream between two requests.
func TestAQuietQueueUnderTheBoundIsNotDropped(t *testing.T) {
	t.Parallel()

	s := newStream()

	s.mu.Lock()
	s.took = time.Now().Add(-100 * stall)
	s.mu.Unlock()

	if !s.offer(make([]byte, readChunk)) {
		t.Error("an idle stream was dropped for having been idle")
	}
}

// The backstop underneath the clock. A drain that keeps taking, but far slower
// than the socket delivers, would grow the queue forever on the strength of
// making progress; this is the point at which progress stops being enough.
func TestAQueuePastTheCeilingIsDropped(t *testing.T) {
	t.Parallel()

	s := newStream()

	chunk := make([]byte, readChunk)
	for sent := 0; sent < ceiling+readChunk; sent += len(chunk) {
		// Progress on every offer, so the clock cannot be what refuses it.
		s.mu.Lock()
		s.took = time.Now()
		s.mu.Unlock()

		if !s.offer(chunk) {
			if sent < ceiling-readChunk {
				t.Fatalf("dropped at %d bytes, well before the ceiling of %d", sent, ceiling)
			}

			return
		}
	}

	t.Errorf("a queue grew past its ceiling of %d bytes", ceiling)
}

// A payload costs more than its own bytes, and payloads carrying none at all
// cost something too.
//
// The format allows a data frame with an empty payload and there is no reason to
// refuse one, so a bound counting only payload bytes would let a peer queue an
// unlimited number of them for nothing — frames containing nothing, filling this
// process's memory. The honest version is the same shape: a local service that
// writes one byte at a time.
func TestPayloadsThatCarryNothingAreStillBounded(t *testing.T) {
	t.Parallel()

	s := newStream()

	for range 1 + ceiling/perPayload {
		// Progress on every offer, so only the ceiling can refuse it.
		s.mu.Lock()
		s.took = time.Now()
		s.mu.Unlock()

		if !s.offer(nil) {
			return
		}
	}

	t.Errorf("a stream queued %d payloads carrying nothing at all", 1+ceiling/perPayload)
}

// Bytes already accepted are delivered even once the peer is done with the
// stream: a response whose last frames arrived just before the close is a
// response, not a truncation.
func TestWhatIsQueuedIsDeliveredAfterTheStreamEnds(t *testing.T) {
	t.Parallel()

	s := newStream()

	s.offer([]byte("first"))  //nolint:errcheck // an empty queue cannot refuse
	s.offer([]byte("second")) //nolint:errcheck // nor can one holding five bytes
	s.finish()

	for _, want := range []string{"first", "second"} {
		payload, ok := s.next()
		if !ok {
			t.Fatalf("the drain stopped before delivering %q", want)
		}
		if string(payload) != want {
			t.Errorf("took %q, want %q", payload, want)
		}
	}

	if _, ok := s.next(); ok {
		t.Error("the drain carried on past the end of a finished stream")
	}
}

// A dropped stream delivers nothing more: what is queued is discarded, the
// drain sees the end at once, and the writer of the local connection is told
// to close it, since it may be blocked in a write that is never taken.
func TestADroppedQueueDeliversNothingAndSignalsTheWriter(t *testing.T) {
	t.Parallel()

	s := newStream()
	fill(t, s, 2*backlog)
	s.drop()
	s.drop()

	select {
	case <-s.dropped:
	default:
		t.Fatal("dropping the stream did not signal the writer")
	}
	if payload, ok := s.next(); ok {
		t.Fatalf("a dropped queue delivered %d bytes", len(payload))
	}
	if depth := s.depth(); depth != 0 {
		t.Fatalf("a dropped queue still holds %d bytes", depth)
	}
}
