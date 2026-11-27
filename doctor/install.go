package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/doctor/wizard"
	"github.com/SvenAndBits/distributed-sbx/setup"
)

// Installing distributed-sbx on this machine, from the wizard's answers.
//
// Every step is a program an operator could run by hand — apt or brew, each
// daemon's own `setup`, `password` and `enroll` — run in the order that makes
// each one's precondition the last one's result: the packages, then the hub,
// which the node enrols with, then the node. Each is run again as it is on a
// second install, so a failed install is finished by running it again. It
// stops at the first failure, saying what failed and what it said.
//
// The doctor itself is not one of the pieces. It is the program doing this,
// and moving it is `update`'s, which knows how to hand over to the new one.

// Installed is what an install did, and the machine afterwards.
type Installed struct {
	// Done is what happened, in order, ending at the first failure.
	Done []Done `json:"done"`

	// RecoveryCode is the hub's recovery code, which its setup prints once
	// and the install repeats at the end, where it is read. Never in JSON.
	RecoveryCode string `json:"-"`

	// After is the report from checking the machine afterwards. Empty when a
	// step failed.
	After Report `json:"after"`
}

// Failed is whether a step failed.
func (i Installed) Failed() bool {
	return len(i.Done) > 0 && i.Done[len(i.Done)-1].Did == Failed
}

// InstallMachine is what the wizard is told about this machine: what is
// installed already, whether gh can download, whether a hub can seal its key
// here and whether the operator's user manager runs, and the release.
//
// On Linux the release is the one named, or this doctor's own (`own`), so
// what it installs is what it knows how to check; a doctor built from a
// checkout has none and installs the latest. On macOS it is what the tap
// carries, which is the latest stable one: brew installs nothing else, so any
// other release named is refused in the review. The release is asked of gh
// only when gh can answer; the review blocks otherwise, and says why.
func InstallMachine(
	ctx context.Context, m Machine, installations []Installation, named, own string,
) (wizard.Machine, Release, error) {
	w := wizard.Machine{
		MacOS:      m.goos() == "darwin",
		Installed:  map[wizard.Piece]string{},
		SystemHome: SystemDaemonHome,
	}
	w.IntelMac = w.MacOS && m.arch() == "amd64"
	for _, installation := range installations {
		if piece, ok := pieceOf[installation.Component]; ok && installation.Present {
			w.Installed[piece] = installation.Version
		}
	}

	tag := named
	if !w.MacOS {
		has, err := m.Host.SealerOrDefault().HasTPM2(ctx)
		if err != nil {
			return wizard.Machine{}, Release{}, fmt.Errorf("ask whether this machine has a TPM2: %w", err)
		}
		w.TPM = has
		w.UserManager = m.userManagerAnswers(ctx)
		if tag == "" && own != devVersion {
			tag = "v" + own
		}
	}

	w.GH = m.ghLoggedIn(ctx)
	if !w.GH {
		return w, Release{Tag: tag, Version: strings.TrimPrefix(tag, "v")}, nil
	}

	if w.MacOS {
		release, err := ResolveRelease(ctx, m, "")
		if err != nil {
			return wizard.Machine{}, Release{}, err
		}
		if named != "" && named != release.Tag {
			w.Refused = fmt.Sprintf("Homebrew installs release %s; selecting release %s with --release is not supported on macOS.",
				release.Tag, named)
		}
		// The cask installs the release's disk image, which is built for
		// Apple Silicon only.
		_, w.AppAvailable = m.assetFor(Installation{Component: App, Owner: Homebrew}, release)

		return w, release, nil
	}

	release, err := ResolveRelease(ctx, m, tag)
	if err != nil {
		return wizard.Machine{}, Release{}, err
	}
	_, w.AppAvailable = m.assetFor(Installation{Component: App, Owner: Deb}, release)

	return w, release, nil
}

