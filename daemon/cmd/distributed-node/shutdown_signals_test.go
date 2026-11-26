package main

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"
)

// The first signal starts the orderly stop; the stop's own bound outlives it.
// A second signal ends that bound at once, so a foreground node that was
// asked twice exits without waiting for its VMs, and releases the signal
// handler, so a third signal terminates the process the default way.
func TestASecondSignalEndsTheOrderlyStop(t *testing.T) {
	signals := make(chan os.Signal, 1)
	released := make(chan struct{})
	ctx, stop := shutdownSignals(signals, func() { close(released) })
	defer stop()

	signals <- syscall.SIGTERM
	select {
	case <-ctx.Done():
	case <-t.Context().Done():
		t.Fatal("the first signal did not end serving")
	}
	stopCtx, cancel := untilAborted(ctx, time.Hour)
	defer cancel()
	if err := stopCtx.Err(); err != nil {
		t.Fatalf("the first signal ended the orderly stop: %v", err)
	}

	select {
	case <-released:
		t.Fatal("the first signal released the signal handler")
	default:
	}

	signals <- os.Interrupt
	select {
	case <-stopCtx.Done():
	case <-t.Context().Done():
		t.Fatal("the second signal did not end the orderly stop")
	}
	select {
	case <-released:
	case <-t.Context().Done():
		t.Fatal("the second signal did not release the signal handler")
	}
}

// Without the signal wiring, as in the serve tests, the orderly stop is bound
// by its budget alone and outlives the serving context.
func TestTheOrderlyStopOutlivesAnEndedServingContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	stopCtx, stop := untilAborted(ctx, time.Hour)
	defer stop()
	if err := stopCtx.Err(); err != nil {
		t.Fatalf("the orderly stop ended with the serving context: %v", err)
	}
}
