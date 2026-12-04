package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Enrolling a machine is one command, and it is not the daemon.
//
// The line the hub's Nodes screen used to hand out was a *start* command that
// enrolled on its way up, and the difference is invisible until it matters: on a
// machine already running a node it binds the API port first and dies with
// `address already in use` before enrolling anything. That is every machine
// being re-enrolled, and every machine whose daemon is running but broken —
// exactly when somebody reaches for the line.
//
// So this binds nothing. It introduces the machine, writes down what it learned,
// and restarts the daemon that will use it.

// hubTimeout bounds each call this command makes to a hub. It runs in front of
// an operator, so a hub that is not answering should say so rather than be
// waited for.
const hubTimeout = 15 * time.Second

// probeTimeout bounds one probe for a hub on this machine. Loopback answers in
// microseconds or not at all — and it is per address rather than for the whole
// search, so an address that hangs does not eat the next one's budget and leave
// a hub on ::1 undiscovered.
const probeTimeout = 2 * time.Second

// loopbackHubs is where a hub on this machine would be listening: the address
// the daemon binds by default, on both loopback families.
//
// A list rather than a search. Scanning ports on the operator's own machine to
// find out what is running there is a different program, and a hub that was
// moved is one the operator can name with --hub.
var loopbackHubs = []string{
	"http://" + net.JoinHostPort("127.0.0.1", hublink.DefaultHubPort),
	"http://" + net.JoinHostPort("::1", hublink.DefaultHubPort),
}

// enrollOptions is what `enroll` was asked to do.
type enrollOptions struct {
	hub         string
	token       string
	name        string
	projectDir  string
	credentials string
	service     setup.Scope
	newIdentity bool
	noRestart   bool
}

// runEnroll is the human-output seam used by the machine-level tests.
func runEnroll(
	ctx context.Context, opts enrollOptions, host setup.Host, probes []string,
	stdout, stderr io.Writer, stdin io.Reader,
) error {
	_, err := enroll(ctx, opts, host, probes, stdout, stderr, stdin)
	return err
}

type enrollResult struct {
	NodeID        string      `json:"nodeId"`
	Hub           string      `json:"hub"`
	Credentials   string      `json:"credentials"`
	Service       setup.Scope `json:"service"`
	Configuration string      `json:"configuration"`
	Restarted     bool        `json:"restarted"`
	Command       string      `json:"command"`
}

