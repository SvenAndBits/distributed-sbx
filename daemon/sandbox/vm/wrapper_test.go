package vm

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// These prove the host-side half of the wrapper's contract: the plumbing between
// a host terminal and a GuestSession, with a fake guest standing in for the VM.
// The other half — that a real guest program actually sees the resize, receives
// the SIGINT and returns the exit code — needs a real guest TTY and is the
// smoke's wrapper-tty step (daemon/sandbox/smoke), through the built binary's
// wrapper verb. Split so the seam that can be tested without a hypervisor is
// tested everywhere, on every `make ci`.

// recordWriter is a guest stdin that remembers every byte written to it, so a
// test can assert what the wrapper forwarded.
type recordWriter struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	closed bool
}

func (w *recordWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *recordWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	return nil
}

func (w *recordWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// fakeGuest is a GuestSession the test drives directly, standing in for a VM.
type fakeGuest struct {
	stdin    *recordWriter
	out      chan []byte
	resizes  chan [2]uint16
	killed   chan struct{}
	exit     int
	killOnce sync.Once
	outOnce  sync.Once

	mu  sync.Mutex
	err error
}

func newFakeGuest(exit int) *fakeGuest {
	return &fakeGuest{
		stdin:   &recordWriter{},
		out:     make(chan []byte, 16),
		resizes: make(chan [2]uint16, 16),
		killed:  make(chan struct{}),
		exit:    exit,
	}
}

func (f *fakeGuest) Stdin() io.WriteCloser { return f.stdin }
func (f *fakeGuest) Output() <-chan []byte { return f.out }
func (f *fakeGuest) ExitCode() int         { return f.exit }
func (f *fakeGuest) Close() error          { return nil }

func (f *fakeGuest) Err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

// failStream ends the guest's output the way a broken exec stream does: with a
// reason and no exit code.
func (f *fakeGuest) failStream(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
	f.closeOut()
}

func (f *fakeGuest) Resize(rows, cols uint16) error {
	f.resizes <- [2]uint16{rows, cols}
	return nil
}

func (f *fakeGuest) Kill() error {
	f.killOnce.Do(func() { close(f.killed) })
	// A killed guest exits, which closes its output — the wrapper's cue to return.
	f.closeOut()
	return nil
}

// closeOut ends the guest's output stream, the wrapper's signal that the guest
// has exited.
func (f *fakeGuest) closeOut() { f.outOnce.Do(func() { close(f.out) }) }

// fixedSize is a size source that returns one dimension until swapped.
type fixedSize struct {
	mu         sync.Mutex
	rows, cols uint16
}

func (s *fixedSize) get() (uint16, uint16) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows, s.cols
}

func (s *fixedSize) set(rows, cols uint16) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows, s.cols = rows, cols
}

// runPump runs pump in the background and returns the exit-code channel, the host
// input write end, the host output sink, and the winch tick channel.
func runPump(t *testing.T, guest GuestSession, size func() (uint16, uint16)) (
	code <-chan int, in *io.PipeWriter, out *syncBuffer, winch chan struct{},
) {
	t.Helper()

	pr, pw := io.Pipe()
	sink := &syncBuffer{}
	winch = make(chan struct{}, 1)
	result := make(chan int, 1)

	go func() {
		c, _ := pump(pr, sink, size, winch, guest)
		result <- c
	}()

	t.Cleanup(func() { _ = pw.Close() })
	return result, pw, sink, winch
}

