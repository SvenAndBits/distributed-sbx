// Command distributed-node is the distributed-sbx node daemon. It owns agent
// harness processes, their PTYs and the authoritative terminal state, and
// exposes them over HTTP.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/cgroup"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/dockerbuild"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/instrument"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/projectimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/retention"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandboxcap"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// version is overridden at build time via -ldflags.
var version = "dev"

// shutdownGrace bounds how long the server waits for in-flight connections
// after a signal.
const shutdownGrace = 5 * time.Second

// reportTimeout bounds a hook's call back into the node.
const reportTimeout = 5 * time.Second

func main() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	ctx, stop := shutdownSignals(signals, func() { signal.Stop(signals) })
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	signal.Stop(signals)
	stop()

	if err != nil {
		if displayError(err) {
			fmt.Fprintf(os.Stderr, "distributed-node: %v\n", err) //nolint:errcheck // nothing to do if stderr is gone
		}
		os.Exit(1)
	}
}

// announce writes a line of progress, treating a failed write as fatal: if the
// operator cannot see what the daemon is doing, it should not silently carry on.
func announce(w io.Writer, format string, args ...any) error {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	return nil
}

// options is the daemon's configuration, all of it from flags.
type options struct {
	addr        string
	id          string
	token       string
	credentials string
	cols        uint16
	rows        uint16

	// guestListener asks for a second listener serving only the guest
	// routes — Vault, MCP, Fleet and browser — for a sandboxed topic's VM.
	// A sandbox-capable node always has one; this flag gives it to a node
	// without sandbox support too. It carries nothing of the hub-token plane,
	// so nothing that reaches the guest socket can open a terminal or read the
	// inventory whatever it presents.
	guestListener bool

	// hub, enrollToken and name describe the node's relationship with a hub.
	// An empty hub means a node nobody has claimed, which still serves its own
	// API — that is how it is developed against.
	hub         string
	enrollToken string
	name        string

	// projectDir is where checked-out repositories go, and checkout is the
	// command that fetches one that is not there yet.
	projectDir string
	checkout   []string

	// sandboxMaxVMs is the most sandbox VMs this node runs at once — SBX-17's
	// resource bound. Zero is unlimited.
	sandboxMaxVMs int

	// sandboxIdle is how long a running sandbox VM with no live terminals
	// waits before it is stopped and snapshotted. Zero never stops.
	sandboxIdle time.Duration

	// dataDir is the configured data root, DISTRIBUTED_DATA_DIR; empty is the
	// default under the daemon user's home (setup.ResolveDataRoot).
	dataDir string
}

// run holds the whole command so it can be exercised in tests without a
// subprocess: everything it touches arrives as an argument.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return runWith(ctx, args, stdout, stderr, os.Stdin)
}

// runWith is run with the standard input named, so the subcommands that read it
// can be exercised without a subprocess.
func runWith(ctx context.Context, args []string, stdout, stderr io.Writer, stdin io.Reader) error {
	// The tree is built without a context and given one here: ExecuteContext is
	// what puts it on the command every RunE reads with cmd.Context(). The
	// linter cannot see through that indirection.
	// Never nil. Cobra reads os.Args when its arguments are nil, so a caller
	// meaning "no arguments" would hand this process's own command line to the
	// tree — in a test, the go runner's -test.timeout and friends.
	if args == nil {
		args = []string{}
	}

	//nolint:contextcheck // see above
	if err := setup.LoadServeEnv(newRootWithOutput(&output{stdout: io.Discard}, io.Discard, stdin), args); err != nil {
		return err //nolint:wrapcheck // already names the file
	}

	out := &output{stdout: stdout}
	//nolint:contextcheck // see above
	root := newRootWithOutput(out, stderr, stdin)
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)

	// Returned as it is, not wrapped. What comes back is either the error a
	// RunE already described or cobra's own sentence about a flag, and main
	// prints it behind "distributed-node: " — a wrapper here would only add a
	// second prefix to a finished sentence.
	//nolint:wrapcheck // see above
	err := root.ExecuteContext(ctx)
	// Serve may fail after announcing readiness. Once stdout has a result, keep
	// later daemon errors on stderr rather than appending a second JSON document.
	if err != nil && !out.wrote && (out.json || requestedJSON(root, args)) {
		return renderError(stdout, err)
	}

	//nolint:wrapcheck // see above
	return err
}

// nodeStateDir is the directory this daemon keeps its own state in — its
// identity, its service catalog, its grant broker's socket, its sentinels, its
// overlays and its preparations — made if it is not there.
//
// It is made here because on a fresh machine nobody has made it. Enrolling is
// what creates it, and enrolling goes through a daemon that is already running,
// so a sandbox-capable node's very first start bound its broker socket in a
// directory that did not exist and died — five times in six seconds, and then
// systemd gave up on the unit for good.
//
// The same two helpers `enroll` uses, so that a path somebody has replaced is
// refused identically wherever it is met: a symbolic link or a file where the
// directory belongs stops the daemon with the path named, rather than being
// followed or written through. What is deliberately not shared is enrolment's
// Lchown — this daemon creates the directory as itself, and has nobody to hand
// it to.
func nodeStateDir(credentialPath string) (string, error) {
	dir := filepath.Dir(credentialPath)

	there, err := stateDirThere(dir)
	if err != nil {
		return "", fmt.Errorf("node state directory: %w", err)
	}
	if there {
		return dir, nil
	}

	// `enroll` makes this same directory and then restarts the daemon, so the two
	// can be here at once and one of them meets a directory that appeared between
	// the look and the make. Re-asked rather than assumed: what is there now still
	// has to be a plain directory to be accepted.
	switch err := makeStateDir(dir); {
	case errors.Is(err, os.ErrExist):
		there, err := stateDirThere(dir)
		if err != nil {
			return "", fmt.Errorf("node state directory: %w", err)
		}
		if !there {
			return "", fmt.Errorf(
				"node state directory: %s is being created and removed underneath this "+
					"daemon, and it will not race whatever is doing that", dir,
			)
		}
	case err != nil:
		return "", fmt.Errorf("node state directory: %w", err)
	}

	return dir, nil
}

// serve runs the node API until a signal or a fatal server error.
type serveResult struct {
	NodeID      string `json:"nodeId"`
	Endpoint    string `json:"endpoint"`
	Token       string `json:"token"`
	Credentials string `json:"credentials"`
	Hub         string `json:"hub,omitempty"`
	// GuestAPI is the second listener, when this node has one: the address
	// a sandboxed topic's guest reaches the guest routes on.
	GuestAPI string `json:"guestApi,omitempty"`
}