func enroll(
	ctx context.Context, opts enrollOptions, host setup.Host, probes []string,
	stdout, stderr io.Writer, stdin io.Reader,
) (enrollResult, error) {
	// The scope first, because the credential this writes has to land where the
	// daemon that will use it looks — and which daemon that is settles where
	// "there" is. Getting this wrong writes a perfectly good credential into a
	// directory nothing reads, reports success, and leaves a node that never
	// connects: the silent half-success this whole command exists to remove.
	chosen, err := host.Choose(ctx, setup.Node, opts.service)
	if err != nil {
		return enrollResult{}, fmt.Errorf("decide which daemon to configure: %w", err)
	}
	if err := setup.Explain(chosen, setup.Node, stdout); err != nil {
		return enrollResult{}, fmt.Errorf("say which daemon this is: %w", err)
	}
	scope := chosen.Scope

	// What the daemon this is configuring already knows about itself. A flag says
	// otherwise where one was given, and where none was this is the answer —
	// including for the description sent to the hub, which the hub records afresh
	// on every connection.
	configured, err := configuredSettings(host, scope)
	if err != nil {
		return enrollResult{}, err
	}

	// What this shell says, but only where the daemon is the person running this.
	// Under the system unit the invoking environment has no relationship to the
	// daemon being configured — `sudo` does not carry that daemon's environment
	// and never did — so letting it outrank /etc/distributed/node.env is one more
	// way to configure the wrong thing, and `configure` would then write the
	// wrong value into the daemon's own file permanently.
	// A hub the operator named, here or in this shell, as opposed to the one the
	// daemon's environment file remembers from an earlier enrol.
	named := firstOf(opts.hub, ambient("DISTRIBUTED_HUB", scope))
	opts.hub = firstOf(named, configured["DISTRIBUTED_HUB"])
	opts.projectDir = firstOf(opts.projectDir,
		ambient("DISTRIBUTED_PROJECT_DIR", scope), configured["DISTRIBUTED_PROJECT_DIR"])

	// Before the hub is contacted, because this command ends by restarting a
	// daemon that will refuse the same thing — and because the description it is
	// about to send is what the hub records about this machine. A node that
	// enrolled without one arrived in the fleet looking like every other node and
	// could not be worked in.
	if err := requireProjectDir(opts.projectDir); err != nil {
		return enrollResult{}, err
	}

	credentialPath, err := credentialsFor(opts.credentials, configured, host, scope)
	if err != nil {
		return enrollResult{}, err
	}
	opts.credentials = credentialPath

	// Who this machine's identity has to belong to, worked out before anything is
	// written. Writing it as root and walking away is the same silent
	// half-success this command exists to remove, one step further along: the
	// credential is correct, the command says "enrolled", and the daemon — which
	// is `User=distributed` under the system unit — cannot read a 0600 file
	// owned by root, comes up unclaimed, and says nothing anybody is watching.
	//
	// The directory is made here only when there is somebody to hand it to.
	// Otherwise it is left to the save below, which makes it the same way, and
	// this returns nil: nothing to hand over on a machine where the daemon and
	// the operator are the same person.
	belongsTo, err := prepare(filepath.Dir(credentialPath), host, scope)
	if err != nil {
		return enrollResult{}, err
	}

	known, err := hublink.LoadCredentials(credentialPath)
	if err != nil {
		return enrollResult{}, fmt.Errorf("read this machine's identity: %w", err)
	}

	remembered := firstOf(configured["DISTRIBUTED_HUB"], known.Hub)
	// Whether this enrol has no token and no credential for the remembered hub,
	// so the hub on this machine, if there is one, is asked for a token.
	holdsCredential := known.Hub == remembered && known.Credential != "" && !opts.newIdentity
	needsToken := opts.token == "" && !holdsCredential

	hub, base, err := findHub(ctx, named, configured["DISTRIBUTED_HUB"], remembered, needsToken, probes, stdout)
	if err != nil {
		return enrollResult{}, err
	}

	// Nothing to present and a hub on this machine: ask the operator for its
	// password and issue this node's token with it. That is the whole of a
	// single-machine install, and it is why the browser is not in it.
	token := opts.token
	presentable := known.Hub == hub && known.Credential != "" && !opts.newIdentity
	if token == "" && !presentable {
		if base == "" {
			return enrollResult{}, errors.New(
				"nothing to present to that hub: pass --enroll-token with a token from its " +
					"Nodes screen. A hub on this machine is asked for one directly, but this " +
					"one is somewhere else",
			)
		}

		token, err = mintToken(ctx, base, stdout, stderr, stdin)
		if err != nil {
			return enrollResult{}, err
		}
	}

	nodeID := known.NodeID
	switch token {
	case "":
		// A machine that already knows this hub, and nothing new to present. The
		// daemon's own link will reconnect as the node it already is, so there is
		// nothing to hand over — only configuration to write and a daemon to
		// restart. Deliberately not a handshake: opening one here would take the
		// live tunnel's place in the hub's registry for no gain.
		if err := announce(stdout, "this machine already knows %s as node %s\n",
			hub, known.NodeID); err != nil {
			return enrollResult{}, err
		}
	default:
		enrolled, err := hublink.Enrollment{
			Hub:            hub,
			Token:          token,
			CredentialPath: credentialPath,
			Describe:       describeThisMachine(ctx, opts, configured, host, scope),
			Own:            belongsTo,
			NewIdentity:    opts.newIdentity,
		}.Run(ctx)
		if err != nil {
			return enrollResult{}, fmt.Errorf("enrol with %s: %w", hub, err)
		}
		nodeID = enrolled.NodeID

		if err := announce(stdout, "enrolled with %s as node %s\ncredential %s\n",
			hub, enrolled.NodeID, credentialPath); err != nil {
			return enrollResult{}, err
		}
	}

	configuredResult, err := configure(ctx, opts, host, scope, hub, stdout)
	if err != nil {
		return enrollResult{}, err
	}

	return enrollResult{
		NodeID:        nodeID,
		Hub:           hub,
		Credentials:   credentialPath,
		Service:       scope,
		Configuration: configuredResult.Configuration,
		Restarted:     configuredResult.Restarted,
		Command:       configuredResult.Command,
	}, nil
}

