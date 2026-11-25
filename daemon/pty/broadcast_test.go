package pty

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
)

// Dropping a client that stops draining is the one policy in this package that
// trades correctness-for-that-client against liveness-for-everyone-else, so it
// is worth testing exactly rather than approximately. These tests call
// broadcast directly: driving it through a real PTY would make the number of
// chunks depend on kernel buffering and scheduler timing, which is precisely
// what the policy must not depend on.

// running starts a process that produces no output of its own, so the
// only chunks an attachment sees are the ones a test broadcasts.
func running(t *testing.T) *Process {
	t.Helper()

	s, err := Start(Spec{Argv: []string{"cat"}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	return s
}

func TestBroadcastFillsAnAttachmentToCapacityWithoutDroppingIt(t *testing.T) {
	s := running(t)

	a := s.Attach()
	defer a.Detach()

	for range maxPendingEvents {
		s.broadcast([]byte("x"))
	}

	select {
	case <-a.done:
		t.Fatalf("attachment dropped at capacity: %v", a.err)
	default:
	}
}

func TestResizeIsQueuedForEveryAttachmentBeforeLaterOutput(t *testing.T) {
	s := running(t)

	first := s.Attach()
	defer first.Detach()
	second, err := s.AttachResized(30, 10)
	if err != nil {
		t.Fatalf("attach resized: %v", err)
	}
	defer second.Detach()

	s.broadcast([]byte("after"))
	for _, a := range []*Attachment{first, second} {
		resize := <-a.Output()
		if resize.Data != nil || resize.Cols != 30 || resize.Rows != 10 || resize.Repaint == "" {
			t.Errorf("first event = %#v, want a 30x10 resize", resize)
		}
		output := <-a.Output()
		if string(output.Data) != "after" {
			t.Errorf("second event = %#v, want output after the resize", output)
		}
	}
}

func TestResizeDropsAViewerBeforeRepaintsFillTheOutputQueue(t *testing.T) {
	s := running(t)
	a := s.Attach()
	defer a.Detach()

	s.mu.Lock()
	for range maxPendingRepaints {
		s.sendLocked(Event{Cols: 30, Rows: 10, Repaint: "screen"})
	}
	s.sendLocked(Event{Cols: 31, Rows: 10, Repaint: "new screen"})
	s.mu.Unlock()

	if err := a.Err(); !errors.Is(err, ErrTooSlow) {
		t.Errorf("undrained resize Err() = %v, want ErrTooSlow", err)
	}
}

func TestBroadcastDropsOnlyTheAttachmentThatStoppedDraining(t *testing.T) {
	s := running(t)

	slow := s.Attach()
	defer slow.Detach()
	fast := s.Attach()
	defer fast.Detach()

	for range maxPendingEvents {
		s.broadcast([]byte("x"))
	}

	// Make room in one of the two, so the next chunk fits there and nowhere
	// else. Nothing here depends on timing.
	<-fast.Output()

	s.broadcast([]byte("y"))

	if err := slow.Err(); !errors.Is(err, ErrTooSlow) {
		t.Errorf("undrained attachment Err() = %v, want ErrTooSlow", err)
	}

	select {
	case <-fast.done:
		t.Fatalf("draining attachment was dropped: %v", fast.err)
	default:
	}
}

func TestBroadcastKeepsFeedingSurvivorsAfterADrop(t *testing.T) {
	s := running(t)

	slow := s.Attach()
	defer slow.Detach()
	fast := s.Attach()
	defer fast.Detach()

	for range maxPendingEvents + 1 {
		s.broadcast([]byte("x"))
		select {
		case <-fast.Output():
		default:
			t.Fatal("drained attachment fell behind a single chunk")
		}
	}

	if err := slow.Err(); !errors.Is(err, ErrTooSlow) {
		t.Fatalf("undrained attachment Err() = %v, want ErrTooSlow", err)
	}

	s.broadcast([]byte("after"))

	select {
	case event := <-fast.Output():
		if string(event.Data) != "after" {
			t.Errorf("got %q, want %q", event.Data, "after")
		}
	default:
		t.Error("survivor stopped receiving after another attachment was dropped")
	}
}

// counting is a slog handler that counts warnings, so a test can hold that a
// drop was said out loud without parsing log text.
type counting struct {
	slog.Handler
	warnings atomic.Int64
}

func (c *counting) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		c.warnings.Add(1)
	}
	return c.Handler.Handle(ctx, r)
}

// Not parallel: it swaps the process-wide default logger.
func TestADropIsSaidAtWarn(t *testing.T) {
	counted := &counting{Handler: slog.NewTextHandler(io.Discard, nil)}
	previous := slog.Default()
	slog.SetDefault(slog.New(counted))
	t.Cleanup(func() { slog.SetDefault(previous) })

	s := running(t)

	slow := s.Attach()
	defer slow.Detach()

	for range maxPendingEvents + 1 {
		s.broadcast([]byte("x"))
	}

	// The drop really happened — without this, the count below could be zero
	// for a reason that has nothing to do with logging.
	if err := slow.Err(); !errors.Is(err, ErrTooSlow) {
		t.Fatalf("undrained attachment Err() = %v, want ErrTooSlow", err)
	}

	if got := counted.warnings.Load(); got != 1 {
		t.Errorf("dropping one attachment logged %d warnings, want 1", got)
	}
}