func serve(ctx context.Context, opts options, out *output) error {
	// Before the port, because a configuration this daemon will not run with is
	// worth saying at the moment somebody ran it rather than after it has taken
	// an address and claimed to be up.
	if err := requireProjectDir(opts.projectDir); err != nil {
		return err
	}
	dataRoot, err := setup.ResolveDataRoot(opts.dataDir, home())
	if err != nil {
		return fmt.Errorf("node data directory: %w", err)
	}
	// Taken before the node exists, as its environment is: children see the
	// runtime home only where VMs live in it.
	runtimeHome := ""
	if sandboxCapable() {
		runtimeHome = dataRoot.Runtime()
	}

	// Bind before anything else starts, so a port already in use fails here
	// rather than after processes have been spawned — and so the address that
	// is announced, and handed to agents as DISTRIBUTED_ENDPOINT, is one that
	// actually works.
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", opts.addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", opts.addr, err)
	}
	defer listener.Close() //nolint:errcheck // the server closes it; this is for the early-return paths

	// The guest-facing listener is bound below, once it is known whether
	// sandbox support is on, which is not known until the sandbox manager is
	// built.
	var guestListener net.Listener

	credentialPath := opts.credentials

	// A node that has been claimed already has a name, and it is the hub's. Read
	// it before anything can be spawned, so a restarted node hands agents the id
	// the operator sees rather than a fresh one that stands until the link comes
	// up. Credentials for some other hub belong to some other node.
	claimed, err := hublink.LoadCredentials(credentialPath)
	if err != nil {
		return fmt.Errorf("read node identity: %w", err)
	}

	// The credential remembers which hub issued it, so it is where the hub comes
	// from when nothing else says. That matters because a container has no
	// environment file to say it in: it is configured by `-e`. It already keeps
	// this file, so it remembers its hub across a change of its environment.
	hub := opts.hub
	if hub == "" {
		hub = claimed.Hub
	}

	id := opts.id
	if claimed.Hub == hub && claimed.NodeID != "" {
		id = claimed.NodeID
	}

	// The way back to the hub, held across reconnections: the tunnel is one
	// socket and one socket does not last, so what a reporter holds is this
	// rather than any particular connection.
	uplink := &tunnel.Uplink{}

	var denialReporting func(protocol.TopicDenials)
	var denialReporter *hublink.DenialReporter
	var networkAppliedReporter *hublink.NetworkAppliedReporter
	var lifecycleReporter *hublink.LifecycleReporter
	var lifecycleIdleStopReporter *hublink.LifecycleIdleStopReporter
	var storageReporter *hublink.SandboxStorageReporter
	var cacheReporter *hublink.DockerCacheReporter
	var cacheReporting func(protocol.DockerCacheReport)
	var storageReporting func(protocol.SandboxStorageReport)
	var lifecycleReporting func(protocol.LifecycleProgressReport)
	var lifecycleIdleStopReporting func(protocol.LifecycleIdleStopReport)
	var provenanceReporting func(protocol.TopicProvenance)
	var networkAppliedReporting func(protocol.TopicNetworkApplied)
	var noticeReporter *hublink.NoticeReporter
	var noticeReporting func(protocol.Notice)
	var control *hublink.Control
	// The hub link and its reporters outlive the signal: the node stops its
	// sandbox VMs after it and reports them stopped before the tunnel closes.
	hubCtx, stopHub := context.WithCancel(context.WithoutCancel(ctx))
	defer stopHub()
	if hub != "" {
		control = hublink.NewControl(uplink)
		denialReporter = hublink.NewDenialReporter(ctx, control, uplink, slog.Default())
		denialReporting = denialReporter.Report
		networkAppliedReporter = hublink.NewNetworkAppliedReporter(ctx, control, uplink, slog.Default())
		networkAppliedReporting = networkAppliedReporter.Report
		lifecycleReporter = hublink.NewLifecycleReporter(hubCtx, control, uplink, slog.Default())
		lifecycleReporting = lifecycleReporter.Report
		lifecycleIdleStopReporter = hublink.NewLifecycleIdleStopReporter(hubCtx, control, uplink, slog.Default())
		lifecycleIdleStopReporting = lifecycleIdleStopReporter.Report
		storageReporter = hublink.NewSandboxStorageReporter(ctx, control, uplink, slog.Default())
		storageReporting = storageReporter.Report
		cacheReporter = hublink.NewDockerCacheReporter(ctx, control, uplink, slog.Default())
		cacheReporting = cacheReporter.Report
		noticeReporter = hublink.NewNoticeReporter(ctx, control, uplink, slog.Default())
		noticeReporting = noticeReporter.Report
		provenanceReporting = func(provenance protocol.TopicProvenance) {
			if err := control.ReportProvenance(ctx, provenance); err != nil {
				slog.Warn("the Hub did not acknowledge a provenance report",
					"topic", provenance.TopicID, "error", err)
			}
		}
	}

	cgroupTree := cgroup.Open(slog.Default())
	n, err := node.New(node.Config{
		Cgroup:   cgroupTree,
		ID:       id,
		Endpoint: "http://" + listener.Addr().String(),
		// The whole of this machine's environment, for a terminal's host-side
		// guest wrapper. The one exception is the runtime home, which is this
		// node's to name.
		Env:             nodeEnviron(os.Environ(), runtimeHome),
		Cols:            opts.cols,
		Rows:            opts.rows,
		AnnounceDenials: denialReporting,
		// The built-provenance record travels to the hub because the hub is
		// the durable home: the node persists no topic state by design.
		AnnounceProvenance:     provenanceReporting,
		AnnounceNetworkApplied: networkAppliedReporting,
		AnnounceNotice:         noticeReporting,
	})
	if err != nil {
		// Construction failed before Node could take ownership of the tree.
		if cgroupTree != nil {
			err = errors.Join(err, cgroupTree.Close())
		}
		return fmt.Errorf("open node: %w", err)
	}
	if denialReporter != nil {
		defer denialReporter.Close()
	}
	if noticeReporter != nil {
		defer noticeReporter.Close()
	}
	if networkAppliedReporter != nil {
		defer networkAppliedReporter.Close()
	}
	if lifecycleReporter != nil {
		defer lifecycleReporter.Close()
	}
	if storageReporter != nil {
		defer storageReporter.Close()
	}
	if cacheReporter != nil {
		defer cacheReporter.Close()
	}
	if lifecycleIdleStopReporter != nil {
		defer lifecycleIdleStopReporter.Close()
	}
	var detachSandboxes func(context.Context) error
	var stopSSHWorker context.CancelFunc
	var sshWorkerDone <-chan struct{}
	defer func() {
		// Cancel the operations before joining any worker that can wait on them.
		// Keep VM handles until preparation cleanup and helper teardown have joined.
		n.BeginShutdown()
		if stopSSHWorker != nil {
			stopSSHWorker()
			<-sshWorkerDone
		}
		if err := n.Close(); err != nil { //nolint:contextcheck // Close owns cleanup deadlines; draining must finish after the run context is canceled.
			slog.Warn("node shutdown cleanup failed", "error", err)
		}
		if detachSandboxes != nil {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer stop()
			if err := detachSandboxes(cleanup); err != nil {
				slog.Warn("VM detach failed", "error", err)
			}
		}
	}()

	// Live rather than recorded: whether this machine can clone is a fact about
	// what is installed on it, and the flag only says how it would.
	checkout := &projects.Checkout{Dir: opts.projectDir, Argv: opts.checkout}
	n.UseProjects(checkout)

	// What this node answers when asked whether it could sandbox a topic:
	// build, platform, virtualization, a provisioned runtime and guest image,
	// and that the runtime will actually start — checked fresh on every health
	// poll. Set on every build, because a refusal with its reason is itself the
	// report — "no sandbox support" from the default static node, or the platform
	// where no build for it exists.
	n.UseSandboxCapability(sandboxProbe().Report)

	// Sandbox support, on only where this build carries the SDK and this machine
	// has the fork provisioned. Nil is the default and the exercised path: the
	// node touches no VM, and everything below behaves as it does today.
	sandboxMgr, catalog, err := newSandboxManager(n.ReportDenials, slog.Default(), opts.sandboxMaxVMs, dataRoot, cgroupTree)
	if err != nil {
		return fmt.Errorf("sandbox support: %w", err)
	}
	if sandboxMgr != nil {
		detachSandboxes = sandboxMgr.Detach
	}
	credentialNotices := newCredentialNotices(n.Notify)
	var grantBroker *oauthgrant.Broker
	var grantBrokerDone chan error
	// The directory the node's durable records live in, made before the first
	// thing that needs it rather than assumed. Every node has one: lifecycle
	// command acceptance is recorded here, and the sandbox stores below join
	// it only when this build can sandbox.
	stateDir, err := nodeStateDir(credentialPath)
	if err != nil {
		return err
	}
	if control != nil { // Only an enrolled node has the hub-owned Fleet authority.
		n.UseFleet(control)
		// Terraform rendering is hubd's and needs no sandbox, so a node without
		// sandbox support serves it too.
		n.UseVaultTerraform(control.VaultTerraform)
	}
	// The durable custody of hub-issued lifecycle commands, and the reports
	// bound to the preparation this node runs — persisted before the 202 the
	// hub's delivery gets, so redelivery stays idempotent across a restart.
	n.UseLifecycleCustody(
		&node.AcceptanceStore{Dir: filepath.Join(stateDir, "lifecycle")},
		lifecycleReporting,
	)
	n.UseLifecycleIdleStopReporting(lifecycleIdleStopReporting)
	n.UseSandboxStorageReporting(storageReporting)
	if sandboxMgr != nil {
		catalog, err = sandbox.DefaultCatalog()
		if err != nil {
			return fmt.Errorf("service catalog: %w", err)
		}
		grantStore, err := newOpenCodeGrantStore(ctx, stateDir, home(), catalog, os.Environ(), claudecredentials.Keychain{})
		if err != nil {
			return fmt.Errorf("oauth grant store: %w", err)
		}
		grantStore.Notify = credentialNotices.grant
		sentinels, err := oauthgrant.NewSentinelStore(stateDir)
		if err != nil {
			return fmt.Errorf("oauth sentinel store: %w", err)
		}
		minted, err := oauthgrant.NewMintStore(stateDir)
		if err != nil {
			return fmt.Errorf("oauth minted secret store: %w", err)
		}
		brokerSocket := filepath.Join(stateDir, oauthgrant.SocketName)
		// The broker holds three stores. The grants are the host credential
		// files; the sentinel store reports the pair the guest should be
		// holding on every answer, and mints a fresh one when a commit moves a
		// JWT-shaped grant on; the mint store holds the secrets a guest's own
		// login created, which no sentinel stood for until the response that
		// carried them.
		grantBroker, err = oauthgrant.Listen(ctx, brokerSocket, grantStore, sentinels, minted)
		if err != nil {
			return fmt.Errorf("oauth grant broker: %w", err)
		}
		// A credential the broker cannot read is this machine's problem, not
		// any one topic's: every sandboxed topic on it is refused the
		// provider. Node-level, so it is shown on the node and on every
		// topic here.
		grantBroker.Notify = credentialNotices.grant
		defer grantBroker.Close() //nolint:errcheck // Serve reports lifecycle failures
		grantBrokerDone = make(chan error, 1)
		go func() { grantBrokerDone <- grantBroker.Serve(ctx) }()
		n.UseSandboxOAuth(sentinels, brokerSocket, grantStore, minted)
	}

	// Both guest address families reach this IPv4 loopback listener through
	// the runtime's explicit host-alias port mapping. No IPv6 bind is needed.
	if sandboxMgr != nil || opts.guestListener {
		guestListener, err = vm.ListenHostAlias(ctx)
		if err != nil {
			return fmt.Errorf("guest listener: %w", err)
		}
		defer guestListener.Close() //nolint:errcheck // the server closes it; this covers early returns
	}

	// Where the runtime writes each sandbox's logs, under the data root beside
	// the runtime home, and where the node's instrumentation samples are. Both
	// are reported in inventory, and empty on a node that cannot sandbox or
	// sample.
	sandboxLogs, sandboxDiagnostics := "", ""
	if sandboxMgr != nil {
		sandboxLogs, err = startSandboxLogRetention(ctx, sandboxMgr, dataRoot)
		if err != nil {
			return err
		}
		n.UseSandbox(sandboxMgr, catalog,
			newCloneCredentials(uplink), newRegistryCredentials(uplink))
		n.UseSandboxDiagnostics(newSandboxDiagnostics(uplink))
		if control != nil { // Only an enrolled node has a hub-owned cloud authority.
			if err := n.UseSandboxStoragePersistence(control.ReportSandboxStorage); err != nil {
				return fmt.Errorf("configure managed storage persistence: %w", err)
			}
			n.UseSSH(control)
			n.UseVault(control.VaultProfiles, control.VaultToken, control.SecretToken, control.RegistryToken, control.VaultNetworkApplied)
			n.UseGoldenRegistryToken(control.GoldenRegistryToken)
			n.UseMCP(control.MCP)
			n.UseBrowser(control.BrowserRequest)
		}

		// Project Dockerfiles build through host Docker into the runtime's
		// cache, through one builder per project: a project's layers and its
		// bounded cache are its own, and no build waits on another project's.
		// The builders' own state — their BuildKit configs and buildx
		// registrations — lives beside the node's, never in a checkout. A
		// machine with no docker refuses the first declared Dockerfile in
		// docker's absence's own words; nothing else on the node needs it.
		builders := dockerbuild.Builder{StateDir: filepath.Join(stateDir, "builder")}
		projectImages, err := projectimage.New(builders, dataRoot.ProjectImageStaging())
		if err != nil {
			return fmt.Errorf("initialize project image builder: %w", err)
		}
		n.UseProjectImages(projectImages)

		// Which built digests the runtime's cache holds, and which topics
		// want them — beside that cache's own home, so a runtime home that is
		// taken away takes the record with it rather than leaving the node
		// claiming images that are gone.
		imageIndex := &builtimage.Index{
			Path: filepath.Join(dataRoot.Runtime(), builtimage.FileName),
		}
		n.UseBuiltImages(imageIndex)
		if builder, ok := sandboxMgr.(interface{ UseGoldenImages(*builtimage.Index) }); ok {
			builder.UseGoldenImages(imageIndex)
		}
		// Cache damage must not disable topics or their preserved volume store.
		// One store instance supplies both working-disk seeds and the worker.
		// Recovery starts only after registry authority and image custody are wired.
		goldenStore, cacheErr := golden.Open(dataRoot.Golden())
		if cacheErr != nil {
			slog.Warn("Docker cache is unavailable", "error", cacheErr)
		} else {
			if seeder, ok := sandboxMgr.(interface{ UseGoldenStorage(*golden.Store) }); ok {
				seeder.UseGoldenStorage(goldenStore)
			}
			driver, _ := sandboxMgr.(node.GoldenBuildDriver)
			n.UseDockerCache(goldenStore, driver, cacheReporting) //nolint:contextcheck // cache work belongs to the node's lifecycle context, not startup's request context
		}

		// Instrumentation samples, one directory per sandbox under the data
		// root's instrumentation directory, swept by age whether or not the hub
		// has instrumentation on. A platform without /proc samples nothing and
		// reports no directory.
		sandboxDiagnostics, err = startSandboxInstrumentation(ctx, n, dataRoot)
		if err != nil {
			return err
		}

		// The one shared builder that shipped before per-project builders is
		// removed here, on the first start that finds it: nothing builds
		// through it any more, and it is a container plus up to 10 GiB of
		// BuildKit cache. Bounded, and best effort: a node whose Docker is
		// away — missing, or wedged and not answering — starts and serves as
		// before, and tries again next time.
		legacyCtx, legacyDone := context.WithTimeout(ctx, time.Minute)
		if err := builders.RemoveLegacyBuilders(legacyCtx); err != nil {
			slog.Warn("the superseded shared project builder is still on this machine", "error", err)
		}
		legacyDone()

		// Which topics finished preparation, beside the same state. A topic's
		// VM exists from the first moment of preparation, so this is the only
		// thing that tells a restarted daemon a finished sandbox from one whose
		// clone, setup or harness launch was cut short (SBX-07, SBX-19).
		n.UseSandboxPreparations(&sandbox.PreparedStore{
			Dir: filepath.Join(stateDir, "prepared"),
		})

		// The current operation's diagnostics per topic, beside the same
		// state: the rolling tail the hub streams to a watching operator and
		// never persists (SBX-07). Setup output can carry credentials, which
		// is why it lives here, 0600, and nowhere durable.
		n.UseOperationOutput(&oplog.Store{
			Dir: filepath.Join(stateDir, "output"),
		})

		// Which topics the hub still has on this node — the claim the startup
		// reap below deletes on, and the only statement that authorizes a
		// delete (SBX-19). A node with no hub is wired nothing here and reaps
		// nothing, which is the honest answer for a machine with nobody to ask.
		//
		// It asks about the topics found on the disk rather than asking for
		// this node's list, so the answer does not depend on which node this
		// process turns out to be — see node.ReapUnclaimedSandboxes.
		if hub != "" {
			n.UseSandboxClaims(newSandboxClaims(uplink))
		}

		// The guest reaches the node here — handed to every sandboxed terminal as
		// DISTRIBUTED_ENDPOINT and added to each VM's egress allowlist. The host
		// is the runtime's alias for the host's loopback, never the listener's
		// own address. Set after the bind, because the port was the kernel's to
		// assign.
		if guestListener != nil {
			port := strconv.Itoa(guestListener.Addr().(*net.TCPAddr).Port)
			n.UseGuestEndpoint("http://" + net.JoinHostPort(vm.RuntimeHostAlias, port))
		}

		// Reattach to the VMs that survived a restart. Reconciliation itself
		// deletes nothing — an empty terminal map says nothing about what an
		// operator still wants (node.ReconcileSandboxes). The reap that does
		// delete runs later, once there is a hub to ask. Logged, not fatal:
		// the node serves its topics whether or not the sweep succeeds.
		if err := n.ReconcileSandboxes(ctx); err != nil {
			slog.Warn("reconciling sandbox VMs", "error", err)
		}

		// SBX-17's disk figures: health weighs the runtime's snapshot and
		// volume storage beside the host free space. Only a sandbox-capable
		// node has storage to weigh; every other node's health says so.
		n.UseSandboxDisk(func() protocol.SandboxDisk { return sandboxcap.DiskUsage(dataRoot.Runtime()) })

		// SBX-17's idle stop: a running VM with no live terminals for longer
		// than the threshold is stopped and snapshotted; the next terminal in
		// the topic restores it. Zero disables it, and the flag said so.
		n.StartSandboxIdleStop(ctx, opts.sandboxIdle)
		// SBX-27's minted secrets: an hour-long value behind a placeholder the
		// guest holds, re-minted on the running VM before it expires.
		n.StartSandboxSecretRotation(ctx)
		n.StartSandboxStorageObservations(ctx)

	}

	api := &httpapi.Server{
		Node:                   n,
		Token:                  opts.token,
		Projects:               checkout,
		SandboxLogRoot:         sandboxLogs,
		SandboxDiagnosticsRoot: sandboxDiagnostics,
		StartedAt:              time.Now(),
	}
	server := &http.Server{
		Handler: api.Handler(),
		// Attach streams for as long as a terminal lives, so there is
		// deliberately no write timeout. Reads are bounded by the request
		// headers instead.
		ReadHeaderTimeout: 10 * time.Second,
	}

	// The guest listener is announced as part of the same line rather than after
	// it, so that what an operator reads is the whole shape of what came up in
	// one place — and so that anything reading this output knows a node with no
	// second listener from one whose line has not arrived yet.
	guests := ""
	var guestServer *http.Server
	if guestListener != nil {
		guestServer = &http.Server{
			Handler:           api.GuestHandler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
		guests = fmt.Sprintf("guest API on http://%s\n", guestListener.Addr())
	}

	started := serveResult{
		NodeID:      n.ID(),
		Endpoint:    "http://" + listener.Addr().String(),
		Token:       opts.token,
		Credentials: credentialPath,
		Hub:         hub,
	}
	if guestListener != nil {
		started.GuestAPI = "http://" + guestListener.Addr().String()
	}
	if out.json {
		if err := out.write(started); err != nil {
			return err
		}
	} else {
		if err := announce(out.stdout, "node %s serving on %s\ntoken %s\ncredentials %s\n%s",
			started.NodeID, started.Endpoint, started.Token, started.Credentials, guests); err != nil {
			return err
		}
		if hub != "" {
			if err := announce(out.stdout, "hub %s\n", hub); err != nil {
				return err
			}
		}
	}

	// This late cancellation runs before listeners/brokers are closed; the
	// unified owner cleanup above subsequently joins workers, closes the node,
	// and only then detaches surviving VMs.
	defer n.BeginShutdown()
	errc := make(chan error, 3) // main API, guest API and OAuth broker
	go func() { errc <- server.Serve(listener) }()
	if grantBrokerDone != nil {
		go func() { errc <- <-grantBrokerDone }()
	}

	if guestListener != nil {
		go func() { errc <- guestServer.Serve(guestListener) }()
	}

	// The link is not part of the node's own service: a node whose hub is down,
	// or which has no hub at all, still serves its API to whatever is on this
	// machine. So a link that gives up is reported and left, not fatal.
	//
	// Declared out here so the diagnostic socket below can ask it what it is
	// doing. Nil is a node with no hub named, and the socket reports that as
	// the "never connected" it is rather than inventing a state for it.
	var link *hublink.Link
	if hub != "" {
		sshReady := make(chan struct{}, 1)
		sshWorkerCtx, stopWorker := context.WithCancel(ctx)
		workerDone := make(chan struct{})
		stopSSHWorker, sshWorkerDone = stopWorker, workerDone
		go func() {
			defer close(workerDone)
			for {
				select {
				case <-sshWorkerCtx.Done():
					return
				case <-sshReady:
					n.ReconcileSSH(sshWorkerCtx)
				}
			}
		}()
		link = &hublink.Link{
			Hub:            hub,
			Target:         listener.Addr().String(),
			Token:          opts.enrollToken,
			CredentialPath: credentialPath,
			Describe: protocol.EnrollRequest{
				InstanceID:  n.InstanceID(),
				Name:        opts.name,
				Platform:    runtime.GOOS + "/" + runtime.GOARCH,
				Version:     version,
				ProjectDir:  checkout.Dir,
				Home:        home(),
				CanCheckout: checkout.Possible(),
				Token:       opts.token,
			},
			Enrolled: func(nodeID string) {
				n.Adopt(nodeID)
			},
			Ready: func(connection context.Context) {
				n.ReplayDockerCacheReports()
				credentialNotices.replay(func(active []protocol.Notice) { noticeReporter.Ready(connection, active) })
				select {
				case sshReady <- struct{}{}:
				default:
				}
			},
			Uplink: uplink,
		}

		go func() {
			if err := link.Run(hubCtx); err != nil {
				slog.Error("the hub link stopped", "error", err)
			}
		}()

		// SBX-19's startup reap, which waits for the tunnel rather than
		// running beside reconciliation: what it deletes on is the hub's
		// answer about which of this machine's topics still exist, and before
		// the first connection there is no answer — only silence, which this
		// must never read as "the operator's topics are gone". A node that
		// never reaches its hub therefore never reaps, by construction.
		//
		// Started unconditionally within this block: a node with no sandbox
		// manager reaps nothing and returns, so a check here would only
		// restate the one the reap already makes.
		go reapOnceConnected(ctx, n, uplink)
	}

	// The diagnostic socket, started last because it reports on everything
	// above it.
	//
	// Started for every node, including one with no hub: "this node has never
	// been claimed" is a state somebody diagnoses, and a socket that only
	// existed on a working node would be missing from exactly the machines
	// worth looking at.
	//
	// In the state directory, which this daemon has already made above. Not the
	// home directory: `--credentials` moves this somewhere else entirely, and a
	// socket asked to bind in a directory nobody created would fail, be logged,
	// and leave the doctor reporting a healthy node as not running.
	if path := diag.SocketPath(stateDir); path != "" {
		var claudeObservation diag.ClaudeObservation
		// Resolve from this daemon's environment, never the diagnostic client's.
		claudeProfile, claudeProfileErr := claudeProfile()
		// The sandbox probe bounds its one exec itself, the same way the
		// hub's capability poll above runs it.
		facts := func() diag.Report { //nolint:contextcheck // see above
			report := diag.Report{
				InstanceID: n.InstanceID(),
				Version:    version,
				StartedAt:  api.StartedAt,
				Listener:   listener.Addr().String(),
				Hub:        hub,
				// Probed now, like the rest: the runtime can be removed or
				// the device's permissions changed under a running daemon.
				Sandbox: sandboxProbe().Report(), //nolint:contextcheck // the probe bounds its own native/runtime checks
			}

			// Read now rather than captured at startup: a node enrolled while
			// it runs has a node id from that moment, and a report that said
			// otherwise would be the stale answer this socket exists to avoid.
			if credentials, err := hublink.LoadCredentials(credentialPath); err == nil {
				report.NodeID = credentials.NodeID
			}
			if link != nil {
				report.Connection = link.Connection()
			}
			if runtime.GOOS == "darwin" {
				//nolint:contextcheck // the security tool waits for definitive completion; see claudecredentials.runSecurity
				access := claudeObservation.Observe(ctx, claudeProfile.Service, func() diag.ClaudeAccess {
					if claudeProfileErr != nil {
						return diag.ClaudeAccess{Outcome: claudeFailure(claudeProfileErr)}
					}
					return claudeRead(claudecredentials.Keychain{}, claudeProfile)
				})
				report.ClaudeKeychain = &access
			}

			return report
		}

		// Joined on the way out rather than left running: the socket is a file
		// in the state directory, and Serve removes it only after its own
		// context ends. A `serve` that returned without waiting would leave the
		// daemon's directory holding a socket for an unbounded moment after the
		// process said it had stopped — which the next thing to touch that
		// directory, a doctor reading a dead node as running or a caller
		// removing it, sees as a node still there.
		//
		// Its own context, because this has to end even when `serve` is
		// returning on a listener error rather than on a cancelled ctx.
		diagCtx, stopDiag := context.WithCancel(ctx)
		diagDone := make(chan struct{})
		defer func() {
			stopDiag()
			<-diagDone
		}()

		go func() {
			defer close(diagDone)

			if err := (&diag.Server{Path: path, Facts: facts}).Serve(diagCtx); err != nil {
				slog.Error("the diagnostic socket stopped", "error", err, "path", path)
			}
		}()
	}

	var serveErr error
	select {
	case err := <-errc:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr = fmt.Errorf("serve: %w", err)
		}
	case <-ctx.Done():
	}

	// Every way out stops the VMs: the service manager kills what is left in
	// the unit once the node has exited.
	stopSandboxes(ctx, n, lifecycleIdleStopReporter)
	stopHub()
	if serveErr != nil {
		return serveErr
	}

	// untilAborted, because by this point ctx is usually already cancelled —
	// that is why we are shutting down — and the grace period still needs to
	// run, unless a second signal ends it.
	shutdownCtx, cancel := untilAborted(ctx, shutdownGrace)
	defer cancel()

	// Both are shut down and the two errors joined. Returning on the guest
	// listener's would leave the loopback server — the greater of the two, and
	// the one the hub is on — never asked to drain at all.
	var guestErr error
	if guestServer != nil {
		if err := guestServer.Shutdown(shutdownCtx); err != nil {
			guestErr = fmt.Errorf("shutdown the guest listener: %w", err)
		}
	}

	if err := server.Shutdown(shutdownCtx); err != nil {
		return errors.Join(fmt.Errorf("shutdown: %w", err), guestErr)
	}

	return guestErr
}

