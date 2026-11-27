package doctor_test

import (
	"encoding/json"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/daemon/diag"
	"github.com/SvenAndBits/distributed-sbx/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/doctor"
	"github.com/SvenAndBits/distributed-sbx/doctor/wizard"
	"github.com/SvenAndBits/distributed-sbx/setup"
)

// Installing, against the fixture's machine.
//
// Every program the install runs is a recorded command line, and each one
// that changes the machine is arranged to change the fixture the way it
// would: apt puts the binaries in place, a daemon's setup turns its unit on
// and writes its configuration. What is asserted is the sequence — which
// program ran, in which order, as whom, with what on its standard input —
// because the sequence is what an install is.

const (
	installing = "7.15.0"
	installTag = "v" + installing
)

// The hub's setup says its recovery code as it does on Linux.
const linuxRecovery = `
  Hub secret encryption is on. This is the recovery code, shown once:

      abcd-efgh-ijkl

  Save it in a password manager now.
`

// debOf is a component's .deb in the release.
func debOf(component string) string {
	if component == "app" {
		return "distributed-app_" + installing + "_linux_amd64.deb"
	}

	return "distributed-" + component + "_" + installing + "_amd64.deb"
}

// ghAnswers records gh logged in and the release, with the files named.
func ghAnswers(t *testing.T, f *fixture, assets ...string) {
	t.Helper()

	type asset struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	answer := struct {
		TagName string  `json:"tagName"`
		Assets  []asset `json:"assets"`
	}{TagName: installTag}
	for _, name := range assets {
		answer.Assets = append(answer.Assets, asset{Name: name, Size: 1})
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}

	// Named, and as the latest, which is what the tap carries.
	f.says("gh auth status", "")
	f.says("gh release view --repo SvenAndBits/distributed-sbx --json tagName,assets "+installTag, string(raw))
	f.says("gh release view --repo SvenAndBits/distributed-sbx --json tagName,assets", string(raw))
}

// bin is where the .deb puts a daemon's binary.
func bin(f *fixture, daemon setup.Daemon) string {
	return filepath.Join(f.root, "usr", "bin", daemon.Unit)
}

// debInstalls is what apt does to the fixture: each daemon at the release,
// owned by its package, with a unit in both scopes and neither turned on.
func debInstalls(f *fixture, daemons ...setup.Daemon) func() {
	return func() {
		for _, daemon := range daemons {
			path := f.installs(daemon, installing)
			f.says("dpkg -S "+path, daemon.Unit+": "+path)
			for _, scope := range []setup.Scope{setup.System, setup.User} {
				f.unit(daemon, scope)
				f.turnedOn(daemon, scope, false)
			}
		}
	}
}

// hubSetUp is what the hub's setup does: its unit on, its configuration
// naming where it answers.
func hubSetUp(f *fixture, scope setup.Scope) func() {
	return func() {
		f.turnedOn(setup.Hub, scope, true)
		f.env(setup.Hub, scope, map[string]string{"DISTRIBUTED_ADDR": hello(f.t, installing)})
	}
}

// nodeSetUp is what the node's setup does: its unit on, and for the user
// one a node answering on its socket.
func nodeSetUp(f *fixture, scope setup.Scope, dir string) func() {
	return func() {
		f.turnedOn(setup.Node, scope, true)
		if scope != setup.User {
			f.env(setup.Node, scope, map[string]string{"DISTRIBUTED_PROJECT_DIR": dir})

			return
		}
		serves(f.t, f, diag.Report{
			NodeID: "nod_abc", Version: installing, StartedAt: time.Now(), Listener: "127.0.0.1:29777",
			Hub: "ws://127.0.0.1:29300/enroll", Connection: hublink.Connection{Connected: true, Since: time.Now(), Attempts: 1},
		})
		if err := setup.MergeEnv(filepath.Join(f.home, ".config", "distributed", "node.env"),
			map[string]string{"DISTRIBUTED_PROJECT_DIR": dir}); err != nil {
			f.t.Fatal(err)
		}
	}
}

