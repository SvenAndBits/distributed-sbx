package auth

import (
	"context"
	"errors"
	"sync/atomic"
)

// How many password checks the hub will do at once.
//
// Verifying a password costs 64 MiB and a fraction of a second on purpose —
// that expense is what makes the stored hash worth having — and the endpoint
// that spends it is outside the gate, so it is a cost anybody who can reach the
// hub may spend. Unbounded, a few dozen posts at once are a few gigabytes of
// memory and a hub that has stopped answering anyone.
//
// So: one at a time, with a short queue behind it. An operator logging in never
// waits on anybody, because there is nobody else; the only caller that ever
// meets the ceiling is one making attempts in bulk, and a hub with one operator
// has no use for that.

// Waiting is how many callers may be in the queue, including the one running,
// before the answer is ErrBusy.
const Waiting = 4

// ErrBusy is a caller that arrived while the queue was full.
var ErrBusy = errors.New("too many password attempts at once")

// Attempts serialises password checks. The zero value is not usable; call
// NewAttempts.
type Attempts struct {
	// turn holds the single slot. A send takes it, a receive gives it back.
	turn chan struct{}

	// queued counts everyone in the queue, the one running included.
	queued atomic.Int32
}

func NewAttempts() *Attempts {
	return &Attempts{turn: make(chan struct{}, 1)}
}

// Take runs work when its turn comes. It returns ErrBusy without running
// anything if too many callers are already waiting.
func (a *Attempts) Take(ctx context.Context, work func() bool) (bool, error) {
	if a.queued.Add(1) > Waiting {
		a.queued.Add(-1)

		return false, ErrBusy
	}
	defer a.queued.Add(-1)

	select {
	case a.turn <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err() //nolint:wrapcheck // a cancelled request, reported as it is
	}
	defer func() { <-a.turn }()

	return work(), nil
}

// Queued is how many callers are in the queue right now, the one running
// included. A reading rather than a promise: by the time it is looked at it may
// already be something else.
func (a *Attempts) Queued() int {
	return int(a.queued.Load())
}