// shutdownReportBudget bounds how long an exiting node waits for the hub to
// acknowledge the topics it stopped. A hub that does not answer learns their
// state from the reconnect inventory instead.
const shutdownReportBudget = 5 * time.Second

// stopSandboxes stops every ready sandbox VM before the node exits, bounded by
// node.ShutdownStopBudget, and waits for the hub to take the stopped reports.
// A second signal ends both waits at once (shutdownSignals).
// The service units allow for both bounds before they kill what is left
// (IDL 0112).
func stopSandboxes(ctx context.Context, n *node.Node, reports *hublink.LifecycleIdleStopReporter) {
	stopCtx, stop := untilAborted(ctx, node.ShutdownStopBudget())
	n.StopSandboxes(stopCtx)
	stop()
	if reports == nil {
		return
	}
	drainCtx, drained := untilAborted(ctx, shutdownReportBudget)
	defer drained()
	if err := reports.Drain(drainCtx); err != nil {
		slog.Warn("the hub did not acknowledge every stopped topic before the node exits; it reads their state when the node reconnects",
			"error", err)
	}
}

// reapOnceConnected runs SBX-19's startup reap as soon as this node has
// reached its hub, and once: what it removes are the leftovers of a restart,
// and a machine that keeps producing unclaimed VMs while it runs has a bug a
// repeating sweep would hide rather than fix.
//
// Waiting is the point. The reap deletes only on the hub's positive statement
// that a topic is gone, so running it before the tunnel is up would ask a
// question nothing could answer — and the answer it must give then, "reap
// nothing", is what it would give every time.
//
// Logged, not fatal, exactly like the reconciliation before it: a node whose
// sweep failed still serves every topic on the machine, and what a failure
// owes the operator is the list of what is still there.
//
// One attempt is all there is, including a failed one. A hub that was
// restarting at this exact moment leaves the leftovers where they are until
// the next node restart, which is the cost of not having a repeating sweep —
// paid deliberately, because the resources this removes are a restart's
// leftovers and nothing else produces them while the node runs.
func reapOnceConnected(ctx context.Context, n *node.Node, up *tunnel.Uplink) {
	if err := up.WaitConnected(ctx); err != nil {
		return
	}

	// The reap says why it kept everything on every path that could not tell,
	// so a failure is reported here once and with the error, rather than
	// restated from the answer it already carries.
	reap, err := n.ReapUnclaimedSandboxes(ctx)
	if err != nil {
		slog.Warn("reaping unclaimed sandbox resources", "error", err)

		return
	}
	if len(reap.Reaped) > 0 {
		slog.Info("removed sandbox resources not owned by any topic",
			"topics", reap.Reaped, "kept", len(reap.Kept))
	}
}

