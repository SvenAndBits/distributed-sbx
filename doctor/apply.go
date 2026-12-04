package doctor

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Carrying a plan out.
//
// This is the second and last place the doctor changes a machine, and it is
// shaped by the same rule as the first: it does what the plan said and nothing
// the plan did not. Every file is verified against the release's SHA256SUMS
// before any of them is installed, every component moves through its owner,
// the hub's database is backed up before the hub moves, and the checks run
// again afterwards — what is reported is the
// machine as it is, not what was done to it.
//
// Privilege is asked for where it is needed: this runs as the operator and
// reaches for `sudo` around apt and the system unit, because a
// process that was root from the start cannot see the operator's user manager
// and would report a user-scope node as not there. Started under sudo, the
// doctor becomes the operator again before it gets here.

// UpdateOptions is how an update is told what it may do.
type UpdateOptions struct {
	// Confirm is asked once, with the whole plan, before anything is changed.
	// Nil is a run with nobody to ask, and changes nothing: an update ends
	// every terminal on this machine and may migrate the hub's database, and a
	// run with nobody there to say yes is not one to assume a yes for.
	Confirm func(Plan) bool

	// Progress is told each thing done as it is done, so whoever is watching
	// sees the update move rather than wait on it. Nil tells nobody.
	Progress func(Done)

	// Hub is the hub the plan was made against, so the checks afterwards are
	// run against it too.
	Hub Hub

	// Settle is how long a restarted node is given to answer on its socket.
	// Zero is settleTimeout.
	Settle time.Duration

	// Staging is where the release's files are downloaded to. Empty is a
	// fresh temporary directory. Kept when a step fails, so what was fetched
	// and verified is there to install by hand, and removed otherwise.
	Staging string
}

// Done is one thing an update did, or failed to do: the download, the hub's
// backup, a component moved.
type Done struct {
	// Component is what was moved, and empty for the download, which is the
	// release's rather than any one component's.
	Component Component `json:"component,omitempty"`

	// Did is applied or failed.
	Did string `json:"did"`

	// Why says what was done, or why it was not — and, for a failure, what
	// is left to do by hand.
	Why string `json:"why"`
}

// Updated is the result of an update: what the plan was, what happened to each
// of its steps, and the machine afterwards.
type Updated struct {
	Plan Plan `json:"plan"`

	// Done is what happened, in order. Empty when the plan was not agreed to.
	Done []Done `json:"done"`

	// Staging is where the release's files were left, when a step failed and
	// they are worth keeping. Empty when everything went through.
	Staging string `json:"staging,omitempty"`

	// Handoff is the new doctor, when this one replaced itself. The rest of
	// the plan is its to carry out, with the release it was planned for, and
	// After is empty: the report that counts is the one the new doctor makes.
	Handoff string `json:"handoff,omitempty"`

	// After is the report from running the checks again. Empty on a handoff.
	After Report `json:"after"`
}

// Failed is whether any step failed.
func (u Updated) Failed() bool {
	for _, done := range u.Done {
		if done.Did == Failed {
			return true
		}
	}

	return false
}

// How long the steps that cross a network or drive a package manager are
// given. A release can be a few hundred megabytes and apt does what apt does;
// askTimeout is sized for a question, not for either.
const (
	downloadTimeout = 10 * time.Minute
	installTimeout  = 10 * time.Minute
	controlTimeout  = 2 * time.Minute
)

// checksumsName is the file every release carries that names every other.
const checksumsName = "SHA256SUMS"

// Update carries a plan out once it is agreed to, and checks again.
func Update(ctx context.Context, m Machine, installations []Installation, plan Plan, options UpdateOptions) (Updated, error) {
	updated := Updated{Plan: plan, Done: []Done{}}

	if plan.Changes() && options.Confirm != nil && options.Confirm(plan) {
		report := func(done Done) {
			updated.Done = append(updated.Done, done)
			if options.Progress != nil {
				options.Progress(done)
			}
		}

		staging, err := m.stage(ctx, plan, options.Staging, report)
		if err != nil {
			return Updated{}, err
		}

		m.Settle = options.Settle
		for _, step := range plan.Steps {
			if !step.Changes {
				continue
			}
			if step.Owner == Docker {
				m.recreate(ctx, step, report)

				continue
			}

			if handoff := m.carryOut(ctx, step, find(installations, step.Component), plan, staging, report); handoff != "" {
				updated.Handoff = handoff

				// The rest is the new doctor's. Its staging directory is its
				// own, so this one goes — what it holds has been verified once
				// and will be again.
				return updated, removeStaging(staging, options.Staging)
			}
		}

		if updated.Failed() {
			updated.Staging = staging
		} else if err := removeStaging(staging, options.Staging); err != nil {
			return Updated{}, err
		}
	}

	after, err := CheckWithHub(ctx, m, options.Hub)
	if err != nil {
		return Updated{}, fmt.Errorf("check this machine: %w", err)
	}
	updated.After = after

	return updated, nil
}

