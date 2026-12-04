package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"path/filepath"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// What the node itself says, as opposed to what its configuration says it
// should be doing.
//
// Everything else in this package is read off the machine: unit files, an
// environment file, a credential, a database header. Those describe an
// installation. They cannot answer the question an operator actually has when a
// node is running and nothing is happening — is it talking to its hub, and if
// not, why — because that answer only exists inside the daemon.
//
// So the daemon publishes it on a Unix socket and this reads it. Nothing here
// is a fallback for the socket being absent: a node that is not running has no
// socket, and that is a finding rather than a gap to fill in from somewhere
// else.

// runtimeChecks are the findings that come from asking the daemon, and what it
// said about itself — nil when it was not asked.
func runtimeChecks(ctx context.Context, m Machine, installation Installation) (*Runtime, []Result) {
	if m.goos() == "darwin" {
		return macClaudeRuntimeChecks(ctx, m, installation)
	}
	service := installation.Service
	if service == nil || service.Active == "" || service.EnvTrouble != "" {
		return nil, nil
	}

	path := m.diagnosticSocket(service)
	report, err := readDiagnostics(ctx, path)

	switch {
	case errors.Is(err, fs.ErrNotExist):
		// No socket. Either the daemon is not running, or it is one from before
		// this surface existed. Both are worth a sentence and neither is a
		// failure of the installation on its own — the scope check above says
		// whether a unit is supposed to be running.
		return &Runtime{}, []Result{warn(
			Node, "node.runtime.reachable",
			"The node is not running.",
			"a running node answers on its diagnostic socket",
			&Repair{
				What:           "start the daemon, and check its log if it does not stay up",
				Command:        fmt.Sprintf("%ssystemctl%s start distributed-node", sudoFor(service.Active), userFlag(service.Active)),
				NeedsPrivilege: service.Active == setup.System,
				// Start, not restart: this finding also covers a daemon from
				// before the socket existed, which is running, and a restart
				// would end its terminals.
				Remedy: StartNode,
			},
			fmt.Sprintf("there is no diagnostic socket at %s", orNowhere(path)),
		)}

	case err != nil:
		return nil, []Result{fail(
			Node, "node.runtime.reachable",
			fmt.Sprintf("The node's diagnostic socket at %s would not answer: %s.", path, err),
			"a running node answers on its diagnostic socket",
			nil,
			"a socket that is there and does not answer is a daemon that is up and wedged,"+
				" which is a different thing from one that is down",
		)}
	}

	results := []Result{pass(
		Node, "node.runtime.reachable",
		fmt.Sprintf("The node %s is running, up since %s.", orUnclaimed(report.NodeID), report.StartedAt.Format(time.RFC3339)),
		"a running node answers on its diagnostic socket",
	)}

	results = append(results, nodeVersionCheck(installation, report))
	results = append(results, listenerCheck(service, report))
	results = append(results, sandboxCheck(m, service, report))
	if report.Sandbox.Supported {
		results = append(results, delayAccountingChecks(m)...)
	}

	running := &Runtime{Running: true, Version: report.Version, Connected: report.Connection.Connected}

	return running, append(results, connectionCheck(report))
}

// nodeVersionCheck is the running node against the binary installed.
//
// A package upgraded under a daemon that was never restarted makes those two
// differ, and every file on the machine agrees with itself.
func nodeVersionCheck(installation Installation, report diag.Report) Result {
	const check = "node.runtime.version"
	const rule = "the running node is the version installed"

	service := installation.Service
	if installation.Version != "" && installation.Version == report.Version {
		return pass(Node, check, fmt.Sprintf("The running node is %s, which is installed.", report.Version), rule)
	}
	if installation.Version == "" || report.Version == "" {
		// The installed side has its own finding when it will not say; the
		// running side is silent only from a node older than the field.
		return warn(Node, check, "The running or the installed node does not report its version, so they cannot be compared.",
			rule, nil, "installed: "+orUnknown(installation.Version), "running: "+orUnknown(report.Version))
	}

	return warn(
		Node, check,
		fmt.Sprintf("Version %s is installed, but the node still runs %s.", installation.Version, report.Version),
		rule,
		&Repair{
			What:           "restart the daemon so it runs the binary that is installed",
			Command:        fmt.Sprintf("%ssystemctl%s restart distributed-node", sudoFor(service.Active), userFlag(service.Active)),
			NeedsPrivilege: service.Active == setup.System,
			EndsTerminals:  true,
			Remedy:         RestartNode,
		},
	)
}

