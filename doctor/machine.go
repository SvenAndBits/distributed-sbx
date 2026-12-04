package doctor

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor/ask"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Machine is what the doctor is allowed to touch.
//
// The zero value is the real machine, which is the shape setup.Host already
// established and the reason this wraps one rather than reimplementing it: the
// scope questions — which unit exists, which was turned on, which environment
// file that scope reads, and the ambiguity when both are on — are answered
// there, are already tested there, and are exactly the questions the doctor
// starts from.
//
// Everything the doctor adds is here for the same reason the Host's fields are
// there: so a test can ask a question of a temporary directory. A suite that
// had to run the real systemctl, look at the real /usr/bin and run the real
// installed daemon would be a suite that passes or fails on the machine it
// happens to be on, which for a program whose whole subject is "what is on this
// machine" is not a test at all.
type Machine struct {
	// Desktop overrides desktop-context observation for isolated fixtures.
	Desktop *bool
	// Host is the filesystem, the scopes and the way to run a program.
	Host setup.Host

	// Settle is how long a restarted node is given to come back. Zero is the
	// package's default; Fix sets it from its options before an Apply runs.
	Settle time.Duration
	// Arch is the architecture this machine is, in Go's spelling. Empty is
	// runtime.GOARCH; a test says otherwise so a plan for an arm64 machine can
	// be asked for on an amd64 one.
	Arch string

	// GitHub is the base URL releases are asked of and downloaded from, laid
	// out as a GitHub server is: the REST API under `/api/v3`, a release's
	// files under `/<owner>/<repository>/releases/download/<tag>/`. Empty is
	// github.com and api.github.com. Only a loopback server is accepted
	// (releaseSource); the command reads it from GitHubEnv.
	GitHub string

	// Look resolves a program on the PATH. Nil is exec.LookPath.
	//
	// Not rooted at Host.Root and deliberately so: a PATH lookup is about the
	// process's own environment and cannot be relocated into a temporary
	// directory. A test that wants to say what is on the PATH says it here, and
	// the rooted candidate paths below cover everything else.
	Look func(name string) (string, error)

	// Interact runs a program that may ask the operator something, with the
	// standard input and standard error named, and answers with what it wrote
	// to its standard output. Nil runs it for real; a test records what would
	// have run.
	//
	// A sibling of Host.Run rather than a change to it: setup's runner answers
	// with everything a program said, which is what its callers parse.
	Interact func(ctx context.Context, stdin io.Reader, stderr io.Writer, name string, args ...string) (string, error)

	// Terminal is whether this process's standard input is a terminal, which
	// is whether there is anybody sudo can ask for a password. Nil asks.
	Terminal *bool

	// Operator is the login name of whoever runs this process, which is who
	// the user unit runs the node as. Empty is user.Current; a test names one
	// so the command a repair prints does not depend on who runs the suite.
	Operator string
}

// operator is the login name the user unit's node runs as.
func (m Machine) operator() (string, error) {
	if m.Operator != "" {
		return m.Operator, nil
	}

	current, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("find who runs this program: %w", err)
	}

	return current.Username, nil
}

func (m Machine) look(name string) (string, error) {
	if m.Look != nil {
		return m.Look(name)
	}

	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("look for %s on the PATH: %w", name, err)
	}

	return path, nil
}

// run runs a program and answers with what it said.
//
// Bounded, because everything the doctor runs is being run to ask it a question
// — a version, a package name — and a program that has not answered in this
// long is not going to. The doctor is a command an operator is watching, and a
// wedged binary must cost one check rather than the run.
func (m Machine) run(ctx context.Context, name string, args ...string) (string, error) {
	return m.ask(ctx, askTimeout, name, args...)
}