// Where this machine's identity lives, and who it has to belong to.
//
// The hazard this is careful about: under the system unit the daemon runs as its
// own user, and that user is the one arbitrary agent programs run as — the unit
// file says so, and fences it accordingly. So `/var/lib/distributed` and
// everything under it is a directory somebody else controls, and a command
// running as root must not follow a path into it. `os.MkdirAll` succeeds on a
// symlink to a directory and `os.Chown` follows one, so the obvious version of
// this hands root's authority over an arbitrary path to that user:
//
//	ln -s /etc /var/lib/distributed/.distributed   # as the daemon user
//	sudo distributed-node enroll ...               # chowns /etc to it
//
// Hence: `Mkdir` rather than `MkdirAll`, which fails on anything already there;
// `Lstat` rather than `Stat`, so a symlink is seen rather than resolved; `Lchown`
// rather than `Chown`, which cannot follow one; and the credential itself handed
// over on its open descriptor before the rename, where there is no path to
// substitute.

// prepare makes the directory this machine's identity lives in and works out who
// it has to belong to.
//
// The owner is taken from the daemon's home directory rather than from a user
// name written down here, because that directory is what the package creates
// (`install -d -o distributed -g distributed`) and it is the daemon's own answer
// to the question. A home that is not there — a machine where nothing was
// packaged — means there is nobody else to hand anything to.
func prepare(dir string, host setup.Host, scope setup.Scope) (*hublink.Ownership, error) {
	home, err := daemonHome(host, scope)
	if err != nil {
		return nil, err
	}

	// The link check first, before the question of who owns anything: a path
	// somebody has replaced is refused whether or not there turns out to be
	// somebody to hand the directory to.
	existed, err := stateDirThere(dir)
	if err != nil {
		return nil, err
	}

	own, err := ownerOf(home, host.Uid())
	if err != nil || own == nil {
		return nil, err
	}

	// Already there, and inside a directory that user owns — so it is theirs to
	// have made, and chowning whatever is at that path is the thing being avoided.
	if existed {
		return own, nil
	}

	if err := makeStateDir(dir); err != nil {
		return nil, err
	}

	// Lchown, so that even if the directory just made were swapped for a symlink
	// in the moment between, what gets chowned is the link and not its target.
	if err := os.Lchown(dir, own.UID, own.GID); err != nil {
		return nil, fmt.Errorf("give %s to the user the daemon runs as: %w", dir, err)
	}

	return own, nil
}

// stateDirThere says whether the directory the node keeps its identity and its
// state in is already there, and refuses anything at that path that is not a
// plain directory.
//
// Both the enrolling command and the daemon itself come through here and through
// makeStateDir below, because the hazard described above is not enrolment's
// alone: whichever of the two runs first on a fresh machine is the one that
// creates the directory, and on a cold boot that is the daemon — nothing has
// enrolled yet, because enrolling is what the daemon is started to make
// possible.
//
// `Lstat` rather than `Stat`, so a symbolic link is seen rather than resolved.
// Never followed and not repaired either — the only safe thing to do with a
// link, or with a file sitting where the directory belongs, is to stop and say
// where it is.
func stateDirThere(dir string) (bool, error) {
	switch info, err := os.Lstat(dir); {
	case err == nil && info.Mode()&os.ModeSymlink != 0:
		return false, fmt.Errorf(
			"%s is a symbolic link, and this will not follow one out of a directory "+
				"the daemon's user controls. Remove it and run this again", dir,
		)
	case err == nil && !info.IsDir():
		return false, fmt.Errorf(
			"%s is where this machine's identity and state belong, and it is not a "+
				"directory. Move it out of the way and run this again", dir,
		)
	case err == nil:
		return true, nil
	case errors.Is(err, iofs.ErrNotExist):
		return false, nil
	default:
		return false, fmt.Errorf("look at %s: %w", dir, err)
	}
}

