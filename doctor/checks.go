package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relay"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// Check runs every check this machine has something to answer.
//
// The order is the order a person reads a diagnosis in: what is installed, then
// which copy of it is the one doing the work, then how that copy is configured,
// then what it is configured to talk to, and last the findings that are about
// more than one component at once. A check whose component is not installed
// produces nothing at all — absence is in the installations, and a machine
// that is only a hub does not need eight passes about a node it does not have.
func Check(ctx context.Context, m Machine) (Report, error) {
	return CheckWithHub(ctx, m, Hub{})
}

// CheckWithHub is Check, with the hub comparison as well.
//
// A separate entry point rather than a field on Machine, because reaching a hub
// is a different kind of act from reading this machine: it needs the operator's
// password, it crosses a network, and everything it produces is a memory rather
// than an observation. A caller that has not been given a password gets the
// local diagnosis, complete, and no hub findings at all — absent rather than
// passing, which is the distinction this whole package is about.
//
// A daemon running as its own system user keeps its configuration, its
// credential and its database where only it and root can read them. Run as the
// operator, those components are checked by this program run again as root —
// see checkSystem — and everything else here, which is the operator's, is
// checked as the operator.
func CheckWithHub(ctx context.Context, m Machine, hub Hub) (Report, error) {
	installations, err := Discover(ctx, m)
	if err != nil {
		return Report{}, err
	}

	report := Report{Installations: installations}

	var system []Component
	for i := range report.Installations {
		installation := &report.Installations[i]
		if !installation.Present {
			continue
		}
		if !m.root() && systemScope(*installation) {
			system = append(system, installation.Component)

			continue
		}

		report.Results = append(report.Results, componentChecks(ctx, m, installation)...)
	}

	// The hub comparison reads the node's credential, so it goes wherever the
	// node's checks go.
	nodeAsRoot := containsComponent(system, Node)
	if len(system) > 0 {
		report, err = m.withSystem(ctx, report, system, hub, nodeAsRoot)
		if err != nil {
			return Report{}, err
		}
	}

	report.Results = append(report.Results, versionChecks(report.Installations)...)
	report.Containers = DiscoverContainers(ctx, m)
	report.Results = append(report.Results, containerChecks(report.Containers)...)
	if !nodeAsRoot {
		report.Results = append(report.Results, hubChecks(ctx, m, hub, report.Installations)...)
	}

	// Here, once the child's findings are in, so a system daemon's repairs
	// are made by this process like any other's.
	m.attach(ctx, report)

	return report, nil
}

// CheckSystem is the half of a check that needs root: the components whose
// active scope is the system one, and the hub comparison when the node is one
// of them. It is what the operator's check asks of this program run as root,
// and reports those components' installations and results and nothing else.
func CheckSystem(ctx context.Context, m Machine, hub Hub) (Report, error) {
	installations, err := Discover(ctx, m)
	if err != nil {
		return Report{}, err
	}

	var report Report
	nodeHere := false
	for _, installation := range installations {
		if !installation.Present || !systemScope(installation) {
			continue
		}

		report.Results = append(report.Results, componentChecks(ctx, m, &installation)...)
		report.Installations = append(report.Installations, installation)
		nodeHere = nodeHere || installation.Component == Node
	}

	if nodeHere {
		report.Results = append(report.Results, hubChecks(ctx, m, hub, installations)...)
	}

	return report, nil
}

// systemScope is whether a daemon runs as its own system user.
func systemScope(installation Installation) bool {
	return installation.Service != nil && installation.Service.Active == setup.System
}