// removeStaging removes the staging directory this run made, and leaves one
// the caller named where it was.
func removeStaging(staging, named string) error {
	if named != "" {
		return nil
	}
	if err := os.RemoveAll(staging); err != nil {
		return fmt.Errorf("remove %s: %w", staging, err)
	}

	return nil
}

// stage downloads every file the plan names and verifies each against the
// release's SHA256SUMS, before any of them is installed.
//
// All of them first, and then all of them checked, because the alternative
// order — fetch one, install it, fetch the next — leaves a machine half moved
// when the second download fails, with the node on the new release and the
// hub on the old one.
func (m Machine) stage(ctx context.Context, plan Plan, named string, report func(Done)) (string, error) {
	// Each file with the size GitHub gave for it, which bounds its download.
	// A step whose plan carries no size is bounded by maxAssetBytes.
	var assets []string
	sizes := map[string]int64{}
	for _, step := range plan.Steps {
		if step.Changes && step.Asset != "" {
			assets = append(assets, step.Asset)
			sizes[step.Asset] = step.Size
		}
	}
	if len(assets) == 0 {
		// A plan that moves only through brew fetches nothing itself.
		return named, nil
	}

	_, downloads, err := m.releaseSource()
	if err != nil {
		return "", err
	}

	staging := named
	if staging == "" {
		dir, err := os.MkdirTemp("", "distributed-doctor-update-*")
		if err != nil {
			return "", fmt.Errorf("make a directory to download into: %w", err)
		}
		staging = dir
	}

	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()

	sizes[checksumsName] = maxChecksumsBytes
	for _, asset := range append(assets, checksumsName) {
		limit := sizes[asset]
		if limit <= 0 {
			limit = maxAssetBytes
		}
		if err := m.download(ctx, downloads, plan.Release, asset, staging, limit); err != nil {
			_ = removeStaging(staging, named)

			return "", fmt.Errorf("download %s from %s: %w", asset, plan.Release, err)
		}
	}

	sums, err := readChecksums(filepath.Join(staging, checksumsName))
	if err != nil {
		_ = removeStaging(staging, named)

		return "", err
	}
	for _, asset := range assets {
		if err := verify(filepath.Join(staging, asset), sums); err != nil {
			// Nothing that failed its checksum is left lying around in a
			// directory this run made, to be installed by hand later.
			_ = removeStaging(staging, named)

			return "", err
		}
	}
	from := ""
	if m.GitHub != "" {
		from = " from " + m.GitHub
	}
	report(Done{Did: Applied, Why: fmt.Sprintf("downloaded %s%s, checked against %s", count(len(assets), "package"), from, checksumsName)})

	return staging, nil
}

// maxChecksumsBytes bounds the download of SHA256SUMS, whose size no plan
// carries. A release's is under 4 KiB.
const maxChecksumsBytes = 1 << 20

// maxAssetBytes bounds the download of a package whose plan step carries no
// size. The largest package of a release is under 1 GiB.
const maxAssetBytes = 4 << 30

// download fetches one file of a release into the staging directory, over
// HTTPS and without a credential: the releases are public. A body longer than
// limit is refused, so a server cannot fill the disk with a file that was
// never going to match its checksum.
func (m Machine) download(ctx context.Context, downloads, tag, name, staging string, limit int64) (err error) {
	// The name becomes a file in the staging directory and a segment of the
	// URL; one that names a path would write outside the directory.
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return fmt.Errorf("%q is not a file name", name)
	}

	response, err := m.get(ctx, assetURL(downloads, tag, name), "application/octet-stream")
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()

	path := filepath.Join(staging, name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	defer func() {
		if closeErr := file.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("write %s: %w", path, closeErr)
		}
	}()

	// One byte past the limit is read, so a body of exactly the limit passes
	// and a longer one is told apart from it.
	written, err := io.Copy(file, io.LimitReader(response.Body, limit+1))
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if written > limit {
		return fmt.Errorf("the server sent more than the %d bytes expected", limit)
	}

	return nil
}