// makeStateDir creates that directory, for the daemon's user alone.
//
// Not MkdirAll: it succeeds when the path is already a symlink to a directory,
// which is the whole attack. This fails on anything at all — including a parent
// that is not there, which on a machine where nothing was packaged is a sentence
// naming the path rather than a directory tree conjured under /var/lib.
func makeStateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	return nil
}

// ownerOf is who owns a directory, when that is somebody other than the caller
// and the caller can do anything about it. Nil means there is nothing to hand
// over.
func ownerOf(dir string, uid int) (*hublink.Ownership, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, iofs.ErrNotExist) {
		// Nothing packaged here, so nobody else: this command and the daemon are
		// the same person.
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("look at %s: %w", dir, err)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, nil
	}

	// The effective uid throughout, because that is the one the kernel checks
	// when this process opens a file and the one a chown needs to be zero.
	owns, group := int(stat.Uid), int(stat.Gid)
	if owns == uid {
		return nil, nil
	}

	// Somebody else's, and only root can hand a file to somebody else. Anyone
	// else meets a permission error on the first read or write instead, which
	// names the path and is the right thing to see.
	if uid != 0 {
		return nil, nil
	}

	return &hublink.Ownership{UID: owns, GID: group}, nil
}

// systemDaemonHome is the home directory of the user the system unit runs as,
// which is where that daemon keeps its credential.
//
// Written down here because this command has to put a file where another process
// will look for it, and that process is not this one. It has to agree with
// `packaging/scripts/node-postinstall.sh`, which is what creates the user —
// there is a test that reads that script and checks.
const systemDaemonHome = "/var/lib/distributed"

// credentialsFor is the explicit credential path used by this daemon scope.
//
// In order: what the operator said, what the environment says, what the
// daemon's own configuration file already says, and only then a default for the
// scope. The last is the one that matters — the system unit runs as another user
// with another home, so a credential written to the operator's own
// `~/.distributed` would be read by nobody.
func credentialsFor(
	asked string, configured map[string]string, host setup.Host, scope setup.Scope,
) (string, error) {
	if asked != "" {
		return asked, nil
	}

	// The shell's own DISTRIBUTED_CREDENTIALS, but only for a daemon that runs as the
	// person typing this. For the system unit the invoking environment has no
	// relationship to the daemon being configured — `sudo` does not carry that
	// daemon's environment and never did — so letting it outrank
	// /etc/distributed/node.env would be one more way to land a credential
	// somewhere nothing reads, which is the failure this function exists to
	// prevent.
	if fromEnv := ambient("DISTRIBUTED_CREDENTIALS", scope); fromEnv != "" {
		return fromEnv, nil
	}

	if written := configured["DISTRIBUTED_CREDENTIALS"]; written != "" {
		return written, nil
	}

	home, err := daemonHome(host, scope)
	if err != nil {
		return "", err
	}

	return filepath.Join(home, ".distributed", "credentials.json"), nil
}

// ambient is a setting from this command's own environment, and nothing at all
// when the daemon being configured is not the person running it.
//
// The system daemon runs as another user with another environment. This shell's
// DISTRIBUTED_* say what somebody typed here, which for the user unit is the same
// thing the daemon reads and for the system unit is unrelated to it.
func ambient(name string, scope setup.Scope) string {
	if scope != setup.User {
		return ""
	}

	return os.Getenv(name)
}