// componentChecks are one installed component's checks. What the running
// daemon said about itself is recorded on the installation as they go.
func componentChecks(ctx context.Context, m Machine, installation *Installation) []Result {
	var results []Result

	switch installation.Component {
	case Node:
		results = append(results, openCodeChecks(ctx, m, *installation)...)
		results = append(results, gitlabToolChecks(ctx, m)...)
		results = append(results, serviceChecks(*installation)...)
		results = append(results, brewChecks(m, *installation)...)
		results = append(results, nodeConfigChecks(*installation)...)
		results = append(results, dataRootChecks(m, *installation)...)
		results = append(results, nodeHubChecks(m, *installation)...)
		runtime, found := runtimeChecks(ctx, m, *installation)
		installation.Runtime = runtime
		results = append(results, found...)
	case Hubd:
		results = append(results, serviceChecks(*installation)...)
		results = append(results, brewChecks(m, *installation)...)
		results = append(results, hubdConfigChecks(*installation)...)
		results = append(results, hubdDatabaseChecks(ctx, m, *installation)...)
		results = append(results, hubConfigurationChecks(ctx, m, *installation)...)
		runtime, found := hubRuntimeChecks(ctx, *installation)
		installation.Runtime = runtime
		results = append(results, found...)
	case App:
		results = append(results, appHubChecks(*installation)...)
	case ClaudeDesktop:
		results = append(results, claudeDesktopChecks(ctx, m, *installation, time.Now())...)
	case Doctor, Install:
	}

	return results
}

func containsComponent(components []Component, component Component) bool {
	for _, c := range components {
		if c == component {
			return true
		}
	}

	return false
}

// serviceChecks are about which copy of a daemon is the one doing the work.
//
// This is the first thing to establish and the thing most worth getting right,
// because every check after it reads a configuration file chosen by this
// answer. Getting it wrong does not produce a wrong finding — it produces a
// whole diagnosis about a daemon that is not running.
func serviceChecks(installation Installation) []Result {
	component := installation.Component
	unit := daemons[component].Unit
	check := string(component) + ".service.scope"
	noun := componentName(component)

	if installation.Service == nil {
		return []Result{pass(
			component, check,
			"Systemd service scopes do not apply on this machine.",
			"the daemon is managed by Homebrew's services",
		)}
	}

	service := installation.Service

	switch len(service.TurnedOn) {
	case 1:
		return []Result{pass(
			component, check,
			fmt.Sprintf("The %s service is the one running, and it reads %s.", service.TurnedOn[0], service.EnvPath),
			"exactly one scope is turned on",
			fmt.Sprintf("unit files are installed in %s", list(scopeNames(service.Installed))),
		)}

	case 2:
		// The failure the whole of setup's scope detection exists to prevent,
		// seen from outside: two daemons, two configuration files, and every
		// command that writes one of them restarting the other.
		return []Result{fail(
			component, check,
			fmt.Sprintf("Both the system and the user %s service are turned on, each reading its own configuration.", noun),
			"exactly one scope is turned on",
			&Repair{
				What: fmt.Sprintf(
					"choose the intended scope for %s and disable the other service",
					unit,
				),
				Command:        fmt.Sprintf("systemctl --user disable --now %s   # or: sudo systemctl disable --now %s", unit, unit),
				NeedsPrivilege: true,
				EndsTerminals:  component == Node,
				Remedy:         ChooseScope,
			},
		)}
	}

	if len(service.Installed) == 0 {
		return []Result{warn(
			component, check,
			fmt.Sprintf("No systemd unit file is installed for the %s.", noun),
			"a unit file is installed and one scope is turned on",
			&Repair{
				What:    "install the daemon from a package, or start it by hand and keep it started",
				Command: fmt.Sprintf("%s setup", unit),
			},
		)}
	}

	return []Result{warn(
		component, check,
		fmt.Sprintf("Neither the system nor the user %s service is turned on.", noun),
		"exactly one scope is turned on",
		&Repair{
			What:           "turn on the scope this machine should run the daemon in",
			Command:        fmt.Sprintf("sudo systemctl enable --now %s   # or, for yourself: systemctl --user enable --now %s", unit, unit),
			NeedsPrivilege: true,
		},
		fmt.Sprintf("unit files are installed in %s", list(scopeNames(service.Installed))),
	)}
}

