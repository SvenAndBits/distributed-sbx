package setup_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Which of the two units a machine has installed is the question this package
// exists to answer, because getting it wrong is invisible: the file is written,
// the command reports success, and the daemon that is actually running never
// reads either.

// machine is a Host over a temporary filesystem, with systemctl recorded rather
// than run — enabling a unit on the machine running the suite is not a test, it
// is a change.
type machine struct {
	setup.Host

	// enabled is which units this machine's operator has turned on, which is what
	// its systemctl answers questions about.
	enabled map[key]bool

	// says replaces that, for the tests about what systemctl's own answers mean.
	says func(args []string) (string, error)

	mu  sync.Mutex
	ran [][]string
}

func newMachine(t *testing.T) *machine {
	t.Helper()

	root := t.TempDir()
	home := filepath.Join(root, "home", "you")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatalf("make a home: %v", err)
	}

	m := &machine{enabled: map[key]bool{}}
	m.Host = setup.Host{
		Root: root,
		Home: home,
		GOOS: "linux",
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			m.mu.Lock()
			m.ran = append(m.ran, append([]string{name}, args...))
			said := m.says
			m.mu.Unlock()

			if said != nil {
				return said(args)
			}

			return m.answer(args), nil
		},
	}

	return m
}

// answer is what this machine's systemctl says.
//
// Only the questions matter here: `is-enabled` and `is-active` decide which
// daemon is the one doing the work, and everything else — enable, restart — is
// recorded and answers nothing.
func (m *machine) answer(args []string) string {
	user := len(args) > 0 && args[0] == "--user"
	if user {
		args = args[1:]
	}
	if len(args) != 2 {
		return ""
	}

	scope := setup.System
	if user {
		scope = setup.User
	}

	switch args[0] {
	case "is-enabled":
		if m.enabled[key{args[1], scope}] {
			return "enabled"
		}

		return "disabled"
	case "is-active":
		if m.enabled[key{args[1], scope}] {
			return "active"
		}

		return "inactive"
	}

	return ""
}

// key names one unit in one scope.
type key struct {
	unit  string
	scope setup.Scope
}

// turnOn is the operator having enabled that unit — which is the only thing that
// distinguishes the daemon doing the work from the unit file beside it. The .deb
// installs both files and enables neither.
func (m *machine) turnOn(d setup.Daemon, scope setup.Scope) {
	m.enabled[key{d.Unit, scope}] = true
}