// userManagerAnswers is whether the operator's systemd user manager is there
// to ask: whether it reports a state of its own. With no manager systemctl
// says it cannot reach one, and exits non-zero as it does for a degraded
// manager too, so the words are the answer and the status is not.
func (m Machine) userManagerAnswers(ctx context.Context) bool {
	said, _ := m.ask(ctx, askTimeout, "systemctl", "--user", "is-system-running")

	return slices.Contains([]string{"initializing", "starting", "running", "degraded", "maintenance", "stopping"}, said)
}

// ghLoggedIn is whether gh is installed and logged in. Neither is an error
// here: the review is where the operator reads it.
func (m Machine) ghLoggedIn(ctx context.Context) bool {
	_, err := m.ask(ctx, releaseTimeout, "gh", "auth", "status")

	return err == nil
}

// pieceOf is the component each piece is, and componentOf the other way.
var (
	pieceOf     = map[Component]wizard.Piece{Hubd: wizard.Hub, Node: wizard.Node, App: wizard.App}
	componentOf = map[wizard.Piece]Component{wizard.Hub: Hubd, wizard.Node: Node, wizard.App: App}
)

// InstallOptions is how an install is told what it may do.
type InstallOptions struct {
	// Progress is told each thing done as it is done. Nil tells nobody.
	Progress func(Done)

	// Staging is where the release's files are downloaded to. Empty is a
	// fresh temporary directory, removed afterwards.
	Staging string
}

// RunInstall carries the answers out, reporting each thing done as it is done,
// and checks the machine afterwards.
func RunInstall(
	ctx context.Context, m Machine, release Release, w wizard.Machine, a *wizard.Answers, options InstallOptions,
) (Installed, error) {
	var installed Installed
	report := func(done Done) {
		installed.Done = append(installed.Done, done)
		if options.Progress != nil {
			options.Progress(done)
		}
	}
	failed := func(component Component, err error) (Installed, error) {
		report(Done{Component: component, Did: Failed, Why: err.Error()})

		return installed, nil
	}

	// A Mac's daemon may still carry settings in the plist its service was
	// loaded from, which setup's restart regenerates without them: into its
	// environment file first, as update does before a move.
	if w.MacOS {
		for _, piece := range a.Chosen() {
			component := componentOf[piece]
			daemon, found := daemons[component]
			if !found {
				continue
			}
			note, err := m.carryBrewSettings(daemon)
			if err != nil {
				return failed(component, err)
			}
			if note != "" {
				report(Done{Component: component, Did: Applied, Why: note})
			}
		}
	}

	if err := m.installPackages(ctx, release, w, a, options.Staging, report); err != nil {
		return failed("", err)
	}

	// Asked again rather than assumed: each daemon's steps below run the
	// binary its package put there, and a package that installed nothing is
	// found here rather than as a missing file halfway through.
	installations, err := Discover(ctx, m)
	if err != nil {
		return installed, err
	}

	if a.Has(wizard.Hub) {
		hubd := find(installations, Hubd)
		if !hubd.Present {
			return failed(Hubd, errors.New("distributed-hubd is not on this machine after its package was installed"))
		}
		code, err := m.installHub(ctx, hubd.Path, w, a, report)
		installed.RecoveryCode = code
		if err != nil {
			return failed(Hubd, err)
		}
	}

	if a.Has(wizard.Node) {
		node := find(installations, Node)
		if !node.Present {
			return failed(Node, errors.New("distributed-node is not on this machine after its package was installed"))
		}
		if err := m.installNode(ctx, node.Path, w, a, report); err != nil {
			return failed(Node, err)
		}
	}

	after, err := CheckWithHub(ctx, m, Hub{})
	if err != nil {
		return Installed{}, fmt.Errorf("check this machine: %w", err)
	}
	installed.After = after

	return installed, nil
}