// newSandboxClaims builds the hub call that says which of the topics on this
// machine still exist — the claim SBX-19's startup reap deletes on.
//
// It rides the same tunnel the credential fetchers do, and answers the same
// way: a stream on this node's uplink reaches the hub that owns it and nowhere
// else, so nothing authenticates and the address is ignored.
//
// It asks about the ids the reap found rather than asking the hub to list this
// node's topics, and that is the whole safety property: a node that
// re-enrolled is a new node id with no topics, and a per-node listing would
// tell it every VM on its disk was abandoned. See node.ReapUnclaimedSandboxes.
//
// Every failure is an error and never an empty answer. The caller deletes
// resources for topics missing from the answer, so "the hub said none survive"
// and "the hub did not say" must not arrive as the same value — that confusion
// is the one that wipes a machine. Which is why the field is a pointer: a 200
// whose body is `{}`, or which names `null`, decodes without error into
// exactly the empty answer that would be read as a verdict, and there is no
// such body this hub sends.
func newSandboxClaims(up *tunnel.Uplink) node.SandboxClaims {
	return func(ctx context.Context, topics []string) ([]string, error) {
		ctx, cancel := context.WithTimeout(ctx, reportTimeout)
		defer cancel()

		client := &http.Client{
			Transport: &http.Transport{DialContext: up.DialContext},
			Timeout:   reportTimeout,
		}
		defer client.CloseIdleConnections()

		asked, err := json.Marshal(struct {
			Topics []string `json:"topics"`
		}{Topics: topics})
		if err != nil {
			return nil, fmt.Errorf("asking the hub which of this machine's topics still exist: %w", err)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			"http://hub/surviving-topics", bytes.NewReader(asked))
		if err != nil {
			return nil, fmt.Errorf("asking the hub which of this machine's topics still exist: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")

		answer, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("asking the hub which of this machine's topics still exist: %w", err)
		}
		defer func() { _ = answer.Body.Close() }()

		return readSurviving(answer)
	}
}