// configuredSettings is what the daemon in this scope is already configured with.
func configuredSettings(host setup.Host, scope setup.Scope) (map[string]string, error) {
	path, err := host.EnvPath(setup.Node, scope)
	if err != nil {
		return nil, fmt.Errorf("find this machine's configuration: %w", err)
	}

	configured, err := setup.ReadEnv(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	return configured, nil
}

// firstOf is the first of these that says anything.
func firstOf(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}

	return ""
}

// daemonHome is the home directory of whoever runs the daemon in this scope,
// which is what the daemon's own default credential path resolves against.
func daemonHome(host setup.Host, scope setup.Scope) (string, error) {
	if scope == setup.System {
		root := host.Root
		if root == "" {
			root = string(filepath.Separator)
		}

		return filepath.Join(root, systemDaemonHome), nil
	}

	if host.Home != "" {
		return host.Home, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the home directory: %w", err)
	}

	return home, nil
}

type configureResult struct {
	Configuration string
	Restarted     bool
	Command       string
}

// configure writes what the daemon reads and restarts it.
func configure(
	ctx context.Context, opts enrollOptions, host setup.Host,
	scope setup.Scope, hub string, stdout io.Writer,
) (configureResult, error) {
	// Identity lives in credentials.json and configuration lives here. The
	// credential is deliberately not written into the environment: every
	// process the daemon starts inherits it there.
	settings := map[string]string{
		"DISTRIBUTED_HUB":         hub,
		"DISTRIBUTED_CREDENTIALS": opts.credentials,
		// Unconditional: this command refused above without one.
		"DISTRIBUTED_PROJECT_DIR": opts.projectDir,
	}
	if opts.name != "" {
		settings["DISTRIBUTED_NAME"] = opts.name
	}

	if err := setup.WriteIn(host, setup.Node, scope, settings, stdout); err != nil {
		return configureResult{}, fmt.Errorf("write this machine's configuration: %w", err)
	}
	configuration, err := host.EnvPath(setup.Node, scope)
	if err != nil {
		return configureResult{}, fmt.Errorf("find this machine's configuration: %w", err)
	}
	result := configureResult{
		Configuration: configuration,
		Command:       host.Line(setup.Node, scope, setup.Restart),
	}

	if opts.noRestart {
		// Worth saying plainly, because half of it is not obvious: a handshake
		// above took this node's place in the hub's registry and then hung up, so
		// the hub cannot reach the machine until the daemon dials again.
		if err := announce(stdout,
			"not restarting, as asked. Until the daemon is restarted it keeps its old\n"+
				"configuration, and the hub has no way through to this machine:\n  %s\n",
			result.Command); err != nil {
			return configureResult{}, err
		}
		return result, nil
	}

	// Said before it happens rather than after: restarting ends the terminals
	// running on this machine.
	if err := announce(stdout,
		"restarting the daemon — this ends the terminals running here\n"); err != nil {
		return configureResult{}, err
	}

	controlled, err := setup.ControlResult(ctx, host, setup.Node, scope, setup.Restart, stdout)
	if err != nil {
		return configureResult{}, fmt.Errorf("restart the daemon: %w", err)
	}
	result.Restarted = controlled.Applied
	result.Command = controlled.Command

	return result, nil
}

