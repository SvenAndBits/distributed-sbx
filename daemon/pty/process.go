// Package pty runs a program on a pseudo-terminal: it starts the process, keeps
// a VT emulator over everything the program draws, fans that output out to any
// number of attached clients, and forwards input back.
//
// This is the primitive and nothing else. It knows nothing about topics or
// HTTP, and it imports nothing from this repository. A topic terminal, the
// operator's login shell, is built on it as a Process.
package pty

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"syscall"

	// The package this one is named after. Aliased because a file inside
	// package pty that says `creack.StartWithSize` is legal and reads like a
	// recursive call.
	creack "github.com/creack/pty"
)

// maxPendingEvents bounds how far one attachment may lag behind the PTY before
// the daemon gives up on it.
//
// The alternative — blocking the read loop until the slowest client catches up —
// would let one stalled browser tab freeze the agent for everyone. Dropping is
// safe because attaching always begins with a snapshot of the authoritative
// screen, so a dropped client recovers fully by reattaching.
const maxPendingEvents = 256

// Repaints are much larger than output events, even though they contain only
// the visible grids. A viewer this far behind reconnects from one fresh
// snapshot instead of retaining another screen for every resize it missed.
const maxPendingRepaints = 8

// MinCols, MaxCols and MaxRows bound the terminal this package will emulate.
//
// The size comes from whatever attaches, and every cell of it is state the
// daemon holds and, on every attach, renders into a snapshot that is sent as one
// message. Unbounded, a client asking for a 65535x65535 terminal would ask this
// process for four billion cells. These are far past any real display — a 4K
// screen at a small font is around 500x150 — so the cap is only ever reached by
// something that is not a window.
const (
	// Two columns are the narrowest grid that can retain a wide glyph.
	MinCols = 2
	MaxCols = 1000
	MaxRows = 500
)

// ErrTooSlow is reported by Attachment.Err when a client could not keep up and
// was detached. Reattaching recovers, starting from a fresh snapshot.
var ErrTooSlow = errors.New("pty: attachment fell too far behind")

// Spec describes a process to run on a PTY.
type Spec struct {
	// Argv is the command and its arguments. Argv[0] is resolved via PATH.
	Argv []string
	// Cwd is the working directory. Empty means the daemon's own.
	Cwd string
	// Env is the complete environment. Empty means the daemon's own.
	Env []string
	// CgroupFD places the child in this cgroup at clone time on Linux.
	// Zero leaves the child in the parent's cgroup.
	CgroupFD int
	// Cols and Rows are the initial terminal size.
	Cols uint16
	Rows uint16
}

// Process is a running process attached to a PTY.
type Process struct {
	pty *os.File
	cmd *exec.Cmd

	// cancel kills the process. A process owns its own lifetime: it outlives
	// whatever request happened to create it, so it does not inherit a caller's
	// context.
	cancel context.CancelFunc

	mu       sync.Mutex
	attached map[*Attachment]struct{}
	cols     uint16
	rows     uint16

	// reaped says cmd.Wait has been called, which is the moment this process's
	// id stops being this daemon's to signal. Guarded by mu and set before the
	// Wait rather than after it — see pump.
	reaped bool

	// ending serializes the full termination attempt, including confirmation
	// after pump is allowed to reap the root. pending retains killed descendant
	// lifetimes until their disappearance is confirmed, guarded by ending.
	ending  sync.Mutex
	pending []Proc

	// screen is the authoritative terminal state. Holding mu while both
	// updating it and registering a new attachment is what makes
	// snapshot-then-subscribe atomic: no output is lost between the two, and
	// none is delivered twice.
	screen *screen

	// exited closes once the process has been reaped and exitCode is final.
	exited   chan struct{}
	exitCode int
}

// Start launches spec on a new PTY. The returned Process is running; call Close
// to terminate it.
func Start(spec Spec) (*Process, error) {
	p, err := start(spec)
	if err != nil {
		return nil, err
	}

	p.run()

	return p, nil
}