// ready arranges everything the install runs that is not the test's subject:
// sudo, the privileged children, the user manager.
func ready(t *testing.T, f *fixture) {
	t.Helper()

	f.says("sudo -n "+self(t)+" check-system --json", "{}")
	for _, line := range []string{
		"sudo -n systemctl restart distributed-hubd",
		"sudo -n " + self(t) + " wait-system hubd",
		"sudo -n " + self(t) + " wait-system node",
		"systemctl --user daemon-reload",
		"sudo -n loginctl enable-linger " + operator(t),
	} {
		f.says(line, "")
	}
	// The operator's user manager answers, before lingering and after.
	f.says("systemctl --user is-system-running", "running")
	f.says("env XDG_RUNTIME_DIR=/run/user/1000 systemctl --user is-system-running", "running")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
}

func operator(t *testing.T) string {
	t.Helper()

	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}

	return current.Username
}

// aptInstalls is the one apt run that installs the staged packages.
func aptInstalls(dir string, names ...string) string {
	line := "sudo -n apt-get install -y -o Dpkg::Options::=--force-confold"
	for _, name := range names {
		line += " " + filepath.Join(dir, name)
	}

	return line
}

// install asks the machine what the wizard needs, answers as told, and runs
// the install.
func install(
	t *testing.T, f *fixture, staging string, answer func(a *wizard.Answers, w wizard.Machine),
) (doctor.Installed, wizard.Machine) {
	t.Helper()

	installations, err := doctor.Discover(t.Context(), f.machine())
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	w, release, err := doctor.InstallMachine(t.Context(), f.machine(), installations, "", installing)
	if err != nil {
		t.Fatalf("look at the machine: %v", err)
	}
	a := wizard.New(w)
	a.Password, a.Again = "hunter2", "hunter2"
	answer(a, w)
	if why := wizard.Blocked(w, a); why != "" {
		t.Fatalf("precondition: the review is blocked: %s", why)
	}

	installed, err := doctor.RunInstall(t.Context(), f.machine(), release, w, a, doctor.InstallOptions{Staging: staging})
	if err != nil {
		t.Fatalf("install: %v", err)
	}

	return installed, w
}

// did is every line the install reported, as the operator reads it.
func did(installed doctor.Installed) []string {
	lines := make([]string, 0, len(installed.Done))
	for _, done := range installed.Done {
		line := done.Why
		if done.Component != "" {
			line = string(done.Component) + " " + line
		}
		if done.Did == doctor.Failed {
			line = "failed: " + line
		}
		lines = append(lines, line)
	}

	return lines
}

// ranInOrder fails the test unless every line ran, in this order.
func ranInOrder(t *testing.T, f *fixture, lines ...string) {
	t.Helper()

	at := 0
	for _, line := range lines {
		i := slices.Index(f.asked[at:], line)
		if i < 0 {
			t.Fatalf("%q did not run after %q; the machine was asked:\n%s", line, f.asked[max(at-1, 0)], strings.Join(f.asked, "\n"))
		}
		at += i + 1
	}
}

