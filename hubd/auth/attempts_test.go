package auth_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
)

const (
	// settle is how long "and then nothing else happened" is given to not happen.
	settle = 100 * time.Millisecond

	// filling is how long the queue is given to fill, and glance is how often it
	// is looked at while it does. Generous, because this is the deadline of a
	// test that has hung rather than a claim about how fast anything is.
	filling = 5 * time.Second
	glance  = time.Millisecond
)

func TestOnlyOnePasswordCheckRunsAtATime(t *testing.T) {
	t.Parallel()

	attempts := auth.NewAttempts()
	started := make(chan struct{}, auth.Waiting)
	release := make(chan struct{})

	var running sync.WaitGroup
	for range auth.Waiting {
		running.Add(1)
		go func() {
			defer running.Done()
			_, _ = attempts.Take(t.Context(), func() bool {
				started <- struct{}{}
				<-release

				return true
			})
		}()
	}

	defer func() {
		close(release)
		running.Wait()
	}()

	// Exactly one has started. The rest are queued behind it, which is the whole
	// point: scrypt is expensive by design, and that expense is what an
	// unauthenticated caller would otherwise get to spend as much of as it liked.
	<-started
	select {
	case <-started:
		t.Fatal("a second check started while the first was still running")
	case <-time.After(settle):
	}
}

func TestACallerThatArrivesWithAFullQueueIsTurnedAway(t *testing.T) {
	t.Parallel()

	attempts := auth.NewAttempts()
	release := make(chan struct{})

	var running sync.WaitGroup
	for range auth.Waiting {
		running.Add(1)
		go func() {
			defer running.Done()
			if _, err := attempts.Take(t.Context(), func() bool {
				<-release

				return true
			}); err != nil {
				t.Errorf("a caller within the queue was refused: %v", err)
			}
		}()
	}

	// However this test leaves, the callers it queued up are let go and waited
	// for first. One of them reporting a failure after the test has finished is
	// a panic rather than a failure, which is a worse way to find out.
	empty := sync.OnceFunc(func() {
		close(release)
		running.Wait()
	})
	defer empty()

	awaitFull(t, attempts)

	if _, err := attempts.Take(t.Context(), func() bool {
		t.Error("the work of a caller past the end of the queue was run")

		return true
	}); !errors.Is(err, auth.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}

	empty()

	// And the queue empties again: busy is a moment, not a state.
	if _, err := attempts.Take(t.Context(), func() bool { return true }); err != nil {
		t.Fatalf("err = %v, want a free queue once the callers have gone", err)
	}
}

func TestACallerThatGivesUpWhileQueuedLeaves(t *testing.T) {
	t.Parallel()

	attempts := auth.NewAttempts()
	release := make(chan struct{})
	holding := make(chan struct{})

	var running sync.WaitGroup
	running.Add(1)
	go func() {
		defer running.Done()
		_, _ = attempts.Take(t.Context(), func() bool {
			close(holding)
			<-release

			return true
		})
	}()
	<-holding

	gone, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := attempts.Take(gone, func() bool {
		t.Error("the work of a caller that had gone away was run anyway")

		return true
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the context's own error", err)
	}

	close(release)
	running.Wait()
}

// awaitFull waits until every caller that belongs in the queue has reached it.
//
// Whether a goroutine has got as far as Take is not something the goroutine can
// be asked, so the queue is asked instead — asked, rather than probed with a
// call of its own. A probe holds a place for as long as it takes to be turned
// away, and a caller arriving in that moment is refused a place that is really
// theirs.
func awaitFull(t *testing.T, attempts *auth.Attempts) {
	t.Helper()

	deadline := time.Now().Add(filling)
	for time.Now().Before(deadline) {
		if attempts.Queued() == auth.Waiting {
			return
		}

		time.Sleep(glance)
	}

	t.Fatalf("%d of %d callers reached the queue", attempts.Queued(), auth.Waiting)
}