// readSurviving turns the hub's reply into the claim, and is the half of this
// call where a mistake deletes an operator's machine.
//
// Only a 200 carrying an explicit list is an answer. Everything else is an
// error, and the pointer is what makes that possible: a body of `{}`, or one
// naming `null`, decodes without complaint into an empty slice — which the
// caller would read as "none of these topics survive" and act on by deleting
// every resource it found. There is no such body this hub sends, so the ones
// that could arrive are a bug, a proxy, or a hub that no longer has the route,
// and none of those is a verdict.
func readSurviving(answer *http.Response) ([]string, error) {
	if answer.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the hub answered status %d for this machine's topics", answer.StatusCode)
	}

	var out struct {
		Surviving *[]string `json:"surviving"`
	}
	if err := json.NewDecoder(answer.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("reading which of this machine's topics still exist: %w", err)
	}
	if out.Surviving == nil {
		return nil, errors.New("the hub answered this machine's topics without a list")
	}

	return *out.Surviving, nil
}

// newCloneCredentials builds the node's clone-credential fetcher: the synchronous
// hub call that hands a sandboxed topic its repo's PAT at preparation time.
//
// It rides the same tunnel the reporter does — a stream on this node's uplink
// goes to the hub that owns it and nowhere else, which is why nothing
// authenticates and the address is ignored. Unlike the reporter this is a
// request the caller waits on: a topic cannot be prepared until the hub answers.
//
// The token is never logged here. An error names the topic and, where the hub
// gave one, the status — never the value.
func newCloneCredentials(up *tunnel.Uplink) node.CloneCredentials {
	return func(ctx context.Context, topicID string) (node.CloneCredential, error) {
		ctx, cancel := context.WithTimeout(ctx, reportTimeout)
		defer cancel()

		client := &http.Client{
			Transport: &http.Transport{DialContext: up.DialContext},
			Timeout:   reportTimeout,
		}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(
			ctx, http.MethodGet,
			"http://hub/clone-credential?topic="+url.QueryEscape(topicID), nil,
		)
		if err != nil {
			return node.CloneCredential{}, fmt.Errorf("clone credential for %s: %w", topicID, err)
		}

		answer, err := client.Do(req)
		if err != nil {
			return node.CloneCredential{}, fmt.Errorf("asking the hub for %s's clone credential: %w", topicID, err)
		}
		defer func() { _ = answer.Body.Close() }()

		if answer.StatusCode != http.StatusOK {
			return node.CloneCredential{}, fmt.Errorf(
				"the hub refused %s's clone credential with status %d", topicID, answer.StatusCode,
			)
		}

		var out struct {
			Project protocol.ProjectDescriptor `json:"project"`
			Source  *protocol.RepositorySource `json:"source"`
			Repo    string                     `json:"repo"`
			Token   string                     `json:"token"`
		}
		if err := json.NewDecoder(answer.Body).Decode(&out); err != nil {
			return node.CloneCredential{}, fmt.Errorf("reading %s's clone credential: %w", topicID, err)
		}

		// An empty token is the hub saying there is no valid credential: the node
		// fails preparation and names the repo, rather than cloning anonymously.
		return node.CloneCredential{
			Project: out.Project,
			Source:  out.Source,
			Repo:    out.Repo,
			Token:   out.Token,
			Present: out.Token != "",
		}, nil
	}
}