// strayCheck is configuration in a scope nobody reads.
//
// Its own check because of how it presents: the operator edits a file, restarts
// the daemon, and nothing changes — repeatedly, because the file they are
// editing is a real environment file for a real unit that is simply not the
// unit that is running. Nothing else on the machine says so.
func strayCheck(installation Installation) []Result {
	component := installation.Component
	check := string(component) + ".config.stray"
	noun := componentName(component)

	service := installation.Service
	if service == nil || len(service.Elsewhere) == 0 {
		return nil
	}

	// Two scopes on is not a stray file, it is two daemons — and both files are
	// being read, by one daemon each. Saying "nobody reads it" there would
	// contradict the scope check standing right beside it, which has already
	// said that two daemons are running and each reads a different file. That
	// finding owns this machine; this one has nothing true to add.
	if len(service.TurnedOn) > 1 {
		return nil
	}

	var where, evidence []string
	for _, stray := range service.Elsewhere {
		where = append(where, string(stray.Scope))
		evidence = append(evidence, fmt.Sprintf("%s sets %s", stray.Path, list(stray.Names)))
	}

	observed := fmt.Sprintf("The %s configuration contains settings the active %s %s service does not read.",
		list(where), service.Active, noun)
	if service.Active == "" {
		observed = fmt.Sprintf("The %s configuration contains settings for a %s service that is not enabled.", list(where), noun)
	}

	// With no scope turned on there is no active file to move these into.
	// Turning a scope on is the thing to do first, and the scope check says
	// so; this one says what will still be in the wrong place afterwards.
	repair := &Repair{
		What: "move these settings into the active scope's file, or delete them",
		Command: fmt.Sprintf("%s%s setup --service %s",
			sudoFor(service.Active), daemons[component].Unit, service.Active),
		NeedsPrivilege: service.Active == setup.System,
	}
	if service.Active == "" {
		repair = &Repair{
			What: "turn on the scope this daemon should run in, then move these settings into that scope's file",
		}
	}

	return []Result{warn(
		component, check, observed,
		"only the active scope's environment file sets anything",
		repair,
		evidence...,
	)}
}

// envCheck is the active scope's environment file being readable at all.
//
// Every check that reads the file waits on this one. A file that could not be
// read is not a file that sets nothing: with it unread `Service.Env` is nil,
// and the checks below would go on to report a node naming no hub — definite
// claims about a file nobody read. So they do not run, and this says why.
func envCheck(installation Installation) (Result, bool) {
	service := installation.Service
	if service.EnvTrouble == "" {
		return Result{}, true
	}

	component := installation.Component

	return fail(
		component, string(component)+".config.env",
		fmt.Sprintf("Its configuration %s could not be read: %s.", service.EnvPath, service.EnvTrouble),
		"the active scope's environment file is readable",
		nil,
	), false
}

