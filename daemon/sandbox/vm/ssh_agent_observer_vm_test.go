//go:build sandboxvm

package vm

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// An unresponsive runtime is outside a normal VM's controllable behavior. This
// exec seam reproduces the pinned SDK contract: cancellation joins Recv, while
// no exit acknowledgment can be manufactured by local handle release.
type stalledSSHExec struct {
	entered  chan struct{}
	returned chan struct{}
	closed   atomic.Bool
	signals  atomic.Int32
}

func (s *stalledSSHExec) Recv(ctx context.Context) (*microsandbox.ExecEvent, error) {
	close(s.entered)
	<-ctx.Done()
	close(s.returned)
	return nil, ctx.Err()
}
func (s *stalledSSHExec) Signal(context.Context, int) error { s.signals.Add(1); return nil }
func (s *stalledSSHExec) Kill(ctx context.Context) error    { return s.Signal(ctx, 9) }
func (s *stalledSSHExec) Close() error {
	select {
	case <-s.returned:
		s.closed.Store(true)
		return nil
	default:
		return errors.New("local handle released before Recv joined")
	}
}

func TestSSHUnknownExitCancelsObserverAndReleasesLocalHandle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	observation, stopObserver := context.WithCancel(ctx)
	defer stopObserver()
	life, stopLife := context.WithCancel(ctx)
	defer stopLife()
	exec := &stalledSSHExec{entered: make(chan struct{}), returned: make(chan struct{})}
	lease := &guestRelay{manager: NewManager(), identity: "observer-proof", done: make(chan struct{}), connections: make(map[*tcpConn]struct{})}
	b := &sshAgentBridge{lease: lease, exec: exec, exited: make(chan struct{}), observerDone: make(chan struct{}), stopObserver: stopObserver, done: make(chan struct{}), cancel: stopLife}
	go b.observe(observation, make(chan string, 1))
	<-exec.entered
	finished := make(chan error, 1)
	go func() { finished <- b.closeContext(life) }()
	select {
	case err := <-finished:
		var unknown *RemoteCleanupUnknown
		if !errors.As(err, &unknown) {
			t.Fatalf("missing durable unknown cleanup: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("local SSH observer survived bounded escalation")
	}
	select {
	case <-b.observerDone:
	default:
		t.Fatal("observer was not joined")
	}
	select {
	case <-b.exited:
		t.Fatal("cancellation was reported as a guest exit")
	default:
	}
	if !exec.closed.Load() || exec.signals.Load() != 2 {
		t.Fatal("local handle release or TERM/KILL escalation was lost")
	}
	var unknown *RemoteCleanupUnknown
	if !errors.As(b.closeContext(ctx), &unknown) {
		t.Fatal("local release erased unknown remote cleanup")
	}
}

// exitedSSHExec is a helper whose exit was already observed.
type exitedSSHExec struct{ stalledSSHExec }

func (*exitedSSHExec) Close() error { return nil }

func TestSSHBridgeReportsASettledCloseOnce(t *testing.T) {
	exited, observed := make(chan struct{}), make(chan struct{})
	close(exited)
	close(observed)
	failed := errors.New("SSH helper exited 1")
	lease := &guestRelay{manager: NewManager(), identity: "settled-close", done: make(chan struct{}), connections: make(map[*tcpConn]struct{})}
	b := &sshAgentBridge{lease: lease, exec: &exitedSSHExec{}, exited: exited, observerDone: observed, exitErr: failed, stopObserver: func() {}, done: make(chan struct{}), cancel: func() {}}
	if err := b.Close(); !errors.Is(err, failed) {
		t.Fatalf("first close lost the helper's outcome: %v", err)
	}
	// Every resource was released and the helper's exit observed: a later
	// close, such as the next Restart's, has nothing left to fail on.
	if err := b.Close(); err != nil {
		t.Fatalf("second close repeated the first close's outcome: %v", err)
	}
}
