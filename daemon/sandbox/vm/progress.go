package vm

import (
	"fmt"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The phases a preparation moves through, in the order it moves through them.
// They are the strings the hub's phased topic state shows, so they read as
// prose rather than as identifiers.
const (
	// PhaseChecking is the strict image contract: before anything is filled in,
	// the base image is checked for the userland distributed-sbx's layer sits on top
	// of. A missing requirement fails the preparation here, naming what is absent.
	PhaseChecking = "checking the image"
	// PhaseCloning is the fresh clone of the repository inside the VM.
	PhaseCloning = "cloning"
	// PhaseSSH applies the captured public SSH configuration before project setup.
	PhaseSSH        = "configuring SSH access and signing"
	PhaseRelayTrust = "installing relay trust"
	// PhaseTools links the node's own guest commands onto the PATH and points
	// the guest Docker CLI at the credential helper, before project setup runs.
	PhaseTools = "installing the guest tools"
	// PhaseHarness installs the guest's copy of the harness wiring — the opencode
	// plugin into the guest's own config directory — after the clone and setup.
	PhaseHarness = "installing the harness"

	// The three phases a soft reset moves through. A restart fills nothing in —
	// the disk already holds the clone and the setup — so it reports its own
	// work rather than a preparation's.
	//
	// PhaseStopping is the running VM being stopped; the snapshot needs it down.
	PhaseStopping = "stopping the VM"
	// PhaseSnapshotting writes the stopped VM's disk to the topic's snapshot.
	PhaseSnapshotting = "snapshotting the disk"
	// PhaseBooting boots the replacement VM from that snapshot.
	PhaseBooting = "booting from the snapshot"
)

// SetupPhase names the setup command being run, counting from one, the way the
// operator reads it: `setup 2/5: pnpm install`.
func SetupPhase(step, of int, command string) string {
	return fmt.Sprintf("setup %d/%d: %s", step, of, command)
}

// Progress is one thing a caller is told about a preparation in flight: which
// phase it is in, and — when the phase produced any — a chunk of what the guest
// wrote while in it.
//
// The contract is deliberately this dumb. Everything that turns it into a topic
// state, a step list or a badge is the caller's, and a richer type here would be
// a second place to change when that display changes.
type Progress struct {
	// Phase is one of the constants above or a SetupPhase string.
	Phase string
	// Output is a chunk of the phase's stdout or stderr, empty on the report
	// that announces the phase.
	Output string
	// Notice, when set, is a condition the operator is told about that failed
	// nothing, such as a malformed guest document moved aside. Phase and Output
	// are then empty. The caller adds the topic.
	Notice *protocol.Notice
}

// ProgressFunc receives every Progress a preparation produces, on the goroutine
// running the preparation. A nil ProgressFunc is allowed and means nobody is
// watching.
type ProgressFunc func(Progress)

// tailBytes bounds both what one Progress carries and how much of a failing
// command's output its error quotes. Enough to see a stack trace's last frames,
// small enough to sit in a report the hub forwards and a dialog renders.
const tailBytes = 4096

// tail keeps the last tailBytes of a stream. Output from a setup command is
// unbounded — a package install writes megabytes — and what anybody reads is
// the end of it.
type tail struct {
	buf []byte
}

func (t *tail) add(chunk []byte) {
	t.buf = append(t.buf, chunk...)
	if len(t.buf) > tailBytes {
		t.buf = t.buf[len(t.buf)-tailBytes:]
	}
}

func (t *tail) String() string { return string(t.buf) }

// bound trims a chunk to the last tailBytes, so a single enormous write does not
// travel to the caller whole.
func bound(chunk []byte) string {
	if len(chunk) > tailBytes {
		chunk = chunk[len(chunk)-tailBytes:]
	}
	return string(chunk)
}

// report sends one Progress, if anybody is listening.
func (r ProgressFunc) report(phase, output string) {
	if r == nil {
		return
	}
	r(Progress{Phase: phase, Output: output})
}

// notice sends one Notice, if anybody is listening.
func (r ProgressFunc) notice(notice protocol.Notice) {
	if r == nil {
		return
	}
	r(Progress{Notice: &notice})
}

// quote renders a failing command's output for an error message, on one line
// when it is one line, so `setup 2/2: false failed` does not become a paragraph.
func quote(output string) string {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return "no output"
	}
	return trimmed
}