// newRegistryCredentials builds the node's registry-credential fetcher: the hub
// call that hands a sandboxed topic its image/build registry credential. A
// configured cloud mapping requires an approved vault grant, never static auth.
//
// It rides the same tunnel the clone credential does and answers the same way: a
// stream on this node's uplink reaches the hub that owns it and nowhere else, so
// nothing authenticates and the address is ignored. The pair is never logged
// here — an error names the topic and, where the hub gave one, the status.
func newRegistryCredentials(up *tunnel.Uplink) node.RegistryCredentials {
	return func(ctx context.Context, topicID, operationID, host string, requireVault bool) (node.RegistryCredential, error) {
		ctx, cancel := context.WithTimeout(ctx, reportTimeout)
		defer cancel()

		client := &http.Client{
			Transport: &http.Transport{DialContext: up.DialContext},
			Timeout:   reportTimeout,
		}
		defer client.CloseIdleConnections()

		query := url.Values{"topic": {topicID}, "host": {host}}
		if operationID != "" {
			query.Set("operationId", operationID)
		}
		if requireVault {
			query.Set("requireVault", "true")
		}
		req, err := http.NewRequestWithContext(
			ctx, http.MethodGet,
			"http://hub/registry-credential?"+query.Encode(), nil,
		)
		if err != nil {
			return node.RegistryCredential{}, fmt.Errorf("registry credential for %s: %w", topicID, err)
		}

		answer, err := client.Do(req)
		if err != nil {
			return node.RegistryCredential{}, fmt.Errorf("asking the hub for %s's registry credential: %w", topicID, err)
		}
		defer func() { _ = answer.Body.Close() }()

		if answer.StatusCode != http.StatusOK {
			return node.RegistryCredential{}, fmt.Errorf(
				"the hub refused %s's registry credential with status %d", topicID, answer.StatusCode,
			)
		}

		var out struct {
			Username  string    `json:"username"`
			Token     string    `json:"token"`
			ExpiresAt time.Time `json:"expiresAt"`
		}
		if err := json.NewDecoder(answer.Body).Decode(&out); err != nil {
			return node.RegistryCredential{}, fmt.Errorf("reading %s's registry credential: %w", topicID, err)
		}

		// An empty token is the hub saying there is no stored credential: the node
		// fails preparation and names the missing Hub Settings entry, rather than
		// pulling unauthenticated.
		return node.RegistryCredential{
			Username:  out.Username,
			Token:     out.Token,
			Present:   out.Token != "",
			ExpiresAt: out.ExpiresAt,
		}, nil
	}
}

// startSandboxInstrumentation wires the sandbox sampler into n and starts it and
// its retention sweeper, returning the directory it writes under. On a
// platform the sampler does not support it returns "" and starts nothing.
func startSandboxInstrumentation(ctx context.Context, n *node.Node, root setup.DataRoot) (string, error) {
	recorder, sweeper, err := sandboxInstrumentation(root)
	if errors.Is(err, instrument.ErrUnsupported) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("start %w", err)
	}
	n.UseSandboxInstrumentation(recorder)
	go recorder.Run(ctx)
	go sweeper.Run(ctx, retention.Every, slog.Default())
	return recorder.Root(), nil
}

// startSandboxLogRetention creates the data root's log directory, where the
// sandbox manager has the runtime write each sandbox's logs, and starts the
// sweeper that deletes them by age. It returns the directory.
func startSandboxLogRetention(ctx context.Context, mgr node.SandboxManager, root setup.DataRoot) (string, error) {
	if err := os.MkdirAll(root.Logs(), 0o700); err != nil {
		return "", fmt.Errorf("create the sandbox log directory %s: %w", root.Logs(), err)
	}
	go sandboxLogSweeper(mgr.Inventory, root).Run(ctx, retention.Every, slog.Default())
	return root.Logs(), nil
}

// sandboxLogSweeper deletes sandbox logs under the data root's log directory,
// never the runtime home's. A sandbox the runtime still holds, as inventory
// lists it, running or stopped, keeps its live logs, which a later start of it
// appends to; its archives, and every file of a sandbox the runtime no longer
// holds, go once their last write is older than the retention period.
func sandboxLogSweeper(inventory func(context.Context) ([]vm.TopicResources, error), root setup.DataRoot) retention.Sweeper {
	return retention.Sweeper{
		Root: root.Logs(), MaxAge: retention.MaxAge,
		Active: func(ctx context.Context) (map[string]bool, error) {
			owned, err := inventory(ctx)
			if err != nil {
				return nil, err
			}
			held := make(map[string]bool, len(owned))
			for _, topic := range owned {
				if topic.Sandbox != "" {
					held[topic.Sandbox] = true
				}
			}
			return held, nil
		},
		Current: vm.IsLiveLog,
	}
}

