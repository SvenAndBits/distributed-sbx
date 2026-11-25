//go:build sandboxvm

// The drain loop's failure paths, which no live VM can be asked to produce on
// demand: a broken event stream and an exec that never started. Both used to end
// the guest's output with nothing said, and everything waiting on that output —
// the terminal, and the wrapper tests' screen polls — was left to guess.
//
// It carries the same tags as the rest of the SDK-facing code because it names
// the SDK's event types, and it boots nothing, so it runs in `make test` with
// the rest of this package's tagged tests that boot nothing.
package vm

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// scriptedStream is an execStream that replays a fixed list of events and then
// returns a fixed error, standing in for a runtime that fails.
type scriptedStream struct {
	events []*microsandbox.ExecEvent
	err    error
}

func (s *scriptedStream) Recv(context.Context) (*microsandbox.ExecEvent, error) {
	if len(s.events) > 0 {
		e := s.events[0]
		s.events = s.events[1:]
		return e, nil
	}
	return nil, s.err
}

func (s *scriptedStream) Resize(context.Context, uint16, uint16) error { return nil }
func (s *scriptedStream) Kill(context.Context) error                   { return nil }
func (s *scriptedStream) Close() error                                 { return nil }

// drainScript runs a guest over the scripted stream and returns everything it
// wrote plus the error it ended on, once its output has closed.
func drainScript(t *testing.T, stream *scriptedStream) (string, error) {
	t.Helper()

	g := &execGuest{
		ctx:    context.Background(),
		handle: stream,
		out:    make(chan []byte, 8),
	}
	go g.drain()

	var got strings.Builder
	deadline := time.After(5 * time.Second)
	for {
		select {
		case chunk, ok := <-g.out:
			if !ok {
				return got.String(), g.Err()
			}
			got.Write(chunk)
		case <-deadline:
			t.Fatal("the guest's output never closed after its stream ended")
		}
	}
}

// TestDrainReportsABrokenStream: when Recv fails, the guest's output closes with
// the transport error recorded, not with silence.
func TestDrainReportsABrokenStream(t *testing.T) {
	t.Parallel()

	out, err := drainScript(t, &scriptedStream{
		events: []*microsandbox.ExecEvent{
			{Kind: microsandbox.ExecEventStdout, Data: []byte("half a line")},
		},
		err: errors.New("the agent connection went away"),
	})
	if out != "half a line" {
		t.Errorf("the guest's output before the break = %q, want the chunk it did send", out)
	}
	if err == nil {
		t.Fatal("a broken exec stream ended the guest's output with no error")
	}
	if !strings.Contains(err.Error(), "the agent connection went away") {
		t.Errorf("the recorded error %q does not carry the stream's own reason", err)
	}
}

// TestDrainReportsAnExecThatNeverStarted: a Failed event carries the runtime's
// structured reason, and every part of it that was populated reaches the caller.
func TestDrainReportsAnExecThatNeverStarted(t *testing.T) {
	t.Parallel()

	_, err := drainScript(t, &scriptedStream{
		events: []*microsandbox.ExecEvent{
			{Kind: microsandbox.ExecEventFailed, Failure: &microsandbox.ExecFailure{
				Kind:      "not_found",
				Message:   "no such file or directory",
				Path:      "/usr/bin/claude",
				ErrnoName: "ENOENT",
			}},
		},
		err: errors.New("the stream must never be read past the failure"),
	})
	if err == nil {
		t.Fatal("a failed exec ended the guest's output with no error")
	}
	for _, want := range []string{"not_found", "no such file or directory", "/usr/bin/claude", "ENOENT"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the reported error %q is missing %q from the runtime's payload", err, want)
		}
	}
}

// TestDrainReportsAFailureWithNoPayload: the payload is best-effort on the
// runtime's side, so a Failed event with nothing in it must still be an error —
// a nil there would read as "the guest ran fine".
func TestDrainReportsAFailureWithNoPayload(t *testing.T) {
	t.Parallel()

	_, err := drainScript(t, &scriptedStream{
		events: []*microsandbox.ExecEvent{{Kind: microsandbox.ExecEventFailed}},
		err:    errors.New("the stream must never be read past the failure"),
	})
	if err == nil {
		t.Fatal("a failed exec with no payload was reported as success")
	}
}

// TestDrainKeepsTheExitCodeWhenTheStreamBreaksAfterIt: the SDK sends Done after
// Exited, and the wrapper's context can be cancelled between the two — a
// `systemctl stop` reaches the whole cgroup. A terminal that ran and exited must
// still report its status then, not a failure it did not have.
func TestDrainKeepsTheExitCodeWhenTheStreamBreaksAfterIt(t *testing.T) {
	t.Parallel()

	g := &execGuest{
		ctx: context.Background(),
		handle: &scriptedStream{
			events: []*microsandbox.ExecEvent{{Kind: microsandbox.ExecEventExited, ExitCode: 7}},
			err:    context.Canceled,
		},
		out: make(chan []byte, 8),
	}
	go g.drain()

	select {
	case _, ok := <-g.out:
		if ok {
			t.Fatal("the guest wrote output it was never given")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the guest's output never closed")
	}
	if err := g.Err(); err != nil {
		t.Errorf("a guest that exited before the stream broke reported %v", err)
	}
	if g.ExitCode() != 7 {
		t.Errorf("exit code = %d, want the guest's 7", g.ExitCode())
	}
}

// TestDrainOnACleanExitReportsNoError: the ordinary path is unchanged — an exit
// code and a nil error, so pump still returns the guest's status.
func TestDrainOnACleanExitReportsNoError(t *testing.T) {
	t.Parallel()

	g := &execGuest{
		ctx: context.Background(),
		handle: &scriptedStream{events: []*microsandbox.ExecEvent{
			{Kind: microsandbox.ExecEventExited, ExitCode: 42},
			{Kind: microsandbox.ExecEventDone},
		}},
		out: make(chan []byte, 8),
	}
	go g.drain()

	select {
	case _, ok := <-g.out:
		if ok {
			t.Fatal("the guest wrote output it was never given")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the guest's output never closed after a clean exit")
	}
	if err := g.Err(); err != nil {
		t.Errorf("a guest that exited cleanly reported %v", err)
	}
	if g.ExitCode() != 42 {
		t.Errorf("exit code = %d, want the guest's 42", g.ExitCode())
	}
}
