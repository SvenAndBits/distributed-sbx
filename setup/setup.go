// Package setup is what the two daemons' `setup`, `enroll` and `password`
// commands have in common: the environment file a packaged daemon is configured
// by, the service unit it is started as, and reading a secret from whoever is
// running the command.
//
// It exists because a node and a hub are installed the same way. There is no
// reason for two daemons in one product to be set up two different ways, and
// two copies of "merge an env file and restart a unit" is how they would drift
// apart.
//
// Nothing here is a package-level default. A Host carries the filesystem, the
// home directory and the way to run a program, so every path through this
// package can be exercised against a temporary directory and a recorded command
// rather than against the machine the test happens to run on.
package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Scope is whether a daemon is installed machine-wide or for one user.
//
// The difference is not cosmetic: the two read different environment files and
// are controlled by different systemd managers, so writing one and restarting
// the other leaves the real daemon running the old configuration.
type Scope string

const (
	// System is the unit under /etc, started by the machine's systemd.
	System Scope = "system"
	// User is the unit under the operator's home, started by theirs.
	User Scope = "user"
)

// Daemon is one of the two programs this package installs, named the way the
// machine names it.
type Daemon struct {
	// Unit is the systemd unit and the Homebrew service, which are the same
	// word: "distributed-node".
	Unit string

	// Env is the base name of the environment file the unit reads, which is not
	// the same word: "node.env".
	Env string
}

// The two daemons.
var (
	Node = Daemon{Unit: "distributed-node", Env: "node.env"}
	Hub  = Daemon{Unit: "distributed-hubd", Env: "hubd.env"}
)

// Host is the machine this command is running on.
//
// The zero value is the real one. A test fills in Root, Home and Run, and then
// nothing in this package touches anything outside its temporary directory.
type Host struct {
	// Root is the filesystem the units and /etc live on. Empty is "/".
	Root string

	// Home is the operator's home directory. Empty is os.UserHomeDir.
	Home string

	// GOOS is the operating system this is installing on. Empty is
	// runtime.GOOS. macOS has no systemd, and this is how a test says so.
	GOOS string

	// Euid is who is running this command. Nil is the real one; a test says
	// otherwise, because the root and non-root answers are both worth proving and
	// a suite runs as one of them.
	Euid *int

	// SudoUser is the operator `sudo` was invoked by, if it was. Nil reads
	// SUDO_USER. It is not used to pick anything — it is used to say that a
	// choice could not see everything, because `systemctl --user` under sudo
	// asks root's user manager and not theirs.
	SudoUser *string

	// Run runs a program, waits for it, and answers with whatever it said. Nil
	// runs it for real; a test records what would have been run, because
	// `systemctl enable` on the machine running the suite is not a test, it is a
	// change.
	//
	// The output is part of the answer because one caller needs it: deciding
	// which of the two units is the one doing the work is a question only
	// systemctl can answer, and it answers in words.
	Run func(ctx context.Context, name string, args ...string) (string, error)

	// Sealer seals the hub's data encryption key to this machine's TPM2 through
	// systemd-creds. Nil is the real one; a test fills it in, so the encryption
	// bootstrap runs against a fake without a TPM.
	Sealer Sealer
}

// ErrNoSystemd reports a machine that does not have units to control. macOS is
// the one that matters: Homebrew's services are launchd, driven through `brew
// services`, and pretending to drive them with systemctl would fail in a way
// that reads like a bug.
var ErrNoSystemd = fmt.Errorf("setup: this machine has no systemd")

func (h Host) root() string {
	if h.Root == "" {
		return string(filepath.Separator)
	}

	return h.Root
}

// home is the operator's home directory, which the user-scope paths are built
// from.
func (h Host) home() (string, error) {
	if h.Home != "" {
		return h.Home, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("setup: find the home directory: %w", err)
	}

	return home, nil
}

// Uid is who is running this command, as the kernel decides what they may open —
// the effective uid, not the real one. They differ under a setuid binary and are
// the same under sudo, and file ownership is an effective-uid question either way.
func (h Host) Uid() int {
	if h.Euid != nil {
		return *h.Euid
	}

	return os.Geteuid()
}

func (h Host) sudoUser() string {
	if h.SudoUser != nil {
		return *h.SudoUser
	}

	return os.Getenv("SUDO_USER")
}

func (h Host) goos() string {
	if h.GOOS == "" {
		return runtime.GOOS
	}

	return h.GOOS
}

// Systemd is whether this machine is controlled by units at all. Where it is
// not, the daemons are Homebrew's services.
func (h Host) Systemd() bool {
	return h.goos() == "linux"
}