// nodeConfigChecks are about the settings the running node actually reads.
func nodeConfigChecks(installation Installation) []Result {
	results := strayCheck(installation)

	service := installation.Service
	if service == nil || service.Active == "" {
		// With no active scope there is no effective configuration to check,
		// and the scope check above has already said so. Inventing one from
		// whichever file happens to exist is the guess this program does not
		// make.
		return results
	}

	if trouble, readable := envCheck(installation); !readable {
		return append(results, trouble)
	}

	// The node's one required setting. The daemon refuses to start without it
	// and guesses nothing, so a node whose unit is enabled and whose file does
	// not set this is a node in a restart loop.
	dir := service.Env["DISTRIBUTED_PROJECT_DIR"]
	if dir == "" {
		return append(results, fail(
			Node, "node.config.project-dir",
			"No project directory is set, so the node will not start.",
			"the node is told where to keep checked-out repositories",
			&Repair{
				What: fmt.Sprintf("name the directory checkouts go in, with `distributed-node setup --service %s --project-dir`;"+
					" the daemon will not start without one", service.Active),
				NeedsPrivilege: service.Active == setup.System,
				EndsTerminals:  true,
				Remedy:         SetProjectDir,
			},
			fmt.Sprintf("%s does not set DISTRIBUTED_PROJECT_DIR", service.EnvPath),
		))
	}

	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		results = append(results, fail(
			Node, "node.config.project-dir",
			fmt.Sprintf("Its project directory %s does not exist.", dir),
			"the project directory exists",
			&Repair{
				What:           "create the directory, owned by the user the daemon runs as",
				Command:        makeProjectDir(service.Active, dir),
				NeedsPrivilege: service.Active == setup.System,
				Remedy:         MakeProjectDir,
			},
		))
	case err != nil:
		results = append(results, fail(
			Node, "node.config.project-dir",
			fmt.Sprintf("Its project directory %s could not be looked at: %v.", dir, err),
			"the project directory exists",
			nil,
		))
	case !info.IsDir():
		results = append(results, fail(
			Node, "node.config.project-dir",
			fmt.Sprintf("Its project directory %s is a file, not a directory.", dir),
			"the project directory is a directory",
			nil,
		))
	default:
		results = append(results, pass(
			Node, "node.config.project-dir",
			fmt.Sprintf("Checkouts go in %s.", dir),
			"the project directory exists",
		))
	}

	return results
}

// nodeHubChecks are about the hub this node is enrolled with.
//
// Two facts, from two places that can disagree: the environment file names a
// hub, and the credential remembers the hub that actually claimed this node. A
// node that has been claimed knows its hub with the setting unset, which is why
// a mismatch between them is a finding rather than an error — the daemon will
// use one of them, and the operator is almost certainly looking at the other.
func nodeHubChecks(m Machine, installation Installation) []Result {
	service := installation.Service
	if service == nil || service.Active == "" || service.EnvTrouble != "" {
		return nil
	}

	configured := service.Env["DISTRIBUTED_HUB"]

	path := service.Env["DISTRIBUTED_CREDENTIALS"]
	if path == "" {
		path = m.defaultCredentials(service.Active)
	}

	credentials, err := hublink.LoadCredentials(path)
	if err != nil {
		return []Result{fail(
			Node, "node.hub.enrolled",
			fmt.Sprintf("Its credential %s could not be read: %s.", path, err),
			"the node's credential is readable and is a credential this daemon understands",
			&Repair{
				What: "re-enrol this node with a token from the hub's Nodes screen;" +
					" the credential file is the node's identity and this one cannot be used",
				NeedsPrivilege: service.Active == setup.System,
				EndsTerminals:  true,
			},
		)}
	}

	if credentials.NodeID == "" {
		return []Result{warn(
			Node, "node.hub.enrolled",
			"The node has never been enrolled with a hub.",
			"the node holds a credential naming the hub that claimed it",
			&Repair{
				What: fmt.Sprintf("enrol this node with the line from the hub's Nodes screen, `distributed-node enroll --service %s`",
					service.Active),
				NeedsPrivilege: service.Active == setup.System,
				Remedy:         EnrollNode,
			},
			"there is no credential at "+path,
			fmt.Sprintf("the environment file names %s", orNothing(configured)),
		)}
	}

	results := []Result{pass(
		Node, "node.hub.enrolled",
		fmt.Sprintf("The node is %s, enrolled with %s.", credentials.NodeID, credentials.Hub),
		"the node holds a credential naming the hub that claimed it",
	)}

	results = append(results, hubMismatchCheck(credentials, configured))

	return append(results, hubSchemeCheck(credentials.Hub))
}