// ask is run with the patience named, for the one question that crosses a
// network rather than the machine.
func (m Machine) ask(ctx context.Context, patience time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()

	if m.Host.Run != nil {
		said, err := m.Host.Run(ctx, name, args...)
		if err != nil {
			return said, fmt.Errorf("run %s: %w", name, err)
		}

		return said, nil
	}

	command := exec.CommandContext(ctx, name, args...)

	output, err := command.CombinedOutput()
	said := strings.TrimSpace(string(output))
	if err != nil {
		return said, fmt.Errorf("run %s: %w", name, err)
	}

	return said, nil
}

// askTimeout bounds one question put to a program on this machine.
const askTimeout = 5 * time.Second

// promptTimeout bounds anything that may ask the operator for a password: a
// person typing it, or walking back to the terminal to do so.
const promptTimeout = 5 * time.Minute

// interact runs a program that may ask the operator something, capturing its
// standard output. stdin nil is this process's own; stderr nil is this
// process's own too, which is where sudo's prompt has to arrive.
func (m Machine) interact(
	ctx context.Context, patience time.Duration, stdin io.Reader, stderr io.Writer, name string, args ...string,
) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()

	if m.Interact != nil {
		said, err := m.Interact(ctx, stdin, stderr, name, args...)
		if err != nil {
			return said, fmt.Errorf("run %s: %w", name, err)
		}

		return said, nil
	}

	if stdin == nil {
		stdin = os.Stdin
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	command := exec.CommandContext(ctx, name, args...)
	command.Stdin = stdin
	command.Stderr = stderr
	// A program run as root through sudo cannot be killed by the operator's
	// process, and a killed sudo leaves its child behind. SIGTERM is one sudo
	// relays to what it runs; WaitDelay bounds how long that is waited for.
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	command.WaitDelay = interactWaitDelay

	output, err := command.Output()
	said := strings.TrimSpace(string(output))
	if err != nil {
		return said, fmt.Errorf("run %s: %w", name, err)
	}

	return said, nil
}

// interactWaitDelay is how long a program told to stop is given before it is
// killed and its pipes are closed.
const interactWaitDelay = 10 * time.Second

// terminal is whether there is a person on this process's standard input.
func (m Machine) terminal() bool {
	if m.Terminal != nil {
		return *m.Terminal
	}

	return ask.Terminal(os.Stdin)
}

// path joins a path onto the machine's root, so every filesystem question this
// package asks lands inside a test's temporary directory when it has one.
func (m Machine) path(parts ...string) string {
	root := m.Host.Root
	if root == "" {
		root = string(filepath.Separator)
	}

	return filepath.Join(append([]string{root}, parts...)...)
}

// unrooted is path as the machine names it, without the root path joins on:
// the length a process on that machine sees. The real machine has no root, so
// this changes only a test's temporary directory.
func (m Machine) unrooted(path string) string {
	if m.Host.Root == "" {
		return path
	}
	rel, err := filepath.Rel(m.Host.Root, path)
	if err != nil || !filepath.IsLocal(rel) {
		// Caller validation: a path outside the root is already the machine's.
		return path
	}
	return string(filepath.Separator) + rel
}

// exists reports whether a path is there at all.
func exists(path string) bool {
	_, err := os.Stat(path)

	return err == nil
}

// statPath is os.Stat, named so the one caller that needs to distinguish
// "there is nothing there" from "it would not answer" reads as what it is.
func statPath(path string) (os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("look at %s: %w", path, err)
	}

	return info, nil
}

// settle is how long to wait for a restarted node.
func (m Machine) settle() time.Duration {
	if m.Settle > 0 {
		return m.Settle
	}

	return settleTimeout
}

// arch is the architecture a package for this machine is named with.
func (m Machine) arch() string {
	if m.Arch != "" {
		return m.Arch
	}

	return runtime.GOARCH
}

// platform is os_arch, the way a tarball is named.
func (m Machine) platform() string {
	return m.goos() + "_" + m.arch()
}

// goos is the operating system this machine runs, in Go's spelling.
func (m Machine) goos() string {
	if m.Host.GOOS != "" {
		return m.Host.GOOS
	}

	return runtime.GOOS
}