// describeThisMachine is what the hub is told about this node.
//
// The node's own bearer token is deliberately absent: this command is not the
// daemon and does not know the token the daemon will generate on its next start.
// The hub learns it from the daemon's own connection a moment later, which is
// what the restart below is for.
func describeThisMachine(
	ctx context.Context, opts enrollOptions, configured map[string]string, host setup.Host, scope setup.Scope,
) protocol.EnrollRequest {
	// The daemon's own name and project directory where the operator did not give
	// one here, because the hub records this description afresh on every
	// connection — so sending the hostname to a machine whose environment file
	// says otherwise renames the node in the operator's fleet. The daemon puts it
	// back when it reconnects, which makes it a flicker with a restart and a
	// permanent rename without one.
	//
	// Found by the VM suite, which is the only place a node has a name, a
	// hostname and an environment file that disagree.
	name := firstOf(opts.name, configured["DISTRIBUTED_NAME"], hostname())
	projectDir := firstOf(opts.projectDir, configured["DISTRIBUTED_PROJECT_DIR"])

	// What the daemon can start, looked up on the daemon's own PATH.
	//
	// `Checkout.Possible` is `exec.LookPath`, so without this it answers for
	// whoever ran the command: under `sudo` that is root's PATH, while the
	// daemon runs as another user under systemd's, with `ProtectHome` between
	// it and every tool installed under a home directory.
	//
	// The user unit's own PATH is spelled out in the unit file rather than in
	// node.env, so a machine that has not overridden it says nothing here and the
	// caller's own is the honest answer: it is the same login either way.
	if path := configured["PATH"]; path != "" {
		restore := os.Getenv("PATH")
		defer func() { _ = os.Setenv("PATH", restore) }()

		if err := os.Setenv("PATH", path); err != nil {
			// Nothing to fall back to but this process's own PATH, which is what
			// it would have used anyway.
			_ = err
		}
	}

	// The command the daemon would use, not an empty one — `Possible` is false
	// for a Checkout with no argv, so this reported `canCheckout: false` from
	// every machine, and the daemon set it back to true on the restart. Under
	// --no-restart it stayed false, which is a node the operator is told cannot
	// fetch a repository.
	checkout := &projects.Checkout{
		Dir:  projectDir,
		Argv: strings.Fields(firstOf(configured["DISTRIBUTED_CHECKOUT"], defaultCheckout)),
	}

	// The daemon's home, not this command's. They are the same under the user
	// unit and are not under the system one, and this is what the hub offers as
	// the starting directory for a topic about no project — so the operator's own
	// home would be a path the daemon cannot even see through `ProtectHome`.
	//
	// Empty rather than a guess when there is nowhere to name: the hub leaves the
	// field blank and the operator types a path, which beats offering one that
	// does not exist.
	daemon, err := daemonHome(host, scope)
	if err != nil {
		daemon = ""
	}

	return protocol.EnrollRequest{
		Name:        name,
		Platform:    runtime.GOOS + "/" + runtime.GOARCH,
		Version:     version,
		ProjectDir:  projectDir,
		Home:        daemon,
		CanCheckout: checkout.Possible(),
	}
}

// findHub settles which hub this machine is being enrolled with, and where its
// HTTP API is if that is somewhere this command can reach.
//
// In order: what the operator said, the hub on this machine when a token has to
// be obtained, what this machine already remembers, and then loopback. The
// loopback probe is the single-machine install — a hub and a node on one
// computer, where the address is not something anybody should have to look up in
// a browser. It outranks a remembered hub only when askLocal is set, because a
// remembered hub with a credential to present needs no token, while one without
// would otherwise block asking the hub that is running here.
//
// envHub is the hub the daemon's environment file names. The hub on this
// machine takes its place only when it is the same hub: enrolling with a
// different one would re-point a node that belongs to a remote hub at whatever
// hubd answers on loopback, so that is refused, naming both. The file names the
// same hub when it holds either the endpoint the hub announces or the loopback
// endpoint it was found at, which is what the refusal itself tells the operator
// to pass as --hub.
func findHub(
	ctx context.Context, asked, envHub, remembered string, askLocal bool, probes []string, stdout io.Writer,
) (hub, base string, err error) {
	if asked != "" {
		return asked, httpBase(asked), nil
	}

	if remembered != "" && askLocal {
		if found, hello, err := probeLoopback(ctx, probes); err == nil {
			local := localEnrollURL(found, hello)
			if envHub != "" && !sameHub(envHub, local) && !sameHub(envHub, enrollURL(found)) {
				return "", "", fmt.Errorf(
					"the node's environment file names the hub %s, and a different hub answers on "+
						"this machine at %s: pass --hub %s to enrol with the hub on this machine, or "+
						"--enroll-token with a token from the Nodes screen of %s",
					envHub, local, enrollURL(found), envHub,
				)
			}
			return announceLocalHub(stdout, found, hello)
		}
	}

	if remembered != "" {
		if err := announce(stdout, "using the hub this machine already knows: %s\n",
			remembered); err != nil {
			return "", "", err
		}

		return remembered, httpBase(remembered), nil
	}

	found, hello, err := probeLoopback(ctx, probes)
	if err != nil {
		return "", "", err
	}

	return announceLocalHub(stdout, found, hello)
}