// hubMismatchCheck is the environment file and the credential disagreeing about
// which hub this is.
func hubMismatchCheck(credentials hublink.Credentials, configured string) Result {
	const check = "node.hub.agreement"
	const rule = "nothing names a hub other than the one that claimed this node"

	if configured == "" {
		return pass(
			Node, check,
			fmt.Sprintf("The configuration names no hub, so the credential's %s is the one used.", credentials.Hub),
			rule,
		)
	}

	if configured == credentials.Hub {
		return pass(
			Node, check,
			fmt.Sprintf("The configuration and the credential both name %s.", credentials.Hub),
			rule,
		)
	}

	return fail(
		Node, check,
		fmt.Sprintf("The configuration names the hub %s, but the node was enrolled with %s.",
			configured, credentials.Hub),
		rule,
		&Repair{
			What: "decide which hub this machine belongs to: point DISTRIBUTED_HUB back at the hub that claimed it," +
				" or enrol it with the other hub, which makes it a different node there",
			EndsTerminals: true,
		},
		"a credential is only good for the hub that issued it, so the node will be refused by the other one",
	)
}

// hubSchemeCheck is the enrolment endpoint being reached the way it should be.
//
// The rule is the one `packaging/node.env` states: `wss://` unless the hub is
// on this machine. A node dialling `ws://` across a network is carrying its
// credential over the wire in the clear.
func hubSchemeCheck(hub string) Result {
	const check = "node.hub.scheme"
	const rule = "a hub that is not on this machine is reached over wss://"

	parsed, err := url.Parse(hub)
	if err != nil {
		return fail(
			Node, check,
			fmt.Sprintf("The credential's hub %s is not a URL: %s.", quote(hub), err),
			"the hub is a ws:// or wss:// URL",
			nil,
		)
	}

	switch parsed.Scheme {
	case "wss":
		return pass(Node, check, fmt.Sprintf("The node reaches %s over TLS.", parsed.Host), rule)
	case "ws":
		if loopback(parsed.Hostname()) {
			return pass(
				Node, check,
				fmt.Sprintf("The hub is on this machine, at %s, so ws:// stays on loopback.", parsed.Host),
				rule,
			)
		}

		return fail(
			Node, check,
			fmt.Sprintf("The node reaches %s over ws://, so its credential crosses the network in the clear.", parsed.Host),
			rule,
			&Repair{
				What:          fmt.Sprintf("re-enrol against the same hub's wss://%s%s endpoint", parsed.Host, parsed.Path),
				EndsTerminals: true,
			},
		)
	}

	return fail(
		Node, check,
		fmt.Sprintf("The credential's hub %s is neither ws:// nor wss://.", quote(hub)),
		"the hub is a ws:// or wss:// URL",
		nil,
	)
}

// appReAdd is the repair for a profile that reaches its hub the wrong way. A
// profile is bound to its hub for life, so the address is corrected by
// removing the profile and adding it again, which is the operator's to do in
// the app and is not applied here.
const appReAdd = "Remove the profile in the app's Hubs dialog and add it again with the corrected address."

// The check id and rule every hub profile is checked under.
const (
	appHubSchemeCheck = "app.hub.scheme"
	appHubSchemeRule  = "a hub that is not on this machine is reached over https://"
)

// appHubChecks is the desktop application's counterpart of hubSchemeCheck,
// once per hub profile: the hub reached over TLS unless it is this machine.
//
// What crosses the wire is different from the node's — a session cookie and
// the operator's password, not a credential — and so is the repair: nothing
// to re-enrol, only a profile to add again in the app.
func appHubChecks(installation Installation) []Result {
	if installation.HubTrouble != "" {
		return []Result{fail(
			App, appHubSchemeCheck,
			fmt.Sprintf("The app's hub profiles could not be read: %s.", installation.HubTrouble),
			"the application's hub profiles are read out of its profile",
			nil,
		)}
	}
	if len(installation.Hubs) == 0 {
		return []Result{pass(
			App, appHubSchemeCheck,
			"The app has no hub profiles. Add one in its Hubs dialog.",
			appHubSchemeRule,
		)}
	}

	results := make([]Result, 0, len(installation.Hubs))
	for _, hub := range installation.Hubs {
		results = append(results, appHubCheck(hub))
	}

	return results
}

