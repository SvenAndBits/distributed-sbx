// Package node is the daemon's model of what this machine is running: its
// topics' sandboxes and the operator terminals inside them.
//
// Everything above it (httpapi) deals in protocol types; everything below it
// (sandbox and pty) deals in machines, processes and bytes.
package node

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/cgroup"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

const (
	// terminalType is what a terminal is told it is drawing on: the terminal
	// this daemon's emulator implements, and the one the browser renders with.
	terminalType = "xterm-256color"
	// terminalColorType advertises the true-colour sequences both emulators support.
	terminalColorType       = "truecolor"
	helperRetirementTimeout = 10 * time.Second
)

// ErrNotFound reports a topic or terminal id that this node has no record of.
var ErrNotFound = errors.New("not found")

// ErrInvalid reports a request this node will not act on. It maps to 400,
// whereas anything else that goes wrong maps to 500.
var ErrInvalid = errors.New("invalid request")

// ErrSandboxNotReady reports a sandboxed topic this node holds no running VM
// for — reaped, never restored, or stopped while somebody was watching it. It
// answers 409: a state that starting the topic changes.
var ErrSandboxNotReady = errors.New("the sandbox for this topic is not ready")

// Config is everything a node needs that it cannot work out for itself.
type Config struct {
	// Cgroup optionally isolates terminal PTYs and sandbox VMs. Node owns its Close.
	Cgroup *cgroup.Tree
	// ID identifies this node until a hub says otherwise. Adopt replaces it
	// with the identity the hub issues at enrollment.
	ID string

	// Endpoint is where this node's own API answers. A terminal's guest
	// wrapper is handed it as DISTRIBUTED_ENDPOINT.
	Endpoint string

	// Env is the base environment of a terminal's host-side guest wrapper,
	// normally os.Environ().
	Env []string

	// Cols and Rows are the terminal size a terminal starts at, before the
	// first client attaches and proposes its own.
	Cols uint16
	Rows uint16
	// AnnounceDenials, when set, is handed a sandboxed topic's aggregated
	// network denials for the hub's dedicated control route. Its own hook
	// because a denial is about a topic.
	AnnounceDenials func(protocol.TopicDenials)

	// AnnounceProvenance, when set, is handed the config provenance a
	// successful sandbox build read its config under, for the hub's dedicated
	// control route. Its own hook for the denials' reason: provenance is about
	// a topic. The hub is the durable home — the node
	// deliberately persists no topic state — and what it stores here is what
	// the `config changed` badge compares the checkout's current state to.
	AnnounceProvenance func(protocol.TopicProvenance)

	// AnnounceNetworkApplied is handed the hub's allow generation and entries
	// applied by a successful Sandbox build.
	AnnounceNetworkApplied func(protocol.TopicNetworkApplied)

	// AnnounceNotice, when set, is handed a notice: a condition that failed no
	// operation of its own and would otherwise be a line in this daemon's
	// log — an SSH agent that is unavailable, a login the
	// broker cannot serve — for the hub's dedicated control route, and the
	// word that it cleared. The hub keeps them and shows them where the
	// operator looks; this node remembers none of it.
	AnnounceNotice func(protocol.Notice)

	Logger *slog.Logger
}