// announceLocalHub says which hub answered on this machine and returns its
// enrollment endpoint and HTTP base.
func announceLocalHub(stdout io.Writer, found string, hello hublink.Hello) (hub, base string, err error) {
	if err := announce(stdout, "found %s %s on this machine at %s\n",
		hello.Product, hello.Version, found); err != nil {
		return "", "", err
	}

	return localEnrollURL(found, hello), found, nil
}

// localEnrollURL is the enrollment endpoint of the hub that answered on this
// machine at found. What the hub's operator configured, if they configured
// anything. Otherwise the address that just answered, which on this machine is
// the right one and is a good deal more useful than refusing because nobody set
// --public-url.
func localEnrollURL(found string, hello hublink.Hello) string {
	if hello.EnrollURL != "" {
		return hello.EnrollURL
	}

	return enrollURL(found)
}

// sameHub reports whether two enrollment endpoints name the same hub, ignoring
// the case of scheme and host, a trailing slash and a scheme's default port
// (80 for ws, 443 for wss). Userinfo, query and any other difference stay
// different.
func sameHub(a, b string) bool {
	normal := func(raw string) string {
		parsed, err := url.Parse(raw)
		if err != nil {
			return raw
		}
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		parsed.Host = strings.ToLower(parsed.Host)
		if port := parsed.Port(); port != "" && port == map[string]string{"ws": "80", "wss": "443"}[parsed.Scheme] {
			parsed.Host = strings.TrimSuffix(parsed.Host, ":"+port)
		}
		parsed.Path = strings.TrimSuffix(parsed.Path, "/")

		return parsed.String()
	}

	return normal(a) == normal(b)
}

// probeLoopback looks for a hub on this machine.
func probeLoopback(ctx context.Context, probes []string) (string, hublink.Hello, error) {
	for _, base := range probes {
		said, err := probeOne(ctx, base)
		if err != nil {
			continue
		}

		return base, said, nil
	}

	return "", hublink.Hello{}, errors.New(
		"no hub named and none answering on this machine: pass --hub with the hub's " +
			"enrollment endpoint, which its Nodes screen prints",
	)
}

// probeOne asks one address whether it is a hub.
func probeOne(ctx context.Context, base string) (hublink.Hello, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	said, err := hublink.AskHello(ctx, base)
	if err != nil {
		return hublink.Hello{}, fmt.Errorf("probe %s: %w", base, err)
	}

	return said, nil
}