// appHubCheck is the scheme check for one hub profile.
func appHubCheck(hub HubProfile) Result {
	name := "The app's profile " + quote(hub.Alias)
	parsed, err := url.Parse(hub.URL)
	if err != nil {
		return fail(
			App, appHubSchemeCheck,
			fmt.Sprintf("%s has the hub %s, which is not a URL: %s.", name, quote(hub.URL), err),
			"the hub is an http:// or https:// URL",
			&Repair{What: "add the profile again with the hub's address", Command: appReAdd},
		)
	}

	switch parsed.Scheme {
	case "https":
		return pass(App, appHubSchemeCheck, fmt.Sprintf("%s reaches %s over TLS.", name, parsed.Host), appHubSchemeRule)
	case "http":
		if loopback(parsed.Hostname()) {
			return pass(
				App, appHubSchemeCheck,
				fmt.Sprintf("%s reaches a hub on this machine, at %s, so http:// stays on loopback.", name, parsed.Host),
				appHubSchemeRule,
			)
		}

		return fail(
			App, appHubSchemeCheck,
			fmt.Sprintf("%s signs in to %s over http://, so its session and the operator's password cross the network in the clear.",
				name, parsed.Host),
			appHubSchemeRule,
			&Repair{
				What:    fmt.Sprintf("add the profile %s again with the same hub's https://%s%s address", quote(hub.Alias), parsed.Host, parsed.Path),
				Command: appReAdd,
			},
		)
	}

	return fail(
		App, appHubSchemeCheck,
		fmt.Sprintf("%s has the hub %s, which is neither http:// nor https://.", name, quote(hub.URL)),
		"the hub is an http:// or https:// URL",
		&Repair{What: "add the profile again with the hub's address", Command: appReAdd},
	)
}

// hubdConfigChecks are about the settings the running hub reads.
func hubdConfigChecks(installation Installation) []Result {
	results := strayCheck(installation)

	service := installation.Service
	if service == nil || service.Active == "" {
		return results
	}

	if trouble, readable := envCheck(installation); !readable {
		return append(results, trouble)
	}

	return results
}

// relayCheck validates accepted relay settings when a baseline exists, or the
// initial desired settings before first acceptance. It never claims pending
// desired settings are in use on an already-baselined hub.
func relayCheck(service *Service, acceptedAt string) []Result {
	const check = "hubd.config.relay"
	const rule = "hubd accepts the relay configuration"

	host := service.Env["DISTRIBUTED_RELAY_HOST"]

	scheme := service.Env["DISTRIBUTED_RELAY_SCHEME"]
	if scheme == "" {
		scheme = relay.DefaultScheme
	}

	var origins []string
	for origin := range strings.SplitSeq(service.Env["DISTRIBUTED_ORIGINS"], ",") {
		if trimmed := strings.TrimSpace(origin); trimmed != "" {
			origins = append(origins, trimmed)
		}
	}

	config := relay.Config{Host: host, Scheme: scheme}
	if err := config.CheckListener(service.Env["DISTRIBUTED_RELAY_LISTEN"]); err != nil {
		return []Result{fail(Hubd, check, err.Error(), rule, &Repair{What: "correct DISTRIBUTED_RELAY_LISTEN in the hub service configuration", NeedsPrivilege: service.Active == setup.System})}
	}
	if host == "" {
		return nil
	}
	if err := config.Check(service.Env["DISTRIBUTED_PUBLIC_URL"], origins); err != nil {
		return []Result{fail(
			Hubd, check,
			fmt.Sprintf("The relay setting %s://*.%s is invalid: %s.", scheme, host, err),
			rule,
			&Repair{
				What: fmt.Sprintf("correct DISTRIBUTED_RELAY_HOST and DISTRIBUTED_RELAY_SCHEME with `distributed-hubd setup --service %s`",
					service.Active),
				NeedsPrivilege: service.Active == setup.System,
			},
		)}
	}

	observed := fmt.Sprintf("The initial relay setting %s://*.%s is valid; no accepted baseline exists yet.", scheme, host)
	if acceptedAt != "" {
		observed = fmt.Sprintf("The accepted relay setting at startup %s is %s://*.%s.", acceptedAt, scheme, host)
	}
	return []Result{pass(Hubd, check, observed, rule)}
}

