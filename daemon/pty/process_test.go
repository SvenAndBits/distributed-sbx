package pty_test

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
)

// These tests drive real processes on real PTYs. Nothing here is mocked: the
// behaviour that matters — echo, sizing, exit status, fan-out — only exists
// once a kernel PTY is involved.

const testTimeout = 10 * time.Second

func start(t *testing.T, argv ...string) *pty.Process {
	t.Helper()

	s, err := pty.Start(pty.Spec{Argv: argv, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start %v: %v", argv, err)
	}
	t.Cleanup(func() { _ = s.Close() })

	return s
}

// startAttached is start for a program whose first bytes matter: it is watching
// before the program can draw, rather than from whenever the test got round to
// attaching.
func startAttached(t *testing.T, argv ...string) (*pty.Process, *pty.Attachment) {
	t.Helper()

	s, a, err := pty.StartAttached(pty.Spec{Argv: argv, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start %v: %v", argv, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	t.Cleanup(a.Detach)

	return s, a
}

// drain accumulates an attachment's output across successive waits, so a test
// can assert on something it has already consumed.
type drain struct {
	a    *pty.Attachment
	seen strings.Builder
}

func newDrain(a *pty.Attachment) *drain { return &drain{a: a} }

// waitFor blocks until everything seen so far contains want, then returns it.
func (d *drain) waitFor(t *testing.T, want string) string {
	t.Helper()

	return d.waitUntil(t, strconv.Quote(want), func(seen string) bool {
		return strings.Contains(seen, want)
	})
}

// waitForMatch blocks until everything seen so far matches want.
//
// What a substring cannot say is where the thing being waited for ends. A PTY
// delivers what a process wrote in whatever chunks it likes, so waiting for a
// prefix can return before the rest of the line exists — which is a race for
// any caller that then reads whole lines out of what it was handed.
func (d *drain) waitForMatch(t *testing.T, want *regexp.Regexp) string {
	t.Helper()

	return d.waitUntil(t, want.String(), want.MatchString)
}

// waitUntil reads output until done is satisfied by everything seen so far.
func (d *drain) waitUntil(t *testing.T, what string, done func(seen string) bool) string {
	t.Helper()

	deadline := time.After(testTimeout)

	for !done(d.seen.String()) {
		select {
		case event, ok := <-d.a.Output():
			if !ok {
				t.Fatalf("output closed before seeing %s; saw %q (err: %v)", what, d.seen.String(), d.a.Err())
			}
			d.seen.Write(event.Data)
		case <-deadline:
			t.Fatalf("timed out waiting for %s; saw %q", what, d.seen.String())
		}
	}

	return d.seen.String()
}

func TestInputIsEchoedBackThroughThePTY(t *testing.T) {
	s := start(t, "cat")
	a := s.Attach()
	defer a.Detach()

	if _, err := s.Write([]byte("hello\n")); err != nil {
		t.Fatalf("write: %v", err)
	}

	// A PTY in canonical mode echoes input, and cat then writes it back, so
	// "hello" must arrive twice.
	newDrain(a).waitFor(t, "hello\r\nhello\r\n")
}

// A harness asks the terminal about itself before it draws anything — which
// terminal is this, where is the cursor — and waits for the answer. Here the
// terminal is the daemon's own emulator, so the daemon is the only thing that
// can answer. A terminal that does not stops dead at the first question: the
// harness waits for a reply that never comes, and the emulator waits for
// someone to take the reply it has already written.
func TestTheEmulatorAnswersWhatTheProcessAsksTheTerminal(t *testing.T) {
	// As a harness does: raw, so the reply arrives as it is written rather than
	// waiting for a line the terminal will never send, and unechoed, so what
	// lands on the screen is what the process read back and printed rather than
	// the reply going past on its way in.
	// Watching from before it starts, because it draws the moment it does and
	// exits when it is finished: an attachment made afterwards can miss the lot.
	// Nine bytes, which is the whole of `CSI ? 62 ; 22 c`: a count that is short
	// reads half an answer and one that is long waits for a terminal that has
	// finished talking. `daemon/pty/answers_test.go` is where the reply itself
	// is pinned, and why it says what it says.
	_, a := startAttached(t, "sh", "-c", `stty -echo -icanon min 1 time 0; printf '\033[c'; printf 'ANSWER=%s' "$(head -c 9 | tr -dc '0-9;?')"; printf ' AND ON'`)

	// What it reports is asserted next door; that it reported it, to the
	// process, through a real PTY, is what this one is for.
	newDrain(a).waitFor(t, "ANSWER=?62;22 AND ON")
}

func TestProcessSeesTheConfiguredSize(t *testing.T) {
	// Attached from the start. `stty size` prints once and the shell exits, so
	// an attachment made after the process was handed back races that one write
	// — and losing is not a slow failure but an immediate one, the output
	// closing with nothing ever having been in it.
	s, a, err := pty.StartAttached(pty.Spec{
		Argv: []string{"sh", "-c", "stty size"},
		Cols: 100,
		Rows: 42,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	defer a.Detach()

	newDrain(a).waitFor(t, "42 100")
}

func TestResizeReachesTheProcess(t *testing.T) {
	// Re-running stty after a resize is the only way to observe that the
	// kernel actually applied it.
	s := start(t, "sh", "-c", "read _; stty size")
	a := s.Attach()
	defer a.Detach()

	if err := a.Propose(120, 50); err != nil {
		t.Fatalf("resize: %v", err)
	}
	if _, err := s.Write([]byte("\n")); err != nil {
		t.Fatalf("write: %v", err)
	}

	newDrain(a).waitFor(t, "50 120")

	if cols, rows := s.Size(); cols != 120 || rows != 50 {
		t.Errorf("Size() = %dx%d, want 120x50", cols, rows)
	}
}

// Two viewers, two window sizes, one screen. The last one to say wins.
//
// There was a rule here that fitted the process to the smallest window watching
// it, so that a phone could not wrap a desktop's screen past its edge. It cost
// more than it bought: a window nobody was looking at held the size down, and a
// resize that quietly did not take is a fault with no visible cause.
func TestTheProcessTakesTheSizeItWasToldLast(t *testing.T) {
	s := start(t, "cat")

	desktop := s.Attach()
	defer desktop.Detach()

	if err := desktop.Propose(200, 60); err != nil {
		t.Fatalf("propose desktop: %v", err)
	}
	if cols, rows := s.Size(); cols != 200 || rows != 60 {
		t.Fatalf("with one viewer, size = %dx%d, want 200x60", cols, rows)
	}

	phone := s.Attach()

	if err := phone.Propose(40, 20); err != nil {
		t.Fatalf("propose phone: %v", err)
	}
	if cols, rows := s.Size(); cols != 40 || rows != 20 {
		t.Errorf("after the phone said its size, size = %dx%d, want 40x20", cols, rows)
	}

	// And the desktop takes it back by saying so, immediately, rather than
	// waiting for the phone to go away.
	if err := desktop.Propose(300, 80); err != nil {
		t.Fatalf("propose desktop again: %v", err)
	}
	if cols, rows := s.Size(); cols != 300 || rows != 80 {
		t.Errorf("after the desktop grew, size = %dx%d, want 300x80", cols, rows)
	}

	// A viewer leaving changes nothing. The process is still drawing on the
	// screen it was given, and there is nobody to grow it back for.
	phone.Detach()

	if cols, rows := s.Size(); cols != 300 || rows != 80 {
		t.Errorf("after a viewer left, size = %dx%d, want 300x80", cols, rows)
	}
}

// The size a process emulates is whatever attached to it last said, and every
// cell of it is memory this process holds and renders into a snapshot. A client
// asking for a terminal no display could be gets the largest one there is.
func TestAWindowLargerThanAnyDisplayIsHeldToTheLimit(t *testing.T) {
	s := start(t, "cat")

	a := s.Attach()
	defer a.Detach()

	if err := a.Propose(65535, 65535); err != nil {
		t.Fatalf("propose: %v", err)
	}

	if cols, rows := s.Size(); cols != pty.MaxCols || rows != pty.MaxRows {
		t.Errorf("size = %dx%d, want %dx%d", cols, rows, pty.MaxCols, pty.MaxRows)
	}

	after := s.Attach()
	defer after.Detach()

	// Rendered at the cap, a blank screen costs a few bytes per line; at the
	// size proposed it would be four billion cells.
	if got, ceiling := len(after.Snapshot().Data), int(pty.MaxCols)*int(pty.MaxRows); got > ceiling {
		t.Errorf("snapshot = %d bytes, want no more than %d", got, ceiling)
	}
}

func TestAWindowKeepsEnoughColumnsForWideText(t *testing.T) {
	s := start(t, "cat")

	a := s.Attach()
	defer a.Detach()
	if err := a.Propose(1, 1); err != nil {
		t.Fatalf("propose: %v", err)
	}

	if cols, rows := s.Size(); cols != pty.MinCols || rows != 1 {
		t.Errorf("size = %dx%d, want %dx1", cols, rows, pty.MinCols)
	}
}

func TestEveryAttachmentSeesTheSameOutput(t *testing.T) {
	s := start(t, "sh", "-c", "read line; echo \"got:$line\"")

	first := s.Attach()
	defer first.Detach()
	second := s.Attach()
	defer second.Detach()

	if _, err := s.Write([]byte("ping\n")); err != nil {
		t.Fatalf("write: %v", err)
	}

	newDrain(first).waitFor(t, "got:ping")
	newDrain(second).waitFor(t, "got:ping")
}

func TestAttachmentStopsAtProcessExit(t *testing.T) {
	s := start(t, "sh", "-c", "exit 7")
	a := s.Attach()
	defer a.Detach()

	// Drain until the channel closes.
	deadline := time.After(testTimeout)
	for open := true; open; {
		select {
		case _, ok := <-a.Output():
			open = ok
		case <-deadline:
			t.Fatal("output did not close after process exit")
		}
	}

	if err := a.Err(); err != nil {
		t.Errorf("Err() = %v, want nil for a clean exit", err)
	}

	select {
	case <-s.Exited():
	case <-time.After(testTimeout):
		t.Fatal("Exited() never closed")
	}

	if got := s.ExitCode(); got != 7 {
		t.Errorf("ExitCode() = %d, want 7", got)
	}
}

func TestKilledProcessReportsSignalExitCode(t *testing.T) {
	s := start(t, "sleep", "60")

	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// 128+SIGKILL, the shell convention.
	if got := s.ExitCode(); got != 137 {
		t.Errorf("ExitCode() = %d, want 137 (128+SIGKILL)", got)
	}
}

func TestAttachingAfterExitYieldsAClosedAttachment(t *testing.T) {
	s := start(t, "sh", "-c", "exit 0")

	select {
	case <-s.Exited():
	case <-time.After(testTimeout):
		t.Fatal("process did not exit")
	}

	a := s.Attach()
	defer a.Detach()

	select {
	case _, ok := <-a.Output():
		if ok {
			t.Error("attachment after exit produced output")
		}
	case <-time.After(testTimeout):
		t.Fatal("attachment after exit never closed")
	}
}

func TestAttachingResizedAfterExitReflowsTheFinalSnapshot(t *testing.T) {
	s := start(t, "sh", "-c", "printf abcdefghi")

	select {
	case <-s.Exited():
	case <-time.After(testTimeout):
		t.Fatal("process did not exit")
	}

	a, err := s.AttachResized(4, 3)
	if err != nil {
		t.Fatalf("attach resized: %v", err)
	}
	defer a.Detach()

	snapshot := a.Snapshot()
	if snapshot.Cols != 4 || snapshot.Rows != 3 || !strings.Contains(snapshot.Data, "efgh") {
		t.Errorf("resized final snapshot = %#v, want 4x3 with the reflowed tail", snapshot)
	}
	resize := <-a.Output()
	if resize.Cols != 4 || resize.Rows != 3 || resize.Repaint == "" {
		t.Errorf("resize event = %#v, want a 4x3 repaint", resize)
	}
}

func TestDetachStopsDelivery(t *testing.T) {
	s := start(t, "cat")

	a := s.Attach()
	a.Detach()

	select {
	case _, ok := <-a.Output():
		if ok {
			t.Error("detached attachment produced output")
		}
	case <-time.After(testTimeout):
		t.Fatal("detached attachment never closed")
	}

	// Detaching twice must not panic.
	a.Detach()
}

func TestStartRejectsBadSpecs(t *testing.T) {
	tests := map[string]pty.Spec{
		"empty argv": {Cols: 80, Rows: 24},
		"zero cols":  {Argv: []string{"cat"}, Cols: 0, Rows: 24},
		"zero rows":  {Argv: []string{"cat"}, Cols: 80, Rows: 0},
	}

	for name, spec := range tests {
		t.Run(name, func(t *testing.T) {
			s, err := pty.Start(spec)
			if err == nil {
				_ = s.Close()
				t.Fatal("got nil error, want failure")
			}
		})
	}
}

func TestStartReportsMissingBinary(t *testing.T) {
	s, err := pty.Start(pty.Spec{
		Argv: []string{"definitely-not-a-real-binary-xyzzy"},
		Cols: 80,
		Rows: 24,
	})
	if err == nil {
		_ = s.Close()
		t.Fatal("got nil error, want failure for a missing binary")
	}
}

// Everything the program drew, including what it drew before anybody was
// looking.
//
// Start hands back a process that is already running, so a caller that attaches
// afterwards is racing the program's first write. What is lost that way is not
// recoverable from the attachment: the screen keeps a rendering of it, and a
// recorder wants the bytes.
//
// This catches a reversion only when it loses that race, which is a minority of
// runs — the deterministic half of the property is the test below.
func TestStartAttachedSeesTheFirstThingDrawn(t *testing.T) {
	_, a := startAttached(t, "sh", "-c", "printf 'the first thing'; sleep 30")

	newDrain(a).waitFor(t, "the first thing")
}

// And the reason it has to be attached from the start: one that subscribes
// afterwards is handed the screen as it stood, not the bytes that drew it.
//
// Deterministic, and without a sleep in it. The first attachment is what makes
// it so: waiting for the text there is proof the program has written before the
// second one subscribes, which is the ordering this is about.
func TestAttachingLaterMissesWhatWasAlreadyDrawn(t *testing.T) {
	s, first := startAttached(t, "sh", "-c", "printf 'drawn before anyone looked'; cat")

	newDrain(first).waitFor(t, "drawn before anyone looked")

	late := s.Attach()
	defer late.Detach()

	// In the snapshot, because that is where the screen keeps it.
	if !strings.Contains(late.Snapshot().Data, "drawn before anyone looked") {
		t.Errorf("snapshot = %q, want the screen to have it", late.Snapshot().Data)
	}

	// And not in the output, which is everything from here on. Proved against a
	// live attachment rather than a silent one: the same reader goes on to see
	// what the program writes next, so "nothing arrived" cannot be a subscriber
	// that was never registered.
	if _, err := s.Write([]byte("and this came after\n")); err != nil {
		t.Fatalf("write: %v", err)
	}

	seen := newDrain(late).waitFor(t, "and this came after")
	if strings.Contains(seen, "drawn before anyone looked") {
		t.Errorf("Output yielded %q, which Attach's contract says is already past", seen)
	}
}