// Node holds this machine's topics and their terminals.
type Node struct {
	checkoutMu    sync.Mutex
	checkoutLocks map[string]*sync.RWMutex
	checkoutReads map[string]*checkoutRead
	dockerCache   *dockerCacheWorker
	// forgetting fences terminal publication while a topic's captured work
	// ends. Guarded by mu; failed cleanup releases the fence but retains custody.
	forgetting map[string]bool
	cfg        Config
	cgroup     *cgroup.Tree

	// watchers tracks the goroutine reaping each terminal. Close waits on it
	// so that when Close returns, every shell has been reaped.
	watchers sync.WaitGroup

	// preps tracks running sandbox preparations. Their own group rather than
	// watchers lets Close cancel and drain lifecycle work independently from
	// live terminal processes.
	preps sync.WaitGroup
	// lifecycleCtx owns command work that must outlive the delivery request but
	// stop with this daemon. Sandbox preparations retain their narrower per-topic
	// contexts; host checkout preparation has no other cancellation owner.
	lifecycleCtx    context.Context
	cancelLifecycle context.CancelFunc

	mu sync.Mutex
	// topicOps serializes lifecycle execution and cleanup for one topic. It is
	// separate from mu because both operations need to wait for processes and
	// manager calls that report back through mu.
	topicOpsMu sync.Mutex
	topicOps   map[string]*contextMutex
	cleanupEnd func(*pty.Process) error
	// id is this node's identity, which the hub may replace at enrollment. It
	// lives behind the mutex because enrollment can replace it while a
	// request reads it.
	id string
	// instanceID identifies this daemon process across tunnel reconnects. It is
	// intentionally not persisted: a new process has no command reservations.
	instanceID string
	// terminals holds the operator's login shells, by terminal id.
	//
	// A terminal is its process and nothing else, so there is no description to
	// keep once the process is gone.
	terminals map[string]*terminal
	// guestSSHDStreams counts the open guest sshd streams per topic, which
	// count as activity for idle stop as terminals do.
	guestSSHDStreams map[string]int

	vaultProfiles       VaultProfilesSource
	vaultToken          VaultTokenSource
	vaultSecret         SecretTokenSource
	vaultRegistry       RegistryTokenSource
	vaultGoldenRegistry GoldenRegistryTokenSource
	vaultTerraform      VaultTerraformSource
	// goldenVaultBearers is guarded by prepMu and exists only during builds.
	goldenVaultBearers map[string]int64
	vaultNetwork       VaultNetworkReporter
	// vaultStopped is guarded by prepMu, like the ephemeral preparation bindings.
	vaultStopped bool
	// stoppingSandboxes is set by StopSandboxes, under prepMu: the node is
	// exiting and accepts no lifecycle command that could boot a VM.
	stoppingSandboxes bool
	// lifecycleInFlight counts, per topic and under prepMu, the lifecycle
	// commands taken past the stoppingSandboxes check whose work has not
	// ended. StopSandboxes stops these topics too, once their work ends.
	lifecycleInFlight map[string]*lifecycleCommands
	// beforeLifecycleOperationLock and awaitingLifecycleCommands are test
	// seams, nil outside tests: the first runs in a lifecycle command's
	// goroutine before it takes the topic's operation lock, the second when
	// a shutdown stop starts waiting for a topic's lifecycle commands.
	beforeLifecycleOperationLock func(topic string)
	awaitingLifecycleCommands    func(topic string)
	mcpForward                   MCPForwarder
	// browserReport hands guest browser requests to hubd. Set by UseBrowser.
	browserReport BrowserReporter

	// sandbox, when set, runs each topic's work in a microVM of its own. Nil is
	// a node without sandbox support, which refuses every topic. It is set
	// once, before serving starts, by UseSandbox.
	sandbox SandboxManager
	// sandboxCapability computes this node's sandbox capability report, set
	// once by UseSandboxCapability before serving starts. Nil — a node a unit
	// test built without the cmd wiring — answers as an untagged build does.
	sandboxCapability func() protocol.SandboxCapability

	// sandboxDisk weighs the sandbox runtime's storage for health — SBX-17's
	// disk figures. Set once by UseSandboxDisk on a sandbox-capable node; nil
	// reports the zero value, whose Known false means nothing to weigh.
	sandboxDisk       func() protocol.SandboxDisk
	oauthSentinels    *oauthgrant.SentinelStore
	oauthBrokerSocket string
	// oauthGrants reads the host credential files the catalog's OAuth sources
	// name. The node asks it one thing — a grant's expiry — so the seeds it
	// writes into a guest carry a date the harness can refresh on. No token
	// ever crosses this seam.
	oauthGrants *oauthgrant.Store
	// oauthMinted holds the secrets a guest's OAuth login created — an API
	// key a provider invented after login, which no sentinel stood for before
	// the response that carried it. They belong to the topic, so the node
	// deletes them with the topic's sentinels and nothing else touches them.
	oauthMinted *oauthgrant.MintStore

	// guestEndpoint is the address a sandboxed topic's guest reaches this node
	// on — the runtime's host alias and the port of the guest-facing listener,
	// which answers on this machine's loopback. Empty without sandbox support. Set by
	// UseGuestEndpoint once the guest listener is bound, and handed to every
	// sandboxed terminal as DISTRIBUTED_ENDPOINT.
	guestEndpoint string

	// catalog resolves the well-known services a project's sandbox config names.
	// Set beside sandbox; nil without sandbox support.
	catalog *sandbox.Catalog

	// prepared records which topics finished preparation on this machine — the
	// one thing a restarted daemon cannot read off the manager's inventory,
	// where a half-built VM and a finished one look the same. Set beside
	// sandbox; nil is a node that does not run the mechanism at all, and
	// reconciles as it did before the marks existed (ReconcileSandboxes).
	prepared *sandbox.PreparedStore

	// sandboxTopics asks the hub which of the topics on this machine still
	// exist — the claim SBX-19's startup reap deletes on. Set by
	// UseSandboxClaims on a node that has a hub; nil is a node with nobody to
	// ask, whose reap therefore deletes nothing at all
	// (ReapUnclaimedSandboxes).
	sandboxTopics SandboxClaims

	// cloneCredentials fetches a sandboxed topic's per-repo PAT from the hub, for
	// the clone that fills its VM. Set beside sandbox; nil without sandbox support.
	cloneCredentials CloneCredentials

	sshAuthority   SSHAuthority
	fleetAuthority FleetAuthority
	fleetBindings  map[string]*topicFleet
	sshClosed      bool
	sshBindings    map[string]*topicSSH // guarded by mu; no private key material
	sshReconcileMu contextMutex

	// registryCredentials fetches the hub's DHI registry credential, for pulling
	// a topic's release-selected default image. Set beside sandbox; nil
	// without sandbox support.
	registryCredentials RegistryCredentials

	// sandboxDiagnostics fetches the hub-owned diagnostic settings at the start
	// of each sandbox preparation and restart. Set on every sandbox-capable
	// production node.
	sandboxDiagnostics SandboxDiagnostics
	// instrumentation samples the sandboxes the hub asked to be instrumented;
	// nil on a node that cannot sample (no /proc).
	instrumentation SandboxInstrumentation

	// projectImages builds a declared Dockerfile into the runtime's cache.
	// nil on a node with no host-Docker builder wired, which refuses one.
	projectImages ProjectImages
	// builtImages records which built digests the runtime's cache holds and
	// which topics want them. nil beside a nil projectImages.
	builtImages *builtimage.Index
	// projects is the same checkout manager the preflight API uses. Lifecycle
	// preparation calls it before judging host checkout identity.
	projects projectCheckout

	// operationOutput is the per-topic operation-output file store the hub
	// relays from. nil on a node that keeps none, whose preparations then
	// leave only the dialog's tail.
	operationOutput *oplog.Store

	// prepMu guards prep. It is its own lock, not n.mu, because a preparation
	// holds it only to read and write a small status while the long work — VM
	// create, clone, setup — runs holding nothing, so a report racing it never
	// waits on a clone.
	prepMu sync.Mutex

	// lifecycle is the durable custody of hub-issued lifecycle commands and
	// the binding that reports preparation against them. Nil until
	// UseLifecycleCustody; a node a unit test builds without one binds
	// nothing.
	lifecycle *lifecycleCustody
	// prep tracks a topic's readiness: absent (no entry) → preparing →
	// ready | failed. An entry exists exactly for a topic this node is running or
	// has run in a VM. Empty on a node without sandbox support.
	prep map[string]*sandboxPrep
	// mintedNotices is the topics whose minted-secret notice is standing. A
	// notice nobody raised is not cleared, so a preparation that has nothing
	// to say about minted secrets stays out of the operator's notice stream.
	mintedNotices map[string]bool
	// guestSSHDNotices is the key of each topic's standing guest sshd notice
	// (EnsureGuestSSHD). Guarded by prepMu, like mintedNotices.
	guestSSHDNotices map[string]string
	// idleSince stamps when each ready sandboxed topic last went quiet — no
	// terminal — for SBX-17's idle stop. Guarded by
	// prepMu like the map it describes; lazily made by the sweep.
	idleSince map[string]time.Time
}

