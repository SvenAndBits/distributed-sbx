//go:build sandboxvm

package vm

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

func TestTCPRelayErrorsPreserveRunClosure(t *testing.T) {
	done := make(chan struct{})
	conn := &tcpConn{relayDone: done}
	for _, err := range []error{io.EOF, errors.New("runtime transport stopped")} {
		if got := conn.relayError(err); got != err {
			t.Fatalf("live run changed error: %v", got)
		}
	}
	close(done)
	for _, err := range []error{io.EOF, errors.New("runtime transport stopped")} {
		got := conn.relayError(err)
		if !errors.Is(got, net.ErrClosed) || !errors.Is(got, err) {
			t.Fatalf("closed run lost error identity: %v", got)
		}
	}
	if err := conn.relayError(nil); err != nil {
		t.Fatalf("successful I/O changed: %v", err)
	}
	if err := (&tcpConn{}).relayError(io.EOF); err != io.EOF {
		t.Fatalf("non-relay error changed: %v", err)
	}
}

// Only the SDK release boundary is faked: these tests exercise no byte I/O.
type fakeTCPRelease struct {
	guestTCPConn
	close func() error
	abort func() error
}

func (c fakeTCPRelease) Close() error { return c.close() }
func (c fakeTCPRelease) Abort() error { return c.abort() }

func TestTCPAbortInterruptsDrainingClose(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	draining := make(chan struct{})
	aborted := make(chan struct{})
	var sdkRelease, requestAbort sync.Once
	var releases, notifications atomic.Int32
	var earlyNotification atomic.Bool
	t.Cleanup(func() { requestAbort.Do(func() { close(aborted) }) })
	// Model the SDK contract: Abort signals before joining the single native
	// release, so Close's drain ends without releasing the native handle twice.
	sdk := fakeTCPRelease{
		close: func() error {
			sdkRelease.Do(func() {
				close(draining)
				<-aborted
				releases.Add(1)
			})
			return microsandbox.ErrTCPCleanupUnknown
		},
		abort: func() error {
			requestAbort.Do(func() { close(aborted) })
			sdkRelease.Do(func() { releases.Add(1) })
			return microsandbox.ErrTCPCleanupUnknown
		},
	}
	conn := &tcpConn{conn: sdk, onClose: func() {
		if releases.Load() != 1 {
			earlyNotification.Store(true)
		}
		notifications.Add(1)
	}}
	closed := make(chan error, 1)
	go func() { closed <- conn.Close() }()
	select {
	case <-draining:
	case <-ctx.Done():
		t.Fatal("Close never entered the SDK drain")
	}
	finishedAbort := make(chan error, 1)
	go func() { finishedAbort <- conn.Abort() }()
	for _, result := range []<-chan error{finishedAbort, closed} {
		select {
		case err := <-result:
			var unknown *RemoteCleanupUnknown
			if !errors.As(err, &unknown) || !errors.Is(err, microsandbox.ErrTCPCleanupUnknown) {
				t.Fatalf("release error = %v, want remote cleanup unknown", err)
			}
		case <-ctx.Done():
			t.Fatal("Abort did not interrupt the draining Close")
		}
	}
	if err := conn.Abort(); !errors.Is(err, microsandbox.ErrTCPCleanupUnknown) {
		t.Fatalf("repeated Abort = %v", err)
	}
	if err := conn.Close(); !errors.Is(err, microsandbox.ErrTCPCleanupUnknown) {
		t.Fatalf("repeated Close = %v", err)
	}
	if releases.Load() != 1 || notifications.Load() != 1 {
		t.Fatalf("native releases = %d, lease notifications = %d; want one each", releases.Load(), notifications.Load())
	}
	if earlyNotification.Load() {
		t.Fatal("lease notified before the native release completed")
	}
}

func TestTCPReleaseRecordsOneOutcome(t *testing.T) {
	for _, abortFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "close", true: "abort"}[abortFirst], func(t *testing.T) {
			closeErr := errors.New("close failed")
			abortErr := errors.New("abort failed")
			want := closeErr
			var notifications int
			conn := &tcpConn{conn: fakeTCPRelease{
				close: func() error { return closeErr },
				abort: func() error { return abortErr },
			}, onClose: func() { notifications++ }}
			first, second := conn.Close, conn.Abort
			if abortFirst {
				first, second = second, first
				want = abortErr
			}
			if err := first(); !errors.Is(err, want) {
				t.Fatalf("first release = %v, want %v", err, want)
			}
			if err := second(); !errors.Is(err, want) {
				t.Fatalf("second release = %v, want %v", err, want)
			}
			if notifications != 1 {
				t.Fatalf("lease notifications = %d, want 1", notifications)
			}
		})
	}
}