// StartAttached is Start with a subscriber already in place, for a caller that
// needs every byte the program writes rather than everything from the moment it
// got around to looking.
//
// Attaching after Start is a race the caller cannot win. The process is running
// and pump is broadcasting by the time Start returns, so whatever was drawn in
// between went to nobody and survives only in the screen — which is a
// rendering, not the bytes that produced it. Subscribing before anything reads
// the PTY is the only way to have all of them.
//
// No lock is taken around the subscription, and none is wanted: the process has
// not been returned to anybody and neither pump nor answer is running, so this
// goroutine is the only one that can see it. Starting them afterwards is what
// publishes it.
func StartAttached(spec Spec) (*Process, *Attachment, error) {
	p, err := start(spec)
	if err != nil {
		return nil, nil, err
	}

	// Unlocked deliberately: the process has not been returned to anybody and
	// neither pump nor answer is running, so this goroutine is the only one that
	// can see it. Starting them below is what publishes it.
	a := p.subscribeLocked()
	p.run()

	return p, a, nil
}

// start builds a process and its PTY without setting anything running, so that
// StartAttached can subscribe in between.
func start(spec Spec) (*Process, error) {
	if len(spec.Argv) == 0 {
		return nil, errors.New("pty: empty argv")
	}
	if spec.Cols == 0 || spec.Rows == 0 {
		return nil, fmt.Errorf("pty: invalid size %dx%d", spec.Cols, spec.Rows)
	}

	spec.Cols, spec.Rows = bound(spec.Cols, spec.Rows)

	ctx, cancel := context.WithCancel(context.Background())

	cmd := exec.CommandContext(ctx, spec.Argv[0], spec.Argv[1:]...) //nolint:gosec // running an operator-chosen program is the entire purpose
	cmd.Dir = spec.Cwd
	cmd.Env = spec.Env
	setCgroup(cmd, spec.CgroupFD)

	f, err := creack.StartWithSize(cmd, &creack.Winsize{Cols: spec.Cols, Rows: spec.Rows})
	if err != nil {
		cancel()
		return nil, fmt.Errorf("pty: start pty: %w", err)
	}

	p := &Process{
		pty:      f,
		cmd:      cmd,
		cancel:   cancel,
		attached: make(map[*Attachment]struct{}),
		cols:     spec.Cols,
		rows:     spec.Rows,
		screen:   newScreen(spec.Cols, spec.Rows),
		exited:   make(chan struct{}),
	}

	return p, nil
}

// run sets the process going. The process is already spawned and may already
// have written into the PTY; what starts here is the reading of it, which is
// why a subscriber added before this call has missed nothing.
func (p *Process) run() {
	go p.pump()
	go p.answer()
}