// New returns a node with no topics.
func New(cfg Config) (*Node, error) {
	if cfg.ID == "" {
		return nil, fmt.Errorf("%w: node id is required", ErrInvalid)
	}
	if cfg.Cols == 0 || cfg.Rows == 0 {
		return nil, fmt.Errorf("%w: terminal size %dx%d", ErrInvalid, cfg.Cols, cfg.Rows)
	}
	if cfg.Env == nil {
		cfg.Env = os.Environ()
	}

	lifecycleCtx, cancelLifecycle := context.WithCancel(context.Background())
	n := &Node{
		cfg:             cfg,
		cgroup:          cfg.Cgroup,
		id:              cfg.ID,
		instanceID:      newID("ins"),
		lifecycleCtx:    lifecycleCtx,
		cancelLifecycle: cancelLifecycle,
		terminals:       make(map[string]*terminal),
		prep:            make(map[string]*sandboxPrep),
		cleanupEnd:      func(process *pty.Process) error { return process.End() },
	}

	return n, nil
}

// workloadCgroupFD applies to host-side sandbox wrappers.
func (n *Node) workloadCgroupFD() int {
	// Without delegation, PTYs retain the node's existing scheduling policy.
	if n.cgroup == nil {
		return 0
	}
	return n.cgroup.WorkloadsFD()
}