// installPackages installs the chosen pieces that are not here at the
// release already: through apt from the verified .debs, or through brew.
func (m Machine) installPackages(
	ctx context.Context, release Release, w wizard.Machine, a *wizard.Answers, staging string, report func(Done),
) error {
	pieces := wizard.Install(w, a, release.Version)
	if len(pieces) == 0 {
		return nil
	}

	names := make([]string, 0, len(pieces))
	for _, piece := range pieces {
		names = append(names, componentName(componentOf[piece]))
	}
	installedLine := fmt.Sprintf("installed %s %s", strings.Join(names, ", "), release.Version)

	if w.MacOS {
		if err := m.brewInstall(ctx, w, pieces); err != nil {
			return err
		}
		report(Done{Did: Applied, Why: installedLine})
		if slices.Contains(pieces, wizard.App) {
			report(Done{Component: App, Did: Applied, Why: "cleared for first launch (quarantine removed)"})
		}

		return nil
	}

	plan := Plan{Release: release.Tag}
	for _, piece := range pieces {
		component := componentOf[piece]
		asset, found := m.assetFor(Installation{Component: component, Owner: Deb}, release)
		if !found {
			return fmt.Errorf("%s has no .deb package for the %s on %s", release.Tag, componentName(component), m.arch())
		}
		plan.Steps = append(plan.Steps, Step{Component: component, Changes: true, Asset: asset.Name})
	}

	named := staging
	staging, err := m.stage(ctx, plan, named, report)
	if err != nil {
		return err
	}
	// Removed whatever happens next: rerunning the install fetches and
	// verifies again, so nothing is kept to install by hand.
	defer func() { _ = removeStaging(staging, named) }()

	// One apt run for every package, so the node's and the hub's dependencies
	// are resolved together. --force-confold as in update: an env file under
	// /etc that is already there is the operator's.
	args := []string{"install", "-y", "-o", "Dpkg::Options::=--force-confold"}
	for _, step := range plan.Steps {
		args = append(args, filepath.Join(staging, step.Asset))
	}
	if said, err := m.asRoot(ctx, installTimeout, "install distributed-sbx "+release.Version, nil, "apt-get", args...); err != nil {
		return fmt.Errorf("apt-get install: %w: %s", err, said)
	}
	report(Done{Did: Applied, Why: installedLine})

	return nil
}

// brewInstall installs the pieces from the tap — or upgrades them, where an
// older one is here, as update does — and clears the app for its first
// launch: it is not notarized, and macOS refuses to open a quarantined app
// that is not, calling it damaged.
func (m Machine) brewInstall(ctx context.Context, w wizard.Machine, pieces []wizard.Piece) error {
	name, url := tap()
	brew := func(args ...string) error {
		if said, err := m.ask(ctx, installTimeout, "brew", args...); err != nil {
			return fmt.Errorf("brew %s: %w: %s", strings.Join(args, " "), err, said)
		}

		return nil
	}

	if err := brew("tap", name, url); err != nil {
		return err
	}
	// Homebrew loads no formula from a third-party tap until it is trusted.
	if err := brew("trust", strings.ToLower(name)); err != nil {
		return err
	}

	verb := func(piece wizard.Piece) string {
		if w.Installed[piece] != "" {
			return "upgrade"
		}

		return "install"
	}
	formulae := map[string][]string{}
	for _, piece := range pieces {
		if piece != wizard.App {
			formulae[verb(piece)] = append(formulae[verb(piece)], daemons[componentOf[piece]].Unit)
		}
	}
	for _, verb := range []string{"install", "upgrade"} {
		if len(formulae[verb]) == 0 {
			continue
		}
		if err := brew(append([]string{verb}, formulae[verb]...)...); err != nil {
			return err
		}
	}
	if !slices.Contains(pieces, wizard.App) {
		return nil
	}

	if err := brew(verb(wizard.App), "--cask", appCask); err != nil {
		return err
	}
	if said, err := m.ask(ctx, controlTimeout, "xattr", "-dr", "com.apple.quarantine", m.path("Applications", appProduct+".app")); err != nil {
		return fmt.Errorf("clear the app's quarantine: %w: %s", err, said)
	}

	return nil
}