// readChecksums reads SHA256SUMS the way sha256sum wrote it: a hex digest,
// two spaces, and the file's name as it was given — `./name`, since the
// release writes it from inside the directory.
func readChecksums(path string) (map[string]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read the release's checksums: %w", err)
	}
	defer func() { _ = file.Close() }()

	sums := map[string]string{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		digest, name, found := strings.Cut(scanner.Text(), "  ")
		if !found {
			continue
		}
		sums[strings.TrimPrefix(name, "./")] = digest
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read the release's checksums: %w", err)
	}

	return sums, nil
}

// verify is one file against the release's own word for it.
func verify(path string, sums map[string]string) error {
	name := filepath.Base(path)
	want, listed := sums[name]
	if !listed {
		return fmt.Errorf("%s has no entry for %s, so the download cannot be verified", checksumsName, name)
	}

	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("read the downloaded %s: %w", name, err)
	}
	defer func() { _ = file.Close() }()

	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return fmt.Errorf("read the downloaded %s: %w", name, err)
	}
	if got := hex.EncodeToString(digest.Sum(nil)); got != want {
		return fmt.Errorf("%s does not match %s: it is %s and the release says %s", name, checksumsName, got, want)
	}

	return nil
}

// carryOut is one step, reported as it goes, and the new doctor when it
// replaced this program.
func (m Machine) carryOut(ctx context.Context, step Step, installation Installation, plan Plan, staging string, report func(Done)) string {
	failed := func(why string) string {
		report(Done{step.Component, Failed, why})

		return ""
	}

	// A Homebrew daemon's settings into its environment file first: the move
	// regenerates the plist that holds them, and the hub's database may be
	// one of them.
	if daemon, found := daemons[step.Component]; found && step.Owner == Homebrew {
		note, err := m.carryBrewSettings(daemon)
		if err != nil {
			return failed("not moved: " + err.Error())
		}
		if note != "" {
			report(Done{step.Component, Applied, note})
		}
	}

	// The hub's database before the hub, because a hubd that advances the
	// schema does it at its first start and there is no path back from that.
	if step.Component == Hubd {
		note, trouble := m.backupBeforeMove(ctx, installation, plan)
		if trouble != "" {
			return failed(trouble)
		}
		if note != "" {
			report(Done{step.Component, Applied, note})
		}
	}

	if err := m.install(ctx, step, installation.Package, staging); err != nil {
		return failed(err.Error())
	}

	moved := step.Target
	if moved == "" {
		// brew's, which moves to whatever the tap carries.
		moved = "upgraded"
	}

	switch step.Component {
	case Doctor:
		// This program is now the old one. Whether it was really replaced is
		// asked of the file rather than assumed from apt's exit status, because
		// handing off to a binary that still says the old version would hand
		// off forever.
		now, err := m.run(ctx, installation.Path, "--version")
		if err != nil {
			return failed(fmt.Sprintf("installed, but could not read the version from %s: %s", installation.Path, err))
		}
		if now == step.Installed {
			return failed(fmt.Sprintf("installed, but %s still reports version %s; continuing the %s update with the current doctor",
				installation.Path, now, plan.Release))
		}
		report(Done{step.Component, Applied, now})

		return installation.Path

	case Node, Hubd:
		restarted, err := m.restart(ctx, daemons[step.Component], installation.Service)
		if err != nil {
			return failed(moved + " installed, and then: " + err.Error())
		}
		if !restarted {
			moved += ", left stopped: no service is turned on"
		}

	case ClaudeDesktop:
		// The running sync is the old binary until its service restarts.
		restarted, err := m.restartService(ctx, claudeDesktopBinary)
		if err != nil {
			return failed(moved + " installed, and then: " + err.Error())
		}
		if !restarted {
			moved += ", its service is not running"
		}

	case App:
	case Install:
		// Never a step: PlanUpdate plans the four components and not the
		// installation as a whole.
	}
	report(Done{step.Component, Applied, moved})

	return ""
}

// install moves one component through its owner.
func (m Machine) install(ctx context.Context, step Step, pkg, staging string) error {
	switch step.Owner {
	case Deb:
		// --force-confold: an operator's env files under /etc are theirs, and
		// an upgrade keeps a modified one rather than stopping on dpkg's
		// question — which nobody is there to answer — or writing over it.
		file := filepath.Join(staging, step.Asset)
		if said, err := m.asRoot(ctx, installTimeout, "install "+step.Asset, nil,
			"apt-get", "install", "-y", "-o", "Dpkg::Options::=--force-confold", file); err != nil {
			return fmt.Errorf("apt-get install %s: %w: %s; the verified package is at %s", step.Asset, err, said, file)
		}

	case Homebrew:
		// Homebrew loads no formula from a third-party tap until it is trusted,
		// and a tap added before Homebrew asked for that is not.
		name, _ := tap()
		if said, err := m.ask(ctx, installTimeout, "brew", "trust", strings.ToLower(name)); err != nil {
			return fmt.Errorf("brew trust %s: %w: %s", strings.ToLower(name), err, said)
		}
		args := []string{"upgrade"}
		if step.Component == App {
			args = append(args, "--cask")
		}
		args = append(args, pkg)
		if said, err := m.ask(ctx, installTimeout, "brew", args...); err != nil {
			return fmt.Errorf("brew %s: %w: %s", strings.Join(args, " "), err, said)
		}

	case Container, Unmanaged:
		// Neither plans a change, so neither reaches here; the plan says what
		// is left to the operator for both.
		return fmt.Errorf("%s is %s, which nothing here installs", step.Component, step.Owner)
	}

	return nil
}