func (n *Node) setWorkloadOOMScore(live *pty.Process) {
	// Without delegation, leave the inherited OOM score unchanged too.
	if n.cgroup == nil {
		return
	}
	if err := n.cgroup.SetOOMScore(live.PID()); err != nil {
		n.log().Warn("could not set terminal process OOM score", "pid", live.PID(), "error", err)
	}
}

// ID returns this node's identity.
func (n *Node) ID() string {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.id
}

// InstanceID identifies this daemon process for creation reconciliation.
func (n *Node) InstanceID() string { return n.instanceID }

// Adopt takes the identity a hub issued at enrollment.
//
// A node has no name for itself worth having. The one the operator sees is the
// hub's, so a node that has enrolled answers to that and forgets the name it
// made up while it had nobody to ask.
func (n *Node) Adopt(id string) {
	if id == "" {
		return
	}

	n.mu.Lock()
	defer n.mu.Unlock()

	if n.id == id {
		return
	}

	n.log().Info("adopting the identity the hub issued", "was", n.id, "now", id)
	n.id = id
}

// Notify hands a notice to the hub, stamped now when the producer did not.
func (n *Node) Notify(notice protocol.Notice) {
	if n.cfg.AnnounceNotice == nil {
		return
	}
	if notice.At.IsZero() {
		notice.At = time.Now().UTC()
	}
	n.cfg.AnnounceNotice(notice)
}

// ReportDenials hands a topic's aggregated network denials to the hub, through
// the dedicated control route: a denial is about the topic — one VM per topic,
// so the sandbox's deny reader attributes a denial to the topic. The node
// passes the aggregate straight through; the summing already happened in the
// reader.
//
// A report is the topic's whole current picture, not a delta, so the hub keeps
// the latest and replaces the last.
func (n *Node) ReportDenials(
	topic string, hosts []protocol.DeniedHost, saturation *protocol.DenialSaturation,
) {
	if n.cfg.AnnounceDenials == nil {
		return
	}

	n.cfg.AnnounceDenials(protocol.TopicDenials{
		TopicID: topic, Hosts: hosts, Saturation: saturation,
	})
}

// forgetTopic is everything a node lets go of for a topic that is over, short
// of the VM: the preparation, the topic's terminals and its Fleet bindings.
//
// The startup reap (ReapUnclaimedSandboxes) reaches a topic through the hub's
// answer about which topics it still has, and lets go of these things,
// including cancellation of a lifecycle preparation before the VM is deleted.
func (n *Node) forgetTopic(topicID string) error {
	// Lifecycle operations nest prepMu before n.mu. Holding both while the
	// preparation is removed fences later terminal publication on that entry.
	n.prepMu.Lock()
	if preparation, ok := n.prep[topicID]; ok {
		preparation.cancel()
	}

	n.mu.Lock()
	if n.forgetting[topicID] {
		n.mu.Unlock()
		n.prepMu.Unlock()
		return fmt.Errorf("%w: topic %s is being forgotten", ErrInvalid, topicID)
	}
	if n.forgetting == nil {
		n.forgetting = map[string]bool{}
	}
	n.forgetting[topicID] = true
	defer func() { n.mu.Lock(); delete(n.forgetting, topicID); n.mu.Unlock() }()
	// newTopicFleet uses the same lock and forgetting fence before publishing custody.
	fleetBindings := make(map[string]*topicFleet)
	for identity, held := range n.fleetBindings {
		if topic, _, ok := protocol.ParseTopicResourceIdentity(identity); ok && topic == topicID {
			fleetBindings[identity] = held
		}
	}

	doomed := []*pty.Process{}
	for _, term := range n.topicTerminalsLocked(topicID) {
		doomed = append(doomed, term.live)
	}

	n.mu.Unlock()
	n.prepMu.Unlock()

	// Outside the lock: End waits for the process to be reaped, and reap needs
	// the lock to record that it was.
	var endErr error
	for _, live := range doomed {
		endErr = errors.Join(endErr, live.End())
	}
	if endErr != nil {
		return fmt.Errorf("end topic %s terminals: %w", topicID, endErr)
	}
	// Like shutdown, join pending Fleet startup with an independent cleanup budget.
	// Retire only captured bindings, after every captured process has terminated.
	fleetCtx, stopFleet := context.WithTimeout(context.Background(), helperRetirementTimeout)
	var fleetErr error
	for identity, held := range fleetBindings {
		fleetErr = errors.Join(fleetErr, n.retireFleetBinding(fleetCtx, identity, held))
	}
	stopFleet()
	if fleetErr != nil {
		return fmt.Errorf("retire topic %s Fleet bindings: %w", topicID, fleetErr)
	}
	// Failed termination keeps local custody so live private work
	// remains reachable. Retire records only after every captured PTY ended.
	n.prepMu.Lock()
	n.mu.Lock()
	for _, term := range n.topicTerminalsLocked(topicID) {
		delete(n.terminals, term.ID)
	}
	delete(n.prep, topicID)
	n.mu.Unlock()
	n.prepMu.Unlock()

	return nil
}