// installHub sets the hub up, waits for it to answer, and sets its password,
// answering with the recovery code its setup printed — even when a step after
// that failed, since it is shown once.
func (m Machine) installHub(ctx context.Context, path string, w wizard.Machine, a *wizard.Answers, report func(Done)) (string, error) {
	// Always the system service on Linux: the hub is shared by everything
	// that reaches it and keeps its database where only it can read it.
	// Homebrew's service is the operator's, and has no scope to name.
	scope := setup.System
	args := []string{"setup", "--service", string(scope)}
	if w.MacOS {
		scope = setup.User
		args = []string{"setup"}
	}
	if a.Reach == wizard.Remote {
		args = append(args, "--public-url", strings.TrimSpace(a.PublicURL))
		if origin := strings.TrimSpace(a.Origin); origin != "" {
			args = append(args, "--origins", origin)
		}
	}
	relayOn := ""
	switch a.Relay {
	case wizard.Local:
		relayOn = wizard.LocalRelayHost()
		args = append(args, "--relay-host", relayOn, "--relay-scheme", "http")
	case wizard.Public:
		relayOn = strings.TrimSpace(a.RelayHost)
		args = append(args, "--relay-host", relayOn, "--relay-scheme", "https")
	default:
		args = append(args, "--relay-host", "")
	}

	said, err := m.saidInScope(ctx, scope, "set up the hub", nil, path, args...)
	code := recoveryCode(said)
	if err != nil {
		// What setup said is in its error, and the recovery code with it
		// wherever setup wrote it. The code is kept to be shown at the end,
		// and not left in a message something else may log.
		why := err.Error()
		if code == "" {
			code = recoveryCode(why)
		}
		if code != "" {
			why = strings.ReplaceAll(why, code, "(the recovery code, shown at the end)")
		}

		return code, errors.New("distributed-hubd setup: " + why)
	}
	report(Done{Component: Hubd, Did: Applied, Why: "configured"})
	key := "with this machine's TPM"
	if w.MacOS {
		key = "with a key in your Keychain"
	}
	report(Done{Component: Hubd, Did: Applied, Why: "database encrypted " + key})

	// setup starts the hub and returns before it answers. On Linux it runs
	// `systemctl enable --now`, which leaves a hub that was already running on
	// the configuration it read before, so it is restarted here. On macOS
	// setup writes ~/.config/distributed/hubd.env, the file the formula's
	// service reads, and runs `brew services restart distributed-hubd` itself
	// through setup.Control; this relies on that, and only waits.
	if w.MacOS {
		err = m.waitFor(ctx, Hubd, scope, "wait for the hub")
	} else {
		err = m.control(ctx, Hubd, scope, setup.Restart, "start the hub")
	}
	if err != nil {
		return code, err
	}
	report(Done{Component: Hubd, Did: Applied, Why: "started"})

	// On stdin, as `password` reads it: never in an argument.
	password := []string{"password"}
	if !w.MacOS {
		password = append(password, "--service", string(scope))
	}
	if err := m.inScope(ctx, scope, "set the hub's password", strings.NewReader(a.Password+"\n"), path, password...); err != nil {
		return code, fmt.Errorf("distributed-hubd password: %w", err)
	}
	report(Done{Component: Hubd, Did: Applied, Why: "password set"})
	if relayOn != "" {
		report(Done{Component: Hubd, Did: Applied, Why: "relay on " + relayOn})
	}

	return code, nil
}

// recoveryCode is the code the hub's setup shows once, on the line after it
// says so, or "" when this setup did not make one.
func recoveryCode(said string) string {
	lines := strings.Split(said, "\n")
	for i, line := range lines {
		if !strings.Contains(line, "recovery code, shown once:") {
			continue
		}
		for _, next := range lines[i+1:] {
			if code := strings.TrimSpace(next); code != "" {
				return code
			}
		}
	}

	return ""
}

