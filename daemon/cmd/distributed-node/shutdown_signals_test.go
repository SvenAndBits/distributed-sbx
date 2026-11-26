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
// asked twice exits without waiting for its VMs.
func TestASecondSignalEndsTheOrderlyStop(t *testing.T) {
	signals := make(chan os.Signal, 1)
	ctx, stop := shutdownSignals(signals)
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

	signals <- os.Interrupt
	select {
	case <-stopCtx.Done():
	case <-t.Context().Done():
		t.Fatal("the second signal did not end the orderly stop")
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
