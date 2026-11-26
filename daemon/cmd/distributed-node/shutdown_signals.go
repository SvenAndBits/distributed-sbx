package main

import (
	"context"
	"log/slog"
	"os"
	"time"
)

type abortKey struct{}

// shutdownSignals returns the node's serving context. The first signal on
// signals cancels it, which starts the orderly stop of the sandbox VMs. The
// second ends that stop at once (untilAborted): the node exits, the service
// manager kills the VMs still running, and the next start reports them
// stopped from their prepared marks. The second signal also calls release,
// which hands SIGINT and SIGTERM back to their default disposition, so a third
// signal terminates the process. stop releases the watcher.
func shutdownSignals(signals <-chan os.Signal, release func()) (ctx context.Context, stop context.CancelFunc) {
	abort, aborted := context.WithCancel(context.Background())
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), abortKey{}, abort))
	go func() {
		select {
		case <-signals:
		case <-abort.Done():
			return
		}
		cancel()
		select {
		case sig := <-signals:
			slog.Warn("a second signal ends the sandbox stop; VMs still running are killed with the node", "signal", sig.String())
			aborted()
			release()
		case <-abort.Done():
		}
	}()
	return ctx, func() {
		cancel()
		aborted()
	}
}

// untilAborted bounds one step of the node's exit by budget. It outlives ctx,
// which is usually already cancelled because the node is exiting, and ends
// early only on the second signal shutdownSignals receives.
func untilAborted(ctx context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	parent, ok := ctx.Value(abortKey{}).(context.Context)
	if !ok {
		parent = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(parent, budget)
}
