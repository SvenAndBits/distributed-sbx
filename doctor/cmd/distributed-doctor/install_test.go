package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/vt"

	"github.com/SvenAndBits/distributed-sbx/doctor/ask"
	"github.com/SvenAndBits/distributed-sbx/doctor/wizard"
)

// The wizard asks, so with nobody to ask it refuses before it looks at
// anything, and says why.
func TestInstallNeedsATerminal(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code, err := runWith(t.Context(), testMachine(), []string{"install"}, &stdout, &stderr, strings.NewReader(""))
	if err == nil || err.Error() != "install needs a terminal" {
		t.Fatalf("install with no terminal: %v", err)
	}
	if code != exitTrouble {
		t.Errorf("exit %d, want %d", code, exitTrouble)
	}
	if stdout.Len() != 0 {
		t.Errorf("it wrote %q", stdout.String())
	}
}

// The review's answer starts as install while nothing blocks it and as quit
// while something does, so Enter on a blocked review quits; what the operator
// picks is the answer from then on.
func TestTheReviewStartsOnWhatItAllows(t *testing.T) {
	why := ""
	install := &choice{blocked: func() string { return why }}
	if !install.Get() {
		t.Error("an allowed review starts on quit")
	}

	why = "This machine has no TPM2."
	if install.Get() {
		t.Error("a blocked review starts on install")
	}

	install.Set(true)
	if !install.Get() {
		t.Error("the operator's pick is not the answer")
	}
}

// The review's relay row has a *, which a Note would read as bold.
func TestTheReviewIsShownAsItIs(t *testing.T) {
	if got := literal("relay  https://*.relay_x `a` \\"); got != "relay  https://\\*.relay\\_x \\`a\\` \\\\" {
		t.Errorf("literal gives %q", got)
	}
}

// A terminal the install form draws on and is typed at: the repository's own
// VT emulator, which answers the form's terminal queries on the same pipe the
// keys go down, as a terminal does.
type screen struct {
	mu    sync.Mutex
	vt    *vt.Emulator
	drawn chan struct{}
}

func newScreen() *screen {
	return &screen{vt: vt.NewEmulator(formCols, formRows), drawn: make(chan struct{}, 1)}
}

// The size the form is drawn at, which a pipe has none of.
const (
	formCols = 100
	formRows = 40
)

func (s *screen) Write(p []byte) (int, error) {
	// A terminal's line discipline turns each newline into a carriage return
	// and a newline, and the program draws relying on it; a pipe does not.
	s.mu.Lock()
	_, err := s.vt.Write(bytes.ReplaceAll(p, []byte("\n"), []byte("\r\n")))
	s.mu.Unlock()
	select {
	case s.drawn <- struct{}{}:
	default:
	}
	if err != nil {
		return 0, err //nolint:wrapcheck // the emulator's own
	}

	return len(p), nil
}

func (s *screen) Read(p []byte) (int, error) { return s.vt.Read(p) } //nolint:wrapcheck // the emulator's own

func (s *screen) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.vt.String()
}

// shows waits for the screen to show this, as the form draws.
func (s *screen) shows(t *testing.T, text string) string {
	t.Helper()

	deadline := time.After(drawTimeout)
	for {
		if now := s.text(); strings.Contains(now, text) {
			return now
		}
		select {
		case <-s.drawn:
		case <-deadline:
			t.Fatalf("the form did not draw %q:\n%s", text, s.text())
		}
	}
}

// press types keys, as a person at the keyboard would.
func (s *screen) press(t *testing.T, keys string) {
	t.Helper()

	if _, err := io.WriteString(s.vt.InputPipe(), keys); err != nil {
		t.Fatal(err)
	}
}

// drawTimeout is how long the form has to draw its next step.
const drawTimeout = 15 * time.Second

// The review is drawn in a goroutine of huh's while the answers are written on
// its main one as keys arrive. Run under -race, this walks the form to the
// review with the keyboard and reads it, which is the path those two meet on.
func TestTheFormReachesTheReviewItDraws(t *testing.T) {
	w := wizard.Machine{SystemHome: "/var/lib/distributed", GH: true, TPM: true, AppAvailable: true, UserManager: true}
	a := wizard.New(w)
	a.Password, a.Again = "hunter2", "hunter2"
	s, stopped := startForm(w, a)

	for _, step := range []struct{ question, keys string }{
		{"What should this machine run?", "\r"},
		{"Who reaches this hub?", "\r"},
		{"Choose the hub's password", "\r\r"},
		{"Relay for topic apps", "\r"},
		{"Run the node as", "\r"},
		{"Where do checkouts go?", "\r"},
		{"Start the node when the machine boots?", "\r"},
	} {
		s.shows(t, step.question)
		s.press(t, step.keys)
	}

	review := s.shows(t, "start at boot")
	for _, want := range []string{"This will:", "system service, only this machine", "http://*.proxy.distributed.localhost:29300", "Install"} {
		if !strings.Contains(review, want) {
			t.Errorf("the review has no %q:\n%s", want, review)
		}
	}

	s.stop(t, stopped)
}

// Choosing who reaches the hub moves the relay's answer, and the relay's
// question is drawn with its options, on that answer.
func TestTheFormsRelayFollowsWhoReachesTheHub(t *testing.T) {
	w := wizard.Machine{SystemHome: "/var/lib/distributed", GH: true, TPM: true, AppAvailable: true, UserManager: true}
	a := wizard.New(w)
	a.PublicURL, a.Origin = "https://hub.example.com", "https://app.example.com"
	a.Password, a.Again = "hunter2", "hunter2"
	s, stopped := startForm(w, a)

	for _, step := range []struct{ question, keys string }{
		{"What should this machine run?", "\r"},
		{"Who reaches this hub?", "\x1b[B\r"},
		{"Hub address", "\r\r"},
		{"Choose the hub's password", "\r\r"},
	} {
		s.shows(t, step.question)
		s.press(t, step.keys)
	}

	relay := s.shows(t, "Relay for topic apps")
	if !strings.Contains(relay, "> Public") {
		t.Errorf("the relay is not on Public for a hub others reach:\n%s", relay)
	}

	s.stop(t, stopped)
}

// startForm draws the install form on a screen of its own, and answers what
// it ends with.
func startForm(w wizard.Machine, a *wizard.Answers) (*screen, <-chan error) {
	install := &choice{blocked: func() string { return wizard.Blocked(w, a) }}
	// A pipe has no size to ask, so the program is told the screen's.
	form := installForm(w, a, "7.15.0", install).WithProgramOptions(tea.WithWindowSize(formCols, formRows))

	s := newScreen()
	stopped := make(chan error, 1)
	go func() { stopped <- ask.Run(form, s, s) }()

	return s, stopped
}

// stop presses Ctrl-C and waits for the form to end on it.
func (s *screen) stop(t *testing.T, stopped <-chan error) {
	t.Helper()

	s.press(t, "\x03")
	select {
	case err := <-stopped:
		if !errors.Is(err, ask.ErrStopped) {
			t.Errorf("Ctrl-C: %v", err)
		}
	case <-time.After(drawTimeout):
		t.Fatal("the form did not stop on Ctrl-C")
	}
}