// answer carries the emulator's replies back to the program.
//
// A program asks the terminal about itself and waits for the answer. On a
// normal machine the terminal it asks is the one the operator is looking at;
// here it is this emulator, and nothing else can speak for it. So the replies
// go back up the PTY as if a real terminal had sent them.
//
// This ends when the screen is closed, which pump does once the process is
// gone.
func (p *Process) answer() {
	buf := make([]byte, 1024)

	for {
		n, err := p.screen.replies().Read(buf)
		if n > 0 {
			_, _ = p.pty.Write(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

// pump reads the PTY until the process goes away, broadcasting as it goes.
func (p *Process) pump() {
	buf := make([]byte, 32*1024)

	for {
		n, err := p.pty.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			// The PTY byte stream carries no geometry marker. As on a local
			// terminal, geometry is established when the emulator gets to the
			// bytes: broadcast and resize contend for mu, and every viewer receives
			// that same chosen order.
			p.broadcast(chunk)
		}
		if err != nil {
			break
		}
	}

	// The child is gone; reap it so exitCode is meaningful, then release the
	// context that was only ever there to kill it.
	//
	// Reaping is what frees the pid for the kernel to hand to somebody else, so
	// it is done under the lock with `reaped` set first: End reads the pid under
	// that same lock, and without this there is a window in which it reads an id
	// that has already been passed on and kills a stranger's subtree. Holding the
	// lock across Wait costs a paused broadcast for as long as a dead process
	// takes to reap, which is nothing.
	p.mu.Lock()
	p.reaped = true
	p.exitCode = waitExitCode(p.cmd)
	p.mu.Unlock()

	p.cancel()

	p.mu.Lock()
	for a := range p.attached {
		a.finish(nil)
	}
	p.attached = nil
	p.screen.close()
	p.mu.Unlock()

	// Exit waiters must see the final attachment state when they reattach.
	close(p.exited)

	_ = p.pty.Close()
}

// waitExitCode reaps cmd and reduces its outcome to an exit status. A process
// killed by a signal reports the shell convention of 128+signal.
func waitExitCode(cmd *exec.Cmd) int {
	err := cmd.Wait()
	if err == nil {
		return 0
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
		return exitErr.ExitCode()
	}

	return -1
}

func (p *Process) broadcast(chunk []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.screen.write(chunk)
	p.sendLocked(Event{Data: chunk})
}

// sendLocked appends one event to every attachment without letting a stalled
// viewer stop the process or the other viewers.
func (p *Process) sendLocked(event Event) {
	for a := range p.attached {
		if event.Repaint != "" && len(a.ch) >= maxPendingRepaints {
			p.dropLocked(a)
			continue
		}
		select {
		case a.ch <- event:
		default:
			// This attachment is not draining fast enough. Drop it rather than
			// stalling the PTY for every other viewer. Said at warn, and said
			// here rather than by whoever holds the socket: this is the one way
			// an attach dies that leaves no other trace at the default level,
			// and the socket's write loop can be stuck mid-write and end with a
			// socket error that never mentions the real reason.
			p.dropLocked(a)
		}
	}
}

func (p *Process) dropLocked(a *Attachment) {
	slog.Warn("pty: attachment fell too far behind and was dropped")
	a.finish(ErrTooSlow)
	delete(p.attached, a)
}

// Title is what the program inside last called this terminal, through OSC 0 or
// OSC 2, or empty if it never has.
//
// Every Process tracks it, because it is a property of a VT and costs one
// string; only the caller decides what it means. For a terminal it is the tab's
// label.
//
// Asked for rather than pushed, deliberately. The title is written from inside
// the emulator, under this Process's own lock, while the node holds its own
// lock across the calls it makes here; a callback out from in there would take
// the two in the opposite order and deadlock a terminal to deliver a name.
func (p *Process) Title() string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.screen.title
}

// Write forwards input to the process.
func (p *Process) Write(input []byte) (int, error) {
	n, err := p.pty.Write(input)
	if err != nil {
		return n, fmt.Errorf("pty: write input: %w", err)
	}
	return n, nil
}

// resize applies a size to the kernel and the emulator. The caller holds mu, so
// that two concurrent resizes cannot apply in opposite orders and leave the
// authoritative screen a different shape from the terminal the process sees.
func (p *Process) resize(cols, rows uint16) error {
	if cols != p.cols || rows != p.rows {
		if err := creack.Setsize(p.pty, &creack.Winsize{Cols: cols, Rows: rows}); err != nil {
			return fmt.Errorf("pty: resize: %w", err)
		}

		p.cols, p.rows = cols, rows
		p.screen.resize(cols, rows)
	}

	p.sendLocked(Event{Cols: cols, Rows: rows, Repaint: p.screen.repaint()})

	return nil
}

// bound holds a size inside what this daemon will emulate. Clamped rather than
// refused: a window larger than any real one is not an error worth failing an
// attach over, and the viewer draws what fits either way.
func bound(cols, rows uint16) (uint16, uint16) {
	return min(max(cols, MinCols), MaxCols), min(max(rows, 1), MaxRows)
}

// Size reports the current terminal dimensions.
func (p *Process) Size() (cols, rows uint16) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cols, p.rows
}

// Attach subscribes to the process's output. The caller must drain Output until
// it closes, and must call Detach when done.
//
// The returned attachment carries a snapshot of the screen as it was at the
// instant of subscribing. Rendering that snapshot and then everything from
// Output reproduces the process exactly.
func (p *Process) Attach() *Attachment {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.attachLocked()
}

// AttachResized subscribes at the current size, then applies the viewer's size
// before any process output can be queued. The receiver can replay the stored
// snapshot, resize, and then consume Output as one ordered stream.
func (p *Process) AttachResized(cols, rows uint16) (*Attachment, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if cols == 0 || rows == 0 {
		return nil, fmt.Errorf("pty: invalid size %dx%d", cols, rows)
	}
	cols, rows = bound(cols, rows)
	if p.attached == nil {
		p.cols, p.rows = cols, rows
		p.screen.resize(cols, rows)
		a := p.newAttachment()
		a.ch <- Event{Cols: cols, Rows: rows, Repaint: p.screen.repaint()}
		a.finish(nil)
		return a, nil
	}

	a := p.subscribeLocked()
	if err := p.resize(cols, rows); err != nil {
		delete(p.attached, a)
		a.finish(err)
		return nil, err
	}

	return a, nil
}

func (p *Process) attachLocked() *Attachment {
	if p.attached == nil {
		// The process already exited; hand back an attachment that is already
		// finished rather than one that never closes. The snapshot is still
		// worth having: it is the final screen the program left behind.
		a := p.newAttachment()
		a.finish(nil)

		return a
	}

	return p.subscribeLocked()
}

// subscribeLocked builds an attachment and registers it. Every caller either
// holds mu or holds a process nobody else can reach yet — see StartAttached,
// which is the only one of the second kind.
func (p *Process) subscribeLocked() *Attachment {
	a := p.newAttachment()
	p.attached[a] = struct{}{}

	return a
}

// newAttachment builds one client's view, carrying the screen as it stands.
// Rendering that snapshot and then everything from Output reproduces the
// process exactly — which holds as long as whoever registers it does so without
// letting go of the screen in between, and that is the registering caller's
// business rather than this one's.
func (p *Process) newAttachment() *Attachment {
	return &Attachment{
		process:  p,
		ch:       make(chan Event, maxPendingEvents),
		done:     make(chan struct{}),
		snapshot: Snapshot{Data: p.screen.snapshot(), Cols: p.cols, Rows: p.rows},
	}
}

// Exited closes once the process has exited and ExitCode is final.
func (p *Process) Exited() <-chan struct{} { return p.exited }

// ExitCode reports the process exit status. It is only meaningful after Exited
// has closed.
func (p *Process) ExitCode() int { return p.exitCode }

// PID is the process id of the program on this PTY — the root of its tree.
//
// For reading about the tree and never for signalling it: what may signal a
// process here is proctree's own walk, which knows whether the process has
// been reaped and this does not. A pid handed out is a pid that may already
// have been recycled by the time the caller uses it, which is why the one
// caller — the stats stream — samples with it rather than acts on it.
func (p *Process) PID() int { return p.cmd.Process.Pid }

// Close terminates the process. It returns once the process has been reaped.
func (p *Process) Close() error {
	// Cancelling kills the process, which closes the PTY's other end, which
	// unblocks the read loop in pump and lets it reap the child.
	p.cancel()
	<-p.exited
	return nil
}

// Snapshot is the screen as it was at one instant, rendered as ANSI that
// reproduces it when written into a fresh terminal.
type Snapshot struct {
	Data string
	Cols uint16
	Rows uint16
}

// Event is one ordered change to a process's terminal. Data is a PTY output
// chunk; otherwise Cols and Rows are the new terminal size and Repaint is the
// authoritative visible screen after reflow.
type Event struct {
	Data    []byte
	Cols    uint16
	Rows    uint16
	Repaint string
}

// Attachment is one client's view of a process's output and geometry.
type Attachment struct {
	process  *Process
	ch       chan Event
	done     chan struct{}
	snapshot Snapshot

	once sync.Once
	err  error
}

// Propose sets the terminal size to this viewer's window.
//
// The last thing said wins. There was a rule here that fitted the process to
// the smallest window watching it, so that a phone attaching to a process sized
// for a desktop could not wrap anybody's screen past its edges — but the cost
// was that a window nobody was looking at could hold the size down, and a
// resize that did not take is a bug the operator cannot see the cause of. One
// screen, one size, set by whoever last said what theirs is.
func (a *Attachment) Propose(cols, rows uint16) error {
	if cols == 0 || rows == 0 {
		return fmt.Errorf("pty: invalid size %dx%d", cols, rows)
	}

	p := a.process

	p.mu.Lock()
	defer p.mu.Unlock()

	cols, rows = bound(cols, rows)

	return p.resize(cols, rows)
}

// Snapshot returns the screen as it was when this attachment was created.
// Everything Output yields happened after it.
func (a *Attachment) Snapshot() Snapshot { return a.snapshot }

// Output yields terminal output and resize events until the attachment ends,
// then closes. Check Err afterwards to learn why it ended.
func (a *Attachment) Output() <-chan Event { return a.ch }

// Err reports why the attachment ended. It is only meaningful once Output has
// closed. A nil result means the process exited or the client detached.
func (a *Attachment) Err() error {
	<-a.done
	return a.err
}

// Detach unsubscribes. It is safe to call more than once.
func (a *Attachment) Detach() {
	p := a.process

	p.mu.Lock()
	if p.attached != nil {
		delete(p.attached, a)
	}
	p.mu.Unlock()

	a.finish(nil)
}

// finish closes the attachment exactly once. Callers holding p.mu must not
// block here — closing channels is non-blocking, so they do not.
func (a *Attachment) finish(err error) {
	a.once.Do(func() {
		a.err = err
		close(a.ch)
		close(a.done)
	})
}