// loopback is whether a host names this machine: localhost, a name below
// .localhost, an address in 127.0.0.0/8, ::1, or no host. The Claude Desktop
// helper's loopbackHost (claudedesktop/hub.go) applies the same rule to its
// hub URL; this package does not import the helper's.
func loopback(host string) bool {
	host = strings.ToLower(host)
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	address, err := netip.ParseAddr(host)

	return err == nil && address.IsLoopback()
}

// defaultCredentials is where a node keeps its credential when nothing names
// one: under the home directory of the user the daemon runs as.
//
// The two scopes have different users and therefore different homes, and the
// system one is not the operator's. Its home is written into the package's
// post-install script and its unit, and this has to agree with them.
func (m Machine) defaultCredentials(scope setup.Scope) string {
	home := m.daemonHome(scope)
	if home == "" {
		return ""
	}

	return filepath.Join(home, ".distributed", "credentials.json")
}

// daemonHome is the home directory of the user the node runs as in this scope.
//
// The two scopes are two different users. The system daemon runs as its own,
// whose home the package's post-install script creates and a test here holds it
// to; the user daemon runs as the operator, whose home is the one every other
// user-scope path is built from.
func (m Machine) daemonHome(scope setup.Scope) string {
	if scope == setup.System {
		return m.path(SystemDaemonHome)
	}

	env, err := m.Host.EnvPath(setup.Node, setup.User)
	if err != nil {
		return ""
	}

	// EnvPath is <home>/.config/distributed/node.env, so the home is three
	// directories up — derived this way so a test says where home is in one
	// place.
	return filepath.Dir(filepath.Dir(filepath.Dir(env)))
}

// scopeNames is scopes as words, for a sentence.
func scopeNames(scopes []setup.Scope) []string {
	names := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		names = append(names, string(scope))
	}

	return names
}

// orNothing is a value for a sentence, or the words for its absence.
func orNothing(value string) string {
	if value == "" {
		return "no hub"
	}

	return value
}

// makeProjectDir is how the directory gets made, which is a different command
// in each scope because a different user has to end up owning it.
//
// The system daemon runs as `distributed`, a user the package's post-install
// script creates, so its directory is made by root and given away. The user
// daemon runs as the operator, and on a machine that has only ever run the user
// unit there is no `distributed` user at all — so the system line there fails
// outright, and on a machine where that user does exist it would create a
// directory inside somebody's home that the daemon reading it cannot write.
func makeProjectDir(scope setup.Scope, dir string) string {
	if scope == setup.System {
		return fmt.Sprintf("sudo install -d -o %s -g %s %s", SystemDaemonUser, SystemDaemonUser, dir)
	}

	return "mkdir -p " + dir
}

// SystemDaemonUser is who the system unit runs the node as, and therefore who
// has to own what it reads and writes. It is the package's decision, made in
// packaging/scripts/node-postinstall.sh and named in the unit; a test holds this
// to it, because nothing else can hold two files to one name.
const SystemDaemonUser = "distributed"

// SystemDaemonHome is that user's home, where the node keeps its credential
// when nothing names another path. Same rule, same test.
const SystemDaemonHome = "/var/lib/distributed"

// sudoFor is the privilege prefix a repair in this scope needs, and nothing
// where it does not.
func sudoFor(scope setup.Scope) string {
	if scope == setup.System {
		return "sudo "
	}

	return ""
}
