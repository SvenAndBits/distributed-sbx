package pty

import (
	"context"
	"fmt"
	"time"
)

func waitStopped(ctx context.Context, one Proc) error {
	return waitStoppedWith(ctx, one, stoppedState)
}

// Non-child descendants have no waitpid notification available to this node.
// Poll kernel acknowledgment, not a guessed settling delay; never retry errors.
func waitStoppedWith(ctx context.Context, one Proc, probe func(Proc) (bool, error)) error {
	tick := time.NewTicker(killPoll)
	defer tick.Stop()
	for {
		stopped, err := probe(one)
		if err != nil {
			return &OwnershipError{one.PID, err}
		}
		if stopped {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for process %d to stop: %w", one.PID, ctx.Err())
		case <-tick.C:
		}
	}
}