func TestEverythingOnlyThisMachine(t *testing.T) {
	f := newFixture(t)
	ready(t, f)
	debs := []string{debOf("hubd"), debOf("node"), debOf("app")}
	ghAnswers(t, f, debs...)
	staging := staged(t, f, installTag, debs...)
	dir := filepath.Join(f.home, "projects")

	apt := aptInstalls(staging, debs...)
	f.effect(apt, debInstalls(f, setup.Hub, setup.Node))
	f.says(apt, "")
	hubSetupLine := "sudo -n " + bin(f, setup.Hub) + " setup --service system --relay-host proxy.distributed.localhost:29300 --relay-scheme http"
	f.says(hubSetupLine, linuxRecovery)
	f.effect(hubSetupLine, hubSetUp(f, setup.System))
	password := "sudo -n " + bin(f, setup.Hub) + " password --service system"
	f.says(password, "")
	nodeSetup := bin(f, setup.Node) + " setup --service user --project-dir " + dir
	f.says(nodeSetup, "")
	f.effect(nodeSetup, nodeSetUp(f, setup.User, dir))
	enroll := bin(f, setup.Node) + " enroll --service user --project-dir " + dir
	f.says(enroll, "")

	installed, _ := install(t, f, staging, func(*wizard.Answers, wizard.Machine) {})

	want := []string{
		"downloaded 3 packages, checked against SHA256SUMS",
		"installed hub, node, app " + installing,
		"hubd configured",
		"hubd database encrypted with this machine's TPM",
		"hubd started",
		"hubd password set",
		"hubd relay on proxy.distributed.localhost:29300",
		"node starts at boot",
		"node configured, checkouts in ~/projects",
		"node enrolled with the hub on this machine",
		"node started",
	}
	if got := did(installed); !slices.Equal(got, want) {
		t.Fatalf("the install did:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// The packages as one apt run through sudo; the hub as its system
	// service, restarted and waited for, then its password; the node as the
	// operator — lingering first, so its manager runs, then told about its
	// unit — and enrolled over loopback.
	ranInOrder(
		t, f,
		"sudo -n -v", apt,
		hubSetupLine, "sudo -n systemctl restart distributed-hubd", "sudo -n "+self(t)+" wait-system hubd", password,
		"sudo -n loginctl enable-linger "+operator(t),
		"env XDG_RUNTIME_DIR=/run/user/1000 systemctl --user is-system-running",
		"systemctl --user daemon-reload", nodeSetup, enroll,
	)

	// Both secrets on standard input, never in an argument.
	if f.stdin[password] != "hunter2\n" || f.stdin[enroll] != "hunter2\n" {
		t.Errorf("the password reached password as %q and enroll as %q", f.stdin[password], f.stdin[enroll])
	}
	for _, line := range f.asked {
		if strings.Contains(line, "hunter2") {
			t.Errorf("the password is in an argument: %q", line)
		}
	}

	if installed.RecoveryCode != "abcd-efgh-ijkl" {
		t.Errorf("the recovery code is %q", installed.RecoveryCode)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("%s was not made", dir)
	}
	if len(installed.After.Installations) == 0 {
		t.Error("the machine was not checked afterwards")
	}
}

func TestEverythingReachedFromOutsideWithAPublicRelay(t *testing.T) {
	f := newFixture(t)
	ready(t, f)
	debs := []string{debOf("hubd"), debOf("node")}
	ghAnswers(t, f, debs...)
	staging := staged(t, f, installTag, debs...)
	dir := filepath.Join(f.home, "code")

	apt := aptInstalls(staging, debs...)
	f.says(apt, "")
	f.effect(apt, debInstalls(f, setup.Hub, setup.Node))
	hubSetupLine := "sudo -n " + bin(f, setup.Hub) + " setup --service system" +
		" --public-url https://hub.example.com --origins https://app.example.com" +
		" --relay-host relay.example.net --relay-scheme https"
	f.says(hubSetupLine, linuxRecovery)
	f.effect(hubSetupLine, hubSetUp(f, setup.System))
	f.says("sudo -n "+bin(f, setup.Hub)+" password --service system", "")
	nodeSetup := bin(f, setup.Node) + " setup --service user --project-dir " + dir
	f.says(nodeSetup, "")
	f.effect(nodeSetup, nodeSetUp(f, setup.User, dir))
	f.says(bin(f, setup.Node)+" enroll --service user --project-dir "+dir, "")

	installed, _ := install(t, f, staging, func(a *wizard.Answers, _ wizard.Machine) {
		a.SetReach(wizard.Remote)
		a.PublicURL, a.Origin, a.RelayHost = "https://hub.example.com", "https://app.example.com", "relay.example.net"
		a.ProjectDir, a.Linger = "~/code", wizard.No
	})

	if installed.Failed() {
		t.Fatalf("the install failed: %v", did(installed))
	}
	// The app is not in this release for this machine, so not installed.
	if got := did(installed)[1]; got != "installed hub, node "+installing {
		t.Errorf("installed %q", got)
	}
	if !slices.Contains(did(installed), "hubd relay on relay.example.net") {
		t.Errorf("the relay is not reported: %v", did(installed))
	}
	if f.ran("sudo -n loginctl enable-linger " + operator(t)) {
		t.Error("lingering was turned on without being asked for")
	}
}

func TestANodeThatJoinsAHubElsewhereAsItsOwnUser(t *testing.T) {
	f := newFixture(t)
	ready(t, f)
	debs := []string{debOf("node")}
	ghAnswers(t, f, debs...)
	staging := staged(t, f, installTag, debs...)
	dir := "/var/lib/distributed/projects"

	apt := aptInstalls(staging, debs...)
	f.says(apt, "")
	f.effect(apt, debInstalls(f, setup.Node))
	mkdir := "sudo -n install -d -o distributed -g distributed " + dir
	f.says(mkdir, "")
	nodeSetup := "sudo -n " + bin(f, setup.Node) + " setup --service system --project-dir " + dir
	f.says(nodeSetup, "")
	f.effect(nodeSetup, nodeSetUp(f, setup.System, dir))
	enroll := "sudo -n " + bin(f, setup.Node) + " enroll --service system --project-dir " + dir +
		" --hub wss://hub.example.com/enroll --enroll-token enr_abc"
	f.says(enroll, "")

	installed, _ := install(t, f, staging, func(a *wizard.Answers, w wizard.Machine) {
		a.Mode, a.Pieces = wizard.Choose, []string{"node"}
		a.SetScope(wizard.System, w)
		a.Enroll = "distributed-node enroll --hub wss://hub.example.com/enroll --enroll-token enr_abc"
	})

	want := []string{
		"downloaded 1 package, checked against SHA256SUMS",
		"installed node " + installing,
		"node configured, checkouts in " + dir,
		"node enrolled with wss://hub.example.com/enroll",
		"node started",
	}
	if got := did(installed); !slices.Equal(got, want) {
		t.Fatalf("the install did:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	ranInOrder(t, f, apt, mkdir, nodeSetup, enroll, "sudo -n "+self(t)+" wait-system node")
	if _, handed := f.stdin[enroll]; handed {
		t.Error("a remote enrolment was handed a password")
	}
	for _, line := range f.asked {
		if strings.Contains(line, bin(f, setup.Hub)) || strings.Contains(line, "loginctl") || strings.Contains(line, "daemon-reload") {
			t.Errorf("a node on its own ran %q", line)
		}
	}
}

func TestAHubOnItsOwnWithTheRelayOff(t *testing.T) {
	f := newFixture(t)
	ready(t, f)
	debs := []string{debOf("hubd")}
	ghAnswers(t, f, debs...)
	staging := staged(t, f, installTag, debs...)

	apt := aptInstalls(staging, debs...)
	f.says(apt, "")
	f.effect(apt, debInstalls(f, setup.Hub))
	// An empty --relay-host is how setup is told the relay is off.
	hubSetupLine := "sudo -n " + bin(f, setup.Hub) + " setup --service system --relay-host "
	f.says(hubSetupLine, linuxRecovery)
	f.effect(hubSetupLine, hubSetUp(f, setup.System))
	f.says("sudo -n "+bin(f, setup.Hub)+" password --service system", "")

	installed, _ := install(t, f, staging, func(a *wizard.Answers, _ wizard.Machine) {
		a.Mode, a.Pieces = wizard.Choose, []string{"hub"}
		a.Relay = wizard.Off
	})

	want := []string{
		"downloaded 1 package, checked against SHA256SUMS",
		"installed hub " + installing,
		"hubd configured",
		"hubd database encrypted with this machine's TPM",
		"hubd started",
		"hubd password set",
	}
	if got := did(installed); !slices.Equal(got, want) {
		t.Fatalf("the install did:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, line := range f.asked {
		if strings.Contains(line, bin(f, setup.Node)+" ") || strings.Contains(line, "loginctl") {
			t.Errorf("a hub on its own ran %q", line)
		}
	}
}

// A piece already at the release is configured again and not installed again,
// and its node comes back restarted.
func TestReconfiguringANodeAlreadyHere(t *testing.T) {
	f := newFixture(t)
	ready(t, f)
	ghAnswers(t, f, debOf("node"))
	debInstalls(f, setup.Node)()
	dir := filepath.Join(f.home, "projects")
	nodeSetup := bin(f, setup.Node) + " setup --service user --project-dir " + dir
	f.says(nodeSetup, "")
	f.effect(nodeSetup, nodeSetUp(f, setup.User, dir))
	f.says(bin(f, setup.Node)+" enroll --service user --project-dir "+dir+" --hub wss://hub.example.com/enroll --enroll-token enr_abc", "")

	installed, w := install(t, f, "", func(a *wizard.Answers, _ wizard.Machine) {
		a.Mode, a.Pieces, a.Linger = wizard.Choose, []string{"node"}, wizard.No
		a.Enroll = "--hub wss://hub.example.com/enroll --enroll-token enr_abc"
	})

	if w.Installed[wizard.Node] != installing {
		t.Fatalf("precondition: the node is not seen at %s: %v", installing, w.Installed)
	}
	want := []string{
		"node configured, checkouts in ~/projects",
		"node enrolled with wss://hub.example.com/enroll",
		"node restarted",
	}
	if got := did(installed); !slices.Equal(got, want) {
		t.Fatalf("the install did:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, line := range f.asked {
		if strings.HasPrefix(line, "gh release download") || strings.Contains(line, "apt-get") {
			t.Errorf("a node already at the release was installed again: %q", line)
		}
	}
}

// The first failure stops the install, saying what failed and what it said,
// and a recovery code shown before it is not lost.
func TestTheFirstFailureStopsTheInstall(t *testing.T) {
	f := newFixture(t)
	ready(t, f)
	debs := []string{debOf("hubd"), debOf("node")}
	ghAnswers(t, f, debs...)
	staging := staged(t, f, installTag, debs...)
	apt := aptInstalls(staging, debs...)
	f.says(apt, "")
	f.effect(apt, debInstalls(f, setup.Hub, setup.Node))
	f.says("sudo -n "+bin(f, setup.Hub)+" setup --service system --relay-host proxy.distributed.localhost:29300 --relay-scheme http", linuxRecovery)
	f.fails("sudo -n "+bin(f, setup.Hub)+" password --service system", "no database at /var/lib/distributed-hubd/hub.db")

	installed, _ := install(t, f, staging, func(*wizard.Answers, wizard.Machine) {})

	if !installed.Failed() {
		t.Fatalf("the install did not fail: %v", did(installed))
	}
	last := did(installed)[len(installed.Done)-1]
	if !strings.HasPrefix(last, "failed: hubd distributed-hubd password") || !strings.Contains(last, "no database at") {
		t.Errorf("the failure says %q", last)
	}
	if installed.RecoveryCode != "abcd-efgh-ijkl" {
		t.Errorf("the recovery code shown before the failure is %q", installed.RecoveryCode)
	}
	for _, line := range f.asked {
		if strings.HasPrefix(line, bin(f, setup.Node)+" setup") || strings.Contains(line, "check-system") {
			t.Errorf("the install went on after the failure: %q", line)
		}
	}
}

// With no TPM2 the hub cannot seal its key, and the review says so before
// anything is done.
func TestNoTPMBlocksTheHub(t *testing.T) {
	f := newFixture(t)
	f.noTPM = true
	ghAnswers(t, f, debOf("hubd"), debOf("node"))

	w, _, err := doctor.InstallMachine(t.Context(), f.machine(), nil, "", installing)
	if err != nil {
		t.Fatal(err)
	}
	if w.TPM {
		t.Fatal("a machine with no TPM2 is seen with one")
	}

	a := wizard.New(w)
	if why := wizard.Blocked(w, a); !strings.HasPrefix(why, "This machine has no TPM2.") {
		t.Errorf("everything on a machine with no TPM2 is blocked with %q", why)
	}
	a.Mode, a.Pieces = wizard.Choose, []string{"node"}
	if why := wizard.Blocked(w, a); why != "" {
		t.Errorf("a node is blocked on the TPM: %s", why)
	}
}

// Without gh logged in nothing can be downloaded, and the release is not asked
// for at all; the review says what to do.
func TestNoGHBlocksTheInstall(t *testing.T) {
	f := newFixture(t)
	f.fails("gh auth status", "You are not logged into any GitHub hosts. To log in, run: gh auth login")

	w, release, err := doctor.InstallMachine(t.Context(), f.machine(), nil, "", installing)
	if err != nil {
		t.Fatal(err)
	}
	if w.GH {
		t.Fatal("gh logged out is seen as logged in")
	}
	if release.Version != installing {
		t.Errorf("the release is %q, want the one named", release.Version)
	}
	for _, line := range f.asked {
		if strings.HasPrefix(line, "gh release") {
			t.Errorf("the release was asked of a gh that is not logged in: %q", line)
		}
	}
	if why := wizard.Blocked(w, wizard.New(w)); why != "Install gh and log in: sudo apt install gh && gh auth login" {
		t.Errorf("blocked with %q", why)
	}
}

// macSetup is a Mac's daemon setup as it runs there: it writes the env file
// the formula's service reads and restarts the service through
// setup.Control, which says the line it ran — and the daemon then answers.
// The install relies on setup doing the start, so the daemon answering is
// this effect's and nothing else's.
func macSetup(f *fixture, daemon setup.Daemon, line, said string, started func()) {
	f.says(line, said+"brew services restart "+daemon.Unit+"\n")
	f.effect(line, started)
}

// onAMac is a Mac with gh logged in and the tap's release recorded, and the
// daemons' setup, password and enrol arranged as that Mac runs them.
func onAMac(t *testing.T, f *fixture) (hubSetupLine, password, nodeSetup, enroll string) {
	t.Helper()

	f.machineGOOS = "darwin"
	if f.machineArch == "" {
		f.machineArch = "arm64"
	}
	ready(t, f)
	// The disk image is Apple Silicon's alone, as the release builds it.
	ghAnswers(t, f, "distributed-app_"+installing+"_darwin_arm64.dmg")
	dir := filepath.Join(f.home, "projects")

	f.says("brew tap SvenAndBits/distributed-sbx https://github.com/SvenAndBits/homebrew-distributed-sbx", "")
	f.says("brew trust svenandbits/distributed-sbx", "")
	f.says("xattr -dr com.apple.quarantine "+filepath.Join(f.root, "Applications", "Distributed.app"), "")
	hubSetupLine = bin(f, setup.Hub) + " setup --relay-host proxy.distributed.localhost:29300 --relay-scheme http"
	macSetup(f, setup.Hub, hubSetupLine,
		"\nEncryption at rest is on. This is the hub's recovery code, shown once:\n\n    mnop-qrst\n\nSave it.\n",
		hubSetUp(f, setup.User))
	password = bin(f, setup.Hub) + " password"
	f.says(password, "")
	nodeSetup = bin(f, setup.Node) + " setup --project-dir " + dir
	macSetup(f, setup.Node, nodeSetup, "", nodeSetUp(f, setup.User, dir))
	enroll = bin(f, setup.Node) + " enroll --project-dir " + dir
	f.says(enroll, "")

	return hubSetupLine, password, nodeSetup, enroll
}

// On macOS the pieces come from the tap, the daemons are Homebrew's services
// run as the operator with no sudo anywhere, started by their own setup, the
// hub's key is in the Keychain, and the app is cleared for its first launch.
func TestEverythingOnMacOS(t *testing.T) {
	f := newFixture(t)
	hubSetupLine, password, nodeSetup, enroll := onAMac(t, f)
	formulae := "brew install distributed-hubd distributed-node"
	f.says(formulae, "")
	f.effect(formulae, func() {
		f.installs(setup.Hub, installing)
		f.installs(setup.Node, installing)
	})
	f.says("brew install --cask distributed", "")
	xattr := "xattr -dr com.apple.quarantine " + filepath.Join(f.root, "Applications", "Distributed.app")

	installed, w := install(t, f, "", func(*wizard.Answers, wizard.Machine) {})

	if !w.MacOS || slices.Contains(wizard.Steps(w, wizard.New(w)), wizard.Scope) {
		t.Fatalf("precondition: not asked as a Mac: %+v", w)
	}
	want := []string{
		"installed hub, node, app " + installing,
		"app cleared for first launch (quarantine removed)",
		"hubd configured",
		"hubd database encrypted with a key in your Keychain",
		"hubd started",
		"hubd password set",
		"hubd relay on proxy.distributed.localhost:29300",
		"node configured, checkouts in ~/projects",
		"node enrolled with the hub on this machine",
		"node started",
	}
	if got := did(installed); !slices.Equal(got, want) {
		t.Fatalf("the install did:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	ranInOrder(t, f, formulae, "brew install --cask distributed", xattr, hubSetupLine, password, nodeSetup, enroll)
	for _, line := range f.asked {
		if strings.HasPrefix(line, "sudo ") || strings.HasPrefix(line, "systemctl") || strings.HasPrefix(line, "brew services") {
			t.Errorf("a Mac was asked %q", line)
		}
	}
	if installed.RecoveryCode != "mnop-qrst" {
		t.Errorf("the recovery code is %q", installed.RecoveryCode)
	}
}

// A Mac with older pieces has them upgraded through brew, as update does, and
// set up again.
func TestReconfiguringAMacUpgradesThroughBrew(t *testing.T) {
	f := newFixture(t)
	f.installs(setup.Hub, "7.14.0")
	f.installs(setup.Node, installing)
	_, _, _, _ = onAMac(t, f)
	upgrade := "brew upgrade distributed-hubd"
	f.says(upgrade, "")
	f.effect(upgrade, func() { f.installs(setup.Hub, installing) })
	f.says("brew install --cask distributed", "")

	installed, _ := install(t, f, "", func(*wizard.Answers, wizard.Machine) {})

	if installed.Failed() {
		t.Fatalf("the install failed: %v", did(installed))
	}
	if got := did(installed)[0]; got != "installed hub, app "+installing {
		t.Errorf("installed %q", got)
	}
	ranInOrder(t, f, upgrade, "brew install --cask distributed")
	for _, line := range f.asked {
		if strings.HasPrefix(line, "brew install distributed-") || strings.Contains(line, "brew upgrade distributed-node") {
			t.Errorf("a formula at the tap's version, or one that is here, was installed: %q", line)
		}
	}
}

// Settings a Mac's node service still carries in its plist are copied into its
// environment file before setup restarts the service without them.
func TestReconfiguringAMacCarriesThePlistSettingsFirst(t *testing.T) {
	f := newFixture(t)
	f.installs(setup.Hub, installing)
	f.installs(setup.Node, installing)
	_, _, nodeSetup, _ := onAMac(t, f)
	f.says("brew install --cask distributed", "")
	recorded, err := os.ReadFile(filepath.Join("testdata", "homebrew.mxcl.distributed-node.plist"))
	if err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(f.home, "Library", "LaunchAgents", "homebrew.mxcl.distributed-node.plist"), string(recorded))
	env := filepath.Join(f.home, ".config", "distributed", "node.env")
	setUp := f.effects[nodeSetup]
	f.effect(nodeSetup, func() {
		if read, err := setup.ReadEnv(env); err != nil || read["DISTRIBUTED_NAME"] != "Q&A box" {
			t.Errorf("the node was set up before its plist's settings were carried: %v %v", read, err)
		}
		setUp()
	})

	installed, _ := install(t, f, "", func(*wizard.Answers, wizard.Machine) {})

	if installed.Failed() {
		t.Fatalf("the install failed: %v", did(installed))
	}
	if !slices.ContainsFunc(did(installed), func(line string) bool { return strings.Contains(line, "homebrew.env-file: copied") }) {
		t.Errorf("the install did not say it carried the settings: %v", did(installed))
	}
}

// brew installs what the tap carries and nothing else, so any other release
// named is refused in the review.
func TestAMacRefusesAnotherRelease(t *testing.T) {
	f := newFixture(t)
	f.machineGOOS = "darwin"
	ghAnswers(t, f)

	w, release, err := doctor.InstallMachine(t.Context(), f.machine(), nil, "v7.14.0", "7.14.0")
	if err != nil {
		t.Fatal(err)
	}
	if release.Tag != installTag {
		t.Errorf("a Mac installs %s, want the tap's %s", release.Tag, installTag)
	}
	if why := wizard.Blocked(w, wizard.New(w)); !strings.Contains(why, "selecting release v7.14.0 with --release is not supported on macOS") {
		t.Errorf("blocked with %q", why)
	}

	w, _, err = doctor.InstallMachine(t.Context(), f.machine(), nil, installTag, "7.14.0")
	if err != nil {
		t.Fatal(err)
	}
	if w.Refused != "" {
		t.Errorf("the tap's own release is refused: %s", w.Refused)
	}
}

// With no user manager to keep, lingering is not asked about but done, before
// anything runs as the operator, and the manager it starts is waited for and
// named to what runs next.
func TestWithNoUserManagerLingeringStartsOne(t *testing.T) {
	f := newFixture(t)
	ready(t, f)
	f.says("systemctl --user is-system-running", "Failed to connect to bus: No medium found")
	t.Setenv("XDG_RUNTIME_DIR", "")
	ghAnswers(t, f, debOf("node"))
	debInstalls(f, setup.Node)()
	dir := filepath.Join(f.home, "projects")
	nodeSetup := bin(f, setup.Node) + " setup --service user --project-dir " + dir
	f.says(nodeSetup, "")
	f.effect(nodeSetup, nodeSetUp(f, setup.User, dir))
	f.says(bin(f, setup.Node)+" enroll --service user --project-dir "+dir+" --hub wss://hub.example.com/enroll --enroll-token enr_abc", "")

	installed, w := install(t, f, "", func(a *wizard.Answers, _ wizard.Machine) {
		a.Mode, a.Pieces, a.Linger = wizard.Choose, []string{"node"}, wizard.No
		a.Enroll = "--hub wss://hub.example.com/enroll --enroll-token enr_abc"
	})

	if w.UserManager {
		t.Fatal("precondition: a user manager is seen")
	}
	if installed.Failed() || did(installed)[0] != "node starts at boot" {
		t.Fatalf("the install did %v", did(installed))
	}
	ranInOrder(t, f,
		"sudo -n loginctl enable-linger "+operator(t),
		"env XDG_RUNTIME_DIR=/run/user/1000 systemctl --user is-system-running",
		"systemctl --user daemon-reload", nodeSetup)
	if got := os.Getenv("XDG_RUNTIME_DIR"); got != "/run/user/1000" {
		t.Errorf("what runs next is not told where the manager is: XDG_RUNTIME_DIR=%q", got)
	}
}

// The recovery code is shown once, by setup; a setup that fails after
// showing it keeps it for the end and out of the error.
func TestTheRecoveryCodeStaysOutOfAnError(t *testing.T) {
	f := newFixture(t)
	ready(t, f)
	debs := []string{debOf("hubd")}
	ghAnswers(t, f, debs...)
	staging := staged(t, f, installTag, debs...)
	apt := aptInstalls(staging, debs...)
	f.says(apt, "")
	f.effect(apt, debInstalls(f, setup.Hub))
	f.fails("sudo -n "+bin(f, setup.Hub)+" setup --service system --relay-host proxy.distributed.localhost:29300 --relay-scheme http",
		linuxRecovery+"start the hub: systemctl enable --now distributed-hubd: exit status 1")

	installed, _ := install(t, f, staging, func(a *wizard.Answers, _ wizard.Machine) {
		a.Mode, a.Pieces = wizard.Choose, []string{"hub"}
	})

	last := installed.Done[len(installed.Done)-1]
	if last.Did != doctor.Failed || !strings.Contains(last.Why, "systemctl enable --now") {
		t.Fatalf("the failure says %+v", last)
	}
	if strings.Contains(last.Why, "abcd-efgh-ijkl") {
		t.Errorf("the recovery code is in the error: %s", last.Why)
	}
	if installed.RecoveryCode != "abcd-efgh-ijkl" {
		t.Errorf("the recovery code kept for the end is %q", installed.RecoveryCode)
	}
}

// On Linux an install is of the release named, or else this doctor's own; a
// doctor built from a checkout has none and installs the latest.
func TestTheReleaseALinuxInstallIsOf(t *testing.T) {
	for _, tc := range []struct{ named, own, asked string }{
		{"v7.2.0", "7.15.0", " v7.2.0"},
		{"", installing, " " + installTag},
		{"", "dev", ""},
	} {
		f := newFixture(t)
		f.says("systemctl --user is-system-running", "running")
		f.says("gh auth status", "")
		f.says("gh release view --repo SvenAndBits/distributed-sbx --json tagName,assets"+tc.asked,
			`{"tagName":"v7.2.0","assets":[]}`)

		if _, _, err := doctor.InstallMachine(t.Context(), f.machine(), nil, tc.named, tc.own); err != nil {
			t.Errorf("--release %q from doctor %s: %v", tc.named, tc.own, err)
		}
	}
}

// The node and the app are built for Apple Silicon only, so an Intel Mac is
// refused a node, offers neither the node nor the app, and installs the hub on
// its own.
func TestAnIntelMacInstallsOnlyTheHub(t *testing.T) {
	f := newFixture(t)
	f.machineArch = "amd64"
	_, _, _, _ = onAMac(t, f)
	formula := "brew install distributed-hubd"
	f.says(formula, "")
	f.effect(formula, func() { f.installs(setup.Hub, installing) })

	installed, w := install(t, f, "", func(a *wizard.Answers, w wizard.Machine) {
		if why := wizard.Blocked(w, a); !strings.Contains(why, "Apple Silicon") {
			t.Errorf("everything on an Intel Mac is blocked with %q", why)
		}
		a.Mode, a.Pieces = wizard.Choose, []string{"hub"}
	})

	if !w.IntelMac || w.AppAvailable {
		t.Fatalf("an Intel Mac is seen as IntelMac=%v AppAvailable=%v", w.IntelMac, w.AppAvailable)
	}
	a := wizard.New(w)
	a.Mode = wizard.Choose
	for _, option := range a.Fields(w, wizard.Pieces)[0].Question.Options[1:] {
		if !strings.HasSuffix(option.Desc, "not available for this machine") {
			t.Errorf("%s is offered as %q", option.Name, option.Desc)
		}
	}
	if got := did(installed)[0]; got != "installed hub "+installing {
		t.Errorf("installed %q", got)
	}
	for _, line := range f.asked {
		if strings.Contains(line, "--cask") || strings.Contains(line, "distributed-node") || strings.Contains(line, bin(f, setup.Node)) {
			t.Errorf("an Intel Mac was asked %q", line)
		}
	}
}