// install puts a unit file where the named scope would find one.
func (m *machine) install(t *testing.T, d setup.Daemon, scope setup.Scope) {
	t.Helper()

	dir := filepath.Join(m.Root, "usr", "lib", "systemd", "system")
	if scope == setup.User {
		dir = filepath.Join(m.Home, ".config", "systemd", "user")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("make %s: %v", dir, err)
	}

	path := filepath.Join(dir, d.Unit+".service")
	if err := os.WriteFile(path, []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func (m *machine) commands() [][]string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append([][]string(nil), m.ran...)
}

// changes is the commands that would have altered this machine, as opposed to
// the questions asked to work out what to do. Asserting on "nothing ran" stopped
// being possible once choosing a scope meant asking systemctl, and asserting on
// the whole list would make every test about the order the questions are asked
// in.
func (m *machine) changes() [][]string {
	var changed [][]string
	for _, ran := range m.commands() {
		if !asking(ran) {
			changed = append(changed, ran)
		}
	}

	return changed
}

func asking(command []string) bool {
	for _, word := range command {
		if word == "is-enabled" || word == "is-active" {
			return true
		}
	}

	return false
}

// ranIt reports whether want is among the commands that ran.
func ranIt(ran [][]string, want []string) bool {
	for _, command := range ran {
		if strings.Join(command, " ") == strings.Join(want, " ") {
			return true
		}
	}

	return false
}

func TestTheUnitThatIsTurnedOnDecidesTheScope(t *testing.T) {
	for _, scope := range []setup.Scope{setup.System, setup.User} {
		t.Run(string(scope), func(t *testing.T) {
			m := newMachine(t)
			// Both files, because that is what the .deb installs. Only one is on.
			m.install(t, setup.Node, setup.System)
			m.install(t, setup.Node, setup.User)
			m.turnOn(setup.Node, scope)

			chosen, err := m.Choose(t.Context(), setup.Node, "")
			if err != nil {
				t.Fatalf("Choose: %v", err)
			}
			if chosen.Scope != scope {
				t.Errorf("Choose() = %q, want %q", chosen.Scope, scope)
			}
			if chosen.Because != setup.TurnedOn {
				t.Errorf("decided by %q, want the unit that is on", chosen.Because)
			}
		})
	}
}

// A machine running both is the one case this will not guess at. The wrong guess
// writes a file the running daemon does not read and restarts a unit that is not
// doing the work, and both halves of that look like success.
func TestBothUnitsRunningIsRefusedRatherThanGuessed(t *testing.T) {
	m := newMachine(t)
	m.turnOn(setup.Node, setup.System)
	m.turnOn(setup.Node, setup.User)

	_, err := m.Choose(t.Context(), setup.Node, "")
	if !errors.Is(err, setup.ErrAmbiguous) {
		t.Fatalf("Choose() = %v, want ErrAmbiguous", err)
	}
	if !strings.Contains(err.Error(), "--service") {
		t.Errorf("error = %q, want it to name the way out", err)
	}
}

func TestWhatTheOperatorSaidWinsOverWhatIsRunning(t *testing.T) {
	m := newMachine(t)
	m.turnOn(setup.Node, setup.System)

	chosen, err := m.Choose(t.Context(), setup.Node, setup.User)
	if err != nil {
		t.Fatalf("Choose: %v", err)
	}
	if chosen.Scope != setup.User {
		t.Errorf("Choose() = %q, want user", chosen.Scope)
	}
	if chosen.Because != setup.Asked {
		t.Errorf("decided by %q, want the flag", chosen.Because)
	}
}

func TestAScopeThatIsNotOneIsRefused(t *testing.T) {
	m := newMachine(t)

	if _, err := m.Choose(t.Context(), setup.Node, "root"); err == nil {
		t.Fatal("Choose() accepted a scope that is not one")
	}
}

func TestTheEnvFileGoesWhereTheUnitReadsIt(t *testing.T) {
	m := newMachine(t)

	system, err := m.EnvPath(setup.Node, setup.System)
	if err != nil {
		t.Fatalf("EnvPath: %v", err)
	}
	if want := filepath.Join(m.Root, "etc", "distributed", "node.env"); system != want {
		t.Errorf("system path = %q, want %q", system, want)
	}

	user, err := m.EnvPath(setup.Hub, setup.User)
	if err != nil {
		t.Fatalf("EnvPath: %v", err)
	}
	if want := filepath.Join(m.Home, ".config", "distributed", "hubd.env"); user != want {
		t.Errorf("user path = %q, want %q", user, want)
	}
}

func TestEnablingRunsSystemctlInTheRightScope(t *testing.T) {
	m := newMachine(t)
	m.install(t, setup.Node, setup.User)

	var out bytes.Buffer
	if err := setup.Control(
		t.Context(), m.Host, setup.Node, setup.User, setup.Enable, &out,
	); err != nil {
		t.Fatalf("Control: %v", err)
	}

	want := []string{"systemctl", "--user", "enable", "--now", "distributed-node"}
	if !ranIt(m.commands(), want) {
		t.Errorf("ran %v, want %v among them", m.commands(), want)
	}
	if !strings.Contains(out.String(), "systemctl --user enable --now distributed-node") {
		t.Errorf("said %q, want the line it ran", out.String())
	}
}

// A daemon run by hand is an ordinary way to run one, and it has no unit. That
// is not a failure — the configuration above it was still written — so it says
// what it did not do and stops.
func TestNoUnitInstalledIsSaidRatherThanFailed(t *testing.T) {
	m := newMachine(t)

	var out bytes.Buffer
	if err := setup.Control(
		t.Context(), m.Host, setup.Node, setup.System, setup.Restart, &out,
	); err != nil {
		t.Fatalf("Control: %v", err)
	}

	if changed := m.changes(); len(changed) != 0 {
		t.Errorf("ran %v, want nothing that changes the machine", changed)
	}
	if !strings.Contains(out.String(), "no system unit") {
		t.Errorf("said %q, want it to say there was no unit", out.String())
	}
}

// macOS has no systemd. Homebrew's services are launchd, driven through `brew
// services`: a daemon whose formula is installed is restarted there, because
// the configuration it reads was just written.
func TestAHomebrewServiceIsRestartedThroughBrew(t *testing.T) {
	m := newMachine(t)
	m.GOOS = "darwin"
	m.says = func([]string) (string, error) { return "", nil }

	var out bytes.Buffer
	if err := setup.Control(
		t.Context(), m.Host, setup.Hub, setup.User, setup.Enable, &out,
	); err != nil {
		t.Fatalf("Control: %v", err)
	}

	want := [][]string{
		{"brew", "list", "--formula", "distributed-hubd"},
		{"brew", "services", "restart", "distributed-hubd"},
	}
	if got := m.commands(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("ran %v, want %v", got, want)
	}
	if !strings.Contains(out.String(), "brew services restart distributed-hubd") {
		t.Errorf("said %q, want the brew line", out.String())
	}
}

// A daemon on a Mac that Homebrew did not install — a tarball, a checkout — has
// no service to restart, and that is a daemon run by hand rather than a failure.
func TestADaemonHomebrewDoesNotHaveIsLeftAlone(t *testing.T) {
	m := newMachine(t)
	m.GOOS = "darwin"
	// A real non-zero exit, which is how brew says it has no such formula.
	notInstalled := exec.CommandContext(t.Context(), "false").Run()
	m.says = func([]string) (string, error) {
		return "Error: No such keg", notInstalled
	}

	var out bytes.Buffer
	if err := setup.Control(
		t.Context(), m.Host, setup.Node, setup.User, setup.Restart, &out,
	); err != nil {
		t.Fatalf("Control: %v", err)
	}

	if got := m.commands(); len(got) != 1 {
		t.Errorf("ran %v, want only the question", got)
	}
	if !strings.Contains(out.String(), "no Homebrew service for distributed-node") {
		t.Errorf("said %q, want it to say there was no service", out.String())
	}
}

// brew that did not answer is not brew saying the formula is missing: a
// deadline, or anything else short of an exit status, is an error rather than
// a daemon quietly left on its old configuration.
func TestABrewThatDoesNotAnswerIsAnError(t *testing.T) {
	m := newMachine(t)
	m.GOOS = "darwin"
	m.says = func([]string) (string, error) { return "", context.DeadlineExceeded }

	err := setup.Control(t.Context(), m.Host, setup.Node, setup.User, setup.Restart, &bytes.Buffer{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Control = %v, want the deadline", err)
	}
	if len(m.commands()) != 1 {
		t.Errorf("ran %v, want only the question", m.commands())
	}
}

// A Homebrew service runs as the operator, so a Mac has one scope, chosen
// without a word, and asking for the system one is refused rather than writing
// a file under /etc nothing reads.
func TestAMacHasOnlyTheUserScope(t *testing.T) {
	m := newMachine(t)
	m.GOOS = "darwin"
	root := 0
	m.Euid = &root

	chosen, err := m.Choose(t.Context(), setup.Node, "")
	if err != nil {
		t.Fatalf("Choose: %v", err)
	}
	if chosen.Scope != setup.User || chosen.Because != setup.Homebrew {
		t.Errorf("Choose() = %+v, want the user scope, because Homebrew", chosen)
	}
	if len(m.commands()) != 0 {
		t.Errorf("ran %v, want no systemctl on a Mac", m.commands())
	}

	if _, err := m.Choose(t.Context(), setup.Node, setup.System); err == nil {
		t.Error("Choose(system) on a Mac: got nil, want a refusal")
	}
}

func TestWriteNamesTheFileAndTheSettings(t *testing.T) {
	m := newMachine(t)
	m.turnOn(setup.Node, setup.User)

	var out bytes.Buffer
	scope, err := setup.Write(t.Context(), m.Host, setup.Node, "", map[string]string{
		"DISTRIBUTED_HUB": "wss://hub.example/enroll",
	}, &out)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if scope != setup.User {
		t.Errorf("scope = %q, want user", scope)
	}

	path, err := m.EnvPath(setup.Node, setup.User)
	if err != nil {
		t.Fatalf("EnvPath: %v", err)
	}
	if !strings.Contains(out.String(), path) {
		t.Errorf("said %q, want it to name %s", out.String(), path)
	}
	if !strings.Contains(out.String(), "DISTRIBUTED_HUB=wss://hub.example/enroll") {
		t.Errorf("said %q, want it to name the setting", out.String())
	}

	values, err := setup.ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv: %v", err)
	}
	if values["DISTRIBUTED_HUB"] != "wss://hub.example/enroll" {
		t.Errorf("settings = %v, want the hub written", values)
	}
}

// The case that matters most, because it is every Debian machine: the .deb
// installs both unit files and enables neither, since which one a machine wants
// is not a package's decision.
//
// Reading the files would answer "both" here and refuse to go on — which would
// have made the line the hub's Nodes screen prints fail on the ordinary install,
// after enrolling. What settles it is which one the operator turned on.
func TestBothUnitFilesInstalledIsNotAmbiguous(t *testing.T) {
	m := newMachine(t)
	m.install(t, setup.Node, setup.System)
	m.install(t, setup.Node, setup.User)

	// Nothing turned on yet: a freshly installed package, which is what `setup`
	// is for. The uid decides, and this suite does not run as root.
	chosen, err := m.Choose(t.Context(), setup.Node, "")
	if err != nil {
		t.Fatalf("Choose() on a stock .deb machine = %v", err)
	}
	if chosen.Scope != setup.User {
		t.Errorf("Choose() = %q, want user — the unit a person logging in should get",
			chosen.Scope)
	}

	// And once one is on, that is the one, regardless of both files being there.
	m.turnOn(setup.Node, setup.System)

	chosen, err = m.Choose(t.Context(), setup.Node, "")
	if err != nil {
		t.Fatalf("Choose: %v", err)
	}
	if chosen.Scope != setup.System {
		t.Errorf("Choose() = %q, want the unit that is actually running", chosen.Scope)
	}
}

// What systemctl actually answers, and what each answer means here.
//
// The words and the exit codes are both real: `systemctl is-enabled` and
// `is-active` were run against systemd 255 for the ones that can be produced
// without root, and the rest are the table in systemctl(1). That matters more
// than usual, because everything this package decides rests on reading these —
// and a fake that answers something real systemd never would is worse than no
// test at all.
//
// The rows that matter most are the ones where a non-zero exit carries a word
// that means "on". `is-active` exits 3 for a unit that is `failed`, and
// `is-enabled` exits non-zero for a `linked` one; a version of this that trusted
// the exit code would read both as off and go on to configure the wrong daemon.
func TestWhatSystemctlSaysAndWhatItMeans(t *testing.T) {
	for _, c := range []struct {
		enabled   string
		enabledRC int
		active    string
		activeRC  int
		on        bool
		why       string
	}{
		{"enabled", 0, "active", 0, true, "the ordinary running daemon"},
		{"enabled", 0, "inactive", 3, true, "enabled and stopped: it comes back on boot"},
		{"disabled", 1, "active", 0, true, "started by hand and never enabled"},
		{"disabled", 1, "failed", 3, true, "started, broken, and exiting non-zero about it"},
		{"linked", 1, "inactive", 3, true, "linked in by hand; is-enabled exits non-zero"},
		{"disabled", 1, "inactive", 3, false, "a unit file nobody turned on"},
		{"static", 0, "inactive", 3, false, "no [Install] section, and not running"},
		{"static", 0, "active", 0, true, "running is running, whatever it says about enabling"},
		{"masked", 1, "inactive", 3, false, "turned off on purpose"},
		{"not-found", 4, "inactive", 4, false, "never installed, and it still prints a word"},
		{"", 1, "", 1, false, "no user manager to ask"},
	} {
		t.Run(c.enabled+"/"+c.active, func(t *testing.T) {
			m := newMachine(t)
			m.says = func(args []string) (string, error) {
				said, code := c.enabled, c.enabledRC
				for _, word := range args {
					if word == "is-active" {
						said, code = c.active, c.activeRC
					}
				}

				var err error
				if code != 0 {
					err = fmt.Errorf("exit status %d", code)
				}

				return said, err
			}

			running, err := m.TurnedOn(t.Context(), setup.Node)
			if err != nil {
				t.Fatalf("TurnedOn: %v", err)
			}
			if got := len(running) > 0; got != c.on {
				t.Errorf("is-enabled=%q rc=%d, is-active=%q rc=%d read as on=%v, want %v — %s",
					c.enabled, c.enabledRC, c.active, c.activeRC, got, c.on, c.why)
			}
		})
	}
}

// A user manager that is not there at all — no session, no lingering — makes
// `systemctl --user` fail outright. That is an answer, not an error: it is a
// scope this daemon is certainly not working in.
func TestAUserManagerThatIsNotThereIsJustANo(t *testing.T) {
	m := newMachine(t)
	m.says = func(args []string) (string, error) {
		for _, word := range args {
			if word == "--user" {
				return "Failed to connect to bus: No such file or directory",
					errors.New("exit status 1")
			}
		}

		return "enabled", nil
	}

	chosen, err := m.Choose(t.Context(), setup.Node, "")
	if err != nil {
		t.Fatalf("Choose: %v", err)
	}
	if chosen.Scope != setup.System {
		t.Errorf("Choose() = %q, want system", chosen.Scope)
	}
}

// With neither unit turned on there is nothing to look at — a machine where the
// package has been installed and no unit chosen yet, and every hand-built
// install, which has no units at all. The uid is what is left.
//
// It is asserted against the real one rather than a stand-in, because that is
// what the code reads: the claim is "this suite does not run as root, so it gets
// the user unit", and a suite that did run as root should say so rather than
// quietly assert the opposite.
func TestWithNothingTurnedOnTheUidDecides(t *testing.T) {
	for uid, want := range map[int]setup.Scope{0: setup.System, 1000: setup.User} {
		m := newMachine(t)
		m.Euid = &uid

		chosen, err := m.Choose(t.Context(), setup.Node, "")
		if err != nil {
			t.Fatalf("Choose: %v", err)
		}
		if chosen.Scope != want {
			t.Errorf("Choose() as uid %d = %q, want %q", uid, chosen.Scope, want)
		}
		if chosen.Because != setup.Uid {
			t.Errorf("decided by %q, want the uid", chosen.Because)
		}
	}
}

// Under sudo, `systemctl --user` asks root's user manager rather than the manager
// of whoever typed sudo — so a machine where alice's user unit is the one doing
// the work reads as "nothing is on", falls through to the uid and picks the
// system daemon: a second daemon started, alice's left on its old configuration,
// and both halves looking like success.
//
// Not refused, because `sudo <daemon> setup` on a fresh machine is the documented
// way to install the system unit and is exactly right. Said out loud instead.
func TestUnderSudoTheChoiceSaysItCouldNotSeeEverything(t *testing.T) {
	m := newMachine(t)
	root, alice := 0, "alice"
	m.Euid, m.SudoUser = &root, &alice

	chosen, err := m.Choose(t.Context(), setup.Node, "")
	if err != nil {
		t.Fatalf("Choose: %v", err)
	}
	if chosen.Blind != "alice" {
		t.Errorf("Blind = %q, want the operator sudo was invoked by", chosen.Blind)
	}

	var out bytes.Buffer
	if err := setup.Explain(chosen, setup.Node, &out); err != nil {
		t.Fatalf("Explain: %v", err)
	}
	for _, want := range []string{"alice", "--service user", "sudo"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("said %q, want it to mention %q", out.String(), want)
		}
	}
}

// And nothing at all when the machine settled it: a line explaining a choice
// nobody had to make is noise on every ordinary run.
func TestAChoiceTheMachineSettledIsNotExplained(t *testing.T) {
	m := newMachine(t)
	m.turnOn(setup.Node, setup.User)

	chosen, err := m.Choose(t.Context(), setup.Node, "")
	if err != nil {
		t.Fatalf("Choose: %v", err)
	}

	var out bytes.Buffer
	if err := setup.Explain(chosen, setup.Node, &out); err != nil {
		t.Fatalf("Explain: %v", err)
	}
	if out.Len() != 0 {
		t.Errorf("said %q, want nothing", out.String())
	}
}