// EnvPath is where a daemon reads its configuration in one scope.
//
// The system path is under /etc because that is what the packaged unit names;
// the user one is under the operator's config directory, which is what the user
// unit names and what a Homebrew service passes as --env-file. Neither is
// guessed — both are written down in packaging/systemd/*.service and
// packaging/homebrew/*.rb.in, and this has to agree with them.
func (h Host) EnvPath(d Daemon, scope Scope) (string, error) {
	if scope == System {
		return filepath.Join(h.root(), "etc", "distributed", d.Env), nil
	}

	home, err := h.home()
	if err != nil {
		return "", err
	}

	return filepath.Join(home, ".config", "distributed", d.Env), nil
}

// unitDirs is where a unit file for one scope may have been installed. A .deb
// puts its units under /usr/lib; an operator who wrote their own puts them under
// /etc or ~/.config.
func (h Host) unitDirs(scope Scope) ([]string, error) {
	if scope == System {
		return []string{
			filepath.Join(h.root(), "etc", "systemd", "system"),
			filepath.Join(h.root(), "usr", "lib", "systemd", "system"),
			filepath.Join(h.root(), "lib", "systemd", "system"),
		}, nil
	}

	home, err := h.home()
	if err != nil {
		return nil, err
	}

	return []string{
		filepath.Join(home, ".config", "systemd", "user"),
		filepath.Join(h.root(), "etc", "systemd", "user"),
		filepath.Join(h.root(), "usr", "lib", "systemd", "user"),
		filepath.Join(h.root(), "lib", "systemd", "user"),
	}, nil
}

// Installed is the scopes this daemon has a unit file in, in the order System,
// User.
//
// Deliberately not the thing Choose uses. The .deb ships both units — which unit
// a machine wants is not a package's decision, so it installs each and enables
// neither — so on the ordinary Debian install this answers "both" and settles
// nothing. What it is good for is the question Control asks: is there a unit here
// to enable at all, or is this a daemon somebody runs by hand.
func (h Host) Installed(d Daemon) ([]Scope, error) {
	if !h.Systemd() {
		return nil, nil
	}

	var found []Scope
	for _, scope := range []Scope{System, User} {
		dirs, err := h.unitDirs(scope)
		if err != nil {
			// No home directory is not a reason to refuse to look for the
			// system unit, which is the one that does not need one.
			if scope == User {
				continue
			}

			return nil, err
		}

		for _, dir := range dirs {
			if _, err := os.Stat(filepath.Join(dir, d.Unit+".service")); err == nil {
				found = append(found, scope)

				break
			}
		}
	}

	return found, nil
}

// TurnedOn is the scopes where this daemon's unit has actually been turned on —
// enabled, or running right now.
//
// This is the question that matters, and the unit files cannot answer it. Both
// are installed on every .deb machine, so "which unit exists" is always "both";
// "which one did the operator turn on" is the one thing that distinguishes the
// daemon doing the work from the unit file beside it.
func (h Host) TurnedOn(ctx context.Context, d Daemon) ([]Scope, error) {
	if !h.Systemd() {
		return nil, nil
	}

	var found []Scope
	for _, scope := range []Scope{System, User} {
		on, err := h.on(ctx, d, scope)
		if err != nil {
			return nil, err
		}
		if on {
			found = append(found, scope)
		}
	}

	return found, nil
}

// on is whether this daemon is enabled or running in one scope.
//
// Both, because they come apart in ways that matter. A unit enabled but stopped
// is the one that comes back on the next boot, and it is the one an operator
// means — including the "daemon is installed but broken" case this whole command
// exists for, where `is-active` says `failed`. A unit started by hand and never
// enabled is the one running right now, and it is also the one they mean.
// Neither is the unit file a package left on the disk that nobody ever turned on.
//
// The word, not the exit status. Measured against systemd 257: `is-enabled`
// answers `enabled`, `enabled-runtime`, `linked`, `linked-runtime`, `static`,
// `indirect`, `disabled`, `masked` or `not-found`, and exits 0 for `static` as
// well as for `enabled`; `is-active` answers `active`, `activating`, `reloading`,
// `deactivating`, `inactive`, `failed` or `not-found`, and exits 4 for a unit that
// does not exist while still printing `inactive`. So an exit code alone would
// count a unit that is not installed at all — and would miss a `linked` one,
// whose `is-enabled` prints a word that means on and exits non-zero.
//
// `static` is deliberately not on the enabled list — a unit with no [Install]
// section is not one anybody enabled — but a static unit that happens to be
// running is still caught by `is-active` below, which is right: whatever is
// running is the daemon doing the work.
//
// An error is the answer "no". `systemctl --user` against a machine with no user
// manager — no session, no lingering — fails outright, and that is a scope this
// daemon is certainly not working in.
func (h Host) on(ctx context.Context, d Daemon, scope Scope) (bool, error) {
	for _, question := range []string{"is-enabled", "is-active"} {
		said, err := h.ask(ctx, scope, question, d.Unit)
		if err != nil && said == "" {
			continue
		}

		switch strings.TrimSpace(said) {
		case "enabled", "enabled-runtime", "linked", "linked-runtime",
			"active", "activating", "reloading", "deactivating", "failed":
			return true, nil
		}
	}

	return false, nil
}

