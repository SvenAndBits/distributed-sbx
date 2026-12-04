//go:build sandboxvm

package smoke

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/vt"
	creack "github.com/creack/pty"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The recordings and their golden grids, shared with daemon/pty's fidelity
// test.
const (
	fixtureDir  = "../../../testdata/terminal"
	fixtureCols = 100
	fixtureRows = 30
)

// terminalWait bounds how long a step waits for the guest to draw something.
const terminalWait = 60 * time.Second

// stepWrapperTTY is the guest PTY wrapper, run the way the node runs it: the
// sandbox-capable distributed-node re-invoked as its hidden wrapper verb, on a
// real host terminal, attached to the topic's VM. A terminal's process runs on
// the guest's kernel in the guest's filesystem and starts in the requested
// directory, a relative one rooted in the guest's home; the guest's exit code, a resize and the operator's ^C cross the
// boundary; recorded harness output survives the round trip byte for byte; and
// the listed shell the guest has is the one that runs, with a working line
// editor.
func stepWrapperTTY(t *testing.T, s *smoke) {
	t.Run("unsigned Settings identity", func(t *testing.T) {
		// A login terminal uses managed Git defaults without launch identity
		// overrides or an agent bridge, and can make an unsigned commit.
		term := s.wrap(t, "", fixtureRows, fixtureCols, "/bin/sh", "-lc",
			`set -eu; test "$(git config user.name)" = '`+unsignedCommitterName+`'; `+
				`test "$(git config user.email)" = '`+unsignedCommitterEmail+`'; `+
				`test "$(git config commit.gpgsign)" = false; `+
				`mkdir unsigned && git -C unsigned init -q && git -C unsigned commit --allow-empty -m unsigned; `+
				`test "$(git -C unsigned show -s --format='%an <%ae>|%cn <%ce>')" = '`+
				unsignedCommitterName+` <`+unsignedCommitterEmail+`>|`+unsignedCommitterName+` <`+unsignedCommitterEmail+`>'; `+
				`test "$(git -C unsigned show -s --format='%G?')" = N`)
		term.requireExit(t, 0)
	})

	t.Run("CA environment names the installed guest anchor", func(t *testing.T) {
		anchor := vm.GuestInterceptionCA
		s.must(t, "test -f "+anchor)
		present := s.wrapEnv(t, "", fixtureRows, fixtureCols, map[string]string{vm.CAGuestEnvVar: "/missing-ca"}, "sh", "-c", `test "$DISTRIBUTED_CA" = '`+anchor+`' && test -r "$DISTRIBUTED_CA"`)
		present.requireExit(t, 0)
	})

	t.Run("runs in the guest", func(t *testing.T) {
		mark := "terminal-live-" + filepath.Base(t.TempDir())
		guestPath := "/tmp/" + mark
		term := s.wrap(t, "", fixtureRows, fixtureCols, "sh", "-c",
			`printf 'user=%s\nhome=%s\n' "$(id -un)" "$HOME"; uname -s; mkdir -p "$HOME/`+mark+`" && echo home-writable; `+
				"echo "+mark+" > "+guestPath+"; cat "+guestPath)
		term.requireExit(t, 0)
		screen := term.String()

		// The identity and home the process reports are not this test
		// process's — which holds whoever the image runs its guest as.
		host, err := user.Current()
		if err != nil {
			t.Fatal(err)
		}
		guestUser, guestHome := field(screen, "user="), field(screen, "home=")
		if guestUser == "" || guestHome == "" {
			t.Fatalf("the terminal reported no identity: %q", screen)
		}
		if guestUser == host.Username && guestHome == host.HomeDir {
			t.Fatalf("the terminal reported this test process's own identity (%s, %s)", guestUser, guestHome)
		}
		for _, want := range []string{"home-writable", "Linux", mark} {
			if !strings.Contains(screen, want) {
				t.Fatalf("the terminal's screen lacks %q: %q", want, screen)
			}
		}
		if _, err := os.Stat(guestPath); err == nil {
			t.Fatalf("the guest's write %s appeared on the host", guestPath)
		}
	})

	t.Run("an absolute directory", func(t *testing.T) {
		s.must(t, "mkdir -p /root/widgets")
		term := s.wrap(t, "/root/widgets", 24, 80, "/bin/sh", "-l")
		term.press(t, "pwd\n")
		term.await(t, "/root/widgets")
		term.press(t, "exit\n")
		term.requireExit(t, 0)
	})

	// The node hands a relative directory — the checkout's base name, all a
	// host can know — and it has to be the directory the clone landed in, in
	// the guest's home, not one at the filesystem root.
	t.Run("a relative directory is the guest's home", func(t *testing.T) {
		term := s.wrap(t, cloneWorkDir, 24, 80, "/bin/sh", "-l")
		term.press(t, "pwd\n")
		term.await(t, s.cloneDir)
		if strings.Contains(term.String(), "\n/"+cloneWorkDir) {
			t.Fatalf("the shell started at /%s, not in the guest's home: %q", cloneWorkDir, term.String())
		}
		term.press(t, "exit\n")
		term.requireExit(t, 0)
	})

	t.Run("exit code", func(t *testing.T) {
		term := s.wrap(t, "", 24, 80, "sh", "-c", "exit 42")
		term.requireExit(t, 42)
	})

	t.Run("resize", func(t *testing.T) {
		term := s.wrap(t, "", 30, 100, "sh", "-c",
			`w() { stty size; }; trap w WINCH; trap 'exit 0' INT; echo READY; while :; do sleep 0.1; done`)
		term.await(t, "READY")
		// The host terminal resized: the kernel signals the wrapper, which
		// resizes the guest's terminal, whose shell reports it.
		if err := creack.Setsize(term.master, &creack.Winsize{Rows: 40, Cols: 120}); err != nil {
			t.Fatal(err)
		}
		term.await(t, "40 120")
		term.press(t, "\x03")
		term.requireExit(t, 0)
	})

	// The operator's ^C is a byte the wrapper forwards, the guest's terminal
	// turns into SIGINT, and the guest's process — not the wrapper — receives.
	t.Run("interrupt", func(t *testing.T) {
		term := s.wrap(t, "", 24, 80, "sh", "-c",
			`trap 'echo GOT-SIGINT; exit 7' INT; echo READY; while :; do sleep 0.1; done`)
		term.await(t, "READY")
		term.press(t, "\x03")
		term.await(t, "GOT-SIGINT")
		term.requireExit(t, 7)
	})

	// Recorded harness output travels in through the host terminal, out of the
	// guest's cat on a raw guest terminal and back, and renders to the golden
	// grid the unsandboxed emulator produced.
	t.Run("fidelity", func(t *testing.T) {
		matches, err := filepath.Glob(filepath.Join(fixtureDir, "*.raw"))
		if err != nil || len(matches) == 0 {
			t.Fatalf("no recordings in %s (err %v)", fixtureDir, err)
		}
		for _, path := range matches {
			name := strings.TrimSuffix(filepath.Base(path), ".raw")
			t.Run(name, func(t *testing.T) {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				got := s.echoThroughGuest(t, raw)
				if !bytes.Equal(got, raw) {
					t.Fatalf("the round trip altered the recording from byte %d of %d", commonPrefix(got, raw), len(raw))
				}
				emu := vt.NewEmulator(fixtureCols, fixtureRows)
				if _, err := emu.Write(got); err != nil {
					t.Fatal(err)
				}
				grid, err := json.MarshalIndent(pty.GridOf(emu), "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				want, err := os.ReadFile(filepath.Join(fixtureDir, name+".grid.json"))
				if err != nil {
					t.Fatalf("read golden grid (run `make golden`): %v", err)
				}
				if !bytes.Equal(append(grid, '\n'), want) {
					t.Fatalf("the sandboxed grid for %s differs from the golden grid", name)
				}
			})
		}
	})

	// The hub's shell list, resolved in the guest through the node's Shell
	// seam, names the first listed shell the guest has — alpine's /bin/ash, with
	// fish, a bash the image lacks and a missing custom entry passed over — and
	// a terminal on that answer edits its line: arrow-up recalls the previous
	// command, which a shell on a cooked terminal echoes as ^[[A instead.
	t.Run("listed shell", func(t *testing.T) {
		list := []protocol.ShellCommand{
			{Executable: "fish", Args: []string{"-l"}},
			{Executable: "bash", Args: []string{"-l"}},
			{Executable: "/opt/nowhere/mine", Args: []string{"--mine"}},
			{Executable: "/bin/ash", Args: []string{"-l"}},
			{Executable: "/bin/sh", Args: []string{"-l"}},
		}
		stdout, stderr, status, err := vm.NewShell(s.sandbox(t)).Run(s.ctx, vm.ResolveShellScript(list), "/", nil)
		if err != nil || status != 0 {
			t.Fatalf("resolving the list in the guest: status %d, err %v, stderr %q", status, err, stderr)
		}
		if strings.TrimSpace(stdout) != "3 /bin/ash" {
			t.Fatalf("the guest resolved %q, want index 3 and /bin/ash", stdout)
		}

		term := s.wrap(t, "/root", 24, 80, "/bin/ash", "-l")
		// BusyBox's line editor restores a cooked terminal before it runs a
		// command and queries the cursor (ESC[6n) once it is reading again:
		// that query, fresh at every prompt, is the only readiness signal that
		// does not manufacture one.
		const cursorQuery = "\x1b[6n"
		screen := term.awaitAfter(t, 0, cursorQuery)
		after := len(screen)
		term.press(t, "echo marker-one\n")
		screen = term.awaitAfter(t, after, cursorQuery)
		if !strings.Contains(screen[after:], "\r\nmarker-one\r\n") {
			t.Fatalf("the first command did not produce its output before the next prompt: %q", screen)
		}
		after = len(screen)
		term.press(t, "\x1b[A again\n")
		screen = term.awaitAfter(t, after, cursorQuery)
		if !strings.Contains(screen[after:], "\r\nmarker-one again\r\n") {
			t.Fatalf("the recalled command did not produce its edited output: %q", screen)
		}
		if strings.Contains(screen, "^[[A") {
			t.Fatalf("the guest echoed the arrow key instead of editing: %q", screen)
		}
		term.press(t, "exit\n")
		term.requireExit(t, 0)
	})
}

// terminal is the wrapper running on a real host terminal: the master end is
// what the operator's screen and keyboard are.
type terminal struct {
	master *os.File

	mu      sync.Mutex
	screen  bytes.Buffer
	changed chan struct{}

	// exited delivers the wrapper's exit code once.
	exited chan int
}

// wrap starts the wrapper the node would spawn for argv in the topic's VM,
// on a host terminal of rows × cols.
func (s *smoke) wrap(t *testing.T, cwd string, rows, cols uint16, argv ...string) *terminal {
	t.Helper()
	return s.wrapEnv(t, cwd, rows, cols, nil, argv...)
}

func (s *smoke) wrapEnv(t *testing.T, cwd string, rows, cols uint16, env map[string]string, argv ...string) *terminal {
	t.Helper()

	name, err := vm.SandboxName(smokeTopic, 1)
	if err != nil {
		t.Fatal(err)
	}
	full := vm.WrapperArgv(s.nodeBinary, name, cwd, s.host.endpoint, s.runtime, env, argv)
	cmd := exec.Command(full[0], full[1:]...)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	master, err := creack.StartWithSize(cmd, &creack.Winsize{Rows: rows, Cols: cols})
	if err != nil {
		t.Fatalf("starting the wrapper: %v", err)
	}
	term := &terminal{master: master, changed: make(chan struct{}, 1), exited: make(chan int, 1)}
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := master.Read(b)
			if n > 0 {
				term.mu.Lock()
				term.screen.Write(b[:n])
				term.mu.Unlock()
				select {
				case term.changed <- struct{}{}:
				default:
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		err := cmd.Wait()
		var exit *exec.ExitError
		switch {
		case err == nil:
			term.exited <- 0
		case errors.As(err, &exit):
			term.exited <- exit.ExitCode()
		default:
			term.exited <- -1
		}
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = master.Close()
	})
	return term
}

func (term *terminal) String() string {
	term.mu.Lock()
	defer term.mu.Unlock()
	return term.screen.String()
}

// press is the operator typing.
func (term *terminal) press(t *testing.T, keys string) {
	t.Helper()
	if _, err := term.master.Write([]byte(keys)); err != nil {
		t.Fatalf("typing %q: %v", keys, err)
	}
}

// await waits for text anywhere on the screen.
func (term *terminal) await(t *testing.T, text string) {
	t.Helper()
	term.awaitAfter(t, 0, text)
}

// awaitAfter waits for text on the screen past offset and answers the whole
// screen. A wrapper that exits first fails the step with what it drew.
func (term *terminal) awaitAfter(t *testing.T, offset int, text string) string {
	t.Helper()

	deadline := time.After(terminalWait)
	for {
		screen := term.String()
		if strings.Contains(screen[offset:], text) {
			return screen
		}
		select {
		case <-term.changed:
		case code := <-term.exited:
			term.exited <- code
			// The last bytes may still be in flight from the reader.
			if screen := term.String(); strings.Contains(screen[offset:], text) {
				return screen
			}
			t.Fatalf("the wrapper exited %d before %q appeared: %q", code, text, term.String())
		case <-deadline:
			t.Fatalf("timed out waiting for %q: %q", text, term.String())
		}
	}
}

// requireExit waits for the wrapper to exit with the guest's code.
func (term *terminal) requireExit(t *testing.T, want int) {
	t.Helper()

	select {
	case got := <-term.exited:
		term.exited <- got
		if got != want {
			t.Fatalf("the wrapper exited %d, want the guest's %d: %q", got, want, term.String())
		}
	case <-time.After(terminalWait):
		t.Fatalf("the wrapper never exited: %q", term.String())
	}
}

// echoThroughGuest has the guest copy the recording back on a raw guest
// terminal and answers what reached the host's screen after the guest said its
// terminal was configured. The copy ends at the recording's length, so the
// guest process has exited before the step moves on.
func (s *smoke) echoThroughGuest(t *testing.T, raw []byte) []byte {
	t.Helper()

	// busybox stty by explicit flag rather than the `raw` alias, which it does
	// not accept. The marker is printed only once the terminal is configured,
	// so no byte is fed to a cooked line discipline.
	const ready = "\x01DISTRIBUTED-READY\x01"
	term := s.wrap(t, "", fixtureRows, fixtureCols, "sh", "-c",
		"stty -echo -icanon -isig -ixon -opost -onlcr -ocrnl -icrnl -inlcr -igncr; printf %s '"+ready+"'; exec head -c "+strconv.Itoa(len(raw)))
	term.await(t, ready)
	start := strings.Index(term.String(), ready) + len(ready)
	term.press(t, string(raw))

	deadline := time.After(terminalWait)
	for {
		screen := term.String()
		if len(screen)-start >= len(raw) {
			term.requireExit(t, 0)
			return []byte(term.String()[start:])
		}
		select {
		case <-term.changed:
		case <-deadline:
			t.Fatalf("%d of %d recorded bytes came back", len(screen)-start, len(raw))
		}
	}
}

func commonPrefix(a, b []byte) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

// field reads one `name=value` line out of a screen.
func field(screen, name string) string {
	for _, line := range strings.Split(screen, "\n") {
		if rest, found := strings.CutPrefix(strings.TrimSpace(line), name); found {
			return rest
		}
	}
	return ""
}