// BeginShutdown revokes local authority and cancels preparations without joining
// them. Call it before joining workers that may depend on a preparation's lock.
func (n *Node) BeginShutdown() {
	if w := n.dockerCache; w != nil {
		w.mu.Lock()
		n.cancelLifecycle()
		w.mu.Unlock()
	} else {
		n.cancelLifecycle()
	}
	n.checkoutMu.Lock()
	for _, read := range n.checkoutReads {
		n.endCheckoutReadLocked(read)
	}
	n.checkoutMu.Unlock()
	n.prepMu.Lock()
	n.vaultStopped = true
	clear(n.goldenVaultBearers)
	for _, preparation := range n.prep {
		preparation.vaultCredential = ""
		preparation.mcpCredential = ""
		preparation.cancel()
	}
	n.prepMu.Unlock()
	n.mu.Lock()
	n.sshClosed = true
	for _, held := range n.sshBindings {
		held.retired.Store(true)
	}
	n.mu.Unlock()
}

// Close cancels and joins preparations, closes SSH bridges, then terminates and
// joins terminals and their process trees.
func (n *Node) Close() (err error) {
	defer func() {
		// Without delegation the node has no cgroup descriptor to release.
		if n.cgroup != nil {
			err = errors.Join(err, n.cgroup.Close())
		}
	}()
	n.BeginShutdown()
	// Preparations first: cancelled so a long clone does not stall the
	// shutdown, and drained before the terminal snapshot below.
	n.preps.Wait()
	sshCtx, stopSSH := context.WithTimeout(context.Background(), helperRetirementTimeout)
	sshErr := n.CloseSSH(sshCtx)
	stopSSH()

	n.mu.Lock()
	live := make([]*pty.Process, 0, len(n.terminals))
	// Not tidiness — this is what lets Close return at all. Every terminal has
	// a `reap` goroutine in the wait group drained below, and each one is
	// blocked on its own shell exiting.
	for _, term := range n.terminals {
		live = append(live, term.live)
	}
	n.mu.Unlock()

	var endErr error
	for _, s := range live {
		endErr = errors.Join(endErr, s.End())
	}
	// A failed safe termination can leave a live PTY and its watcher. Joining
	// that watcher would conceal the error behind an unbounded shutdown wait.
	if endErr != nil {
		return errors.Join(sshErr, endErr)
	}

	n.watchers.Wait()

	return sshErr
}

func (n *Node) log() *slog.Logger {
	if n.cfg.Logger != nil {
		return n.cfg.Logger
	}
	return slog.Default()
}

// newID returns a prefixed random identifier. Random rather than sequential:
// ids end up in URLs, and a guessable one invites treating it as a capability.
func newID(prefix string) string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on any platform this daemon runs on, and a
		// node that cannot generate ids has nothing useful left to do.
		panic("node: no randomness available: " + err.Error())
	}
	return prefix + "_" + hex.EncodeToString(b[:])
}