// mintToken asks a hub on this machine for an enrollment token of this node's
// own, using the operator's password, and hands the session back afterwards.
//
// The password never reaches an argument — see setup.AskSecret — and the login
// it buys is not left lying about: an operator session lives for a month, and a
// month-long one on a node's disk is a credential that opens the whole fleet
// sitting where an agent runs.
func mintToken(
	ctx context.Context, base string, stdout, stderr io.Writer, stdin io.Reader,
) (string, error) {
	password, err := setup.AskSecret(stdin, stderr, "the hub's password: ")
	if err != nil {
		return "", fmt.Errorf("ask for the hub's password: %w", err)
	}
	if password == "" {
		return "", errors.New("hub password required to request an enrollment token")
	}

	var session struct {
		Token string `json:"token"`
	}
	if err := postJSON(ctx, base+"/api/auth/password", "",
		map[string]string{"password": password}, &session); err != nil {
		return "", fmt.Errorf("log in to %s: %w", base, err)
	}
	defer func() {
		// On its own context: the point of logging out is that it happens even
		// when the enrollment above did not.
		if err := postJSON(context.WithoutCancel(ctx), base+"/api/auth/logout",
			session.Token, struct{}{}, nil); err != nil {
			_ = announce(stderr, "could not log out of the hub again: %v\n", err)
		}
	}()

	var issued struct {
		Token string `json:"token"`
	}
	if err := postJSON(ctx, base+"/api/enrollment-tokens", session.Token,
		map[string]int{"uses": 1}, &issued); err != nil {
		return "", fmt.Errorf("ask %s for an enrollment token: %w", base, err)
	}
	if issued.Token == "" {
		return "", fmt.Errorf("%s issued no enrollment token", base)
	}

	if err := announce(stdout, "issued this machine an enrollment token\n"); err != nil {
		return "", err
	}

	return issued.Token, nil
}

// httpBase is the hub's HTTP address, worked back from the socket a node dials.
//
// Empty for anything that is not a hub on this machine: the only thing this
// address is used for is asking a local hub for a token with a password typed at
// this terminal, and a password typed here has no business travelling to another
// host over whatever this string turns out to name.
func httpBase(enroll string) string {
	parsed, err := url.Parse(enroll)
	if err != nil {
		return ""
	}

	switch parsed.Scheme {
	case "ws":
		parsed.Scheme = "http"
	case "wss":
		parsed.Scheme = "https"
	default:
		return ""
	}

	if !isLoopbackHost(parsed.Hostname()) {
		return ""
	}

	parsed.Path = strings.TrimSuffix(parsed.Path, "/enroll")
	parsed.RawQuery = ""

	return strings.TrimSuffix(parsed.String(), "/")
}

// enrollURL is the socket a node dials, built from a hub's HTTP address. It is
// the same rule the hub applies to its own public URL, applied here to the
// address that answered on this machine.
func enrollURL(base string) string {
	parsed, err := url.Parse(base)
	if err != nil {
		return ""
	}

	switch parsed.Scheme {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
	default:
		return ""
	}

	parsed.Path = strings.TrimSuffix(parsed.Path, "/") + "/enroll"

	return parsed.String()
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

// postJSON is the whole of this command's HTTP client. Small, bounded, and
// with the bearer token — when there is one — kept out of the URL.

func postJSON(ctx context.Context, address, bearer string, body, into any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode the request: %w", err)
	}

	return call(ctx, http.MethodPost, address, bearer, encoded, into)
}

// maxAnswerBytes is how much of a hub's answer call reads. Every answer it
// expects is a small JSON object.
const maxAnswerBytes = 64 << 10

func call(ctx context.Context, method, address, bearer string, body []byte, into any) error {
	ctx, cancel := context.WithTimeout(ctx, hubTimeout)
	defer cancel()

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, address, reader)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, address, err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, address, err)
	}
	defer response.Body.Close() //nolint:errcheck // the body is read or drained below

	raw, err := io.ReadAll(io.LimitReader(response.Body, maxAnswerBytes))
	if err != nil {
		return fmt.Errorf("%s %s: read the answer: %w", method, address, err)
	}

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("%s answered %s: %s", address, response.Status, said(raw))
	}

	if into == nil {
		return nil
	}

	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("%s %s: the answer is not JSON: %w", method, address, err)
	}

	return nil
}

// said is whatever a hub put in a failed answer, which is a sentence written for
// an operator — "that is not the password" — and worth repeating verbatim.
func said(raw []byte) string {
	var problem struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &problem); err == nil && problem.Error != "" {
		return problem.Error
	}

	return strings.TrimSpace(string(raw))
}