// hubRuntimeChecks ask the running hub what it is, over the hello it answers
// on loopback: whether it answers at the address its configuration names, and
// which version it runs.
func hubRuntimeChecks(ctx context.Context, installation Installation) (*Runtime, []Result) {
	service := installation.Service
	if service == nil || service.Active == "" || service.EnvTrouble != "" {
		return nil, nil
	}

	address := service.Env["DISTRIBUTED_ADDR"]
	if address == "" {
		address = api.DefaultAddr
	}

	ctx, cancel := context.WithTimeout(ctx, diagnosticTimeout)
	defer cancel()

	hello, err := hublink.AskHello(ctx, "http://"+loopbackAddress(address))
	if err != nil {
		return &Runtime{}, []Result{warn(
			Hubd, "hubd.runtime.reachable",
			fmt.Sprintf("The hub is not answering on %s.", address),
			"a running hub answers on the address its configuration names",
			&Repair{
				What:           "start the hub, and check its log if it does not stay up",
				Command:        fmt.Sprintf("%ssystemctl%s start distributed-hubd", sudoFor(service.Active), userFlag(service.Active)),
				NeedsPrivilege: service.Active == setup.System,
				Remedy:         StartHub,
			},
			err.Error(),
		)}
	}

	running := &Runtime{Running: true, Version: hello.Version, Address: address}
	results := []Result{pass(
		Hubd, "hubd.runtime.reachable",
		fmt.Sprintf("The hub answers on %s.", address),
		"a running hub answers on the address its configuration names",
	)}

	const check = "hubd.runtime.version"
	const rule = "the running hub is the version installed"
	if installation.Version != "" && installation.Version == hello.Version {
		return running, append(results, pass(Hubd, check,
			fmt.Sprintf("The running hub is %s, which is installed.", hello.Version), rule))
	}
	if installation.Version == "" || hello.Version == "" {
		return running, append(results, warn(Hubd, check,
			"The running or the installed hub does not report its version, so they cannot be compared.",
			rule, nil, "installed: "+orUnknown(installation.Version), "running: "+orUnknown(hello.Version)))
	}

	return running, append(results, warn(
		Hubd, check,
		fmt.Sprintf("Version %s is installed, but the hub still runs %s.", installation.Version, hello.Version),
		rule,
		&Repair{
			What:           "restart the hub so it runs the binary that is installed",
			Command:        fmt.Sprintf("%ssystemctl%s restart distributed-hubd", sudoFor(service.Active), userFlag(service.Active)),
			NeedsPrivilege: service.Active == setup.System,
			Remedy:         RestartHub,
		},
	))
}

// loopbackAddress is an address a hub listens on, as this machine reaches it:
// a hub bound to every interface answers its hello on loopback only.
func loopbackAddress(address string) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return address
	}

	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}

	return net.JoinHostPort(host, port)
}