// sandboxInstrumentation is the sampler and its sweeper for a data root: both
// over the root's instrumentation directory, never the runtime home, whose
// disk the samples record.
func sandboxInstrumentation(root setup.DataRoot) (*instrument.Recorder, retention.Sweeper, error) {
	recorder, err := instrument.New(root.Instrumentation(), root.Runtime(), slog.Default())
	if err != nil {
		return nil, retention.Sweeper{}, fmt.Errorf("sandbox instrumentation under %s: %w", root.Instrumentation(), err)
	}
	sweeper := retention.Sweeper{
		Root: recorder.Root(), MaxAge: retention.MaxAge,
		Active:  func(context.Context) (map[string]bool, error) { return recorder.Active(), nil },
		Current: instrument.IsCurrent,
	}
	return recorder, sweeper, nil
}

func newSandboxDiagnostics(up *tunnel.Uplink) node.SandboxDiagnostics {
	return func(ctx context.Context) (protocol.SandboxDiagnostics, error) {
		ctx, cancel := context.WithTimeout(ctx, reportTimeout)
		defer cancel()

		client := &http.Client{
			Transport: &http.Transport{DialContext: up.DialContext},
			Timeout:   reportTimeout,
		}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://hub/sandbox-diagnostics", nil)
		if err != nil {
			return protocol.SandboxDiagnostics{}, fmt.Errorf("sandbox diagnostics: %w", err)
		}
		answer, err := client.Do(req)
		if err != nil {
			return protocol.SandboxDiagnostics{}, fmt.Errorf("asking the hub for the sandbox diagnostics settings: %w", err)
		}
		defer func() { _ = answer.Body.Close() }()
		if answer.StatusCode != http.StatusOK {
			return protocol.SandboxDiagnostics{}, fmt.Errorf("the hub refused the sandbox diagnostics settings with status %d", answer.StatusCode)
		}
		var out protocol.SandboxDiagnostics
		if err := json.NewDecoder(answer.Body).Decode(&out); err != nil {
			return protocol.SandboxDiagnostics{}, fmt.Errorf("reading the sandbox diagnostics settings: %w", err)
		}
		if !out.LogLevel.Valid() {
			return protocol.SandboxDiagnostics{}, fmt.Errorf("the hub answered with unknown sandbox log level %q", out.LogLevel)
		}
		return out, nil
	}
}

// defaultCheckout is the command that fetches a repository when nothing says
// otherwise: what a machine with the GitHub CLI logged in already has. Named
// because `enroll` has to describe this machine the way the daemon would, and
// that includes whether it could check anything out.
const defaultCheckout = "gh repo clone"

// requireProjectDir is the one sentence a node is refused with for the one
// setting it will not run without.
//
// The hub has never seen this machine's filesystem — it is told where checkouts
// go at enrollment and records what it is told — so the machine is the only
// place the question can be answered, and nothing here guesses: a daemon that
// picked somewhere plausible would be writing repositories into a directory
// nobody chose, on a machine the operator is not looking at.
//
// The setting is named rather than the file it usually lives in, because one of
// the shapes a node ships in has no such file: a container is configured by its
// environment.
func requireProjectDir(dir string) error {
	if strings.TrimSpace(dir) != "" {
		return nil
	}

	return errors.New("no project directory: set DISTRIBUTED_PROJECT_DIR or pass " +
		"--project-dir, where this machine keeps its checkouts")
}

// defaultCredentialsPath is where a node keeps the identity issued by its Hub.
func defaultCredentialsPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "credentials.json"
	}
	return filepath.Join(home, ".distributed", "credentials.json")
}

// home is where a topic about no project starts on this machine, which the hub
// is told at enrollment because it has no way to work it out.
//
// Empty rather than a guess when there is no home directory to name. The hub
// leaves the field blank in that case and the operator types a path, which is
// better than offering one that does not exist.
func home() string {
	dir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	return dir
}

// env is a flag's default, taken from the environment when it is set there.
func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}

	return fallback
}

// hostname is what a node calls itself when nobody said otherwise.
func hostname() string {
	name, err := os.Hostname()
	if err != nil || name == "" {
		return "unnamed node"
	}
	return name
}

// orRandom returns value, or a fresh random identifier when it is empty.
//
// Generating the credential rather than defaulting it means a node started with
// no arguments is still not one anybody on the machine can drive.
func orRandom(value, prefix string) string {
	if value != "" {
		return value
	}

	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("no randomness available: " + err.Error())
	}

	return prefix + "_" + hex.EncodeToString(b[:])
}

// reset discards this machine's durable Hub identity and reaps the sandbox
// resources this node left on it. The next daemon starts unclaimed because the
// same file also names the Hub that issued it, and it starts with no VM to
// reattach to, because a reset node's topics belong to a hub it no longer has.
//
// This is the authoritative reap (SBX-19). Startup reaps too, but only what
// the hub says is gone (node.ReapUnclaimedSandboxes) — a machine whose hub is
// unreachable, or whose topics all still exist, keeps everything. This is the
// one that clears a machine outright, and it needs no hub to do it.
//
// The credential goes first, and the reap's failure is reported after it: an
// operator whose runtime is broken must still be able to take this node's
// identity away, and what a failed reap owes them is the list of what is still
// on the machine, not a refusal to do the half that worked.
//
// That ordering is why the reaper arrives here as a constructor rather than as
// a reaper. Building one reaches for this machine's runtime and can fail — a
// runtime that is not on the machine, or one built from a commit this binary's
// FFI does not match — and a caller that built it before calling this would
// turn a broken runtime into a node that cannot be de-enrolled at all.
//
// A reset that gets that far and then fails still has something to say, and
// under --json it has to say it in JSON: the identity is gone and the machine
// is not clean, which is a different situation from either a clean sweep or a
// command that did nothing. So resetResult carries what happened as well as the
// refusal that ended it, and reset returns a filled one beside its error.
//
// The zero value is the opposite, and the line it draws is the credential step
// rather than "was a file removed": a reset that found no credential to delete
// still went on to sweep this machine, so it owes the caller a result too, with
// Deleted false. Only a reset that never got past the credential — none named,
// or one that would not go — is zero, and that is what tells the caller to
// print the ordinary error document instead.
type resetResult struct {
	Credentials string `json:"credentials"`
	Deleted     bool   `json:"deleted"`
	// Reaped is whether this machine's sandboxes were swept. False with
	// Deleted true is the case worth naming: an identity that is gone and
	// resources that are still here.
	Reaped bool `json:"reaped"`
	// Error is the sentence that ended the reset, empty when it finished. Named
	// the way protocol.ErrorResponse names it, so a caller that only knows how
	// to read the sentence still reads it.
	Error string `json:"error,omitempty"`
}

// resetTarget is what a reset deletes and sweeps: the credential and the data
// root of the daemon in the chosen scope, resolved the way enroll resolves
// them, and the account that daemon runs as when it is not the caller.
type resetTarget struct {
	credentials string
	root        setup.DataRoot
	// owner is the account that owns the daemon's home when the caller is root
	// and the daemon is another account's, and nil otherwise.
	owner *hublink.Ownership
}

