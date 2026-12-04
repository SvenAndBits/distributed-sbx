package doctor_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// A machine built out of a temporary directory.
//
// Every one of these tests is about what is on a machine, so every one of them
// needs a machine it can put things on. The alternative — asking questions of
// whatever box the suite runs on — would make the suite's answers depend on
// whether the person running it happens to have a node installed, which for
// this package is not a flaky test, it is no test at all.
type fixture struct {
	t    *testing.T
	root string
	home string

	// answers is what a program says when it is run, keyed by the whole command
	// line. A command not in here has not been arranged for, and the fixture
	// fails the test rather than returning an empty string that some check
	// would then quietly interpret.
	answers map[string]string

	// asked is every command line the machine was asked to run, in order.
	asked []string

	// failures is what a program says when it fails, keyed the same way, and
	// codes the exit status it fails with when that is not 1.
	failures map[string]string
	codes    map[string]int

	// machineGOOS is what the machine says it runs; empty is linux.
	machineGOOS string

	// uid is who is running the doctor; nil is an ordinary operator, 1000.
	uid *int

	// terminal is whether the doctor has a person on its standard input, whom
	// sudo could ask for a password. False unless a test says.
	terminal bool

	// stdin is what a program run through Interact was handed on its standard
	// input, keyed like answers.
	stdin map[string]string

	// onPath is what the PATH resolves, by name. Nothing, unless a test says.
	onPath map[string]string

	// effects is what a command changes on the machine when it runs, keyed
	// like answers: the way installing a package changes what a binary
	// answers to --version afterwards.
	effects map[string]func()

	// noTPM is a machine with no TPM2 for the hub to seal its key to.
	noTPM bool

	// machineArch is the machine's architecture; empty is amd64.
	machineArch string

	// operator is who runs the doctor and the user node; empty is "op".
	operator string

	// github is the loopback server that stands where GitHub does.
	github *github
}

// github is a loopback HTTP server laid out as GitHub is for the doctor: the
// REST API's description of a release under `/api/v3`, and a release's files
// under `/<owner>/<repository>/releases/download/<tag>/`. A path nothing
// arranged is answered 404, as GitHub answers for a release that is not there.
type github struct {
	url string

	mu sync.Mutex
	// releases is the description of each release by tag; "" is the latest.
	releases map[string]string
	// refusals is the status and body a release is refused with, by tag.
	refusals map[string]refusal
	// published is the directory each release's files are served from, by tag.
	published map[string]string
	// requested is every path asked for, in order.
	requested []string
}

// refusal is an answer that is not 200.
type refusal struct {
	status int
	body   string
}

const (
	releaseAPIPath = "/api/v3/repos/SvenAndBits/distributed-sbx/releases/"
	downloadPath   = "/SvenAndBits/distributed-sbx/releases/download/"
)

func newGitHub(t *testing.T) *github {
	t.Helper()

	g := &github{releases: map[string]string{}, refusals: map[string]refusal{}, published: map[string]string{}}
	server := httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(server.Close)
	g.url = server.URL

	return g
}

func (g *github) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.requested = append(g.requested, r.URL.Path)

	if rest, ok := strings.CutPrefix(r.URL.Path, releaseAPIPath); ok {
		tag := ""
		if rest != "latest" {
			tag = strings.TrimPrefix(rest, "tags/")
		}
		if refused, ok := g.refusals[tag]; ok {
			w.WriteHeader(refused.status)
			_, _ = io.WriteString(w, refused.body)

			return
		}
		if said, ok := g.releases[tag]; ok {
			_, _ = io.WriteString(w, said)

			return
		}
	}

	if rest, ok := strings.CutPrefix(r.URL.Path, downloadPath); ok {
		tag, name, _ := strings.Cut(rest, "/")
		if dir, ok := g.published[tag]; ok && name == filepath.Base(name) {
			http.ServeFile(w, r, filepath.Join(dir, name))

			return
		}
	}

	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}

// releaseSays arranges GitHub's description of a release; tag "" is the latest.
func (f *fixture) releaseSays(tag, said string) {
	f.github.mu.Lock()
	defer f.github.mu.Unlock()

	f.github.releases[tag] = said
}

// releaseRefused arranges for GitHub to refuse the question about a release.
func (f *fixture) releaseRefused(tag string, status int, body string) {
	f.github.mu.Lock()
	defer f.github.mu.Unlock()

	f.github.refusals[tag] = refusal{status: status, body: body}
}

// publishes serves a directory as the files of a release.
func (f *fixture) publishes(tag, dir string) {
	f.github.mu.Lock()
	defer f.github.mu.Unlock()

	f.github.published[tag] = dir
}