// backupBeforeMove copies the hub's database aside before the hub moves, and
// says where — or why it could not.
//
// Every time the hub moves, not only when the schema is known to advance:
// whether it advances is a fact about the new hubd, and this doctor may not be
// the one the release shipped — a release with no doctor package, a doctor
// built from a checkout, a doctor apt left where it was — so its own schema
// number is not evidence about the file. A copy of a database that turns out
// not to migrate costs a file beside it; a migration of one that was not
// copied costs the only copy of the fleet.
//
// The copy is named for the release, and one an earlier attempt at this same
// move left is kept: the file has not moved yet, so that copy is the one this
// start needs, and a backup is never written over.
//
// System-scope databases are read by this executable through sudo, like apt
// and the system manager. The parent stays the operator so it can still reach
// the operator's user manager. A backup failure stops only the hubd step.
func (m Machine) backupBeforeMove(ctx context.Context, hubd Installation, plan Plan) (note, trouble string) {
	path, trouble := m.hubDatabase(hubd.Service)
	if trouble != "" {
		return "", trouble
	}
	if path == "" {
		// No hub is running, so no hub is restarted and nothing migrates at
		// this update. What is on disk stays as it is.
		return "", ""
	}
	var err error
	if hubd.Service != nil && hubd.Service.Active == setup.System {
		// The disk belongs to the system daemon: even checking for an earlier
		// backup or a missing database must happen with that privilege.
		var self string
		self, err = os.Executable()
		if err == nil {
			note, err = m.asRoot(ctx, promptTimeout, "back up the hub's database", nil,
				self, "backup-hub-database", "--", path, plan.Release)
			if err != nil {
				err = fmt.Errorf("run the privileged backup: %w: %s", err, note)
			}
		}
	} else {
		note, err = BackupHubDatabase(ctx, path, plan.Release)
	}
	if err != nil {
		return "", fmt.Sprintf("the database was not backed up, so the hub was not moved: %s", err)
	}

	return strings.TrimSpace(note), ""
}

// hubDatabase is the database the running hub keeps, or "" when no hub runs,
// or why it could not be found.
//
// With units, it is the active scope's. Without them the hub is Homebrew's
// service on macOS, which reads the user-scope environment file: the database
// that names, or the daemon's own default under the operator's home — and that
// hub is restarted by this update like any other, so its database is backed up
// like any other's.
func (m Machine) hubDatabase(service *Service) (path, trouble string) {
	if service == nil {
		if m.goos() != "darwin" {
			return "", ""
		}

		env, err := m.Host.EnvPath(setup.Hub, setup.User)
		if err != nil {
			return "", "the hub's database cannot be found to back it up: " + err.Error()
		}
		configured, err := setup.ReadEnv(env)
		if err != nil {
			return "", fmt.Sprintf("%s could not be read, so the hub's database cannot be found to back it up: %s",
				env, err)
		}
		if path := configured["DISTRIBUTED_DB"]; path != "" {
			return path, ""
		}

		path, err := m.userDatabase()
		if err != nil {
			return "", "the hub's database cannot be found to back it up: " + err.Error()
		}

		return path, ""
	}
	if service.Active == "" {
		return "", ""
	}
	if service.EnvTrouble != "" {
		return "", fmt.Sprintf("%s could not be read, so the hub's database cannot be found to back it up: %s",
			service.EnvPath, service.EnvTrouble)
	}

	path, trouble = m.databaseFor(service)
	if trouble != "" {
		return "", "the hub's database cannot be found to back it up: " + trouble
	}

	return path, ""
}