// listenerCheck is the address the daemon actually bound against the address
// its configuration names.
//
// The configured value is the one compared, and nothing here goes looking for
// what else might be listening: a doctor that found a responsive port and
// called it the node would be adopting a value instead of observing one.
func listenerCheck(service *Service, report diag.Report) Result {
	const check = "node.runtime.listener"
	const rule = "the daemon is listening on the address its configuration names"

	configured := service.Env["DISTRIBUTED_ADDR"]
	if configured == "" {
		return pass(
			Node, check,
			fmt.Sprintf("The node listens on %s, its default.", report.Listener),
			rule,
		)
	}

	if sameAddress(configured, report.Listener) {
		return pass(
			Node, check,
			fmt.Sprintf("The node listens on %s, as configured.", report.Listener),
			rule,
		)
	}

	return fail(
		Node, check,
		fmt.Sprintf("The node listens on %s, but DISTRIBUTED_ADDR is %s.", report.Listener, configured),
		rule,
		&Repair{
			What: "restart the daemon so it reads the address it is configured with," +
				" or set the setting to the address you meant",
			Command:        fmt.Sprintf("%ssystemctl%s restart distributed-node", sudoFor(service.Active), userFlag(service.Active)),
			NeedsPrivilege: service.Active == setup.System,
			EndsTerminals:  true,
			Remedy:         RestartNode,
		},
		"a daemon started before the setting was last changed is the ordinary way this happens",
	)
}

// connectionCheck is whether the node is actually talking to its hub.
//
// This is the finding the whole socket exists for. Everything else about a node
// can be true — the unit on, the configuration right, the credential present,
// the port bound — while it reaches nothing, and until now the only trace of
// that was a line in the daemon's log.
func connectionCheck(report diag.Report) Result {
	const check = "node.runtime.connection"
	const rule = "the node is connected to its hub"

	connection := report.Connection

	switch {
	case report.Hub == "" && report.NodeID == "":
		return warn(
			Node, check,
			"The node is not enrolled with a hub, so it is connected to nothing.",
			rule,
			&Repair{What: "enrol this node with the line from the hub's Nodes screen", Remedy: EnrollNode},
		)

	case connection.Connected:
		return pass(
			Node, check,
			fmt.Sprintf("The node is connected to %s since %s.", report.Hub, connection.Since.Format(time.RFC3339)),
			rule,
		)

	case connection.Since.IsZero():
		// No attempt has finished yet, which is what a daemon that has just
		// started looks like. Asked of Since rather than of Attempts: the
		// counter is incremented before the attempt it counts, so it reads 1
		// while the first connection is still being made, and a check on it
		// would report a healthy starting node as a failure.
		return warn(
			Node, check,
			fmt.Sprintf("The node has not finished an attempt to reach %s yet.", report.Hub),
			rule, nil,
			fmt.Sprintf("%d attempt(s) started so far", connection.Attempts),
		)
	}

	// Down, and the daemon knows why. The reason is the evidence rather than
	// the finding: what to do about a refused credential and about a hub that
	// is not answering are different things, and this package is not going to
	// guess which one a sentence from the daemon describes.
	evidence := []string{
		fmt.Sprintf("%d connection attempt(s) since the daemon started", connection.Attempts),
	}
	if connection.LastError != "" {
		evidence = append(evidence, "the daemon's last error was: "+connection.LastError)
	}
	if !connection.Since.IsZero() {
		evidence = append(evidence, "last change of state at "+connection.Since.Format(time.RFC3339))
	}

	return fail(
		Node, check,
		fmt.Sprintf("The node is not connected to %s.", report.Hub),
		rule,
		&Repair{
			What: "read the daemon's own log for the attempts behind this," +
				" and check the hub is reachable from this machine",
			Command: "journalctl -u distributed-node -n 50",
		},
		evidence...,
	)
}

// readDiagnostics asks a node's socket what it is.
func readDiagnostics(ctx context.Context, path string) (diag.Report, error) {
	if path == "" {
		return diag.Report{}, fs.ErrNotExist
	}

	// Statted first so that "there is no socket" is fs.ErrNotExist rather than
	// whichever dial error a platform happens to produce for a missing path.
	// The two mean different things here — not running, against running and
	// unreachable — and only one of them is a fault.
	if _, err := statPath(path); err != nil {
		return diag.Report{}, err
	}

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dialer net.Dialer

				return dialer.DialContext(ctx, "unix", path) //nolint:wrapcheck // the caller reports the path
			},
		},
		Timeout: diagnosticTimeout,
	}

	// The host is ignored — the transport dials the socket — but a URL needs
	// one, and naming the socket makes an error message say which one.
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://node/", nil)
	if err != nil {
		return diag.Report{}, fmt.Errorf("ask %s: %w", path, err)
	}

	response, err := client.Do(request)
	if err != nil {
		return diag.Report{}, fmt.Errorf("ask %s: %w", path, err)
	}
	defer func() { _ = response.Body.Close() }()

	var report diag.Report
	if err := json.NewDecoder(io.LimitReader(response.Body, diagnosticLimit)).Decode(&report); err != nil {
		return diag.Report{}, fmt.Errorf("read the answer from %s: %w", path, err)
	}

	return report, nil
}