// requested is every path GitHub was asked for, in order.
func (f *fixture) requested() []string {
	f.github.mu.Lock()
	defer f.github.mu.Unlock()

	return slices.Clone(f.github.requested)
}

// downloaded is whether any file of a release was asked for.
func (f *fixture) downloaded() bool {
	return slices.ContainsFunc(f.requested(), func(path string) bool {
		return strings.HasPrefix(path, downloadPath)
	})
}

// tpm is the machine's TPM2 as setup asks about it: there or not, and never
// sealing anything, since nothing the doctor does seals a key itself.
type tpm bool

func (t tpm) HasTPM2(context.Context) (bool, error) { return bool(t), nil }

func (tpm) Seal(context.Context, []byte) ([]byte, error) {
	return nil, errors.New("the doctor seals nothing")
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	root := t.TempDir()
	home := filepath.Join(root, "home", "operator")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatalf("make the home directory: %v", err)
	}

	// A kernel with delay accounting on, unless a test turns it off.
	delay := filepath.Join(root, "proc", "sys", "kernel", "task_delayacct")
	if err := os.MkdirAll(filepath.Dir(delay), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(delay, []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// sudo has a credential cached, unless a test says it refuses.
	return &fixture{t: t, root: root, home: home, answers: map[string]string{"sudo -n -v": ""}, github: newGitHub(t)}
}

// machine is the fixture as the doctor sees it.
func (f *fixture) machine() doctor.Machine {
	uid := 1000
	if f.uid != nil {
		uid = *f.uid
	}
	terminal := f.terminal

	return doctor.Machine{
		Host: setup.Host{
			Root:   f.root,
			Home:   f.home,
			GOOS:   f.goos(),
			Euid:   &uid,
			Run:    f.run,
			Sealer: tpm(!f.noTPM),
		},
		GitHub:   f.github.url,
		Interact: f.interact,
		Terminal: &terminal,
		// Named, so the repair that puts the operator in a group prints the
		// same line whoever runs the suite.
		Operator: f.operatorName(),
		// Nothing is on the PATH. Everything these tests install is installed
		// somewhere on the fixture's own filesystem, which is the only place a
		// test can put a file.
		Look: func(name string) (string, error) {
			if path, ok := f.onPath[name]; ok {
				return path, nil
			}

			return "", os.ErrNotExist
		},
		// One architecture whatever the suite runs on, so the asset a plan
		// names is the same asset in every run and the recorded release below
		// can carry it.
		Arch: f.arch(),
	}
}

func (f *fixture) operatorName() string {
	if f.operator != "" {
		return f.operator
	}

	return "op"
}

func (f *fixture) arch() string {
	if f.machineArch != "" {
		return f.machineArch
	}

	return "amd64"
}

func (f *fixture) run(ctx context.Context, name string, args ...string) (string, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.asked = append(f.asked, line)

	// A program is not started under a context that has ended, as exec's
	// CommandContext refuses to: what a cancelled update still runs is what
	// it runs under a context of its own.
	if err := ctx.Err(); err != nil {
		return "", err
	}

	if said, failing := f.failures[line]; failing {
		code := 1
		if f.codes != nil && f.codes[line] != 0 {
			code = f.codes[line]
		}

		return said, exitStatus(code)
	}

	if effect, changes := f.effects[line]; changes {
		effect()
		// A context that ended while the program ran kills it, as
		// exec's CommandContext does.
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}

	said, ok := f.answers[line]
	if !ok {
		// Deliberately not an empty success. A check that runs a command this
		// fixture has not been told about is a check reading an answer nobody
		// wrote, and the test that follows would be asserting on a default.
		return "", fmt.Errorf("nothing arranged an answer for %q", line)
	}

	return said, nil
}

// interact is run for a program that may ask the operator something: the same
// recorded answers, with what it was handed on its standard input kept, and a
// failure's words on its standard error, where such a program says them.
func (f *fixture) interact(ctx context.Context, stdin io.Reader, stderr io.Writer, name string, args ...string) (string, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	if stdin != nil {
		given, err := io.ReadAll(stdin)
		if err != nil {
			return "", fmt.Errorf("read what %s was handed: %w", name, err)
		}
		if f.stdin == nil {
			f.stdin = map[string]string{}
		}
		f.stdin[line] = string(given)
	}

	said, err := f.run(ctx, name, args...)
	if _, failing := f.failures[line]; failing && stderr != nil {
		if _, werr := io.WriteString(stderr, said); werr != nil {
			return "", werr
		}

		return "", err
	}

	return said, err
}

// exitStatus is a program's failure as exec reports it: with a code.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func (e exitStatus) ExitCode() int { return int(e) }

// effect arranges what a command changes on the machine when it runs.
func (f *fixture) effect(line string, change func()) {
	if f.effects == nil {
		f.effects = map[string]func(){}
	}
	f.effects[line] = change
}

// ran is whether the machine was asked to run this exact command line.
func (f *fixture) ran(line string) bool {
	for _, asked := range f.asked {
		if asked == line {
			return true
		}
	}

	return false
}

// says arranges what a program answers.
func (f *fixture) says(line, said string) {
	f.answers[line] = said
}

// fails arranges for a program to fail, saying why.
func (f *fixture) fails(line, said string) {
	if f.failures == nil {
		f.failures = map[string]string{}
	}
	f.failures[line] = said
}

// installs puts a daemon's binary where the .deb puts it, and arranges for it
// to report a version.
func (f *fixture) installs(daemon setup.Daemon, version string) string {
	f.t.Helper()

	path := filepath.Join(f.root, "usr", "bin", daemon.Unit)
	f.write(path, "#!/bin/sh\n")

	f.says(path+" --version", version)
	// Not a .deb and not Homebrew: nothing in the fixture claims it, which is
	// what `unmanaged` means and what a test that has not said otherwise has.
	f.says("dpkg -S "+path, "")

	return path
}

// unit puts a unit file in a scope, which is what makes the scope exist.
func (f *fixture) unit(daemon setup.Daemon, scope setup.Scope) {
	f.t.Helper()

	dir := filepath.Join(f.root, "usr", "lib", "systemd", "system")
	if scope == setup.User {
		dir = filepath.Join(f.home, ".config", "systemd", "user")
	}

	f.write(filepath.Join(dir, daemon.Unit+".service"), "[Unit]\n")
}

// turnedOn arranges systemctl's answers so a scope reads as on or off.
//
// Both questions, because that is what setup.Host asks: `is-enabled` first and
// `is-active` after it, and a scope is on if either says so.
func (f *fixture) turnedOn(daemon setup.Daemon, scope setup.Scope, on bool) {
	f.t.Helper()

	prefix := "systemctl "
	if scope == setup.User {
		prefix = "systemctl --user "
	}

	enabled, active := "disabled", "inactive"
	if on {
		enabled, active = "enabled", "active"
	}

	f.says(prefix+"is-enabled "+daemon.Unit, enabled)
	f.says(prefix+"is-active "+daemon.Unit, active)
}

// env writes an environment file for a scope.
func (f *fixture) env(daemon setup.Daemon, scope setup.Scope, settings map[string]string) string {
	f.t.Helper()

	path := filepath.Join(f.root, "etc", "distributed", daemon.Env)
	if scope == setup.User {
		path = filepath.Join(f.home, ".config", "distributed", daemon.Env)
	}

	var lines strings.Builder
	for name, value := range settings {
		fmt.Fprintf(&lines, "%s=%s\n", name, value)
	}
	f.write(path, lines.String())

	return path
}

func (f *fixture) write(path, content string) {
	f.t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatalf("make %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatalf("write %s: %v", path, err)
	}
}

// check runs the doctor against the fixture.
func (f *fixture) check() doctor.Report {
	f.t.Helper()

	report, err := doctor.Check(f.t.Context(), f.machine())
	if err != nil {
		f.t.Fatalf("check: %v", err)
	}

	return report
}

// result is one check's result, failing the test when there is none — a test
// that silently skipped a missing check would pass for the wrong reason.
func result(t *testing.T, report doctor.Report, check string) doctor.Result {
	t.Helper()

	found, ok := report.Find(check)
	if !ok {
		var ran []string
		for _, r := range report.Results {
			ran = append(ran, r.Check)
		}
		t.Fatalf("no result for %q; the checks that ran were %v", check, ran)
	}

	return found
}

func wantStatus(t *testing.T, got doctor.Result, want doctor.Status) {
	t.Helper()

	if got.Status != want {
		t.Errorf("%s is %s, want %s\n  observed: %s", got.Check, got.Status, want, got.Observed)
	}
}

func (f *fixture) goos() string {
	if f.machineGOOS != "" {
		return f.machineGOOS
	}

	return "linux"
}

// hello is a hub's loopback hello at this version, as hubd answers it, and the
// address it answers on: what a hub fixture names as DISTRIBUTED_ADDR, so the
// doctor asks this and never whatever happens to run on the suite's machine.
func hello(t *testing.T, version string) string {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/hub/hello" {
			http.NotFound(w, r)

			return
		}
		_, _ = fmt.Fprintf(w, `{"product":"distributed-hubd","version":%q}`, version)
	}))
	t.Cleanup(server.Close)

	return server.Listener.Addr().String()
}

// notAHub is an address something answers on that is not a hub.
func notAHub(t *testing.T) string {
	t.Helper()

	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)

	return server.Listener.Addr().String()
}