// resetTargetFor resolves the target. The credential is the flag's value when
// credentialsGiven, else what enroll would have written for the scope. The data
// root is, in order: --data-dir, then this shell's DISTRIBUTED_DATA_DIR where
// the daemon is the person running this (as enroll reads it), then the scope's
// node.env, then the default under that daemon user's home.
//
// Caller validation: --data-dir names the data root outright, so a reset given
// it consults no daemon's configuration, needs no resolvable service and names
// no owner unless --service asks for that daemon's credential. Its credential
// is --credentials, else this shell's DISTRIBUTED_CREDENTIALS, else the
// invoking user's ~/.distributed/credentials.json.
func resetTargetFor(
	ctx context.Context, host setup.Host, service setup.Scope, flagged, credentials string, credentialsGiven bool,
) (resetTarget, error) {
	if flagged != "" && (credentialsGiven || service == "") {
		root, err := setup.ResolveDataRoot(flagged, "")
		if err != nil {
			return resetTarget{}, fmt.Errorf("node data directory: %w", err)
		}
		if !credentialsGiven {
			credentials = env("DISTRIBUTED_CREDENTIALS", defaultCredentialsPath())
		}
		return resetTarget{credentials: credentials, root: root}, nil
	}
	chosen, err := host.Choose(ctx, setup.Node, service)
	if err != nil {
		return resetTarget{}, fmt.Errorf("decide which daemon's sandboxes to reap: %w", err)
	}
	configured, err := configuredSettings(host, chosen.Scope)
	if err != nil {
		return resetTarget{}, err
	}
	home, err := daemonHome(host, chosen.Scope)
	if err != nil {
		return resetTarget{}, err
	}
	if !credentialsGiven {
		credentials, err = credentialsFor("", configured, host, chosen.Scope)
		if err != nil {
			return resetTarget{}, err
		}
	}
	root, err := setup.ResolveDataRoot(
		firstOf(flagged, ambient(setup.DataDirEnv, chosen.Scope), configured[setup.DataDirEnv]), home,
	)
	if err != nil {
		return resetTarget{}, fmt.Errorf("node data directory: %w", err)
	}
	target := resetTarget{credentials: credentials, root: root}
	if chosen.Scope == setup.System {
		target.owner, err = ownerOf(home, host.Uid())
		if err != nil {
			return resetTarget{}, err
		}
	}

	return target, nil
}

// becomeOwner drops root's privileges for the account that owns the system
// daemon's home. The sandbox runtime refuses a storage root whose ancestors are
// owned by another account, because that account could swap a directory for a
// link while root works inside it; reset therefore runs as the owner, as the
// daemon does, and deletes the credential as that account too. The group list
// is cut to the owner's group first, since it cannot be changed after the uid.
func becomeOwner(owner *hublink.Ownership) error {
	if err := syscall.Setgroups([]int{owner.GID}); err != nil {
		return fmt.Errorf("drop root's groups: %w", err)
	}
	if err := syscall.Setgid(owner.GID); err != nil {
		return fmt.Errorf("switch to group %d: %w", owner.GID, err)
	}
	if err := syscall.Setuid(owner.UID); err != nil {
		return fmt.Errorf("switch to user %d: %w", owner.UID, err)
	}

	return nil
}

// reaperFor builds this machine's reaper over the runtime home under the data
// root, or says why it cannot. It is newSandboxReaper in production, and a
// stand-in in the tests that are about the sweep rather than about reaching
// the runtime.
type reaperFor func(context.Context, setup.DataRoot) (sandboxReaper, error)

func reset(ctx context.Context, credentials string, root setup.DataRoot, newReaper reaperFor, stdout io.Writer) (resetResult, error) {
	if credentials == "" {
		return resetResult{}, errors.New("no credential file to delete: name one with --credentials")
	}

	// done is filled as the work happens, and every failure past the credential
	// step returns it: from there this command has an answer about the machine,
	// and a zero result would say it had none. Both arms below fill it — the one
	// that removed a credential and the one that found none to remove, because
	// both go on to sweep. Only the refusal underneath them leaves it zero, and
	// that is what the verb reads to decide whether it owes the caller a result
	// at all.
	var done resetResult

	switch err := os.Remove(credentials); {
	case err == nil:
		done = resetResult{Credentials: credentials, Deleted: true}
		if err := announce(stdout, "deleted %s\n", credentials); err != nil {
			done.Error = err.Error()
			return done, err
		}
	case errors.Is(err, iofs.ErrNotExist):
		done = resetResult{Credentials: credentials}
		if err := announce(stdout, "nothing at %s\n", credentials); err != nil {
			done.Error = err.Error()
			return done, err
		}
	default:
		return resetResult{}, fmt.Errorf("delete %s: %w", credentials, err)
	}

	reaper, err := newReaper(ctx, root)
	if err != nil {
		done.Error = err.Error()
		return done, err
	}
	if err := reapSandboxes(ctx, reaper, stdout); err != nil {
		done.Error = err.Error()
		return done, err
	}
	done.Reaped = true

	// Not "it will enrol as a new one when it next starts", which is what this
	// used to say and stopped being true the moment the credential became the
	// place a node remembers its hub: with credentials.json gone there is no hub
	// to dial and no token to present, so a reset node comes up unclaimed and
	// silent unless somebody tells it where to go.
	if err := announce(stdout,
		"this node has no identity and no hub now. "+
			"Enrol it again with `distributed-node enroll`\n"); err != nil {
		done.Error = err.Error()
		return done, err
	}

	return done, nil
}

// sandboxReaper is the half of this machine's sandbox manager a reset needs:
// what is here, and take it away. An interface so `reset` is one function
// whatever the build — a node compiled without the sandbox SDK has no manager
// to hand over and is the only thing that ever hands over nil.
type sandboxReaper interface {
	// Inventory is every topic this node owns resources for on this machine.
	Inventory(ctx context.Context) ([]vm.TopicResources, error)
	// Delete removes one exact generation's sandbox, snapshots and volumes.
	Delete(ctx context.Context, topic string, generation uint64) error
}

// absentRuntimeHome is the reaper for a runtime home that does not exist: it
// owns nothing, and reset creates nothing to look inside it.
type absentRuntimeHome struct{ home string }

// Inventory is unreachable: reapSandboxes recognizes the type and returns
// before listing. It holds nothing.
func (absentRuntimeHome) Inventory(context.Context) ([]vm.TopicResources, error) { return nil, nil }

// Delete is unreachable for the same reason; it refuses rather than claims.
func (a absentRuntimeHome) Delete(_ context.Context, topic string, generation uint64) error {
	return fmt.Errorf("no sandbox runtime home at %s holds topic %s generation %d", a.home, topic, generation)
}

// reapSandboxes removes every sandbox and snapshot this node owns on the
// machine, naming each one it took away. A topic's volumes go with its
// sandbox — the runtime keeps a sandbox's disk under it — so removing the
// sandbox is what removes them, and there is no third namespace to sweep.
//
// A topic that will not go does not stop the others: the sweep finishes and
// the failure names every identity still on the machine, which is what an
// operator needs to finish the job by hand.
func reapSandboxes(ctx context.Context, reaper sandboxReaper, stdout io.Writer) error {
	// The guard defends the operator against a reset that reports an empty
	// machine it never looked at. Only the untagged build reaches here with
	// nil (sandbox_off.go): a binary with no sandbox SDK could not have made a
	// sandbox, so "nothing to reap" is the truth about the *build* and is said
	// as one. Every build that could have made one either hands over a reaper
	// or fails saying why it cannot look — see newSandboxReaper in
	// sandbox_on.go, which is what turns a missing runtime into a refusal
	// rather than into this sentence.
	if reaper == nil {
		return announce(stdout, "%s, so it never created one: nothing to reap\n",
			sandboxcap.UnsupportedBuildReason)
	}
	if absent, ok := reaper.(absentRuntimeHome); ok {
		// Said about the runtime home looked at, not about the machine.
		return announce(stdout, "no sandbox runtime home at %s: nothing to reap\n", absent.home)
	}

	owned, err := reaper.Inventory(ctx)
	if err != nil {
		return fmt.Errorf("listing this machine's sandbox resources: %w", err)
	}
	if len(owned) == 0 {
		return announce(stdout, "no sandbox resources on this machine\n")
	}

	var stranded []error
	for _, topic := range owned {
		names := strings.Join(topic.Identities(), ", ")
		if err := reaper.Delete(ctx, topic.Topic, topic.Generation); err != nil {
			stranded = append(stranded, fmt.Errorf("%s: %w", names, err))
			continue
		}
		if err := announce(stdout, "reaped %s\n", names); err != nil {
			return err
		}
	}
	if len(stranded) > 0 {
		return fmt.Errorf("these sandbox resources are still on this machine: %w",
			errors.Join(stranded...))
	}

	return nil
}