// installNode configures the node, enrols it and waits for it to answer.
func (m Machine) installNode(ctx context.Context, path string, w wizard.Machine, a *wizard.Answers, report func(Done)) error {
	scope := setup.Scope(a.NodeScope(w))
	typed := strings.TrimSpace(a.ProjectDir)
	dir, err := m.absolute(typed)
	if err != nil {
		return err
	}

	var service []string
	if !w.MacOS {
		service = []string{"--service", string(scope)}
	}

	// Lingering first: with no user manager running, it is what starts one,
	// and everything below that runs as the operator needs it.
	if a.Lingers(w) {
		if err := m.linger(ctx); err != nil {
			return err
		}
		report(Done{Component: Node, Did: Applied, Why: "starts at boot"})
	}

	if err := makeDirectory(scope, dir, "create "+dir)(ctx, m); err != nil {
		return err
	}
	// The user manager is not told about a unit file the package put in
	// place; only the system one is.
	if !w.MacOS && scope == setup.User {
		if err := m.systemctl(ctx, setup.User, "configure the node", "daemon-reload"); err != nil {
			return err
		}
	}
	if err := m.inScope(ctx, scope, "configure the node", nil, path,
		append(append([]string{"setup"}, service...), "--project-dir", dir)...); err != nil {
		return fmt.Errorf("distributed-node setup: %w", err)
	}
	report(Done{Component: Node, Did: Applied, Why: "configured, checkouts in " + typed})

	// A hub on this machine issues the node its token for the password; any
	// other hub's comes in the enrol line. `enroll` restarts the node.
	enroll := append(append([]string{"enroll"}, service...), "--project-dir", dir)
	var stdin io.Reader
	with := "the hub on this machine"
	if a.Has(wizard.Hub) {
		stdin = strings.NewReader(a.Password + "\n")
	} else {
		hub, token, err := wizard.EnrolLine(a.Enroll)
		if err != nil {
			return fmt.Errorf("read the enrol line: %w", err)
		}
		enroll = append(enroll, "--hub", hub, "--enroll-token", token)
		with = hub
	}
	if err := m.inScope(ctx, scope, "enrol the node", stdin, path, enroll...); err != nil {
		return fmt.Errorf("distributed-node enroll: %w", err)
	}
	report(Done{Component: Node, Did: Applied, Why: "enrolled with " + with})

	if err := m.waitFor(ctx, Node, scope, "wait for the node"); err != nil {
		return err
	}
	started := "started"
	if w.Installed[wizard.Node] != "" {
		started = "restarted"
	}
	report(Done{Component: Node, Did: Applied, Why: started})

	return nil
}

// linger has the operator's user manager started at boot, and waits for it
// to answer: lingering starts it now as well when none runs.
func (m Machine) linger(ctx context.Context) error {
	operator, err := user.Current()
	if err != nil {
		return fmt.Errorf("look up current user: %w", err)
	}
	if said, err := m.asRoot(ctx, promptTimeout, "start the node at boot", nil,
		"loginctl", "enable-linger", operator.Username); err != nil {
		return fmt.Errorf("loginctl enable-linger: %w: %s", err, said)
	}

	// systemctl --user finds the manager through XDG_RUNTIME_DIR, which a
	// session that had no manager may not have set. The manager's own
	// directory is this one, and every user-scope program run below — this
	// process's children — needs it named.
	runtimeDir := fmt.Sprintf("/run/user/%d", m.Host.Uid())
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		if err := os.Setenv("XDG_RUNTIME_DIR", runtimeDir); err != nil {
			return fmt.Errorf("set XDG_RUNTIME_DIR: %w", err)
		}
	}

	return m.settleOn(ctx, "the operator's user manager has not answered since", func(ctx context.Context) error {
		said, _ := m.ask(ctx, askTimeout, "env", "XDG_RUNTIME_DIR="+runtimeDir, "systemctl", "--user", "is-system-running")
		if said != "running" && said != "degraded" {
			return fmt.Errorf("the user manager is %s", said)
		}

		return nil
	})
}