const (
	// diagnosticTimeout bounds the whole exchange. It is a local socket
	// answering with one short document, so this is a ceiling on a wedged
	// daemon rather than a budget.
	diagnosticTimeout = 3 * time.Second

	// diagnosticLimit is how much of the answer is read. The document is a few
	// hundred bytes; anything answering with more is not this.
	diagnosticLimit = 1 << 20
)

// diagnosticSocket is where the node of a given scope publishes its socket.
//
// Read out of that daemon's own environment and nowhere else, which is the same
// rule every other check here follows: the configuration that matters is the one
// the running service reads. `diag.SocketPath` is deliberately not called —
// it resolves the override with os.Getenv, which for the daemon means its unit's
// environment file and for this process would mean the operator's shell. Those
// are two different things, and taking the second for the first is how a doctor
// ends up looking somewhere the daemon never was.
//
// The override first, because a daemon told where to put its socket put it
// there. Then the credential's directory, which is the one the daemon makes for
// itself at startup wherever the credential points.
func (m Machine) diagnosticSocket(service *Service) string {
	if named := service.Env[diag.SocketEnv]; named != "" {
		return named
	}

	credentials := service.Env["DISTRIBUTED_CREDENTIALS"]
	if credentials == "" {
		credentials = m.defaultCredentials(service.Active)
	}
	if credentials == "" {
		return ""
	}

	return filepath.Join(filepath.Dir(credentials), diag.SocketName)
}

// userFlag is systemctl's scope flag, for a command in a sentence.
func userFlag(scope setup.Scope) string {
	if scope == setup.User {
		return " --user"
	}

	return ""
}

// orUnclaimed names a node, or says it has none.
func orUnclaimed(nodeID string) string {
	if nodeID == "" {
		return "not claimed by any hub"
	}

	return nodeID
}

// sameAddress is whether a bound address is the one a configured address asked
// for.
//
// Not string equality, because three of the ways an operator legitimately
// writes an address come back different from the kernel:
//
//   - a port of `0` asks for any free port, so the daemon binds one nobody
//     named and the number cannot be compared at all;
//   - an empty host — `:29777` — asks for every interface, and comes back as
//     `[::]` or `0.0.0.0` depending on the machine;
//   - `localhost` resolves to a loopback literal.
//
// Anything this cannot reconcile is reported as a mismatch, which is the safe
// direction: a false finding names both addresses and an operator can see at a
// glance that they agree, where a false pass hides a daemon running on an
// address nobody meant.
func sameAddress(configured, bound string) bool {
	wantHost, wantPort, err := net.SplitHostPort(configured)
	if err != nil {
		return false
	}

	gotHost, gotPort, err := net.SplitHostPort(bound)
	if err != nil {
		return false
	}

	if wantPort != "0" && wantPort != gotPort {
		return false
	}

	return sameHost(wantHost, gotHost)
}

// sameHost is whether two host parts name the same interface.
func sameHost(want, got string) bool {
	if want == got {
		return true
	}

	anywhere := map[string]bool{"": true, "::": true, "0.0.0.0": true}
	if anywhere[want] && anywhere[got] {
		return true
	}

	loopback := map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true}

	return loopback[want] && loopback[got]
}

// orNowhere names a socket path, or says there was none to look at — which is a
// node whose daemon has no home directory to keep one in.
func orNowhere(path string) string {
	if path == "" {
		return "any path this node could keep one at"
	}

	return path
}