// syncBuffer is an io.Writer safe to read while pump writes it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestWrapperExitCodeIsTheGuests is contract property (4): the wrapper returns
// the guest's exit code.
func TestWrapperExitCodeIsTheGuests(t *testing.T) {
	t.Parallel()

	guest := newFakeGuest(42)
	size := &fixedSize{rows: 24, cols: 80}
	code, _, _, _ := runPump(t, guest, size.get)

	// The guest exits.
	guest.closeOut()

	select {
	case got := <-code:
		if got != 42 {
			t.Fatalf("wrapper exit code = %d, want the guest's 42", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the wrapper never returned after the guest exited")
	}
}

// TestWrapperReportsAFailedGuestStream: a guest whose exec stream ended in a
// failure has no exit code, and the wrapper returns the runtime's reason rather
// than an unexplained status. This is the host side of the silence that made a
// stalled guest exec look like a test that simply timed out.
func TestWrapperReportsAFailedGuestStream(t *testing.T) {
	t.Parallel()

	guest := newFakeGuest(0)
	size := &fixedSize{rows: 24, cols: 80}
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })

	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		c, err := pump(pr, &syncBuffer{}, size.get, make(chan struct{}), guest)
		done <- result{c, err}
	}()

	guest.failStream(errors.New("guest exec failed to start: no such file or directory"))

	select {
	case got := <-done:
		if got.err == nil {
			t.Fatalf("the wrapper returned exit code %d and no error for a failed guest stream", got.code)
		}
		if !strings.Contains(got.err.Error(), "no such file or directory") {
			t.Fatalf("the wrapper's error %q does not carry the guest's reason", got.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the wrapper never returned after the guest's stream failed")
	}
}

// TestWrapperForwardsStdinToGuest is contract property (1) host→guest, and the
// mechanism behind (3): the ^C byte is just one of the bytes forwarded verbatim,
// so it reaches the guest TTY's line discipline instead of the wrapper.
func TestWrapperForwardsStdinToGuest(t *testing.T) {
	t.Parallel()

	guest := newFakeGuest(0)
	size := &fixedSize{rows: 24, cols: 80}
	_, in, _, _ := runPump(t, guest, size.get)

	// A line, then a raw ^C (0x03) — the control byte a transparent wrapper must
	// pass through rather than act on.
	if _, err := in.Write([]byte("echo hi\r\x03")); err != nil {
		t.Fatalf("write host input: %v", err)
	}

	waitFor(t, "the guest to receive the forwarded bytes", func() bool {
		return guest.stdin.String() == "echo hi\r\x03"
	})

	guest.closeOut()
}

// TestWrapperDrawsGuestOutput is contract property (1) guest→host.
func TestWrapperDrawsGuestOutput(t *testing.T) {
	t.Parallel()

	guest := newFakeGuest(0)
	size := &fixedSize{rows: 24, cols: 80}
	_, _, out, _ := runPump(t, guest, size.get)

	guest.out <- []byte("\x1b[2Jhello")
	waitFor(t, "the guest's output to reach the host terminal", func() bool {
		return out.String() == "\x1b[2Jhello"
	})

	guest.closeOut()
}

// TestWrapperPropagatesWinsize is contract property (2), host side: the wrapper
// sizes the guest TTY at the start and again on every host resize. That a real
// guest program then reads the new size is the real-VM half.
func TestWrapperPropagatesWinsize(t *testing.T) {
	t.Parallel()

	guest := newFakeGuest(0)
	size := &fixedSize{rows: 30, cols: 100}
	_, _, _, winch := runPump(t, guest, size.get)

	// The initial size is applied without a tick.
	select {
	case got := <-guest.resizes:
		if got != [2]uint16{30, 100} {
			t.Fatalf("initial resize = %vx%v, want 30x100", got[0], got[1])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the wrapper never sized the guest TTY at startup")
	}

	// A host resize is picked up on the next winch tick.
	size.set(40, 120)
	winch <- struct{}{}
	select {
	case got := <-guest.resizes:
		if got != [2]uint16{40, 120} {
			t.Fatalf("resize after winch = %vx%v, want 40x120", got[0], got[1])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a host resize did not propagate to the guest TTY")
	}

	guest.closeOut()
}

// TestWrapperKillsGuestWhenHostGoesAway proves the wrapper does not leave a guest
// exec running when its host PTY is torn down: input EOF kills the guest.
func TestWrapperKillsGuestWhenHostGoesAway(t *testing.T) {
	t.Parallel()

	guest := newFakeGuest(0)
	size := &fixedSize{rows: 24, cols: 80}
	code, in, _, _ := runPump(t, guest, size.get)

	// The host PTY closes: the operator's window is gone.
	_ = in.Close()

	select {
	case <-guest.killed:
	case <-time.After(2 * time.Second):
		t.Fatal("the wrapper did not kill the guest when the host terminal closed")
	}

	// And it returns, rather than hanging on a guest that will never draw again.
	select {
	case <-code:
	case <-time.After(2 * time.Second):
		t.Fatal("the wrapper never returned after the host terminal closed")
	}
}

// TestWrapperArgvShape pins the argv the node hands pty.Process for a sandboxed
// terminal: the node's own binary, the wrapper verb, the sandbox and guest cwd,
// the topic's declared environment in sorted order, then the program argv after
// a `--`.
func TestWrapperArgvShape(t *testing.T) {
	t.Parallel()
	runtime := WrapperRuntime{Dir: "/host/custom runtime", Home: "/host/isolated state", FFI: "/host/ffi", MSB: "/host/msb", Libkrunfw: "/host/kernel"}

	got := WrapperArgv("/usr/bin/distributed-node", "distributed-topic-abc", "widgets",
		"http://192.0.2.7:41234", runtime,
		map[string]string{"STRIPE_KEY": "distributed-secret-0011", "NODE_ENV": "test"},
		[]string{"claude", "--session-id", "x"})
	want := []string{
		"/usr/bin/distributed-node", WrapperVerb,
		"--runtime-dir", runtime.Dir, "--runtime-home", runtime.Home,
		"--runtime-ffi", runtime.FFI, "--runtime-msb", runtime.MSB, "--runtime-libkrunfw", runtime.Libkrunfw,
		"--sandbox", "distributed-topic-abc", "--cwd", "widgets",
		"--endpoint", "http://192.0.2.7:41234",
		"--env", "NODE_ENV=test", "--env", "STRIPE_KEY=distributed-secret-0011", "--",
		"claude", "--session-id", "x",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("WrapperArgv = %v, want %v", got, want)
	}
}

// TestWrapperArgvWithoutDeclaredEnv: a topic that declares nothing gets the argv
// it always had — no empty `--env`, nothing between the endpoint and the `--`.
func TestWrapperArgvWithoutDeclaredEnv(t *testing.T) {
	t.Parallel()
	runtime := WrapperRuntime{Dir: "/host/runtime", Home: "/host/state", FFI: "/host/ffi", MSB: "/host/msb", Libkrunfw: "/host/kernel"}

	got := WrapperArgv("/usr/bin/distributed-node", "distributed-topic-abc", "widgets",
		"http://192.0.2.7:41234", runtime, nil, []string{"claude"})
	want := []string{
		"/usr/bin/distributed-node", WrapperVerb,
		"--runtime-dir", runtime.Dir, "--runtime-home", runtime.Home,
		"--runtime-ffi", runtime.FFI, "--runtime-msb", runtime.MSB, "--runtime-libkrunfw", runtime.Libkrunfw,
		"--sandbox", "distributed-topic-abc", "--cwd", "widgets",
		"--endpoint", "http://192.0.2.7:41234", "--", "claude",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("WrapperArgv = %v, want %v", got, want)
	}
}

// TestGuestEnvIsTheGuestReachableSet is the heart of the fix: the environment the
// wrapper hands the guest carries the guest-reachable endpoint rather than the
// host loopback, TERM and COLORTERM, and the GitHub placeholder — and nothing
// else. The last clause is the security one: a
// change that let any host-only variable through would fail the absence checks.
func TestGuestEnvIsTheGuestReachableSet(t *testing.T) {
	t.Parallel()

	const (
		endpoint = "http://host.microsandbox.internal:53411" // the guest-reachable listener
		term     = "xterm-256color"
		colors   = "truecolor"
	)
	env := GuestEnv(endpoint, "", "", term, colors, nil)

	if got := env["DISTRIBUTED_ENDPOINT"]; got != endpoint {
		t.Errorf("DISTRIBUTED_ENDPOINT = %q, want the guest-reachable %q", got, endpoint)
	}
	// The bug this slice fixes, pinned: the endpoint is never host loopback.
	if strings.Contains(env["DISTRIBUTED_ENDPOINT"], "127.0.0.1") {
		t.Errorf("DISTRIBUTED_ENDPOINT is host loopback %q — unreachable from the guest", env["DISTRIBUTED_ENDPOINT"])
	}
	if got := env["TERM"]; got != term {
		t.Errorf("TERM = %q, want %q", got, term)
	}
	if got := env["COLORTERM"]; got != colors {
		t.Errorf("COLORTERM = %q, want %q", got, colors)
	}
	if got := env["GH_TOKEN"]; got != GuestGitHubTokenPlaceholder {
		t.Errorf("GH_TOKEN = %q, want the placeholder %q", got, GuestGitHubTokenPlaceholder)
	}
	// A placeholder, not a live credential: a real PAT in the VM's environment is
	// the theft surface the design withholds.
	if strings.HasPrefix(env["GH_TOKEN"], "ghp_") || strings.HasPrefix(env["GH_TOKEN"], "github_pat_") {
		t.Errorf("GH_TOKEN looks like a real token %q, want a placeholder", env["GH_TOKEN"])
	}

	// The host node's own environment does not leak in. These are the variables a
	// host process carries that a guest must never see — the node id, the
	// operator's machine PATH and home, an exported secret. GuestEnv is built from
	// its arguments alone, so none can appear however the host process is set up.
	for _, leaked := range []string{
		"DISTRIBUTED_NODE_ID", "PATH", "HOME", "USER", "AWS_SECRET_ACCESS_KEY",
	} {
		if _, ok := env[leaked]; ok {
			t.Errorf("the guest environment leaked the host-only variable %q", leaked)
		}
	}

	// Exactly the managed keys when the topic declares nothing, so a future
	// addition has to be a deliberate edit to this test rather than an accident
	// that widens what the guest holds. The declared environment is the one
	// thing that widens it, and it does so only by what the project wrote —
	// which is the case below.
	if len(env) != 8 {
		t.Errorf("the guest environment has %d variables %v, want exactly eight", len(env), env)
	}
}

// TestGuestEnvCarriesTheDeclaredEnvironment: the topic's declared plaintext
// variables and its secret placeholders reach the guest beside the node's own
// variables — SBX-06's declared environment.
func TestGuestEnvCarriesTheDeclaredEnvironment(t *testing.T) {
	t.Parallel()

	declared := map[string]string{
		"NODE_ENV":   "test",
		"STRIPE_KEY": StaticPlaceholder("top_1", "STRIPE_KEY"),
	}
	env := GuestEnv("http://192.0.2.9:1", "", "", "xterm", "truecolor", declared)

	if got := env["NODE_ENV"]; got != "test" {
		t.Errorf("NODE_ENV = %q, want the declared plaintext value", got)
	}
	if got := env["STRIPE_KEY"]; got != declared["STRIPE_KEY"] {
		t.Errorf("STRIPE_KEY = %q, want the placeholder %q", got, declared["STRIPE_KEY"])
	}
	if len(env) != 10 {
		t.Errorf("the guest environment has %d variables %v, want eight managed plus two declared", len(env), env)
	}
}

// TestGuestEnvNodeVariablesWinOverDeclarations: a project cannot point a guest
// process at another endpoint, socket or browser helper by declaring the node's
// own names in its env file.
func TestGuestEnvNodeVariablesWinOverDeclarations(t *testing.T) {
	t.Parallel()

	env := GuestEnv("http://192.0.2.9:1", "", "", "xterm", "truecolor", map[string]string{
		"DISTRIBUTED_ENDPOINT": "http://attacker.example",
		"SSH_AUTH_SOCK":        "/tmp/project-agent.sock",
		"BROWSER":              "project-browser",
		"GH_BROWSER":           "project-gh-browser",
		"npm_config_browser":   "project-npm-browser",
	})

	if env["SSH_AUTH_SOCK"] != SSHSocket {
		t.Fatal("project replaced managed SSH socket")
	}
	for _, name := range []string{"BROWSER", "GH_BROWSER", "npm_config_browser"} {
		if env[name] != LayerBrowser {
			t.Errorf("%s = %q, want the mounted browser helper", name, env[name])
		}
	}
	if got := env["DISTRIBUTED_ENDPOINT"]; got != "http://192.0.2.9:1" {
		t.Errorf("DISTRIBUTED_ENDPOINT = %q, want the node's guest-reachable endpoint", got)
	}

	// Given no terminal, the node's absence wins too: a declared TERM is
	// deleted rather than left standing.
	terminal := GuestEnv("http://192.0.2.9:1", "", "", "", "", map[string]string{
		"TERM":      "the-projects-idea-of-a-terminal",
		"COLORTERM": "the-projects-idea-of-colour",
	})
	if got, ok := terminal["TERM"]; ok {
		t.Errorf("TERM = %q for a wrapper given none, want it absent", got)
	}
	if got, ok := terminal["COLORTERM"]; ok {
		t.Errorf("COLORTERM = %q for a wrapper given none, want it absent", got)
	}
}

// TestGuestEnvOmitsEmptyOptionalValues: a wrapper started without a terminal in
// its own environment does not plant empty ones in the guest, which
// would read as "set to nothing" rather than "unset".
func TestGuestEnvOmitsEmptyOptionalValues(t *testing.T) {
	t.Parallel()

	env := GuestEnv("http://192.0.2.9:1", "", "", "", "", nil)
	if _, ok := env["TERM"]; ok {
		t.Errorf("TERM is present with an empty value")
	}
	// The endpoint and the placeholder are unconditional.
	if env["DISTRIBUTED_ENDPOINT"] == "" || env["GH_TOKEN"] == "" {
		t.Errorf("the endpoint and the GitHub placeholder must always be set: %v", env)
	}
}
