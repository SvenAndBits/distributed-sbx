//go:build sandboxvm

package vm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path"
	"sync"
	"syscall"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
	"golang.org/x/term"
)

// RunGuestSession is the body of the hidden run-in-sandbox verb: it connects to
// the named VM, starts the harness argv inside it on a guest TTY, and wires the
// host terminal (this process's stdin/stdout, which the node handed a PTY) to it
// until the guest exits, returning the guest's exit code.
//
// env is handed to the guest process. It is the terminal environment the node
// composed; the wrapper forwards it rather than inventing one.
//
// The host terminal is put in raw mode for the duration, which is what makes the
// wrapper transparent: control characters (^C, ^Z, ^D) are forwarded as bytes to
// the guest TTY instead of being acted on here. The mode is always restored.
func RunGuestSession(ctx context.Context, sandboxName, guestCwd string, argv []string, env map[string]string) (int, error) {
	if len(argv) == 0 {
		return 0, fmt.Errorf("run-in-sandbox: no command to run in the guest")
	}

	handle, err := microsandbox.GetSandbox(ctx, sandboxName)
	if err != nil {
		return 0, fmt.Errorf("run-in-sandbox: looking up VM %s: %w", sandboxName, err)
	}
	env, err = guestTerminalLocale(handle.ConfigJSON(), env)
	if err != nil {
		return 0, fmt.Errorf("run-in-sandbox: %w", err)
	}
	sb, err := handle.Connect(ctx)
	if err != nil {
		return 0, fmt.Errorf("run-in-sandbox: connecting to VM %s: %w", sandboxName, err)
	}
	// Release this connection without stopping the VM — the manager holds its own
	// and the topic keeps running.
	defer func() { _ = sb.Detach(context.Background()) }()

	guest, err := startGuest(ctx, sb, guestCwd, argv, env)
	if err != nil {
		return 0, fmt.Errorf("run-in-sandbox: starting the guest process: %w", err)
	}
	defer func() { _ = guest.Close() }()

	fd := int(os.Stdin.Fd())
	old, err := term.MakeRaw(fd)
	if err != nil {
		return 0, fmt.Errorf("run-in-sandbox: raw mode on the host terminal: %w", err)
	}
	defer func() { _ = term.Restore(fd, old) }()

	winch := make(chan struct{}, 1)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGWINCH)
	defer signal.Stop(sig)
	go func() {
		for range sig {
			select {
			case winch <- struct{}{}:
			default:
			}
		}
	}()

	size := func() (uint16, uint16) {
		cols, rows, err := term.GetSize(fd)
		if err != nil {
			return 0, 0
		}
		return uint16(rows), uint16(cols)
	}

	return pump(os.Stdin, os.Stdout, size, winch, guest)
}

// execStream is the part of the SDK's ExecHandle execGuest drives. It is an
// interface only so the drain loop — the one place a runtime failure becomes
// something a caller can see — can be tested against an event stream that fails,
// which no real VM can be asked to do on demand.
type execStream interface {
	Recv(ctx context.Context) (*microsandbox.ExecEvent, error)
	Resize(ctx context.Context, rows, cols uint16) error
	Kill(ctx context.Context) error
	Close() error
}

// execGuest adapts a microsandbox streaming exec to GuestSession. One goroutine
// drains the SDK's event stream into Output and records the exit code and, if
// the stream ended in a failure rather than an exit, the error that ended it;
// Stdin, Resize and Kill go straight to the handle, which the SDK allows
// concurrently with the Recv loop.
type execGuest struct {
	ctx    context.Context
	handle execStream
	stdin  io.WriteCloser
	out    chan []byte
	exit   int

	// exited records that the guest process reported its status, which is what
	// makes a later stream error not a failure: the run is already over, and the
	// status is the answer.
	exited bool

	// mu guards err, which the drain goroutine writes and every waiter — pump,
	// and the tests that poll a guest's screen — reads while the stream is still
	// running.
	mu  sync.Mutex
	err error
}