// ask runs a systemctl query and answers with what it said.
func (h Host) ask(ctx context.Context, scope Scope, args ...string) (string, error) {
	if scope == User {
		args = append([]string{"--user"}, args...)
	}

	run := h.runner()

	// The caller's context with a short deadline on top: this is a question asked
	// to decide what to do next, and a systemd that is wedged should not hold a
	// command an operator is watching.
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	return run(ctx, "systemctl", args...)
}

// queryTimeout bounds one systemctl question. Answering takes milliseconds or
// the manager is not there to answer.
const queryTimeout = 5 * time.Second

// ErrAmbiguous reports a machine running both units, with nothing said about
// which one was meant.
//
// Guessing here is the failure the whole scope-detection exists to avoid: the
// wrong guess writes a file the running daemon does not read and restarts a unit
// that is not the one doing the work, and both halves of that look like success.
var ErrAmbiguous = fmt.Errorf(
	"setup: this machine is running both the system and the user unit",
)

// Choose picks the scope to configure.
//
// asked wins if it was given. Otherwise it is whichever unit has been turned on,
// which is a better answer than the effective uid: a .deb node re-enrolled by the
// operator who owns the machine would otherwise write ~/.config/distributed and
// restart a user unit nobody started, while the real daemon carried on with the
// old configuration.
//
// With neither turned on there is nothing to look at — a machine where the
// package has been installed and no unit chosen yet, which is exactly what
// `setup` is for — and the uid is all that is left: root configures the machine,
// anybody else configures themselves. That matches what the packages recommend,
// since the user unit is the one to reach for on a machine somebody logs into.
func (h Host) Choose(ctx context.Context, d Daemon, asked Scope) (Chosen, error) {
	// A Homebrew service runs as the operator who started it, and Homebrew
	// refuses to run under sudo, so there is one scope and nothing to decide.
	if !h.Systemd() {
		if asked == System {
			return Chosen{}, fmt.Errorf("setup: a Homebrew service runs as you, so there is no system one")
		}

		return Chosen{Scope: User, Because: Homebrew}, nil
	}

	switch asked {
	case System, User:
		return Chosen{Scope: asked, Because: Asked}, nil
	case "":
	default:
		return Chosen{}, fmt.Errorf("setup: %q is not a scope; it is `system` or `user`", asked)
	}

	running, err := h.TurnedOn(ctx, d)
	if err != nil {
		return Chosen{}, err
	}

	switch len(running) {
	case 1:
		return Chosen{Scope: running[0], Because: TurnedOn}, nil
	case 2:
		return Chosen{}, fmt.Errorf("%w: say which one with --service", ErrAmbiguous)
	}

	chosen := Chosen{Scope: User, Because: Uid}
	if h.Uid() == 0 {
		chosen.Scope = System
	}

	// Under sudo the question that was just asked could not see the answer. A
	// `systemctl --user` run as root asks root's user manager, not the manager of
	// whoever typed sudo — so a machine where alice's user unit is the one doing
	// the work reads as "nothing is on", falls through to the uid, and picks the
	// system daemon: a second daemon started, alice's left on its old
	// configuration, and both halves looking like success.
	//
	// Reported rather than refused, because `sudo <daemon> setup` on a fresh
	// machine is the documented way to install the system unit and is exactly
	// right. The caller says so, and --service settles it either way.
	chosen.Blind = h.sudoUser()

	return chosen, nil
}

// Chosen is a scope and how it was arrived at, because the how is worth saying
// out loud when nothing on the machine settled it.
type Chosen struct {
	Scope Scope

	// Because is what decided.
	Because Reason

	// Blind is the operator sudo was invoked by, when the choice was made without
	// being able to see their user units. Empty otherwise.
	Blind string
}