// restart brings a daemon up on its new binary, in the scope that runs it,
// and says whether it did.
//
// A daemon nothing runs is left that way: a doctor that started a unit the
// operator never turned on would be making the one decision the packages leave
// to them.
func (m Machine) restart(ctx context.Context, daemon setup.Daemon, service *Service) (bool, error) {
	if service == nil {
		// No units on this machine. On macOS that means Homebrew's services;
		// anywhere else it means nothing here knows what runs the daemon.
		if m.goos() != "darwin" {
			return false, fmt.Errorf("cannot restart %s: no systemd service configuration or macOS service manager",
				daemon.Unit)
		}

		return m.restartService(ctx, daemon.Unit)
	}
	if service.Active == "" {
		return false, nil
	}

	// The user manager is not told about a changed unit file by the package's
	// postinstall, which reloads the system one.
	reason := "restart " + daemon.Unit
	if service.Active == setup.User {
		if err := m.systemctl(ctx, setup.User, reason, "daemon-reload"); err != nil {
			return false, err
		}
	}
	if err := m.systemctl(ctx, service.Active, reason, "restart", daemon.Unit); err != nil {
		return false, err
	}

	if daemon != setup.Node {
		return true, nil
	}

	return true, m.waitFor(ctx, Node, service.Active, reason)
}

// restartService is restart on macOS, where Homebrew's services are the
// daemons and `brew services` the only way to reach them.
//
// Only a service that is running is restarted; one that is not is not
// started, for the reason restart gives.
func (m Machine) restartService(ctx context.Context, formula string) (bool, error) {
	running, err := m.brewServiceRunning(ctx, formula)
	if err != nil || !running {
		return false, err
	}

	if said, err := m.ask(ctx, controlTimeout, "brew", "services", "restart", formula); err != nil {
		return false, fmt.Errorf("brew services restart %s: %w: %s", formula, err, said)
	}

	return true, nil
}

// brewServiceRunning is whether Homebrew's service for a formula is running.
func (m Machine) brewServiceRunning(ctx context.Context, formula string) (bool, error) {
	said, err := m.ask(ctx, controlTimeout, "brew", "services", "info", formula, "--json")
	if err != nil {
		return false, fmt.Errorf("brew services info %s: %w: %s", formula, err, said)
	}

	var services []struct {
		Running bool `json:"running"`
	}
	if err := json.Unmarshal([]byte(said), &services); err != nil {
		return false, fmt.Errorf("read what brew says about %s: %w", formula, err)
	}

	return len(services) > 0 && services[0].Running, nil
}

// asRoot runs a program as root: directly when this process is root, and
// through sudo otherwise.
//
// Asking and running are two steps, so a refusal is never mistaken for the
// program failing. `sudo -v` asks first: at a terminal with the reason above
// its prompt, so the operator reads why before typing anything, and without
// one with `-n`, which says there is nobody to ask instead of waiting. Its
// failure is sudo's refusal — no password cached, a declined or wrong one.
// The program then runs under `sudo -n` on the credential just cached, and
// what it says on stderr is kept for its error. sudo expands `%` escapes in a
// prompt, so the reason's own are doubled.
func (m Machine) asRoot(
	ctx context.Context, patience time.Duration, reason string, stdin io.Reader, name string, args ...string,
) (string, error) {
	if m.root() {
		return m.interact(ctx, patience, stdin, nil, name, args...)
	}

	if err := m.authenticate(ctx, reason); err != nil {
		return "", err
	}

	var stderr bytes.Buffer
	said, err := m.interact(ctx, patience, stdin, &stderr, "sudo", append([]string{"-n", name}, args...)...)
	if err != nil {
		return said, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}

	return said, nil
}

// authenticate has sudo cache the operator's credential, asking for it when
// there is a terminal to ask at, and answers sudoRefused when it will not.
func (m Machine) authenticate(ctx context.Context, reason string) error {
	if m.terminal() {
		prompt := "distributed-doctor needs root to " + strings.ReplaceAll(reason, "%", "%%") +
			".\n[sudo] password for %p: "
		if _, err := m.interact(ctx, promptTimeout, nil, nil, "sudo", "-v", "-p", prompt); err != nil {
			return sudoRefused{Said: "sudo did not run it"}
		}

		return nil
	}

	var stderr bytes.Buffer
	if _, err := m.interact(ctx, promptTimeout, nil, &stderr, "sudo", "-n", "-v"); err != nil {
		told := strings.TrimSpace(stderr.String())
		if told == "" {
			told = "sudo did not run it"
		}

		return sudoRefused{Said: told}
	}

	return nil
}

// sudoRefused is sudo declining to run anything: no password cached and nobody
// to ask, or a declined or wrong one typed. Said is sudo's own sentence.
type sudoRefused struct{ Said string }

func (e sudoRefused) Error() string { return e.Said }

// root is whether this process is root.
func (m Machine) root() bool {
	return m.Host.Uid() == 0
}