// startGuest starts argv inside the sandbox on a guest TTY with a stdin pipe.
//
// A relative cwd is rooted in the guest's home, which is where Prepare cloned.
// The node hands one for a terminal on the topic's own checkout —
// the checkout's base name — because the host cannot know how an image spells
// its home; only the guest can answer that. Handed to the runtime as it came, a
// relative cwd would be resolved against the guest's filesystem root instead,
// which is not where the clone is and, on an image whose guest is not root, is
// not a directory it could have been.
//
// An absolute cwd is left exactly as it came.
func startGuest(ctx context.Context, sb *microsandbox.Sandbox, cwd string, argv []string, env map[string]string) (*execGuest, error) {
	var err error
	env, err = guestExecEnv(ctx, sb, env)
	if err != nil {
		return nil, err
	}
	opts := []microsandbox.ExecOption{
		microsandbox.WithExecTTY(true),
		microsandbox.WithExecStdinPipe(),
	}
	if cwd != "" && !path.IsAbs(cwd) {
		rooted, err := guestPath(ctx, sb, "~/"+cwd)
		if err != nil {
			return nil, err
		}
		cwd = rooted
	}
	if cwd != "" {
		opts = append(opts, microsandbox.WithExecCwd(cwd))
	}
	if len(env) > 0 {
		opts = append(opts, microsandbox.WithExecEnv(env))
	}

	handle, err := sb.ExecStream(ctx, argv[0], argv[1:], opts...)
	if err != nil {
		return nil, err
	}

	g := &execGuest{
		ctx:    ctx,
		handle: handle,
		stdin:  handle.TakeStdin(),
		out:    make(chan []byte, 256),
	}
	go g.drain()
	return g, nil
}

// drain turns the SDK's exec events into an Output stream and the final exit
// code. A TTY-backed exec merges stderr into stdout, but both kinds are drawn to
// the same host terminal here in any case.
//
// The two ways the stream can end without the guest process exiting — a Recv
// error and a Failed event — are recorded in err before Output closes, because
// the alternative is what this code used to do: close Output with nothing in it
// and let the caller decide for itself what an empty screen meant. It could not.
// A terminal whose guest exec never started died with a bare exit status, and the
// wrapper tests waited out their deadlines on a blank screen.
//
// A StdinError event is deliberately not one of them: the SDK sends it when a
// write to the guest's stdin failed and the guest process is still running, so
// the run continues and its own exit status is the verdict.
//
// Nor is a Recv error that arrives after the guest has exited. The SDK sends
// Done after Exited, and between the two the wrapper's context can be cancelled
// — a `systemctl stop` reaches the whole cgroup — which would otherwise turn a
// terminal that ran and exited into a failure and throw its status away.
func (g *execGuest) drain() {
	defer close(g.out)
	g.exit = -1
	for {
		event, err := g.handle.Recv(g.ctx)
		if err != nil {
			if !g.exited {
				g.fail(fmt.Errorf("guest exec stream: %w", err))
			}
			return
		}
		switch event.Kind {
		case microsandbox.ExecEventStdout, microsandbox.ExecEventStderr:
			g.out <- append([]byte(nil), event.Data...)
		case microsandbox.ExecEventExited:
			g.exit = event.ExitCode
			g.exited = true
		case microsandbox.ExecEventFailed:
			g.fail(failureError(event.Failure))
			return
		case microsandbox.ExecEventDone:
			return
		}
	}
}

// failureError turns a Failed event's payload into an error carrying whatever
// the runtime said. The payload is best-effort on the runtime's side — every
// field but Message is optional, and on a serialisation failure even Message is
// all there is — so a failure with nothing in it still becomes an error rather
// than a nil the caller would read as success.
func failureError(f *microsandbox.ExecFailure) error {
	if f == nil {
		return errors.New("guest exec failed to start; the runtime gave no reason")
	}
	msg := f.Message
	if msg == "" {
		msg = "no message"
	}
	if f.Kind != "" {
		msg = f.Kind + ": " + msg
	}
	if f.Path != "" {
		msg += " (" + f.Path + ")"
	}
	if f.ErrnoName != "" {
		msg += " [" + f.ErrnoName + "]"
	}
	return fmt.Errorf("guest exec failed to start: %s", msg)
}

// fail records the error that ended the stream. Called once, from drain, on its
// way out of the loop.
func (g *execGuest) fail(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.err = err
}

func (g *execGuest) Stdin() io.WriteCloser { return g.stdin }
func (g *execGuest) Output() <-chan []byte { return g.out }
func (g *execGuest) ExitCode() int         { return g.exit }

// Err reports the failure that ended the event stream, or nil if the guest
// process ran and exited. It may be read at any time — a waiter that sees it
// non-nil already knows no more output is coming.
func (g *execGuest) Err() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.err
}

func (g *execGuest) Resize(rows, cols uint16) error {
	return g.handle.Resize(g.ctx, rows, cols)
}
func (g *execGuest) Kill() error  { return g.handle.Kill(context.Background()) }
func (g *execGuest) Close() error { return g.handle.Close() }