// Reason is what settled a scope.
type Reason string

const (
	// Asked is the operator having said so with --service.
	Asked Reason = "asked"
	// TurnedOn is the unit that has been enabled or started.
	TurnedOn Reason = "turned-on"
	// Uid is the fallback: nothing is turned on, so root configures the machine
	// and anybody else configures themselves.
	Uid Reason = "uid"
	// Homebrew is a machine with no units, whose one service runs as the
	// operator.
	Homebrew Reason = "homebrew"
)

// systemctl runs one systemctl command in a scope.
func (h Host) systemctl(ctx context.Context, scope Scope, args ...string) error {
	if !h.Systemd() {
		return ErrNoSystemd
	}

	if scope == User {
		args = append([]string{"--user"}, args...)
	}

	run := h.runner()

	if _, err := run(ctx, "systemctl", args...); err != nil {
		return fmt.Errorf("systemctl %s: %w", strings.Join(args, " "), err)
	}

	return nil
}

// Action is what a command wants done to a daemon once its configuration has
// been written.
type Action string

const (
	// Enable turns the unit on and starts it, which is the whole of installing a
	// daemon that was not running.
	Enable Action = "enable"
	// Restart starts a daemon that is not running and restarts one that is,
	// which is what a configuration change means either way.
	Restart Action = "restart"

	// Start starts a daemon that is not running and leaves one that is alone.
	// The difference from Restart is the sessions: a running node restarted
	// loses every one, and a running node started loses nothing.
	Start Action = "start"
)

// Do carries an action out, through systemctl or, on a machine with no units,
// through `brew services`.
func (h Host) Do(ctx context.Context, d Daemon, scope Scope, action Action) error {
	if !h.Systemd() {
		args := []string{"services", brewVerb(action), d.Unit}
		if _, err := h.runner()(ctx, "brew", args...); err != nil {
			return fmt.Errorf("brew %s: %w", strings.Join(args, " "), err)
		}

		return nil
	}

	if action == Enable {
		return h.systemctl(ctx, scope, "enable", "--now", d.Unit)
	}

	return h.systemctl(ctx, scope, string(action), d.Unit)
}

// Line is what an operator would type to do the same thing by hand.
func (h Host) Line(d Daemon, scope Scope, action Action) string {
	if !h.Systemd() {
		return "brew services " + brewVerb(action) + " " + d.Unit
	}

	words := []string{"systemctl"}
	if scope == User {
		words = append(words, "--user")
	}
	if action == Enable {
		words = append(words, "enable", "--now")
	} else {
		words = append(words, string(action))
	}

	return strings.Join(append(words, d.Unit), " ")
}

// brewVerb is an action as `brew services` says it.
//
// Enable is a restart there, not a start: `setup` has just written the file the
// service reads, and `brew services start` leaves a running service on what it
// read before. Both register the service to start at login.
func brewVerb(action Action) string {
	if action == Start {
		return "start"
	}

	return "restart"
}

// brewHas is whether Homebrew has this daemon's formula installed, and so a
// service to control. brew exiting non-zero is the answer "no" — a daemon
// unpacked from a tarball — and so is no brew at all. Anything else, a timeout
// included, is an error: it is not an answer.
func (h Host) brewHas(ctx context.Context, d Daemon) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, brewQueryTimeout)
	defer cancel()

	_, err := h.runner()(ctx, "brew", "list", "--formula", d.Unit)

	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit), errors.Is(err, exec.ErrNotFound):
		return false, nil
	}

	return false, fmt.Errorf("ask brew whether %s is installed: %w", d.Unit, err)
}

// brewQueryTimeout bounds the one question put to brew. It starts a Ruby
// interpreter before it answers, which is seconds rather than milliseconds.
const brewQueryTimeout = 30 * time.Second

// runner is Run, or the real thing when a test has not replaced it.
func (h Host) runner() func(ctx context.Context, name string, args ...string) (string, error) {
	if h.Run != nil {
		return h.Run
	}

	return runProgram
}

// runProgram runs a program, answers with what it said, and folds that into the
// error as well — because `systemctl: exit status 1` on its own tells an operator
// nothing.
func runProgram(ctx context.Context, name string, args ...string) (string, error) {
	command := exec.CommandContext(ctx, name, args...)

	output, err := command.CombinedOutput()
	said := strings.TrimSpace(string(output))
	if err == nil {
		return said, nil
	}
	if said == "" {
		return "", fmt.Errorf("%w", err)
	}

	return said, fmt.Errorf("%w: %s", err, said)
}
