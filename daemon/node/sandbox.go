package node

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/buildctx"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/dockerbuild"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/guestshell"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/projectimage"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/protocol"
	"github.com/SvenAndBits/distributed-sbx/vault"
)

// SandboxManager is the half of a topic's VM lifecycle the node drives. It is
// an interface so the node compiles and is testable without the microsandbox
// SDK — the real implementation is a per-platform, sandbox-tagged build that
// wraps sandbox/vm.Manager, and the default node carries none of it.
//
// The methods the node actually calls, and no more: reattach and reap at
// startup, prepare a topic's VM, soft-reset it, remove it, and let go on
// shutdown. Archive and unarchive are the hub's to proxy and have no node-side
// event yet — they are not on this seam until one exists.
type SandboxManager interface {
	// Reconcile reattaches to the running VMs already on the machine and
	// answers with the topics this node still holds — the manager's own
	// inventory, read from VM and snapshot names, is the one durable record of
	// which topics this node sandboxes. An entry marked archived is a topic
	// with a snapshot and no running VM: nothing to reattach to, and a disk to
	// restore from. It deletes nothing: retiring a VM is the hub's decision,
	// delivered as a forget, or as the startup reap's answer about which topics
	// that hub still has (ReapUnclaimedSandboxes).
	Reconcile(ctx context.Context) ([]vm.Reconciled, error)

	// Inventory is everything on this machine that belongs to this node: one
	// entry per topic, naming the sandbox and the snapshot found under the
	// node's two prefixes, running or not. It attaches to nothing and deletes
	// nothing.
	//
	// Reconcile is about what can open a terminal; this is about what occupies
	// the disk, which is the question a reap asks. The two readers of it are
	// `distributed-node reset` and the startup reap
	// (ReapUnclaimedSandboxes) — and only the second is on this seam,
	// because the first runs with no node at all.
	Inventory(ctx context.Context) ([]vm.TopicResources, error)

	// ImageDigest is the manifest digest of the image the runtime holds
	// under ref, asked after a boot so every Sandbox preparation records the
	// identity of what actually booted — pulled or built here.
	ImageDigest(ctx context.Context, ref string) (string, error)

	// GuestBaseVersion is what the topic's guest said its distributed-sbx base
	// version is, from /etc/distributed-sandbox/base-version — read where the
	// managed image contract is checked, at the boot that created the VM. It
	// is the image's own word about what booted, beside the tag the hub asked
	// for. Empty is no answer: a boot that ran no managed contract, or a VM
	// this process did not create.
	GuestBaseVersion(topic string, generation uint64) string

	// RemoveImage takes an image out of the runtime's cache; an absent one
	// is already removed. Without force an image a sandbox still uses is
	// refused rather than pulled out from under it.
	RemoveImage(ctx context.Context, ref string, force bool) error

	// Prepare creates a topic's VM and fills it: a fresh clone and the config's
	// setup commands, reporting each phase through report (which may be nil). It
	// must pass ctx through all creation and fill work; the node follows a canceled
	// call with Delete because detached VM creation may win the cancellation race.
	// token is the per-repo PAT the clone authenticates with, obtained from the
	// hub. It never enters the guest at all: the manager registers it with the
	// VM's runtime at creation, which substitutes it on the wire toward the
	// repository host — the guest only ever holds a per-topic placeholder.
	//
	// beforeSetup applies the accepted public SSH snapshot and starts its bridge
	// after boot, before clone/setup can exercise that authority.
	//
	// registry is the credential the VM's image is pulled with when this release
	// selected the default image because the project config named none; nil is an
	// explicit project image, pulled unauthenticated. It exists only for the
	// create call and never rests on the node's disk.
	//
	// service is the repo catalog service when the project's sandbox.yaml
	// explicitly grants it — the entry's env name and inject domains, read from
	// the catalog and nothing else. It makes the same per-repo PAT live behind
	// the guest's GITHUB_TOKEN placeholder for in-guest fetch, push and gh. nil
	// is a project without the grant: the clone stays the only substitution.
	//
	// static are the project's own declared secrets, already paired with the
	// values the node read out of the checkout's `secrets.sources`. Each one is
	// registered with the runtime behind a per-topic placeholder and travels
	// only toward the destinations `secrets.allow` named — the values never
	// enter the guest, and the type keeps them out of logs and errors.
	Prepare(ctx context.Context, topic string, generation uint64, cfg *sandbox.Config, checkout, token string, beforeSetup vm.BeforeSetup, registry *vm.RegistryAuth, oauth []sandbox.OAuthGrant, service *sandbox.StaticService, static []*vm.StaticSecret, logLevel protocol.SandboxLogLevel, hubMCP bool, report vm.ProgressFunc) error

	// SoftReset stops a topic's VM, snapshots its disk and boots a fresh VM
	// from that snapshot with the config supplied now — SBX-18's soft reset.
	// The disk survives; processes and screens do not. token, oauth and
	// service are the same credentials Prepare takes, re-fetched by the reset
	// and re-registered on the snapshot boot: the disk kept the placeholders,
	// so the new VM needs the values behind them. There is no registry
	// credential and no image here — a snapshot boot pulls nothing.
	// Before success, refresh node-owned harness assets on the retained disk;
	// project setup and user configuration are not replayed or replaced.
	//
	// report is the restart's progress seam, the one Prepare has: the stop, the
	// snapshot and the boot each announce themselves, so a restart reports its
	// phases into the same dialog and the same operation-output file a
	// preparation writes.
	SoftReset(ctx context.Context, topic string, generation uint64, cfg *sandbox.Config, checkout, token string, beforeSetup vm.BeforeSetup, oauth []sandbox.OAuthGrant, service *sandbox.StaticService, static []*vm.StaticSecret, logLevel protocol.SandboxLogLevel, hubMCP bool, report vm.ProgressFunc) error
	// State is the post-operation evidence used to report what a failed restart
	// actually retained. Running and archived are usable; other states are not.
	State(ctx context.Context, topic string, generation uint64) (vm.State, error)

	// Archive stops a topic's VM and snapshots its disk — SBX-16's archive,
	// which SBX-17's idle stop drives too. Nothing is deleted: the snapshot
	// stays, and a later SoftReset boots from it.
	Archive(ctx context.Context, topic string, generation uint64) error

	// Delete removes a topic's VM, its snapshots and its volumes.
	Delete(ctx context.Context, topic string, generation uint64) error

	// GuestArgv wraps a harness's argv so it runs inside the topic's VM on a
	// guest TTY, with guestCwd the working directory inside the guest and endpoint
	// the guest-reachable node address the wrapper hands the harness. It returns
	// ok=false when the topic has no running VM, and the caller refuses the
	// topic. The bytes above pty.Process never learn which happened. declared is the
	// topic's environment — its plaintext declared vars and one placeholder per
	// declared secret — which the wrapper hands the guest process.
	GuestArgv(topic string, generation uint64, adapterArgv []string, guestCwd, endpoint string, declared map[string]string) (argv []string, ok bool)

	// Sandboxed reports whether the topic has a running VM. It is what GuestArgv
	// keys on.
	Sandboxed(topic string, generation uint64) bool

	// GuestFiles returns the file browser's operations against the
	// topic's running VM, or ok=false when the topic has no VM running — the
	// same not-ready answer GuestArgv gives, and the caller refuses.
	GuestFiles(topic string, generation uint64) (files GuestFiles, ok bool)

	// GuestShell runs one shell script inside the topic's running VM, or
	// ok=false when the topic has no VM running — the same not-ready answer
	// GuestArgv and GuestFiles give. A terminal resolves its shell with it; it
	// never boots a VM.
	GuestShell(topic string, generation uint64) (shell guestshell.Shell, ok bool)

	// GuestRootShell is GuestShell's exec as the guest's root, or ok=false when
	// the topic has no VM running. Only the stats reading uses it.
	GuestRootShell(topic string, generation uint64) (shell RootShell, ok bool)

	// GuestRelay pins relay authorization and dials to the current VM run.
	GuestRelay(topic string, generation uint64) (vm.RelayTarget, bool)

	// Detach releases the handles to running VMs without stopping them, so a
	// daemon restart reattaches rather than killing every conversation.
	Detach(ctx context.Context) error
}

// CloneCredential is how a node clones a sandboxed topic's repository: the repo
// the hub resolved, and the token to clone it with. Present is false when the
// hub holds no valid credential for the repo — the node fails preparation and
// names the repo, rather than cloning anonymously, which is a repo a sandboxed
// topic is never allowed to.
type CloneCredential struct {
	Project protocol.ProjectDescriptor
	Source  *protocol.RepositorySource
	Repo    string
	Token   string
	Present bool
}

// CloneCredentials asks the hub for a topic's clone credential. It is the one
// piece of this the node cannot do alone: the per-repo PAT lives on the hub, and
// this is the wire that carries it down at preparation time.
type CloneCredentials func(ctx context.Context, topicID string) (CloneCredential, error)

// RegistryCredential is the hub-supplied cloud or static credential for a
// sandbox image/build registry. Present is false when no credential is stored;
// explicit public images may then pull anonymously, while the default requires
// a credential. Required cloud mappings are refused by the source when unapproved.
// The pair is held only in the preparation call stack: never persisted on the
// node, never logged, never in an error, never in command arguments.
type RegistryCredential struct {
	Username  string
	Token     string
	Present   bool
	ExpiresAt time.Time
}

// RegistryCredentials asks the hub for an image/build registry credential.
// requireVault is a restrictive signal from parsed project config: no approved
// cloud mapping means refusal, never a saved static credential. The hub alone
// resolves approved identities, including when requireVault is false. operationID
// is the preparation's captured lifecycle custody, not a later operation on the
// same topic. Only static credentials may be served without operation custody.
type RegistryCredentials func(ctx context.Context, topicID, operationID, host string, requireVault bool) (RegistryCredential, error)

// SandboxDiagnostics asks the hub for the log level and instrumentation, at the
// start of a sandbox preparation or restart. It is global, so unlike
// credentials it does not name a topic.
type SandboxDiagnostics func(ctx context.Context) (protocol.SandboxDiagnostics, error)

// SandboxInstrumentation samples a sandbox's host-side resource usage and
// records its preparation phases (daemon/sandbox/instrument).
type SandboxInstrumentation interface {
	// Begin starts sampling a sandbox whose preparation starts.
	Begin(sandbox string)
	// Phase records a phase of a sampled sandbox's preparation; others are ignored.
	Phase(sandbox, phase, detail string)
	// End records how the preparation ended; sampling continues while the VM runs.
	End(sandbox, outcome string)
	// Stop ends sampling of a sandbox whose preparation starts without
	// instrumentation, so turning it off takes effect at that start.
	Stop(sandbox string)
}

// ProjectImages builds a project's Dockerfile into the runtime's cache — the
// host-Docker path the design warns the operator about. This separates node
// orchestration from Docker and runtime processes; projectimage.Builder is
// the production pipeline, with its own real-dependency coverage.
type ProjectImages interface {
	// Digest builds the project's context without exporting anything and
	// answers the manifest digest of what it builds.
	Digest(ctx context.Context, req projectimage.Request) (string, error)
	// Export returns one completed archive and its actual exporter digest.
	Export(ctx context.Context, req projectimage.Request) (*projectimage.Archive, error)
	// Import loads that completed file under its actual digest-derived reference.
	Import(ctx context.Context, ref, path string, progress func(string)) error
	// Available answers whether a build could run at all right now — the
	// preflight's build dimension. Nil means yes; an error is the sentence the
	// operator is shown before they commit a topic to a build that would die.
	Available() error
}

// UseProjectImages wires the project Dockerfile builder. A sandbox-capable
// node without one refuses a declared Dockerfile loudly at preparation.
func (n *Node) UseProjectImages(builder ProjectImages) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.projectImages = builder
}

// UseBuiltImages wires the record of which project images the runtime's
// cache holds. A node that can build without one cannot tell an image it
// already has from one it has to export, so preparation refuses a declared
// Dockerfile without it, the same way it refuses one without a builder.
func (n *Node) UseBuiltImages(index *builtimage.Index) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.builtImages = index
}

// UseOperationOutput wires the operation-output file store: one 0600 file
// per topic, the rolling tail of the current operation's preparation and
// build diagnostics, served to the hub as a line-sequenced stream.
func (n *Node) UseOperationOutput(store *oplog.Store) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.operationOutput = store
}

// OperationOutput is the store the hub-facing stream route serves from; nil
// when unwired.
func (n *Node) OperationOutput() *oplog.Store {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.operationOutput
}

// OperationOutputKey is the generation-qualified key of a sandbox operation's
// retained output. Lifecycle-free host work keeps its topic key.
func (n *Node) OperationOutputKey(topicID string) string {
	return n.topicResourceIdentity(topicID)
}

// startOperationOutput opens the topic's output file for the operation the
// node holds — the hub's operation id, which is what the stream's URL
// names. A preparation nobody holds an operation for (a node with no hub)
// writes under no id, which no request can address. nil when the store is
// unwired or the file cannot be opened, which is logged and costs the
// preparation nothing.
func (n *Node) startOperationOutput(topicID string, generation uint64) *oplog.Writer {
	store := n.OperationOutput()
	if store == nil {
		return nil
	}
	var operationID string
	if _, held := n.heldOperation(topicID); held != nil {
		operationID = held.OperationID
	}
	w, err := store.Start(protocol.TopicResourceIdentity(topicID, generation), operationID)
	if err != nil {
		n.log().Warn("the operation output file could not be opened", "topic", topicID, "error", err)
		return nil
	}
	return w
}

// finishOperationOutput closes the file behind a preparation that ended,
// however it ended.
func (n *Node) finishOperationOutput(topicID string, w *oplog.Writer) {
	if w == nil {
		return
	}
	if err := w.Finish(); err != nil {
		n.log().Warn("the operation output file could not be written", "topic", topicID, "error", err)
	}
}

// UseSandbox turns sandbox support on for this node, before it starts serving.
// A nil manager leaves the node without sandbox support. clone fetches a topic's
// per-repo PAT and registry fetches image credentials. SSH authority is wired
// separately through UseSSH and never delivers a private key.
func (n *Node) UseSandbox(manager SandboxManager, catalog *sandbox.Catalog, clone CloneCredentials, registry RegistryCredentials) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.sandbox = manager
	n.catalog = catalog
	n.cloneCredentials = clone
	n.registryCredentials = registry
	// Only managers producing runtime notices implement this optional callback.
	if producer, ok := manager.(interface{ SetNoticeHandler(func(protocol.Notice)) }); ok {
		producer.SetNoticeHandler(n.Notify)
	}
}

// UseSandboxDiagnostics wires the hub-owned diagnostics fetch before any VM
// can boot.
func (n *Node) UseSandboxDiagnostics(fetch SandboxDiagnostics) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.sandboxDiagnostics = fetch
}

// UseSandboxInstrumentation wires the sampler before any VM can boot.
func (n *Node) UseSandboxInstrumentation(instrumentation SandboxInstrumentation) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.instrumentation = instrumentation
}

func (n *Node) sandboxInstrumentation() SandboxInstrumentation {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.instrumentation
}

// UseSandboxCapability tells this node how to compute its sandbox capability
// report, before it starts serving. Set on every build — tagged or not —
// because a refusal with its reason is itself a report: "this build has no
// sandbox support" from the default static node, or the platform, on one no
// build is made for.
func (n *Node) UseSandboxCapability(report func() protocol.SandboxCapability) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sandboxCapability = report
}

// SandboxCapability is this node's sandbox capability, computed fresh — a few
// stats and one bounded `msb --version`, cheap enough to be true on every
// health poll — and then squared with what this node can actually do: the
// manager is wired once, at startup, so a runtime that arrived while the daemon
// runs has healthy artifacts and no manager to use them. That node reports
// unhealthy with the restart named, rather than a ready it cannot honour.
//
// A packaged install does not get here: the runtime is inside the package, so
// it is on disk before the unit ever starts and the manager is wired on the
// first try. What still reaches this branch is the machine that gained a
// runtime under a running daemon — an upgrade that added one, or a development
// node whose DISTRIBUTED_SANDBOX_RUNTIME tree was built while it served.
// SandboxCapable is whether this node has a sandbox manager wired, which is
// exactly what ProbeSandbox reports as a probe's Capable. Exported for the
// probe route's own use: an answer about a checkout that is not there has no
// ProbeSandbox to ask, and the capability it reports must still be the one
// meaning of capable on that route.
func (n *Node) SandboxCapable() bool {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.sandbox != nil
}

func (n *Node) SandboxCapability() protocol.SandboxCapability {
	n.mu.Lock()
	report := n.sandboxCapability
	wired := n.sandbox != nil
	n.mu.Unlock()

	if report == nil {
		return protocol.SandboxCapability{Reason: "this build has no sandbox support"}
	}

	capability := report()
	if capability.Healthy && !wired {
		capability.Healthy = false
		capability.Reason = "the sandbox runtime arrived after this node started; restart the node to use it"
	}
	return capability
}

// UseSandboxDisk tells this node how to weigh its sandbox storage for the
// health report, before it starts serving. Left unset — every node without a
// sandbox manager — health reports the zero value, whose Known false says
// there is no sandbox storage here to weigh.
func (n *Node) UseSandboxDisk(report func() protocol.SandboxDisk) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sandboxDisk = report
}

// SandboxDisk is this node's sandbox storage accounting, computed fresh on
// every health poll like the capability beside it.
func (n *Node) SandboxDisk() protocol.SandboxDisk {
	n.mu.Lock()
	report := n.sandboxDisk
	n.mu.Unlock()

	if report == nil {
		return protocol.SandboxDisk{}
	}
	return report()
}

// UseSandboxPreparations wires the store that records which topics finished
// preparation on this node (SBX-07, SBX-19). Set beside UseSandbox on a
// sandbox-capable node, which `distributed-node serve` always does.
//
// It is what makes a restart's answer honest: with a store, a reattached topic
// is ready only where a mark says its preparation finished. Without one the
// node runs no marks at all and reconciliation restores ready as it did before
// they existed — the mechanism is off, rather than failing every topic over a
// record this node was never going to write. Nothing about a live preparation
// depends on it either way.
func (n *Node) UseSandboxPreparations(store *sandbox.PreparedStore) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.prepared = store
}

// preparedMarks is the prepared-mark store under the lock, nil when unwired.
func (n *Node) preparedMarks() *sandbox.PreparedStore {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.prepared
}

// SandboxClaims asks the hub which of the given topics it still has. The
// answer is the claim the startup reap deletes on, and the reason it is a hub
// call rather than something read off the disk is in ReapUnclaimedSandboxes.
//
// It takes the topics rather than answering with a list of its own because the
// reap's question is about the resources in front of it — "is the topic this
// VM belongs to still a topic?" — and because a list scoped to this node is
// exactly the answer that wipes a machine after a re-enrollment.
//
// An error is "the hub did not answer", and it is never an empty answer: a
// reap handed an error deletes nothing, so the two must not be confusable.
type SandboxClaims func(ctx context.Context, topics []string) ([]string, error)

// UseSandboxClaims wires the hub call that says which topics still exist, for
// the startup reap. Set beside UseSandbox on a node that has a hub; a node
// with no hub leaves it nil and reaps nothing, which is the honest answer for
// a machine with no authority to ask.
func (n *Node) UseSandboxClaims(claims SandboxClaims) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sandboxTopics = claims
}

// sandboxClaims is the hub's claim source under the lock, nil when unwired.
func (n *Node) sandboxClaims() SandboxClaims {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.sandboxTopics
}

// UseSandboxOAuth wires the host broker and stable placeholder store before any
// topic can create a VM. grants is the same host credential store the broker
// serves from: file-based Claude grants and generation-bound native OpenCode
// registrations remain separate. Native custody retires only after confirmed
// VM shutdown and sentinel deletion. A nil store cannot prepare native grants.
func (n *Node) UseSandboxOAuth(sentinels *oauthgrant.SentinelStore, brokerSocket string, grants *oauthgrant.Store, minted *oauthgrant.MintStore) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.oauthSentinels = sentinels
	n.oauthBrokerSocket = brokerSocket
	n.oauthGrants = grants
	n.oauthMinted = minted
}

// oauthGrantStore is the host credential store under the lock, nil when
// unwired.
func (n *Node) oauthGrantStore() *oauthgrant.Store {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.oauthGrants
}

// oauthMintStore is the store of guest-minted secrets under the lock, nil when
// unwired.
func (n *Node) oauthMintStore() *oauthgrant.MintStore {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.oauthMinted
}

// sandboxManager returns the manager, catalog and the three credential fetchers
// under the lock, so a report racing UseSandbox reads a consistent set.
func (n *Node) sandboxManager() (SandboxManager, *sandbox.Catalog, *oauthgrant.SentinelStore, string, CloneCredentials, RegistryCredentials, SandboxDiagnostics) {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.sandbox, n.catalog, n.oauthSentinels, n.oauthBrokerSocket, n.cloneCredentials, n.registryCredentials, n.sandboxDiagnostics
}

// UseGuestEndpoint records the address a sandboxed topic's guest reaches this
// node on: the runtime's host alias and the port of the guest-facing listener,
// which answers on this machine's loopback. The node hands it to the guest as
// DISTRIBUTED_ENDPOINT and adds it to each VM's egress allowlist, so an in-guest
// report or signature can get back out.
//
// Set separately from UseSandbox because it is only known after the guest
// listener is bound — the port is the kernel's to assign — whereas the manager is
// built before. A node without sandbox support never sets it and never reads it.
func (n *Node) UseGuestEndpoint(endpoint string) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.guestEndpoint = endpoint
}

// guestEndpointURL is the guest-reachable node address under the lock.
func (n *Node) guestEndpointURL() string {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.guestEndpoint
}

func (n *Node) topicResourceIdentity(topicID string) string {
	n.prepMu.Lock()
	preparation := n.prep[topicID]
	n.prepMu.Unlock()
	if preparation == nil || preparation.generation == 0 {
		return topicID
	}
	return protocol.TopicResourceIdentity(topicID, preparation.generation)
}

// ReconcileSandboxes reattaches the manager to surviving VMs and restores the
// node's in-memory sandbox identity for each topic it actually holds. The
// manager's inventory is the source — VM and snapshot names encode topic ids,
// and with no topic state on disk it is the only record of which topics this
// node sandboxes — so everything it names gets an entry, and nothing is ever
// destroyed here: an empty terminal map after a restart says nothing about what
// an operator still wants. Registration still happens when reconciliation
// reports a partial error.
//
// A topic the manager reports as archived comes back archived: its VM was
// stopped and snapshotted, by the idle sweep or by an archive, and the snapshot
// is the topic. An explicit lifecycle restart restores it; terminal commands do
// not mutate the environment.
//
// What the inventory cannot say is whether a VM was ever finished. It exists
// from the first moment of preparation, so a topic whose clone, setup or
// harness launch was cut short by a restart looks exactly like one that ran to
// the end — and coming back ready on that would land the next terminal in a
// half-built machine (SBX-07). The prepared marks are the missing fact, and
// the rule keys on the store rather than on the mark:
//
//   - A node with a mark store is strict. A marked topic comes back ready; a
//     topic with no mark, or one whose mark cannot be read, comes back failed
//     with a cause naming the restart, because hard reset is then the way on.
//     `distributed-node serve` always wires one, so this is what a real node
//     does — including the case where the store's directory was wiped, which
//     is genuinely "cannot show it was finished".
//   - A node with no store keeps no such record, and never did: the marks are
//     not a fact it is missing, they are a mechanism it does not run. It
//     restores ready exactly as it did before the marks existed. Saying
//     "failed" there would be a verdict about this node's wiring dressed up as
//     one about the operator's VMs, and it would put every such topic through
//     a hard reset for nothing. It is said out loud instead, once, below.
//
// The rule keys on the mark, and the snapshot is what decides where a missing
// mark sends the topic. A mark says the disk a topic stands on is a finished
// preparation, and archiving preserves that disk, so the mark rides through an
// archive untouched (markArchived); what clears one is a rebuild, the restore
// included, since it goes through startTopicReset and only writes the mark
// again once it has run to the end. So an unmarked topic with a snapshot is a
// topic whose restore was cut short — a soft reset, or an archive being booted
// back — and its snapshot is the disk that restore was booting. It comes back
// archived and is simply restored again.
//
// That is not a hole in the rule above, it is the rule pointed at the state
// that actually exists. What SBX-07 refuses to call ready is a machine that
// may be half-built, and a half-built machine has no snapshot — not by
// argument but by construction, in the one place a VM is ever booted: a boot
// from the image discards the topic's snapshot before it starts, so the only
// snapshots that outlive a boot are snapshots of the disk that boot came from
// (Manager.create). A delete's halves are ordered for the same reason
// (Manager.deleteSteps). The unmarked topic with no snapshot therefore still
// comes back failed, hard reset and all; the unmarked topic with one is sent
// to the restore rather than to the one recovery that would delete the
// snapshot the restart exists to save.
//
// A topic that came back archived is not asked for its mark at all: "archived"
// claims no readiness for a missing one to contradict. A stopped VM without a
// snapshot is the exception: it comes back archived only when its mark and
// lifecycle custody prove it a sandbox the operator still has
// (stoppedAsArchived), because an interrupted delete leaves the same remnant.
//
// Every boot is fenced before it begins (beginSandboxBoot),
// and a fenced topic is read before anything else: never ready; restored
// again when it has a mark, failed when it has none.
func (n *Node) ReconcileSandboxes(ctx context.Context) error {
	manager, _, _, _, _, _, _ := n.sandboxManager()
	prepared := n.preparedMarks()
	topics, err := manager.Reconcile(ctx)

	restored := make(map[string]*sandboxPrep, len(topics))
	reattached := 0
	for _, found := range current(n.stoppedAsArchived(topics, prepared), n.log()) {
		topic := found.Topic
		generation := found.Generation
		_, cancel := context.WithCancel(context.Background())
		fenced, fenceErr := preparationFenced(prepared, topic, generation)
		receipt, receiptErr := readBootReceipt(prepared, protocol.TopicResourceIdentity(topic, generation))
		unproven := false
		if receipt == nil && receiptErr == nil && prepared != nil {
			unproven, receiptErr = n.unprovenLegacyBoot(topic, generation)
		}
		if receiptErr != nil {
			restored[topic] = &sandboxPrep{status: prepFailed, generation: generation, cancel: cancel, failure: receiptErr.Error()}
			n.log().Error("could not read sandbox runtime readiness", "topic", topic, "error", receiptErr)
			continue
		}
		if fenceErr != nil {
			restored[topic] = &sandboxPrep{status: prepFailed, generation: generation, cancel: cancel, failure: fenceErr.Error()}
			n.log().Error("a sandboxed topic came back unreadable", "topic", topic, "error", fenceErr)
			continue
		}
		// Disk integrity: a replaced VM cannot inherit the prior disk mark's
		// readiness. A pending receipt also covers a crash after Mark cleared
		// the fence but before the runtime receipt was published.
		if fenced || unproven || (receipt != nil && !receipt.Proven) {
			// The node went during a replacement boot. Its
			// runtime may have changed without finishing preparation, so it
			// is stopped and never adopted as ready. A marked
			// topic was restarting and goes back through a restart from the
			// snapshot the stop takes; an unmarked one was a first
			// preparation, and its snapshot, if any, holds no clone.
			restored[topic] = &sandboxPrep{status: prepArchived, generation: generation, cancel: cancel, bootReceipt: receipt, runtimeUnproven: true}
			if !found.Archived {
				if stopErr := manager.Archive(ctx, topic, generation); stopErr != nil {
					// A marked topic's disk is whole and a restart stops and
					// restores it; an unmarked one was never finished.
					remedy := "Restart the topic to stop it and restore its disk"
					if unfinishedPreparation(prepared, topic, generation) != "" {
						remedy = "Destroy & recreate the topic to build it again"
					}
					restored[topic].status = prepFailed
					restored[topic].failure = fmt.Sprintf("an unfinished sandbox boot could not be stopped: %v — %s", stopErr, remedy)
					n.log().Error("a fenced sandbox could not be stopped", "topic", topic, "error", stopErr)
					continue
				}
			}
			if failure := unfinishedPreparation(prepared, topic, generation); failure != "" {
				restored[topic].status, restored[topic].failure = prepFailed, failure
				n.log().Error("a sandboxed topic came back unfinished", "topic", topic, "error", failure)
				continue
			}
			n.log().Info("a sandboxed topic came back mid-restart; a lifecycle restart is required before its next attachment", "topic", topic)
			continue
		}
		if found.Archived {
			restored[topic] = &sandboxPrep{status: prepArchived, generation: generation, cancel: cancel, bootReceipt: receipt}
			n.log().Info("a sandboxed topic came back archived; a lifecycle restart is required before its next attachment", "topic", topic)
			continue
		}
		reattached++
		restored[topic] = &sandboxPrep{status: prepReady, generation: generation, cancel: cancel, bootReceipt: receipt, mcpCredential: newMCPCredential()}
		failure := unfinishedPreparation(prepared, topic, generation)
		switch {
		case failure == "":
		case found.Snapshot:
			// A running VM, no mark, and a snapshot behind it: the topic was
			// mid-restore when this node went away, and the snapshot is the
			// disk that restore was booting. Restoring it again is the way on,
			// not the hard reset a failure would offer.
			restored[topic].status = prepArchived
			restored[topic].mcpCredential = ""
			n.log().Info("a sandboxed topic came back mid-restore; a lifecycle restart is required before its next attachment",
				"topic", topic, "reason", failure)
		default:
			restored[topic].status = prepFailed
			restored[topic].failure = failure
			n.log().Error("a sandboxed topic came back unfinished", "topic", topic, "error", failure)
		}
	}
	if prepared == nil && reattached > 0 {
		// The one place the second case above is visible. A node that reaches
		// here is one nothing wired a mark store into, and it is restoring VMs
		// it cannot vouch for — worth a line, since the whole point of the
		// marks is that this used to happen silently.
		n.log().Warn("this node keeps no record of finished preparations, so reattached topics are restored ready without one",
			"topics", reattached)
	}

	n.prepMu.Lock()
	for topic, preparation := range restored {
		preparation.vaultIncarnation = newID("vmi")
		n.prep[topic] = preparation
	}
	n.prepMu.Unlock()
	if prepared != nil {
		for topic, preparation := range restored {
			if preparation.runtimeUnproven || (preparation.bootReceipt != nil && !preparation.bootReceipt.Proven) {
				continue // The old disk mark cannot report the interrupted replacement's runtime policy.
			}
			record, found, readErr := prepared.Read(protocol.TopicResourceIdentity(topic, preparation.generation))
			if readErr != nil || !found {
				continue
			}
			n.reportNetworkApplied(protocol.TopicNetworkApplied{
				TopicID: topic, Generation: int64(record.OverlayGeneration),
				EnvironmentGeneration: preparation.generation,
				AppliedAt:             record.AppliedAt, Allow: slices.Clone(record.OverlayAllow),
				FleetAllow: slices.Clone(record.FleetAllow),
			})
		}
	}

	if err != nil {
		return fmt.Errorf("reconcile sandbox VMs: %w", err)
	}
	return nil
}

// stoppedAsArchived settles the stopped VMs without a snapshot. A VM the
// node's service stop, a crash or a host reboot ended leaves its sandbox and
// disk behind with no snapshot; so does a hard reset or deletion interrupted
// between its halves (vm.Manager.deleteSteps), whose disk must never be offered
// back.
//
// The prepared mark and the lifecycle custody tell the two apart. Every path
// that deletes a VM clears the mark first (clearPrepared) or fences the
// generation durably first (CleanupTopic's deletion fence), and a recreate's
// accepted command names a newer generation. So a stopped VM whose generation
// is marked prepared, is the generation custody last accepted, and is not
// fenced for deletion is a whole sandbox the operator still has: it comes back
// as Archived, the stopped state an idle stop leaves, and the next Start
// captures its disk and boots it (vm.Manager.SoftReset). Every other stopped
// VM is logged and dropped as before, and its terminals stay refused until a
// lifecycle restart or Destroy & recreate.
func (n *Node) stoppedAsArchived(found []vm.Reconciled, prepared *sandbox.PreparedStore) []vm.Reconciled {
	kept := make([]vm.Reconciled, 0, len(found))
	for _, one := range found {
		if !one.Stopped {
			kept = append(kept, one)
			continue
		}
		if reason := n.stoppedUnrestorable(prepared, one.Topic, one.Generation); reason != "" {
			n.log().Warn("sandbox VM is stopped and has no snapshot; it was not reattached, and terminals are refused until the topic is restarted or recreated",
				"topic", one.Topic, "generation", one.Generation, "reason", reason)
			continue
		}
		n.log().Info("sandbox VM is stopped; the topic is reported stopped and Start boots its disk",
			"topic", one.Topic, "generation", one.Generation)
		one.Stopped = false
		one.Archived = true
		kept = append(kept, one)
	}

	return kept
}

// stoppedUnrestorable is why a stopped VM without a snapshot cannot be shown
// as a stopped topic, or empty when its prepared mark and lifecycle custody
// prove it is one (stoppedAsArchived).
func (n *Node) stoppedUnrestorable(prepared *sandbox.PreparedStore, topic string, generation uint64) string {
	// Disk integrity: without the mark nothing separates an interrupted delete
	// from a finished sandbox.
	if prepared == nil {
		return "this node keeps no record of finished preparations"
	}
	_, done, err := prepared.Read(protocol.TopicResourceIdentity(topic, generation))
	if err != nil {
		return fmt.Sprintf("the prepared mark could not be read: %v", err)
	}
	if !done {
		return "the VM has no prepared mark: a deletion or rebuild cleared it"
	}
	custody := n.lifecycle
	if custody == nil {
		return "this node keeps no lifecycle custody"
	}
	custody.mu.Lock()
	record, found, err := custody.store.Read(topic)
	custody.mu.Unlock()
	switch {
	case err != nil:
		return fmt.Sprintf("the lifecycle custody could not be read: %v", err)
	case !found:
		return "the topic has no lifecycle custody on this node"
	case record.Deletion != nil && generation <= record.Deletion.Generation:
		return "the topic's deletion was accepted"
	}
	var accepted uint64
	switch {
	case record.Current != nil:
		accepted = record.Current.Generation
	case record.LastApplied != nil:
		accepted = record.LastApplied.Generation
	}
	if accepted != generation {
		return fmt.Sprintf("the topic's last accepted command is for generation %d", accepted)
	}
	return ""
}

// current picks each topic's newest generation out of the runtime's inventory,
// which answers one row per generation and not one per topic.
//
// A topic legitimately has two: a recreate advances the generation, and the
// hub's cleanup errand for the one it replaced may not have landed before this
// node restarted. The newest is the topic's environment; an older one is a
// leftover the cleanup errand removes, never a second reading of the same
// topic. `n.prep` holds one entry per topic, so keyed by topic alone the second
// row simply overwrote the first, and which of them survived rested on an
// ordering the inventory never promised.
func current(found []vm.Reconciled, log *slog.Logger) []vm.Reconciled {
	// One row per (topic, generation) is what the inventory groups by, so two
	// rows for one topic differ in generation and this picks between them. Two
	// rows at the same generation would be the runtime answering twice about
	// one thing, which GroupByTopic's own keying rules out.
	newest := map[string]vm.Reconciled{}
	for _, one := range found {
		if held, seen := newest[one.Topic]; seen && held.Generation >= one.Generation {
			continue
		}
		newest[one.Topic] = one
	}

	kept := make([]vm.Reconciled, 0, len(newest))
	for _, one := range found {
		if newest[one.Topic].Generation == one.Generation {
			kept = append(kept, one)
			continue
		}
		log.Info("sandbox resources remain from an older generation; awaiting hub cleanup",
			"topic", one.Topic, "generation", one.Generation, "current", newest[one.Topic].Generation)
	}

	return kept
}

// unfinishedPreparation is the cause a reattached topic comes back failed
// with, or empty when nothing here contradicts a ready topic. The two failing
// answers are separate sentences on purpose: an operator reading "the mark
// could not be read" fixes something different from one reading "this VM was
// never finished".
//
// A node with no store is the empty answer, not a failure: it runs no marks,
// so there is no missing one to hold against a topic. ReconcileSandboxes says
// so in a log line rather than in every topic's status.
func unfinishedPreparation(prepared *sandbox.PreparedStore, topic string, generation uint64) string {
	if prepared == nil {
		return ""
	}
	_, done, err := prepared.Read(protocol.TopicResourceIdentity(topic, generation))
	if err != nil {
		return fmt.Sprintf("whether this VM was ever finished could not be read: %v — Destroy & recreate the topic to build it again", err)
	}
	if !done {
		return "preparation did not finish before this node restarted: the VM exists but its clone, setup or harness launch never completed — Destroy & recreate the topic to build it again"
	}
	return ""
}

// unfence takes a restart's fence away once no unproven replacement remains,
// leaving the topic's mark as it stands.
func (n *Node) unfence(topicID string, generation uint64) {
	prepared := n.preparedMarks()
	if prepared == nil {
		return
	}
	if err := prepared.Unfence(protocol.TopicResourceIdentity(topicID, generation)); err != nil {
		n.log().Error("removing a topic's replacement fence", "topic", topicID, "error", err)
	}
}

// preparationFenced reads whether a topic's replacement boot was under way
// (beginSandboxBoot). A node with no store has none.
func preparationFenced(prepared *sandbox.PreparedStore, topic string, generation uint64) (bool, error) {
	if prepared == nil {
		return false, nil
	}
	fenced, err := prepared.Fenced(protocol.TopicResourceIdentity(topic, generation))
	if err != nil {
		return false, fmt.Errorf("whether this VM was ever finished could not be read: %w — Destroy & recreate the topic to build it again", err)
	}
	return fenced, nil
}

// clearPrepared takes a topic's prepared mark away: its VM is being rebuilt or
// removed, so what stands on the machine is no longer a finished preparation.
func (n *Node) clearPrepared(topicID string, generation uint64) {
	prepared := n.preparedMarks()
	if prepared == nil {
		return
	}
	if err := prepared.Clear(protocol.TopicResourceIdentity(topicID, generation)); err != nil {
		n.log().Error("clearing a topic's prepared mark", "topic", topicID, "error", err)
	}
	if err := clearBootReceipt(prepared, protocol.TopicResourceIdentity(topicID, generation)); err != nil {
		n.log().Error("clearing sandbox boot receipt", "topic", topicID, "error", err)
	}
}

// prepStatus is where a sandboxed topic sits on the way to a ready guest.
type prepStatus string

const (
	prepPreparing prepStatus = "preparing"
	prepReady     prepStatus = "ready"
	prepFailed    prepStatus = "failed"
	// prepStopping is internal ownership of a ready VM by the idle archiver.
	// Opening a terminal requires prepReady, so no process can start after this
	// claim and before Archive settles.
	prepStopping prepStatus = "stopping"
	// prepArchived is a topic idle-stopped by SBX-17: its VM is stopped and
	// snapshotted, nothing is deleted, and an explicit lifecycle restart restores
	// it before another attachment. The entry stays so host terminals in the
	// topic go on being refused.
	prepArchived prepStatus = "archived"
)

// sandboxPrep is a sandboxed topic's readiness, tracked per topic under prepMu.
// Its presence is what tells the node a terminal in this topic must run in
// the guest and never on the host — an entry exists for exactly the topics this
// node runs, or is bringing up, in a VM.
type sandboxPrep struct {
	relay              *protocol.RelayAuthority
	relayTLS           *protocol.RelayGuestTLS
	relayLeafExpiresAt string
	relayProxy         *protocol.RelayProxyStatus
	status             prepStatus
	// effective is the hub's last command stamp, restored on reconnect.
	// Commandless execution uses this instead of reading the project file.
	effective       *protocol.EffectiveSandboxConfig
	managedStorage  *protocol.SandboxStorageCommand
	managedRevision uint64
	// Ephemeral VM-scoped bearer, excluded from every durable/public record.
	vaultCredential string
	mcpCredential   string
	// Bound epoch, or the newest observed floor after retiring a stale bearer.
	vaultAccessEpoch uint64
	// Immutable lifecycle custody for registry auth and applied-network reports.
	vaultOperationID string
	vaultIncarnation string
	// Approved vault contribution to the policy passed to this boot.
	vaultHosts []string
	fleetAllow []string
	// Repository endpoint from the accepted public SSH application.
	repositorySource *protocol.RepositorySource
	project          protocol.ProjectDescriptor
	// mintedSecrets is what the rotation sweep needs to keep this VM's minted
	// values live, keyed by the environment variable the runtime registered
	// each one under: the grant it was minted from and the window it is good
	// for. Empty for a preparation restored from the manager's inventory after
	// a node restart — that topic's values are undatable, so the sweep re-mints
	// them at once rather than serving something it cannot date.
	mintedSecrets map[string]mintedSecret
	// mintedRead says this preparation has read the hub's approvals at least
	// once. Without it a topic with no minted secrets and a topic nobody has
	// asked about look the same, and the sweep would ask the hub about every
	// sandboxed topic every tick.
	mintedRead bool
	// mintedRetryAfter holds a preparation whose registered names could not be
	// read at all — the hub was away, or the runtime would not answer what its
	// boot recorded. Without it such a topic is asked again every tick for as
	// long as it runs, because a preparation that has read nothing is always a
	// candidate.
	mintedRetryAfter time.Time
	// mintedCheckedAt is when this preparation's approvals were last read from
	// the hub. It bounds how long a withdrawal can sit on a running VM: see
	// secretApprovalTick.
	mintedCheckedAt time.Time
	// mintedWithdrawn are minted secrets a sweep removed from this running VM
	// because their approval was withdrawn. They stay named until the topic is
	// prepared again, because that is how long the condition holds: the VM goes
	// on running without them.
	mintedWithdrawn []string
	// generation is the Hub lifecycle environment this readiness belongs to.
	// Terminal commands must match it before and after resolving their launch.
	generation uint64
	// checkout is the topic's host checkout directory, for refusing topicless
	// file requests aimed under it. Empty for a preparation restored from the
	// manager's inventory after a restart: the VM name encodes only the topic,
	// so a restored sandbox cannot anchor this refusal.
	checkout string
	phase    string // one of the coarse phases above, while preparing
	detail   string // the VM package's finer phase, for the output header
	// The execution profile as the project declared it, captured when the
	// config is read so the success report can carry it to the hub.
	declaredImage     string
	declaredHarnesses []string
	// imageTag is the combined default image version the hub pinned this topic
	// to, from the lifecycle command. It is what boots when the project
	// declares neither an image nor a build; a project that declares one of
	// those boots that instead and this is unused.
	imageTag string
	// hubMCP is the topic's MCP setting from the lifecycle command. The
	// preparation registers the hub MCP server in the guest-wide harness
	// configuration when it is true and removes it when it is false.
	hubMCP bool
	// claudeDesktop is the topic's Claude Desktop switch from the lifecycle
	// command. The preparation opens the catalog's claude-desktop hosts in the
	// VM's network policy when it is true.
	claudeDesktop bool
	// baseVersion is what the guest said its distributed-sbx base version is, read
	// after the boot and carried on the success report. Empty on a snapshot
	// restore and on a guest that would not say.
	baseVersion string
	// retained is a restart: the disk, and the image it was built from, are
	// kept. Such a run verifies no image and no harness, so it reports no
	// profile — the declaration it just re-read describes what a Destroy &
	// recreate would build, not what is running (SBX-18.3).
	retained bool
	// digest is the manifest digest the runtime reported for the image this
	// preparation booted, carried on the success report. Empty on a
	// snapshot restore, whose image did not change — the hub keeps the
	// digest it holds.
	digest string
	// diagnostics is the operation-output file this preparation writes to;
	// nil when the node keeps none. The preparing goroutine alone touches
	// it.
	diagnostics *oplog.Writer
	output      string // a tail of the running phase's output
	failure     string // the specific error, when status is prepFailed
	// fail overrides ordinary preparation failure for a restart, which must
	// preserve any usable environment the manager can still prove.
	fail func(string)
	// resetPrior holds the settled runtime until SoftReset may replace its VM.
	// The old goroutine finishes before reset work reads this snapshot.
	resetPrior  *sandboxPrep
	bootReceipt *sandboxBootReceipt
	// A recovered interrupted boot must be restarted before any stamp can be
	// attached, including older disks whose prepared mark predates receipts.
	runtimeUnproven bool
	cancel          context.CancelFunc
	// The hub's allow generation and entries become durable only at markReady.
	hubGeneration int64
	hubAllow      []string
	// done is closed when this preparation's prepareSandbox goroutine has
	// returned, cleanup included. nil for a preparation that never had one — a
	// ready sandbox restored from the manager's inventory after a restart. A
	// hard reset waits on it so its delete cannot race the old goroutine's
	// canceled-cleanup delete around its own fresh create.
	done chan struct{}
}

// ErrSandboxIncapable is the reason a node without sandbox support gives: every
// topic runs in a sandbox, and sandboxing needs a manager this node does not
// have. The probe answers it as the reason, and preparation and resets fail
// with it.
var ErrSandboxIncapable = errors.New("sandbox support is not available on this node")

// SandboxProbe is what one probe found: node capability and checkout execution
// facts for the hub's stamped project declaration.
type SandboxProbe struct {
	// Public declarations for operator approval, never runtime authority.
	Integrations  vault.Config
	RegistryHosts []string
	// Nil when discovery was not performed, never an empty successful scan.
	RegistryDiscovery *projectimage.RegistryDiscovery
	Capable           bool
	Eligible          bool
	// Reason is why this node cannot sandbox, in the capability report's own
	// words, on a probe that answers Capable false for an eligible project,
	// which the dialog shows. Empty otherwise.
	Reason string
	// Harnesses is the project's declared execution profile: the harnesses its
	// project image installs. Empty means none.
	Harnesses []protocol.Harness
	// Dockerfile is the project's declared Dockerfile path, empty when it
	// declares none. The dialog needs it to say what creating this topic will
	// do — build project instructions through host Docker, before any Sandbox
	// exists (SBX-21.2) — and to say so only where it is true.
	Dockerfile string
	// Build is whether this node could run that build: a wired builder with
	// docker on its PATH. Advisory, like the whole probe: preparation is what
	// decides, and its refusal is the authority. Nil on a probe with no reason
	// to ask — a project this node cannot sandbox, or one that opts out.
	Build *protocol.Capability
	// Image is whether the image the project selects is already in this node's
	// runtime cache. Advisory and nil in the same way. It is not a claim about
	// the registry: nothing here contacts one.
	Image *protocol.Capability
}

// ProbeSandbox answers node capability against a hub-stamped effective config.
// Nothing is written — node capabilities and checkout inputs can change
// between probes. An absent stamp means the hub found no eligible layer.
func (n *Node) ProbeSandbox(ctx context.Context, dir string, effective *protocol.EffectiveSandboxConfig) (SandboxProbe, error) {
	manager, _, _, _, _, _, _ := n.sandboxManager()
	if effective == nil {
		return SandboxProbe{Capable: manager != nil}, nil
	}

	if manager == nil {
		// An answer rather than a failure: the project opted in and this
		// node cannot honour it, so the dialog says why, in the capability
		// report's words, because a broken runtime and a build without the
		// SDK are different fixes.
		reason := n.SandboxCapability().Reason
		if reason == "" {
			reason = ErrSandboxIncapable.Error()
		}
		return SandboxProbe{Eligible: true, Reason: reason}, nil
	}

	cfg, err := sandbox.Decode(effective.YAML)
	if err != nil {
		return SandboxProbe{Capable: true, Eligible: true}, fmt.Errorf("sandbox config: %w", err)
	}

	probe := SandboxProbe{Capable: true, Eligible: true}
	if cfg.Build != nil {
		probe.Dockerfile = cfg.Build.Dockerfile
	}
	for _, name := range cfg.Harnesses {
		probe.Harnesses = append(probe.Harnesses, protocol.Harness(name))
	}
	// Computed values resolve here so the image answer is about the reference
	// preparation will actually ask for; a config whose expressions cannot
	// evaluate over this checkout fails the probe the way a parse error does.
	image, buildArgs, err := cfg.EvaluateComputed(ctx, dir)
	if err != nil {
		return SandboxProbe{Capable: true, Eligible: true}, fmt.Errorf("sandbox config: %w", err)
	}
	build := n.buildCapability()
	probe.Build, probe.Image = &build, n.imageCapability(ctx, manager, cfg, image)
	probe.Integrations = cfg.Integrations
	probe.RegistryHosts, probe.RegistryDiscovery, err = discoverRegistries(dir, cfg, effective.Dockerfile, image, buildArgs)
	if err != nil {
		return probe, err
	}

	return probe, nil
}

// selectedRecipe shares source selection between preflight and preparation.
func selectedRecipe(checkout string, cfg *sandbox.Config, companion *protocol.SandboxDockerfile) ([]byte, error) {
	if companion != nil {
		// Caller validation: the stamped recipe belongs to this build declaration.
		if cfg.Build == nil || cfg.Build.Dockerfile != companion.Path {
			return nil, errors.New("companion Dockerfile path must match build.dockerfile")
		}
		if len(companion.Bytes) == 0 || len(companion.Bytes) > buildctx.MaxDockerfileBytes {
			return nil, fmt.Errorf("companion Dockerfile must contain 1 to %d bytes", buildctx.MaxDockerfileBytes)
		}
		return slices.Clone(companion.Bytes), nil
	}
	if cfg.Build == nil {
		return nil, nil
	}
	recipe, err := os.ReadFile(filepath.Join(checkout, cfg.Build.Dockerfile))
	if err != nil {
		return nil, fmt.Errorf("read Dockerfile: %w", err)
	}
	return recipe, nil
}

func discoverRegistries(checkout string, cfg *sandbox.Config, companion *protocol.SandboxDockerfile, image string, args map[string]string) ([]string, *projectimage.RegistryDiscovery, error) {
	recipe, err := selectedRecipe(checkout, cfg, companion)
	if err != nil {
		return nil, nil, fmt.Errorf("read Dockerfile registry dependencies: %w", err)
	}
	report := &projectimage.RegistryDiscovery{Mode: "image", Diagnostics: []projectimage.RegistryDiagnostic{}}
	hosts := []string{}
	if image != "" {
		report.Image = image
		hosts = append(hosts, projectimage.RegistryHost(image))
	} else if cfg.Build == nil {
		// The untagged repository, which the runtime resolves as `latest`: this
		// runs for the create dialog's probe, before a topic exists, and which
		// version the hub will pin it to is not the node's to know. The
		// reference is never booted from here. The registry host — which is the whole
		// of what this report is about — is the same either way.
		report.Image = protocol.SandboxImageRepository
		hosts = append(hosts, projectimage.RegistryHost(protocol.SandboxImageRepository))
	}
	if cfg.Build != nil {
		report.Mode, report.Dockerfile = "dockerfile", cfg.Build.Dockerfile
		if image != "" {
			report.Mode = "combined"
		}
		scan := projectimage.ScanDockerfile(cfg.Build.Dockerfile, recipe, args)
		hosts = append(hosts, scan.Hosts...)
		report.Diagnostics = scan.Diagnostics
	}
	slices.Sort(hosts)
	return slices.Compact(hosts), report, nil
}

// buildCapability says whether this node could build a project Dockerfile: a
// builder has to be wired, and the docker it shells out to has to be on the
// PATH the daemon runs with. Both are cheap to check and both are how the build
// actually fails when they are missing — a preparation that got as far as the
// build and then said "docker: executable file not found" is a topic the
// operator already committed to.
func (n *Node) buildCapability() protocol.Capability {
	n.mu.Lock()
	builder := n.projectImages
	n.mu.Unlock()

	if builder == nil {
		return protocol.Capability{
			Reason: "project Dockerfile builds are unavailable: this node has no host Docker builder configured",
		}
	}
	if err := builder.Available(); err != nil {
		return protocol.Capability{Reason: err.Error()}
	}

	return protocol.Capability{Available: true}
}

// imageCapability says whether the image the project selects — the one it
// names, or the combined default when it names none — is already in this
// node's runtime cache.
//
// Cached, and preparation boots it; not cached, and preparation pulls it
// first, which is ordinary and not a fault. That is the whole of what a node
// can answer here without a pull of its own: `ImageDigest` is a lookup in the
// runtime's cache, not a registry call, and this deliberately makes none —
// whether a registry will serve the reference is not knowable in the time a
// create dialog is willing to wait, and it is the hub that holds the
// credential a pull would use.
//
// So "unavailable" here means "not here yet", and the form says exactly that
// rather than treating it as something wrong.
func (n *Node) imageCapability(
	ctx context.Context, manager SandboxManager, cfg *sandbox.Config, image string,
) *protocol.Capability {
	// A build with no image of its own selects none: what boots is what the
	// build produces, and the build dimension is that question. Nothing to
	// answer, so nothing is answered — absent is this probe's word for "not
	// asked". An image beside a build is still answered: it is the pull
	// preparation tries first.
	if cfg.Build != nil && image == "" {
		return nil
	}
	ref := image
	if ref == "" {
		// The untagged repository, for the reason discoverRegistries uses it:
		// the probe answers before a topic exists, and the version is the hub's
		// to choose. The runtime resolves it as `latest`, so this answers
		// whether some copy of the default image is already here rather than
		// whether the pinned one is. Close enough for what the answer is worth:
		// nothing in the dialog reads this dimension today.
		ref = protocol.SandboxImageRepository
	}

	if _, err := manager.ImageDigest(ctx, ref); err != nil {
		return &protocol.Capability{
			Reason: fmt.Sprintf("%s is not on this node yet; preparation pulls it first", ref),
		}
	}

	return &protocol.Capability{Available: true}
}

// prepOutputTail bounds the output the dialog renders for the running phase.
// It is the same 4 KiB the VM package bounds one chunk to, applied to the
// accumulation of them: the node reports output as it arrives, in chunks of
// whatever the guest happened to write, and what the operator asked for is the
// last 4 KiB of the command — not the last write.
const prepOutputTail = 4096

// setPrepPhase moves a preparing topic to a coarse phase and, when the VM
// package reports one, the finer phase and a tail of its output. Never the
// terminal states — markReady and failPrep own those. The preparation pointer
// is compared because a hard reset replaces the topic's entry while the old
// goroutine still winds down, and the old one must not scribble its phases onto
// the new preparation.
//
// Output accumulates within a fine phase and starts empty at each new one. A
// setup command's chunks belong together — a stack trace arrives over several
// of them — while the previous command's last bytes under the next command's
// header would be a lie.
func (n *Node) setPrepPhase(topicID string, preparation *sandboxPrep, phase, detail, output string) {
	n.prepMu.Lock()
	p, ok := n.prep[topicID]
	if !ok || p != preparation {
		n.prepMu.Unlock()

		return
	}
	p.status = prepPreparing
	p.phase = phase
	if detail != "" && detail != p.detail {
		p.detail = detail
		p.output = ""
	}
	if output != "" {
		p.output = lastBytes(p.output+output, prepOutputTail)
	}
	n.prepMu.Unlock()

	// Outside prepMu: the binding reads a file and may talk to a reporter,
	// and this path runs for every progress callback.
	// The durable phase is the finest one in hand: the design has a prepare
	// report "setup n/m with the command", not just the dialog's four coarse
	// steps, and the hub is the durable home. Deduplicated downstream, so
	// output chunks under one phase cost one revision, not one each.
	durable := phase
	if detail != "" {
		durable = detail
	}
	n.lifecyclePhase(topicID, durable)

	// A phase marker in the sandbox's instrumentation, when it is sampled;
	// the recorder ignores other sandboxes and repeats of the last phase.
	if instrumentation := n.sandboxInstrumentation(); instrumentation != nil {
		instrumentation.Phase(protocol.SandboxResourceIdentity(topicID, preparation.generation), phase, detail)
	}
}

// setResetPhase announces one of the restart's own steps: the coarse phase the
// dialog highlights, no finer detail beneath it, and the same words in the
// operation's output file so the tail says where the work is.
func (n *Node) setResetPhase(topicID string, preparation *sandboxPrep, phase string) {
	n.setPrepPhase(topicID, preparation, phase, "", "")
	n.writeDiagnostic(preparation, phase)
}

// writeDiagnostic puts one line of the node's own words into the operation's
// output file — a phase the operator would otherwise see only as a step
// highlight, or the cause a failure died of. Without it a restart's file would
// be empty (a snapshot boot produces no guest output) and every failure would
// live only in the durable record, so the tail the dialog renders would go
// blank exactly when the operator needs it.
//
// Only the goroutine running the preparation calls this, which is the same
// goroutine that owns the writer.
func (n *Node) writeDiagnostic(preparation *sandboxPrep, line string) {
	// No file when the node keeps none — a node with no hub, or a store that
	// could not be opened. An empty line would commit a blank one, which says
	// nothing and costs the tail a row.
	if preparation.diagnostics == nil || line == "" {
		return
	}
	preparation.diagnostics.Write([]byte(line + "\n"))
}

// lastBytes keeps the final limit bytes of s. It cuts on a byte boundary, as
// the VM package's own bounding does: the output is a terminal stream, not
// text this node is entitled to interpret, and a split rune renders as one
// replacement character in a panel that is already showing a fragment.
func lastBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[len(s)-limit:]
}

// failPrep marks a topic's preparation failed with the specific cause. There is
// no host fallback, and the dialog shows this message.
func (n *Node) failPrep(topicID string, preparation *sandboxPrep, failure string) {
	n.invalidatePreparationSSH(topicID, preparation)
	n.writeDiagnostic(preparation, failure)
	if preparation.fail != nil {
		preparation.fail(failure)
		return
	}
	n.prepMu.Lock()
	p, ok := n.prep[topicID]
	if ok && p == preparation {
		p.status = prepFailed
		p.failure = failure
	}
	n.prepMu.Unlock()

	if ok && p == preparation {
		n.lifecycleFailed(topicID, failure)
	}

	n.log().Error("sandbox preparation failed", "topic", topicID, "error", failure)
}

// failReset records a restart failure and preserves only a manager-proven
// usable environment: a running VM is ready, while a snapshot without a VM is
// stopped. A stopped remnant or missing/unknown resources prove neither.
func (n *Node) failReset(ctx context.Context, topicID string, preparation *sandboxPrep, manager SandboxManager, failure string) {
	operationID := preparation.vaultOperationID
	var retained protocol.LifecycleState
	state, err := manager.State(ctx, topicID, preparation.generation)
	if err == nil {
		switch state {
		case vm.StateRunning:
			retained = protocol.LifecycleReady
		case vm.StateArchived:
			retained = protocol.LifecycleStopped
		}
	}

	if preparation.bootReceipt == nil || preparation.bootReceipt.Proven {
		// No unproven replacement remains: the surviving runtime can still be
		// recovered from its earlier preparation.
		n.unfence(topicID, preparation.generation)
	}

	n.prepMu.Lock()
	p, ok := n.prep[topicID]
	_, held := n.heldOperation(topicID)
	// Lifecycle custody and preparation identity fence a late failure from
	// restoring runtime facts or completing a newer reset's operation.
	// Without a lifecycle store, direct reset execution is fenced by the
	// preparation identity alone; there is no durable operation to compare.
	current := ok && p == preparation && (n.lifecycle == nil || (operationID == "" && held == nil) ||
		(held != nil && held.OperationID == operationID && held.Generation == preparation.generation))
	if current {
		// Only a settled, same-generation runtime that has not been handed to
		// SoftReset can still be described by the prior successful stamp.
		if prior := p.resetPrior; prior != nil && prior.generation == p.generation &&
			(prior.status == prepReady || prior.status == prepArchived) &&
			(retained == protocol.LifecycleReady || retained == protocol.LifecycleStopped) {
			runtime := *prior
			// Keep this attempt's sequencing and diagnostics. Reusing prior.done
			// would let another reset race this goroutine's deferred cleanup.
			runtime.cancel, runtime.done, runtime.fail = p.cancel, p.done, p.fail
			runtime.diagnostics = p.diagnostics
			runtime.phase, runtime.detail, runtime.output = p.phase, p.detail, p.output
			runtime.resetPrior = nil
			*p = runtime
		}
		p.resetPrior = nil
		p.failure = failure
		switch retained {
		case protocol.LifecycleReady:
			p.status = prepReady
		case protocol.LifecycleStopped:
			p.status = prepArchived
			p.mcpCredential = ""
		default:
			p.status = prepFailed
		}
	}
	n.prepMu.Unlock()
	if current {
		n.lifecycleFailedRetaining(topicID, failure, retained, operationID)
	}
	n.log().Error("sandbox restart failed", "topic", topicID, "error", failure, "retained", retained)
}

// markReady publishes a topic as ready once its durable preparation record is
// written.
func (n *Node) markReady(topicID string, preparation *sandboxPrep) {
	// The store is read before the lock so the mark can be written under it:
	// where preparation ends is where it is written down (SBX-07), and writing
	// it before the status flips means nothing can observe a ready topic whose
	// machine is not yet recorded as prepared.
	prepared := n.preparedMarks()

	n.prepMu.Lock()
	applied, durableFailure, current := n.markReadyLocked(topicID, preparation, prepared)
	n.prepMu.Unlock()
	n.finishReadyTransition(
		topicID, applied, durableFailure, current,
		declaredProfile(preparation), preparation.digest, preparation.baseVersion,
	)
}

// markReadyLocked performs the durable transition while prepMu keeps deletion
// and reset from replacing the preparation. Callers must hold prepMu.
func (n *Node) markReadyLocked(topicID string, preparation *sandboxPrep, prepared *sandbox.PreparedStore) (*protocol.TopicNetworkApplied, string, bool) {
	p, ok := n.prep[topicID]
	if !ok || p != preparation {
		return nil, "", false
	}

	var applied *protocol.TopicNetworkApplied
	var durableFailure string
	if prepared != nil {
		record, err := prepared.Mark(
			protocol.TopicResourceIdentity(topicID, preparation.generation), uint64(preparation.hubGeneration), preparation.hubAllow, preparation.fleetAllow,
		)
		if err != nil {
			durableFailure = fmt.Sprintf("the VM became ready, but the durable preparation record could not be written: %v", err)
		} else {
			applied = &protocol.TopicNetworkApplied{
				TopicID: topicID, Generation: int64(record.OverlayGeneration),
				EnvironmentGeneration: preparation.generation,
				AppliedAt:             record.AppliedAt, Allow: slices.Clone(record.OverlayAllow),
				FleetAllow: slices.Clone(record.FleetAllow),
			}
		}
	}
	if durableFailure == "" && prepared != nil && p.bootReceipt != nil {
		proven := *p.bootReceipt
		proven.Proven = true
		if err := writeBootReceipt(prepared, protocol.TopicResourceIdentity(topicID, p.generation), &proven); err != nil {
			durableFailure = fmt.Sprintf("record sandbox runtime readiness: %v", err)
		} else {
			p.bootReceipt = &proven
		}
	}
	if durableFailure == "" {
		p.status = prepReady
	} else {
		p.status = prepFailed
		p.failure = durableFailure
	}
	p.phase = ""
	p.detail = ""
	p.output = ""

	return applied, durableFailure, true
}

func (n *Node) finishReadyTransition(
	topicID string, applied *protocol.TopicNetworkApplied, durableFailure string, current bool,
	declared *protocol.ExecutionProfile, digest, baseVersion string,
) {
	if !current {
		return
	}
	if durableFailure != "" {
		n.lifecycleFailed(topicID, durableFailure)
		n.log().Error("sandbox preparation failed", "topic", topicID, "error", durableFailure)
		return
	}
	if applied != nil {
		n.reportNetworkApplied(*applied)
	}

	n.lifecycleSucceeded(topicID, declared, digest, baseVersion)
	n.log().Info("sandbox ready", "topic", topicID)
}

// forcedExclusions is what a project build may never see, whatever its
// Dockerfile says: every path `env.files` and `secrets.sources` point at, so a
// build cannot copy the node's own inputs into an image an operator may push.
// `.git` is buildctx's own, always.
//
// `host.expose` is deliberately not among them. It grants the guest read access
// to checkout-relative paths the project chose to expose, and those are
// ordinary project input a Dockerfile may legitimately copy; forcing them out
// would break builds over a guarantee nobody asked for (SBX-04.5). A path that
// is also a secret source is already excluded by being one — the config refuses
// to let a source be re-exposed at all.
func forcedExclusions(cfg *sandbox.Config) buildctx.Exclusions {
	var exclusions buildctx.Exclusions
	for _, file := range cfg.Env.Files {
		exclusions.Files = append(exclusions.Files, file.Path)
	}
	exclusions.Files = append(exclusions.Files, cfg.Secrets.Sources...)

	return exclusions
}

// declaredProfile is the execution profile stamped for this preparation.
// Read the preparation in hand so a racing reset cannot replace it. An
// empty list declares no harness.
//
// Nothing at all for a restart, which built nothing and verified nothing: what
// it re-read describes the environment a Destroy & recreate would make, and the
// hub keeps the profile it already holds (SBX-18.3).
func declaredProfile(preparation *sandboxPrep) *protocol.ExecutionProfile {
	if preparation.retained {
		return nil
	}
	profile := &protocol.ExecutionProfile{Image: preparation.declaredImage}
	for _, name := range preparation.declaredHarnesses {
		profile.Harnesses = append(profile.Harnesses, protocol.Harness(name))
	}
	return profile
}

func (n *Node) reportNetworkApplied(applied protocol.TopicNetworkApplied) {
	if n.cfg.AnnounceNetworkApplied != nil {
		n.cfg.AnnounceNetworkApplied(applied)
	}
}

// TopicPreparation is this node's own view of a sandboxed topic's environment.
// Local, and no longer on any wire: the hub owns the durable lifecycle every
// client reads, and this is the node's working copy — what reconciliation
// judges its evidence from, and what a restart or a terminal launch checks
// before it acts.
type TopicPreparation struct {
	TopicID string
	Status  string
	Phase   string
	Detail  string
	Output  string
	Failure string
}

// TopicPreparation is that view for one topic. The second return is false for a
// topic this node is not sandboxing.
func (n *Node) TopicPreparation(topicID string) (TopicPreparation, bool) {
	n.prepMu.Lock()
	defer n.prepMu.Unlock()

	p, ok := n.prep[topicID]
	if !ok {
		return TopicPreparation{}, false
	}
	status := p.status
	if status == prepStopping {
		status = prepPreparing
	}
	return TopicPreparation{
		TopicID: topicID,
		Status:  string(status),
		Phase:   p.phase,
		Detail:  p.detail,
		Output:  p.output,
		Failure: p.failure,
	}, true
}

// coarsePhase folds the VM package's fine phase into one of the dialog's steps.
// A setup phase is "setup 2/5: …", a signing phase falls under cloning (it is
// post-clone git config), and anything unrecognised sits under running setup.
func coarsePhase(fine string) string {
	switch fine {
	case vm.PhaseChecking:
		return protocol.PhaseCreatingVM
	case vm.PhaseCloning, vm.PhaseSSH, vm.PhaseRelayTrust:
		return protocol.PhaseCloning
	default:
		return protocol.PhaseRunningSetup
	}
}

// defaultImageRef is the combined default Sandbox image this topic boots: one
// private repository with no harness installed (ADR 0062), on ghcr.io, pulled
// with the operator's exact-host ghcr.io credential from Hub Settings. There
// is no anonymous default pull.
//
// The tag comes from the hub, which pins every sandboxed topic to an exact
// version at creation: nothing here composes `latest`, so a republished moving
// tag cannot change what an existing topic boots. The digest the node reports
// afterwards stays the evidence of what actually ran (SBX-04).
func defaultImageRef(tag string) string {
	return protocol.SandboxImageRepository + ":" + tag
}

// prepareSandbox creates and fills a sandboxed topic's VM. Every failure is
// fail-fast and specific: a bad config, a missing
// PAT, a failing setup command each mark the topic failed with a message the
// dialog shows, and no terminal ever starts on the host instead.
func (n *Node) prepareSandbox(ctx context.Context, topicID, checkout string, preparation *sandboxPrep) {
	// Ad-hoc sandboxes read no checkout and hold no checkout read lease.
	if preparation.project != (protocol.ProjectDescriptor{}) {
		releaseCheckout, err := n.takeCheckoutRead(preparation.vaultOperationID)
		if err != nil {
			n.failPrep(topicID, preparation, err.Error())
			n.finishSSHPreparation(ctx, topicID, preparation)
			return
		}
		if releaseCheckout == nil { // Direct preparations have no preceding hub configuration read.
			checkoutLock := n.checkoutLock(checkout)
			checkoutLock.RLock()
			releaseCheckout = checkoutLock.RUnlock
		}
		defer releaseCheckout()
	}
	defer n.finishSSHPreparation(ctx, topicID, preparation)
	if err := n.retireSSH(ctx, protocol.TopicResourceIdentity(topicID, preparation.generation)); err != nil {
		n.failPrep(topicID, preparation, err.Error())
		return
	}
	manager, catalog, sentinels, brokerSocket, clone, registry, diagnosticsFetch := n.sandboxManager()
	// The operation's output file, replacing the previous operation's, opened
	// before the first thing that can fail so that every failure below reaches
	// the tail as well as the record — a node with no sandbox support refuses
	// here, and that refusal is what the operator is reading.
	preparation.diagnostics = n.startOperationOutput(topicID, preparation.generation)
	defer n.finishOperationOutput(topicID, preparation.diagnostics)
	if manager == nil {
		n.failPrep(topicID, preparation, ErrSandboxIncapable.Error())
		return
	}
	// From here the topic's VM is being built, so whatever stood before is no
	// longer a finished preparation. Cleared first and written again at the
	// end, so a restart in between finds no mark and says so.
	n.clearPrepared(topicID, preparation.generation)
	// A canceled CreateSandbox may still have created its detached VM before it
	// notices cancellation. This final delete runs after Prepare returns, so it
	// closes that race even when the forget path's earlier delete found nothing.
	defer n.settleCanceledPreparation(ctx, topicID, preparation, manager, sentinels)
	if ctx.Err() != nil {
		return
	}

	cfg, ok := n.commandSandboxConfig(topicID, preparation)
	if !ok {
		return
	}
	// Fetched before the image is built or pulled, so that an instrumented
	// preparation records those phases too.
	diagnostics, ok := n.fetchSandboxDiagnostics(ctx, diagnosticsFetch, topicID, preparation)
	if !ok {
		return
	}
	defer n.instrumentPreparation(topicID, preparation, diagnostics.Instrumentation)()
	image := cfg.Image.Const()
	var buildArgs map[string]string
	var err error
	// Computed expressions execute against a project checkout, never the host home.
	if preparation.project != (protocol.ProjectDescriptor{}) {
		image, buildArgs, err = cfg.EvaluateComputed(ctx, checkout)
	}
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		n.failPrep(topicID, preparation, fmt.Sprintf("sandbox config: %v", err))
		return
	}
	// The profile as the project declared it, in its evaluated string form:
	// what the hub persists is the declaration, and an empty image means the
	// default (or the build's own product), and harnesses name what a project
	// image installs.
	preparation.declaredImage = image

	// The hub selects approved cloud mappings before static credentials. A
	// configured cloud mapping is mandatory even before approval, so it cannot
	// silently receive a saved static credential. Unmapped explicit images may
	// pull anonymously; the default image always requires a credential.
	var registryAuth *vm.RegistryAuth
	if image != "" {
		cred, err := n.registryCredential(ctx, topicID, preparation.vaultOperationID, projectimage.RegistryHost(image), cfg, registry)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			n.failPrep(topicID, preparation, fmt.Sprintf("could not fetch the registry credential for %s from the hub", projectimage.RegistryHost(image)))
			return
		}
		if cred.Present {
			registryAuth = &vm.RegistryAuth{Username: cred.Username, Password: cred.Token}
		}
	}

	// Which reference boots. An image alone is pulled; a build alone builds;
	// both is pull-first, with the build as the not-found fallback; neither
	// is the default image. A fallback build keeps its minted reference —
	// the runtime cache tells a registry's image from a local build by the
	// BuiltImagePrefix, and blurring that would boot one topic's build under
	// another topic's pull.
	useBuild := cfg.Build != nil
	if image != "" && useBuild {
		useBuild = false
		if _, err := manager.ImageDigest(ctx, image); err == nil {
			// Already in the runtime's cache: no registry is asked — and the
			// credential is dropped so none is asked later either, because a
			// credential riding into the create sets always-pull, which is
			// the ask this fast path exists to avoid. An image-only topic
			// keeps the always-pull revocation posture; a pull-first one
			// prefers the cache it already verified.
			registryAuth = nil
		} else {
			// Not in the runtime's cache: ask the registry, before the VM
			// exists and before a 20-minute build is committed to. Only
			// not-found falls back — an auth or network failure fails the
			// preparation, because a fallback there would hide a broken
			// credential behind a build that succeeds forever after.
			found, err := projectimage.RegistryHasManifest(ctx, image, manifestAuth(registryAuth))
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				n.failPrep(topicID, preparation, fmt.Sprintf("asking %s for %s: %v", projectimage.RegistryHost(image), image, err))
				return
			}
			if !found {
				n.writeDiagnostic(preparation, fmt.Sprintf("%s is not in its registry yet; building from %s instead\n", image, cfg.Build.Dockerfile))
				useBuild = true
			}
		}
	}

	switch {
	case useBuild:
		// Built through host Docker into the runtime's cache before the VM
		// exists, and booted from there: the loaded reference becomes the
		// resolved image, so everything below — Prepare, the digest — sees
		// an image like any other.
		if !n.buildProjectImage(ctx, manager, topicID, checkout, cfg, buildArgs, registry, preparation) {
			return
		}
		registryAuth = nil
	case image != "":
		cfg.ResolvedImage = image
	default:
		if preparation.imageTag == "" {
			// The hub pins every sandboxed topic to a version, so an empty tag
			// here is a command that should never have been accepted. Refusing
			// beats composing a moving reference.
			n.failPrep(topicID, preparation, "the hub named no sandbox image version for this topic")
			return
		}
		cred, err := n.registryCredential(ctx, topicID, preparation.vaultOperationID, projectimage.RegistryHost(protocol.SandboxImageRepository), cfg, registry)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			n.failPrep(topicID, preparation, "could not fetch the registry credential for the default image from the hub")
			return
		}
		if !cred.Present {
			n.failPrep(topicID, preparation, "no registry credential stored for the default image’s host — add one under Hub Settings")
			return
		}
		cfg.ResolvedImage = defaultImageRef(preparation.imageTag)
		registryAuth = &vm.RegistryAuth{Username: cred.Username, Password: cred.Token}
	}
	if ctx.Err() != nil {
		return
	}

	built := n.stampedProvenance(ctx, topicID, checkout, preparation)

	// Before the grants, not after: an injection nobody selected must be out of
	// `secrets.allow` while composeGrants is deciding which harness logins this
	// project took the host for. A name that will never hold a value claims
	// nothing, and the login it would have displaced is brokered as usual.
	approved, epoch, ok := n.selectInjections(ctx, topicID, cfg, catalog, preparation)
	if !ok {
		return
	}

	oauth, repoService, ok := n.composeGrants(ctx, topicID, cfg, catalog, sentinels, brokerSocket, preparation)
	if !ok {
		return
	}

	static, ok := n.composeStaticSecrets(ctx, topicID, cfg, checkout, approved, epoch, preparation)
	if !ok {
		return
	}

	n.allowGuestListener(cfg)

	log := n.log().With("topic", topicID)
	if !n.composeVaultNetwork(ctx, topicID, cfg, preparation) {
		return
	}
	if !n.composeFleetNetwork(ctx, topicID, cfg, preparation) {
		return
	}

	token, ok := n.fetchCloneToken(ctx, topicID, clone, preparation)
	if !ok {
		return
	}

	log.Info("sandbox preparing")

	// An image the runtime does not hold yet is pulled by the create below,
	// and the pull is most of a first topic's wait — so it is reported as
	// the step it is, naming the image, rather than hidden under the boot. A
	// built image was loaded by the build above and is skipped here. The
	// guard is against the runtime's answer, not its reachability: a lookup
	// that fails for any reason — the image absent, the runtime away — is
	// reported as a pull, because the create below will attempt exactly
	// that, and a step that said nothing would be the lie.
	if !vm.IsBuiltImage(cfg.ResolvedImage) {
		if _, err := manager.ImageDigest(ctx, cfg.ResolvedImage); err != nil {
			n.setPrepPhase(topicID, preparation, protocol.PhasePreparingImage, "pulling "+cfg.ResolvedImage, "")
		}
	}

	// The tail is surfaced to the operator here but never logged: a clone or a
	// setup command can echo a secret, and a log is the wrong place for it. The
	// dialog is the right one — it renders the tail beneath the running step.
	report := func(p vm.Progress) {
		if n.topicNotice(topicID, p) {
			return
		}
		n.setPrepPhase(topicID, preparation, coarsePhase(p.Phase), p.Phase, p.Output)
		if p.Output != "" && preparation.diagnostics != nil {
			preparation.diagnostics.Write([]byte(p.Output))
		}
		log.Info("sandbox preparing", "phase", p.Phase)
	}

	beforeSetup := func(ctx context.Context) error {
		report(vm.Progress{Phase: vm.PhaseSSH})
		if err := n.startTopicSSH(ctx, topicID, preparation, false); err != nil {
			return err
		}
		return n.installGuestRelayTrust(ctx, topicID, preparation, cfg, report)
	}
	if !n.beginSandboxBoot(ctx, topicID, preparation) {
		return
	}
	if err := manager.Prepare(ctx, topicID, preparation.generation, cfg, checkout, token, beforeSetup, registryAuth, oauth, repoService, static, diagnostics.LogLevel, preparation.hubMCP, report); err != nil {
		if ctx.Err() != nil {
			return
		}
		n.failPrep(topicID, preparation, fmt.Sprintf("%v", err))
		return
	}
	if ctx.Err() != nil {
		return
	}

	// The identity of what booted, from the runtime rather than from the
	// name: a tag moves, a digest does not, and the hub records only the
	// latter. A VM the runtime cannot name the image of is not a finished
	// preparation — the evidence is the design's requirement, not a nicety.
	// The VM stays up behind that failure, like it does behind a harness
	// that will not start: a reset is the operator's way through, and a
	// restart's reconciliation finds an unmarked VM and says so.
	digest, err := manager.ImageDigest(ctx, cfg.ResolvedImage)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		n.failPrep(topicID, preparation, fmt.Sprintf("the VM is up, but the runtime cannot say which image it booted: %v", err))
		return
	}
	preparation.digest = digest

	// What the image says it is, from the guest itself: the node asked for a
	// version, and this is the version that answered. No answer is not a
	// failed preparation — a boot with no managed storage runs no contract
	// script — so the hub simply keeps whatever it holds.
	preparation.baseVersion = manager.GuestBaseVersion(topicID, preparation.generation)

	n.reportBuiltProvenance(built)

	n.finishPreparation(ctx, topicID, preparation)
}

// finishPreparation marks the prepared environment ready. Terminals are later,
// independent commands and none is opened here.
func (n *Node) finishPreparation(ctx context.Context, topicID string, preparation *sandboxPrep) {
	if ctx.Err() != nil {
		return
	}
	if !n.reportVaultNetwork(ctx, topicID, preparation) {
		return
	}
	n.markReady(topicID, preparation)
}

// settleCanceledPreparation is the deferred close of a preparation goroutine
// whose context was canceled. It removes the topic's VM — a canceled CreateSandbox may still
// have created its detached VM before noticing cancellation, so this delete
// closes that race even when the forget path's earlier delete found nothing.
// A preparation that ran to completion (or failed on its own terms) has a live
// context and this does nothing.
func (n *Node) settleCanceledPreparation(ctx context.Context, topicID string, preparation *sandboxPrep, manager SandboxManager, sentinels *oauthgrant.SentinelStore) {
	if ctx.Err() == nil {
		return
	}
	_ = n.cleanupSandbox(context.WithoutCancel(ctx), topicID, preparation.generation, manager, sentinels)
}

// commandSandboxConfig decodes the canonical execution document stamped by the
// hub. Schema validation, catalog application and layer composition belong to
// the hub; this decode is solely for the runtime's typed execution API.
func (n *Node) commandSandboxConfig(topicID string, preparation *sandboxPrep) (*sandbox.Config, bool) {
	if preparation.effective == nil {
		n.failPrep(topicID, preparation, "the hub supplied no effective sandbox configuration")
		return nil, false
	}
	cfg, err := sandbox.Decode(preparation.effective.YAML)
	if err != nil {
		n.failPrep(topicID, preparation, fmt.Sprintf("decode hub sandbox configuration: %v", err))
		return nil, false
	}
	// The declared harnesses are captured here; the declared image is set by
	// the preparation flow once the expressions are evaluated, because the
	// declaration's honest string form is the evaluated one.
	preparation.declaredHarnesses = slices.Clone(cfg.Harnesses)
	_, catalog, _, _, _, _, _ := n.sandboxManager()
	// Only a selected project needs a deployment-specific repository service.
	if preparation.project != (protocol.ProjectDescriptor{}) {
		catalog, err = catalog.ForProject(preparation.project)
		if err != nil {
			n.failPrep(topicID, preparation, fmt.Sprintf("select repository service: %v", err))
			return nil, false
		}
	} else {
		// Caller validation: checkout-relative declarations must not read the
		// node's current directory even if supplied in an invalid hub stamp.
		cfg.Build = nil
		cfg.Host.Expose = nil
		cfg.Env.Files = nil
		cfg.Secrets.Sources = nil
		cfg.Docker = sandbox.Docker{}
	}
	cfg.Project = preparation.project
	cfg.RepositorySource = preparation.repositorySource
	cfg.RestoreExecutionWarnings(catalog)
	cfg.ManagedStorage = preparation.managedStorage
	cfg.ManagedStorageRevision = preparation.managedRevision
	if preparation.repositorySource != nil {
		err := preparation.repositorySource.ValidateProject(preparation.project)
		// Validate source syntax without granting network access. Only project
		// network declarations and operator approvals authorize SSH egress.
		if err != nil {
			n.failPrep(topicID, preparation, fmt.Sprintf("invalid repository source: %v", err))
			return nil, false
		}
	}
	preparation.hubGeneration = preparation.effective.HubGeneration
	preparation.hubAllow = append(make([]string, 0, len(preparation.effective.HubAllow)), preparation.effective.HubAllow...)
	return cfg, true
}

func (n *Node) stampedProvenance(ctx context.Context, topicID, checkout string, preparation *sandboxPrep) protocol.TopicProvenance {
	report := protocol.TopicProvenance{TopicID: topicID, RuntimeConfigHash: preparation.effective.RuntimeConfigHash}
	// Ad-hoc sandboxes have no host checkout provenance to read.
	if preparation.project == (protocol.ProjectDescriptor{}) {
		return report
	}
	head, err := gitIn(ctx, checkout, "rev-parse", "HEAD")
	if err != nil {
		n.log().Warn("this build's checkout HEAD was not recorded", "topic", topicID, "error", err)
	} else {
		report.HostCommit = head
	}
	return report
}

// composeStaticSecrets reads the project's declared environment and its own
// secrets out of the host checkout, and shapes the secrets into the
// wire-substituted entries a VM boot registers — SBX-04's loading half and
// SBX-09's static values.
//
// The environment is read here too, and thrown away: opening a terminal composes
// it again from the same files, and reading it now is what turns a missing
// required env file into a named preparation failure rather than a terminal that
// will not open much later, when the operator is looking somewhere else.
//
// A value in a source that nobody declared is warned about and withheld,
// exactly as SBX-04 says — by name, never by value, and never as a failure. A
// declared name with no value is the failure, and LoadSecrets names it.
//
// The names `integrations.secrets` declares are not in the checkout at all:
// the hub mints them against an approved identity, and this is where that
// happens, before the boot registers anything. It happens here and not later
// because the runtime only serves a secret the boot registered — a value that
// arrives after the VM is up is not live in it — so a selected injection that
// will not mint fails the preparation naming it, rather than booting a topic
// whose placeholder stands for nothing. The caller has already narrowed the
// config to the selected injections and hands over the approvals it read,
// because that narrowing has to happen before the grants are composed.
func (n *Node) composeStaticSecrets(
	ctx context.Context, topicID string, cfg *sandbox.Config, checkout string,
	approved map[string]vault.Grant, epoch uint64, preparation *sandboxPrep,
) ([]*vm.StaticSecret, bool) {
	if _, err := cfg.LoadEnv(checkout); err != nil {
		n.failPrep(topicID, preparation, fmt.Sprintf("the declared environment could not be read: %v", err))
		return nil, false
	}

	values, undeclared, err := cfg.LoadSecrets(checkout)
	if err != nil {
		n.failPrep(topicID, preparation, fmt.Sprintf("the declared secrets could not be read: %v", err))
		return nil, false
	}
	// SBX-04.9's warning half, and the withheld-login half beside it. The names
	// — never the values — go three places that all reach somebody: this
	// machine's log, the operation's output tail, and the durable lifecycle
	// record every client already reads. The set is recomputed from the config
	// on every preparation, so it replaces the last one rather than adding to
	// it, and fixing the project clears it.
	//
	// Both halves are assembled here because the lifecycle set is replaced
	// rather than added to, so it has to be written once. A withheld login is
	// this function's business anyway: it is a project secret of the kind
	// composed here that took the host, and the line says which one.
	warnings := append(withheldLoginWarnings(cfg.WithheldLogins), undeclaredWarnings(undeclared)...)
	n.warnLifecycle(topicID, warnings)
	for _, login := range cfg.WithheldLogins {
		n.log().Warn("a harness login was not brokered: this project claims the host with a secret of its own",
			"topic", topicID, "service", login.Service, "host", login.Host, "secret_name", login.Claim)
	}
	if len(undeclared) > 0 {
		n.log().Warn("secret values in this project's sources are not declared in secrets.allow, so they were not injected",
			"topic", topicID, "names", strings.Join(undeclared, ", "))
	}
	for _, warning := range warnings {
		n.writeDiagnostic(preparation, warning)
	}

	if !n.mintSelectedSecrets(ctx, topicID, cfg, values, approved, epoch, preparation) {
		return nil, false
	}
	// What this boot registers as minted, recorded on the sandbox so the sweep
	// after a node restart reads a fact rather than inferring one from the
	// hub's approvals — which may name a secret the project has since stopped
	// declaring, and which this VM therefore never registered.
	cfg.MintedSecretNames = cfg.MintedSecrets()

	secrets, err := vm.NewStaticSecrets(topicID, cfg.Secrets.Allow, values)
	if err != nil {
		n.failPrep(topicID, preparation, fmt.Sprintf("the declared secrets could not be prepared: %v", err))
		return nil, false
	}
	return secrets, true
}

// withheldLoginWarnings is what an operator reads when a harness login was not
// brokered because their own secret claims its host. Not a failure and not a
// silence: the project outranks the harness default deliberately, and this is
// the sentence that says the choice was made and by what. It names the secret
// by its variable name, never its value, for the reason undeclaredWarnings
// below gives.
func withheldLoginWarnings(withheld []sandbox.WithheldLogin) []string {
	warnings := make([]string, 0, len(withheld))
	for _, login := range withheld {
		warnings = append(warnings, fmt.Sprintf(
			"%s login not brokered: the project claims %s with its own secret (%s)",
			login.Service, login.Host, login.Claim,
		))
	}
	if len(warnings) == 0 {
		return nil
	}

	return warnings
}

// undeclaredWarnings is one operator-facing sentence per undeclared value: the
// variable's name, where it was found, and what the node did about it. Never
// the value — a warning that quoted one would put a secret in the hub's
// database and on every client that reads the record.
func undeclaredWarnings(undeclared []string) []string {
	warnings := make([]string, 0, len(undeclared))
	for _, name := range undeclared {
		warnings = append(warnings, fmt.Sprintf(
			"%s is in this project's secret sources but not in secrets.allow, so it was not injected",
			name,
		))
	}
	if len(warnings) == 0 {
		return nil
	}

	return warnings
}

// topicGuestEnv reads the hub's last stamped declaration from the preparation
// and reads only its referenced environment files from the checkout. A node
// restart restores the declaration through the lifecycle query before spawning.
//
// No secret value is read here. A spawn needs the sentinels the guest holds,
// and the values behind them are the runtime's, registered at boot.
func (n *Node) topicGuestEnv(topicID, checkout string) (map[string]string, error) {
	n.prepMu.Lock()
	preparation := n.prep[topicID]
	var effective *protocol.EffectiveSandboxConfig
	if preparation != nil {
		effective = preparation.effective
	}
	n.prepMu.Unlock()
	return n.guestEnvFromStamp(topicID, checkout, effective)
}

// guestEnvFromStamp composes one launch's environment from its accepted command
// stamp, or a commandless path's prepared stamp. Only referenced env files are
// read from the checkout; the project config is never re-read here.
func (n *Node) guestEnvFromStamp(topicID, checkout string, effective *protocol.EffectiveSandboxConfig) (map[string]string, error) {
	if effective == nil {
		return nil, errors.New("the hub has not stamped this topic's sandbox configuration")
	}
	cfg, err := sandbox.Decode(effective.YAML)
	if err != nil {
		return nil, fmt.Errorf("decode stamped sandbox config: %w", err)
	}
	_, catalog, _, _, _, _, _ := n.sandboxManager()
	// One variable per injection this VM actually holds. A declared name the
	// operator did not select was never registered by the boot, and neither was
	// one selected after it, so neither gets a placeholder that stands for
	// nothing. Read from this node, never from the hub: opening a terminal does
	// not depend on the hub being reachable.
	n.prepMu.Lock()
	if preparation := n.prep[topicID]; preparation != nil {
		cfg.Project = preparation.project
	}
	n.prepMu.Unlock()
	// Caller validation: project launches need their recorded host checkout;
	// ad-hoc launches compose only inline values without reading host files.
	if checkout == "" && cfg.Project != (protocol.ProjectDescriptor{}) {
		return nil, errors.New("this topic's host checkout is gone, so the environment its project declares cannot be read — restore the checkout, or Destroy & recreate the topic")
	}
	if declared := cfg.MintedSecrets(); len(declared) > 0 {
		registered, err := n.registeredInjections(topicID, declared)
		if err != nil {
			return nil, err
		}
		cfg.KeepMintedSecrets(registered, catalog)
	}
	env, err := vm.TopicGuestEnv(topicID, cfg, checkout)
	if err != nil {
		return nil, fmt.Errorf("the declared environment could not be read: %w", err)
	}
	// This reserved bearer travels in the wrapper's process environment, never
	// in the declared --env arguments.
	delete(env, VaultTokenEnv)
	delete(env, MCPTokenEnv)
	return env, nil
}

// composeGrants walks the config's granted services and shapes what a VM boot
// takes for them: their network-only support hosts, one OAuth grant per
// selected OAuth service, and the repo service when it is listed.
//
// One grant per service, in the order the project listed them: each carries its
// own sentinels — the sentinel store is keyed on topic and service — its own
// broker grant id, its own inject hosts and token endpoint, and its own seeds.
// The runtime holds a list, so a project that selects two providers gets two
// grants that know nothing about each other.
func (n *Node) composeGrants(ctx context.Context, topicID string, cfg *sandbox.Config, catalog *sandbox.Catalog, sentinels *oauthgrant.SentinelStore, brokerSocket string, preparation *sandboxPrep) (oauth []sandbox.OAuthGrant, repoService *sandbox.StaticService, ok bool) {
	var err error
	// Ad-hoc sandboxes use the shared harness catalog, not a project service.
	if preparation.project != (protocol.ProjectDescriptor{}) {
		catalog, err = catalog.ForProject(preparation.project)
		if err != nil {
			n.failPrep(topicID, preparation, err.Error())
			return nil, nil, false
		}
	}
	if preparation.claudeDesktop {
		// The topic's Claude Desktop switch: ordinary egress with no
		// credential, independent of any login a declared harness brings. A
		// host a login also opens collapses into one rule in the policy, and
		// the login's grant still substitutes toward it.
		hosts, err := catalog.ClaudeDesktopHosts()
		if err != nil {
			n.failPrep(topicID, preparation, err.Error())
			return nil, nil, false
		}
		cfg.Network.Allow = append(cfg.Network.Allow, hosts...)
	}
	grants := n.oauthGrantStore()
	for _, name := range cfg.Secrets.Services {
		// The config was validated against this catalog, so the name resolves
		// and the entry is static or OAuth, never neither — a refused entry
		// failed the config check with its reason before any of this ran.
		service, found := catalog.Services[name]
		// Caller validation: a stamped service must exist in this selected
		// deployment's catalog. In particular, ad-hoc and GitHub topics cannot
		// acquire the synthesized GitLab repository service.
		if !found {
			n.failPrep(topicID, preparation, fmt.Sprintf("sandbox service %q is not configured for the selected project", name))
			return nil, nil, false
		}
		// Support hosts are ordinary egress. They join the project's allowlist
		// only because this service was selected, but never join either secret
		// type's inject destinations.
		cfg.Network.Allow = append(cfg.Network.Allow, service.Network.Allow...)
		if service.Static != nil {
			// The repo service is the static entry whose value the node holds:
			// the per-repo PAT the hub already delivers for the clone, so the
			// grant travels as the catalog entry's own data and Prepare pairs
			// it with that token. Every other static entry reads its value from
			// the project's `secrets.sources`, and Parse folded it into
			// `secrets.allow` — so composeStaticSecrets is what gives it its
			// value, its guest placeholder and its egress, and what fails the
			// preparation by name when the operator provisioned nothing.
			if sandbox.IsRepoService(name) {
				// Credential authority: a project PAT cannot authenticate another provider.
				if name != string(preparation.project.Provider) {
					n.failPrep(topicID, preparation, fmt.Sprintf("the %s service requires a selected %s project credential", name, name))
					return nil, nil, false
				}
				grant := *service.Static
				repoService = &grant
			}
			continue
		}
		if service.OAuth.Source == nil && service.OAuth.OpenCode == nil {
			n.failPrep(topicID, preparation, fmt.Sprintf("the %s OAuth service has no authoritative source", name))
			return nil, nil, false
		}
		if sentinels == nil || brokerSocket == "" {
			n.failPrep(topicID, preparation, "OAuth support is not available on this node")
			return nil, nil, false
		}
		// Everything a boot makes of a catalog entry is oauthgrant.Compose:
		// the sentinel shape's reading of the host document, the sentinels, the
		// broker grant id and the expiry the seeds carry. It is a package the
		// fork suite can reach, so the guest it boots is configured by this code
		// rather than by a second spelling of it.
		var grant sandbox.OAuthGrant
		var err error
		if service.OAuth.OpenCode != nil {
			if grants == nil {
				n.failPrep(topicID, preparation, "OpenCode credential storage is not available on this node")
				return nil, nil, false
			}
			var brokered bool
			grant, brokered, err = grants.PrepareOpenCode(ctx, protocol.TopicResourceIdentity(topicID, preparation.generation), name, *service.OAuth, sentinels, brokerSocket)
			// The node host has no OpenCode (IDL 0111): the login is not
			// brokered, and the guest's OpenCode logs in by hand. Its provider's
			// inject domains and flow endpoints are opened as ordinary egress,
			// the hosts the grant would have opened, so that login reaches them.
			if err == nil && !brokered {
				cfg.Network.Allow = append(cfg.Network.Allow, openCodeLoginHosts(*service.OAuth)...)
				continue
			}
		} else {
			grant, err = oauthgrant.Compose(
				ctx,
				protocol.TopicResourceIdentity(topicID, preparation.generation), name,
				*service.OAuth, grants, sentinels, brokerSocket,
			)
		}
		if err != nil {
			n.failPrep(topicID, preparation, err.Error())
			return nil, nil, false
		}
		if ctx.Err() != nil {
			return nil, nil, false
		}
		oauth = append(oauth, grant)
	}
	return oauth, repoService, true
}

// openCodeLoginHosts is the egress an unbrokered OpenCode login needs: the
// service's inject domains and the hosts of its flow endpoints, as
// vm.networkPolicy opens them for a grant.
func openCodeLoginHosts(oauth sandbox.OAuthService) []string {
	hosts := make([]string, 0, len(oauth.Inject))
	for _, inject := range oauth.Inject {
		hosts = append(hosts, inject.Domain)
	}
	for _, endpoint := range oauth.Endpoints() {
		// Caller validation: the catalog validated every endpoint as an HTTPS URL.
		if parsed, err := url.Parse(endpoint); err == nil {
			hosts = append(hosts, parsed.Host)
		}
	}
	return hosts
}

// allowGuestListener prepends the node's own baseline allow, first in the
// composition: without it the VM's default-deny egress drops every report and
// signature the guest sends back, so the guest-facing listener would be
// reachable by routing yet unreachable by policy. The address is the runtime's
// host alias on a high port, which the runtime answers itself, so no outside DNS
// and no TLS interception are in the way — reports ride plain HTTP to a host the
// firewall was told to allow.
func (n *Node) allowGuestListener(cfg *sandbox.Config) {
	if host := guestListenerAllow(n.guestEndpointURL()); host != "" {
		cfg.Network.Allow = append([]string{host}, cfg.Network.Allow...)
	}
}

// fetchCloneToken asks the hub for the topic's per-repo PAT, failing the
// preparation with the operator's fix when the hub holds none. The token never
// rests on this node beyond the value this returns, is deliberately not
// logged, and the failures name the repo, not the token.
func (n *Node) fetchCloneToken(ctx context.Context, topicID string, clone CloneCredentials, preparation *sandboxPrep) (string, bool) {
	// No project means no clone and no repository credential request.
	if preparation.project == (protocol.ProjectDescriptor{}) {
		return "", true
	}
	cred, err := n.cloneCredential(ctx, topicID, clone)
	if err != nil {
		if ctx.Err() != nil {
			return "", false
		}
		n.failPrep(topicID, preparation, "could not fetch the repository credential from the hub")
		return "", false
	}
	if !cred.Present || cred.Token == "" {
		// No valid PAT stored: the strict doctrine's fail-fast. Named so the
		// operator knows the repo and the fix.
		n.failPrep(topicID, preparation, fmt.Sprintf("no credential stored for %s — add a PAT under Projects", cred.Repo))
		return "", false
	}
	// Credential authority: the hub receipt must describe this preparation's
	// selected project, including deployment and any known upstream identity.
	if cred.Project.Validate() != nil || cred.Project.Provider != preparation.project.Provider || cred.Project.Instance != preparation.project.Instance || !preparation.project.SameNamespace(cred.Project.Namespace) ||
		preparation.project.UpstreamID != nil && (cred.Project.UpstreamID == nil || *cred.Project.UpstreamID != *preparation.project.UpstreamID) ||
		cred.Source == nil || cred.Source.ValidateProject(cred.Project) != nil {
		n.failPrep(topicID, preparation, "the repository credential does not match the selected project")
		return "", false
	}
	return cred.Token, true
}

// cloneCredential asks the hub for a topic's clone credential. A node with a
// manager but no fetcher is a wiring mistake rather than a state to reach: the
// two are set together, so the guard names what is missing and stops.
func (n *Node) cloneCredential(ctx context.Context, topicID string, clone CloneCredentials) (CloneCredential, error) {
	if clone == nil {
		return CloneCredential{}, errors.New("sandbox support is on but no clone-credential source is wired")
	}

	return clone(ctx, topicID)
}

// guestListenerAllow turns the guest-reachable endpoint URL into the egress
// allowlist entry that lets a VM reach it: `host:port`, which the firewall reads
// as one destination on one port. An empty or unparseable endpoint yields the
// empty string — a node with no guest listener adds no rule, rather than a
// malformed one. The scheme is dropped: the allowlist matches on host and port,
// and the endpoint's http is not part of either.
func guestListenerAllow(endpoint string) string {
	if endpoint == "" {
		return ""
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host
}

// guestArgvIn returns the argv to spawn for a terminal in this topic: the
// guest PTY wrapper around the program when the topic's VM is running, and an
// error when it is not — a topic whose VM is down is refused, never a silent
// spawn on the host. guestCwd is the working directory inside the guest.
// checkout is the topic's host checkout, which the topic's declared
// environment is composed from; empty is a spawn with no host directory behind
// it. guestEnv is the hub's guest environment, composed after the declared one.
func (n *Node) guestArgvIn(topicID string, generation uint64, argv []string, guestCwd, checkout string, guestEnv map[string]string) ([]string, error) {
	manager, _, _, _, _, _, _ := n.sandboxManager()
	if manager == nil {
		return nil, fmt.Errorf("%w: the sandbox for this topic is not ready", ErrInvalid)
	}
	declared, err := n.guestLaunchEnv(topicID, generation, checkout, guestEnv)
	if err != nil {
		return nil, err
	}
	wrapped, ok := manager.GuestArgv(topicID, generation, argv, guestCwd, n.guestEndpointURL(), declared)
	if !ok {
		return nil, fmt.Errorf("%w: the sandbox for this topic is not ready", ErrInvalid)
	}
	return wrapped, nil
}

// guestLaunchEnv is the topic environment a guest launch carries below the
// node-owned variables (vm.GuestEnv): the declared environment, then the hub's
// guest environment, then inline OpenCode settings. A terminal hands it to the
// guest wrapper; an SSH session gets it through the guest sshd's session file.
func (n *Node) guestLaunchEnv(topicID string, generation uint64, checkout string, guestEnv map[string]string) (map[string]string, error) {
	declared, err := n.topicGuestEnv(topicID, checkout)
	if err != nil {
		// The environment the topic declared is part of what a terminal in it
		// is; starting one without it would be a shell that behaves
		// differently with nothing on screen to say why.
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	maps.Copy(declared, guestEnv)
	if err := n.openCodeGuestLaunchEnvironment(topicID, generation, declared); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return declared, nil
}

// Compose inline native settings after the hub's guest environment, using only
// the grants this generation was prepared with: the accepted service selection
// less every OAuth service that holds no sentinels for the generation. An
// OpenCode service skipped because the node host has no OpenCode (IDL 0111)
// holds none, so the inline document agrees with the prepared global one.
// Launch never selects or rebinds host credentials.
func (n *Node) openCodeGuestLaunchEnvironment(topicID string, generation uint64, env map[string]string) error {
	if env["OPENCODE_CONFIG_CONTENT"] == "" {
		return nil // No inline document can override the prepared guest configuration.
	}
	var effective *protocol.EffectiveSandboxConfig
	n.prepMu.Lock()
	if p := n.prep[topicID]; p != nil && p.generation == generation {
		effective = p.effective
	}
	n.prepMu.Unlock()
	if effective == nil {
		return errors.New("the hub has not stamped this topic's sandbox configuration")
	}
	cfg, err := sandbox.Decode(effective.YAML)
	if err != nil {
		return fmt.Errorf("decode stamped sandbox config: %w", err)
	}
	// A topic that does not declare opencode has no OpenCode prepared in its
	// guest (ADR 0062), so the operator's inline document is passed unchanged.
	if !vm.OpenCodeWork(cfg.Harnesses) {
		return nil
	}
	_, catalog, sentinels, _, _, _, _ := n.sandboxManager()
	// Preparation mints sentinels for every grant it composes and for nothing
	// it skips, so the sentinel store records which grants this boot carries.
	prepared := map[string]bool{}
	if sentinels != nil {
		ids, err := sentinels.GrantIDs()
		if err != nil {
			return fmt.Errorf("read prepared OAuth grants: %w", err)
		}
		for _, id := range ids {
			prepared[id] = true
		}
	}
	identity := protocol.TopicResourceIdentity(topicID, generation)
	var grants []sandbox.OAuthGrant
	for _, name := range cfg.Secrets.Services {
		// Caller validation: a stamped service must still resolve in the node catalog.
		if catalog == nil {
			return errors.New("sandbox service catalog is unavailable")
		}
		service, ok := catalog.Services[name]
		if !ok {
			return fmt.Errorf("sandbox service %s is unavailable", name)
		}
		if service.OAuth != nil && prepared[sandbox.GrantID(identity, name)] {
			grants = append(grants, sandbox.OAuthGrant{OAuth: *service.OAuth})
		}
	}
	entries := make([]string, 0, len(env))
	for name, value := range env {
		entries = append(entries, name+"="+value)
	}
	configured, err := vm.OpenCodeGuestEnvironment(entries, grants)
	if err != nil {
		return fmt.Errorf("configure OpenCode guest environment: %w", err)
	}
	for _, entry := range configured {
		name, value, _ := strings.Cut(entry, "=")
		if name == "OPENCODE_CONFIG_CONTENT" {
			env[name] = value
		}
	}
	return nil
}

// registryCredential asks the hub for a topic's registry credential. Like
// the other fetchers, a manager without one is a wiring mistake rather than a
// state to reach: they are set together, so the guard names what is missing and
// stops.
func (n *Node) registryCredential(ctx context.Context, topicID, operationID, host string, cfg *sandbox.Config, registry RegistryCredentials) (RegistryCredential, error) {
	if registry == nil {
		return RegistryCredential{}, errors.New("sandbox support is on but no registry-credential source is wired")
	}

	requireVault, err := registryRequiresVault(cfg, host)
	if err != nil {
		return RegistryCredential{}, err
	}
	return registry(ctx, topicID, operationID, host, requireVault)
}

// Config can only restrict credential delivery; it never approves an identity.
// Match the same canonical exact authority hubd uses, including explicit ports.
func registryRequiresVault(cfg *sandbox.Config, host string) (bool, error) {
	// Requested Docker authorities also include static IP/localhost registries.
	// Normalize case and numeric ports without treating them as cloud mappings.
	authority := strings.ToLower(host)
	if hostname, port := vault.SplitDestination(authority); port != "" {
		authority = hostname + ":" + strings.TrimLeft(port, "0")
	}
	// Docker Hub's several names are the one authority a mapping is written
	// under, on this side of the comparison as on the configured one.
	authority = vault.CanonicalRegistryHost(authority)
	required := false
	for _, mapping := range cfg.Integrations.Registries {
		configured, err := vault.ExactGrantHost(mapping.Host)
		if err != nil { // An invalid caller configuration cannot downgrade to static auth.
			return false, fmt.Errorf("validate configured vault registry %q: %w", mapping.Host, err)
		}
		if configured == authority {
			required = true
		}
	}
	return required, nil
}

// buildProjectImage runs the declared build through the node's host-Docker
// pipeline and points cfg.ResolvedImage at the result. False means the
// preparation is already marked failed with the cause — BuildKit's or the
// importer's own words, which the design leaves unredacted on this path.
//
// Two phases. The first builds the project's context with no export at all
// and answers the digest of what it builds; the second — only when the
// runtime's cache does not already hold that digest — exports the build and
// imports its staged archive into the cache. An unchanged project
// therefore costs its builder's cache lookup without an archive transfer.
// On a miss the sole export's actual digest determines
// the reference; inspection must verify it before publishing a claim or booting.
func (n *Node) buildProjectImage(ctx context.Context, manager SandboxManager, topicID, checkout string, cfg *sandbox.Config, buildArgs map[string]string, registry RegistryCredentials, preparation *sandboxPrep) bool {
	key, err := preparation.project.BuilderKey()
	if err != nil {
		n.failPrep(topicID, preparation, err.Error())
		return false
	}
	n.mu.Lock()
	builder := n.projectImages
	index := n.builtImages
	n.mu.Unlock()
	if builder == nil {
		n.failPrep(topicID, preparation, "this node cannot build a project Dockerfile: no host Docker builder is configured")
		return false
	}
	if index == nil {
		n.failPrep(topicID, preparation, "this node cannot build a project Dockerfile: no built-image index is wired")
		return false
	}

	var companion *protocol.SandboxDockerfile
	if preparation.effective != nil {
		companion = preparation.effective.Dockerfile
	}
	recipe, err := selectedRecipe(checkout, cfg, companion)
	if err != nil {
		n.failPrep(topicID, preparation, fmt.Sprintf("reading the project's Dockerfile: %v", err))
		return false
	}

	// Hubd exclusively selects approved cloud mappings over static
	// credentials and issues those build tokens for one hour, covering the
	// bounded twenty-minute build.
	hosts := projectimage.BaseHosts(recipe, buildArgs)
	// A cancelled build must not borrow a newer operation's authority.
	// Capture now; never consult current lifecycle custody in the deferred source.
	operationID := preparation.vaultOperationID
	resolve := func(ctx context.Context) ([]dockerbuild.Auth, error) {
		auths := []dockerbuild.Auth{}
		for _, host := range hosts {
			cred, err := n.registryCredential(ctx, topicID, operationID, host, cfg, registry)
			if err != nil {
				return nil, fmt.Errorf("could not fetch the registry credential for %s from the hub", host)
			}
			if cred.Present {
				auths = append(auths, dockerbuild.Auth{Host: host, Username: cred.Username, Token: cred.Token, ExpiresAt: cred.ExpiresAt})
			}
		}
		return auths, nil
	}
	// Both phases are one build, so they get one set of credentials: asking
	// twice would mint a second short-lived token for a pull the first phase
	// already resolved, and the two phases could then disagree about which
	// identity built the image.
	var once sync.Once
	var resolved []dockerbuild.Auth
	var resolveErr error
	authSource := func(ctx context.Context) ([]dockerbuild.Auth, error) {
		once.Do(func() { resolved, resolveErr = resolve(ctx) })
		return resolved, resolveErr
	}

	// The dialog's first step, the image: the build is how this project's
	// image comes to be, and its output is the step's running detail.
	progress := func(line string) {
		n.setPrepPhase(topicID, preparation, protocol.PhasePreparingImage, "building the image", line)
		n.writeDiagnostic(preparation, line)
	}
	n.setPrepPhase(topicID, preparation, protocol.PhasePreparingImage, "building the image", "")

	request := projectimage.Request{
		// Instance and upstream identity separate same-named repositories;
		// the readable name changes the cache key on an accepted rename.
		Project:    key,
		Checkout:   checkout,
		Dockerfile: cfg.Build.Dockerfile,
		Exclusions: forcedExclusions(cfg),
		AuthSource: authSource,
		Args:       buildArgs,
		Target:     cfg.Build.Target,
		Progress:   progress,
	}
	if companion != nil {
		request.DockerfileBytes = recipe
	}
	built, err := builder.Digest(ctx, request)
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		n.failPrep(topicID, preparation, err.Error())
		return false
	}

	ref, cached, err := n.prepareBuiltImage(ctx, manager, index, builder, topicID, request, built)
	if err != nil {
		// Cancellation still records diagnostics, including cleanup failures,
		// without changing a superseding preparation's status.
		n.writeDiagnostic(preparation, err.Error())
		if ctx.Err() == nil {
			n.failPrep(topicID, preparation, err.Error())
		} else {
			n.log().Error("project image preparation cancelled", "topic", topicID, "error", err)
		}
		return false
	}
	n.log().Info("project image ready", "topic", topicID, "image", ref, "cached", cached)
	cfg.ResolvedImage = ref
	return true
}

// prepareBuiltImage holds digest custody from inspection through publication,
// including failed-import cleanup. Export holds only the project builder lock,
// so different projects can build concurrently even if their output is equal.
func (n *Node) prepareBuiltImage(ctx context.Context, manager SandboxManager, index *builtimage.Index, builder ProjectImages, topic string, request projectimage.Request, probe string) (ref string, cached bool, err error) {
	unlock, err := index.Lock(ctx, probe)
	if err != nil {
		return "", false, fmt.Errorf("acquire project image %s: %w", probe, err)
	}
	ref, cached, err = verifiedBuiltImage(ctx, manager, index, probe, request.Progress)
	if err == nil && cached {
		err = ctx.Err()
		if err == nil { // Cancelled preparations must not publish new custody.
			err = index.Add(topic, probe, ref)
		}
	}
	unlock()
	if err != nil || cached {
		if err != nil {
			return ref, cached, fmt.Errorf("claim cached project image %s: %w", probe, err)
		}
		return ref, cached, nil
	}
	archive, err := builder.Export(ctx, request)
	if err != nil {
		return "", false, fmt.Errorf("export project image: %w", err)
	}
	defer func() { err = errors.Join(err, archive.Close()) }()
	if archive.Digest != probe { // The probe is only a hint; never re-export to reproduce it.
		request.Progress(fmt.Sprintf("the build exported %s where it reported %s; using the exported image", archive.Digest, probe))
	}
	unlock, err = index.Lock(ctx, archive.Digest)
	if err != nil {
		return "", false, fmt.Errorf("acquire exported project image %s: %w", archive.Digest, err)
	}
	defer unlock()
	ref, cached, err = verifiedBuiltImage(ctx, manager, index, archive.Digest, request.Progress)
	if err != nil {
		return "", false, err
	}
	if !cached {
		ref = vm.BuiltImageRef(archive.Digest)
		// Existing claims survive a failed repair. Only an unclaimed import is
		// disposable, under this same digest lock until cleanup has completed.
		var claimed bool
		_, claimed, err = index.Holds(archive.Digest)
		if err != nil {
			return "", false, fmt.Errorf("read exported project image claim: %w", err)
		}
		defer func() {
			if err != nil && !claimed { // No other claimant or importer can adopt it while locked.
				if cleanupErr := manager.RemoveImage(context.WithoutCancel(ctx), ref, true); cleanupErr != nil {
					err = errors.Join(err, fmt.Errorf("remove failed project image %s: %w", ref, cleanupErr))
				}
			}
		}()
		if err = builder.Import(ctx, ref, archive.Path, request.Progress); err != nil {
			return ref, false, fmt.Errorf("import project image %s: %w", ref, err)
		}
		var actual string
		actual, err = manager.ImageDigest(ctx, ref)
		if err != nil {
			return ref, false, fmt.Errorf("inspect imported project image %s: %w", ref, err)
		}
		if actual != archive.Digest { // Runtime bytes must match the completed export before any claim or boot.
			return ref, false, fmt.Errorf("imported project image %s holds %s, want %s", ref, actual, archive.Digest)
		}
	}
	if err = ctx.Err(); err != nil { // Cancellation cannot publish an unbootable stale preparation's claim.
		return ref, cached, fmt.Errorf("claim exported project image: %w", err)
	}
	if err = index.Add(topic, archive.Digest, ref); err != nil {
		return ref, cached, fmt.Errorf("claim exported project image %s: %w", archive.Digest, err)
	}
	return ref, cached, nil
}

// An index entry is only a candidate: external runtime pruning or replacement
// requires a repair, never a boot based solely on persisted metadata.
func verifiedBuiltImage(ctx context.Context, manager SandboxManager, index *builtimage.Index, digest string, progress func(string)) (string, bool, error) {
	ref, recorded, err := index.Holds(digest)
	if err != nil {
		return ref, false, fmt.Errorf("read project image claim: %w", err)
	}
	if !recorded { // Only a recorded and runtime-verified image can skip import.
		return ref, false, nil
	}
	actual, inspectErr := manager.ImageDigest(ctx, ref)
	if ctx.Err() != nil { // Cancellation must not trigger an export or repair.
		return "", false, fmt.Errorf("inspect cached project image: %w", ctx.Err())
	}
	// Cache repair must retain the failed verification in operation output.
	if inspectErr != nil {
		progress(fmt.Sprintf("could not inspect recorded project image %s: %v", ref, inspectErr))
	} else if actual != digest {
		progress(fmt.Sprintf("recorded project image %s holds %s, want %s", ref, actual, digest))
	}
	return ref, inspectErr == nil && actual == digest, nil
}

// releaseBuiltImages drops a deleted topic's claim on the project images it
// built, and takes out of the runtime's cache every image no other topic
// wants. A node that never built one has no index and nothing to release.
func (n *Node) releaseBuiltImages(ctx context.Context, topicID string, manager SandboxManager) {
	n.mu.Lock()
	index := n.builtImages
	n.mu.Unlock()
	if index == nil || manager == nil {
		return
	}
	err := index.Release(ctx, topicID, func(ref string) error {
		// Forced: the topic's VM was deleted before releasing its last claim.
		return manager.RemoveImage(ctx, ref, true)
	})
	if err != nil {
		n.log().Error("releasing a deleted topic's project images", "topic", topicID, "error", err)
	}
	// The image releases before the digest-keyed cache loaded under this
	// topic's own name. Nothing in the index knows it — it was loaded by a
	// node that had no index — and nothing else will ever remove it, so the
	// topic that owned it takes it along. Removing a reference the runtime
	// does not have succeeds, so a topic that never had one pays a lookup.
	// This goes when no node in the fleet has run a release older than the
	// one that introduced the index.
	ref := vm.PreviousTopicImageRef(topicID)
	// Forced: the VM that booted it was deleted before this ran.
	if err := manager.RemoveImage(ctx, ref, true); err != nil {
		n.log().Error("unreferenced project image could not be removed from the runtime cache",
			"topic", topicID, "image", ref, "error", err)
	}
}

// manifestAuth is the registry credential in the shape the manifest check
// takes, from the shape the VM's pull takes; nil stays nil, which is an
// unauthenticated ask.
func manifestAuth(auth *vm.RegistryAuth) *dockerbuild.Auth {
	if auth == nil {
		return nil
	}
	return &dockerbuild.Auth{Username: auth.Username, Token: auth.Password}
}

func (n *Node) fetchSandboxDiagnostics(
	ctx context.Context,
	fetch SandboxDiagnostics,
	topicID string,
	preparation *sandboxPrep,
) (protocol.SandboxDiagnostics, bool) {
	if fetch == nil {
		n.failPrep(topicID, preparation, "sandbox diagnostics are not connected to the hub")
		return protocol.SandboxDiagnostics{}, false
	}
	diagnostics, err := fetch(ctx)
	if err != nil {
		if ctx.Err() == nil {
			n.failPrep(topicID, preparation, "could not fetch the sandbox diagnostics settings from the hub")
		}
		return protocol.SandboxDiagnostics{}, false
	}
	if !diagnostics.LogLevel.Valid() {
		n.failPrep(topicID, preparation, fmt.Sprintf("the hub returned an unknown sandbox log level %q", diagnostics.LogLevel))
		return protocol.SandboxDiagnostics{}, false
	}
	return diagnostics, true
}

// instrumentPreparation starts sampling the topic's sandbox for this
// preparation when the hub turned instrumentation on, and returns what records
// the preparation's end. A node that cannot sample says so in the operation's
// output and prepares the sandbox regardless.
func (n *Node) instrumentPreparation(topicID string, preparation *sandboxPrep, on bool) func() {
	instrumentation := n.sandboxInstrumentation()
	name := protocol.SandboxResourceIdentity(topicID, preparation.generation)
	if !on {
		// A restart keeps the sandbox's name, and an earlier instrumented
		// preparation may still be sampling it.
		if instrumentation != nil {
			instrumentation.Stop(name)
		}
		return func() {}
	}
	if instrumentation == nil {
		n.writeDiagnostic(preparation, "Sandbox instrumentation is not available on this node; preparing without it")
		return func() {}
	}
	instrumentation.Begin(name)
	return func() {
		// How the preparation ended. Each operation has its own sandboxPrep,
		// so a recorded failure is this one's, even when a failed restart
		// left the earlier VM ready or stopped. One still preparing returned
		// without a result, which is a cancellation; one no longer in the
		// table was replaced by a newer operation or a deletion.
		outcome := "superseded"
		n.prepMu.Lock()
		if p, ok := n.prep[topicID]; ok && p == preparation {
			switch {
			case p.failure != "":
				outcome = "failed"
			case p.status == prepPreparing:
				outcome = "cancelled"
			default:
				outcome = string(p.status)
			}
		}
		n.prepMu.Unlock()
		instrumentation.End(name, outcome)
	}
}

// cleanupSandbox removes all node-side resources for a topic. It is idempotent:
// the forget path and a canceled preparation both call it because only the latter
// is guaranteed to run after a VM creation that raced the first deletion.
//
// It answers with failures to remove the VM or retire credential custody.
// Every caller logs it; the startup reap (ReapUnclaimedSandboxes) also
// needs it as a value, because a resource that would not go away is what its
// report to the operator is for — a machine still holding what nothing claims
// is the thing that has to be named rather than counted as reaped. The
// credential custody remains retryable until sentinel deletion succeeds.
func (n *Node) cleanupSandbox(ctx context.Context, topicID string, generation uint64, manager SandboxManager, sentinels *oauthgrant.SentinelStore) error {
	n.prepMu.Lock()
	if p := n.prep[topicID]; p != nil && p.generation == generation {
		// Local resource destruction invalidates this generation's guest bearer.
		p.vaultCredential = ""
		p.mcpCredential = ""
	}
	n.prepMu.Unlock()
	// Retire SSH authority before the VM. Unknown exec cleanup remains accounted
	// for until a confirmed deletion of that exact VM settles it.
	identity := protocol.TopicResourceIdentity(topicID, generation)
	sshErr := n.retireSSH(ctx, identity)

	// The prepared mark describes a VM that is being taken away, so it goes
	// with it — a topic id is reusable and a stale mark would call the next
	// VM under that id finished.
	n.clearPrepared(topicID, generation)

	// The operation output describes work on that VM; it goes too, and a
	// producer still writing is cut off.
	if store := n.OperationOutput(); store != nil {
		if err := store.Remove(identity); err != nil {
			n.log().Error("removing a deleted topic's operation output", "topic", topicID, "error", err)
		}
	}

	// The secrets the topic's own guest minted go with its sentinels: they were
	// created by a login inside this VM, they are addressed by a grant id
	// that carries this topic, and the disk that held the sentinels naming them
	// is being taken away. Leaving them would be leaving live provider
	// credentials on the node for a topic that no longer exists. Like the
	// sentinel failure, this one stays a log line — it leaves no VM behind.
	if minted := n.oauthMintStore(); minted != nil {
		if err := minted.Delete(identity); err != nil {
			n.log().Error("removing a deleted topic's minted OAuth secrets", "topic", topicID, "error", err)
		}
	}
	if manager != nil {
		if err := manager.Delete(ctx, topicID, generation); err != nil {
			n.log().Error("removing a deleted topic's sandbox", "topic", topicID, "error", err)

			return errors.Join(sshErr, fmt.Errorf("removing the sandbox of topic %s: %w", topicID, err))
		}
		if n.sshVMsRemoved(protocol.TopicResources{Signing: []string{identity}, VMs: []string{protocol.SandboxResourceIdentity(topicID, generation)}}) {
			sshErr = nil
		}
	}
	// Custody must outlive a VM that may still use its broker registrations.
	// A successful exact-generation Delete confirms shutdown before sentinels go;
	// a node without a manager runs no VM, so its sentinels go at once.
	if sentinels != nil {
		if err := sentinels.Delete(identity); err != nil {
			return errors.Join(sshErr, fmt.Errorf("remove OAuth sentinels: %w", err))
		}
		// File-only OAuth stores have no native environment custody to retire.
		if grants := n.oauthGrantStore(); grants != nil && grants.RetireOpenCodeCustody != nil {
			if err := grants.RetireOpenCode(identity); err != nil {
				return errors.Join(sshErr, fmt.Errorf("retire OpenCode custody: %w", err))
			}
		}
	}

	return sshErr
}

// HardResetTopic destroys a sandboxed topic's VM, its snapshots and everything
// on its disk, then prepares afresh from image, clone and setup — SBX-18's
// hard reset, and SBX-07's retry for a failed preparation. It answers accepted
// or refused at once; completion is observed through the topic's preparation,
// exactly as a first creation's is.
//
// The topic's live guest work ends first: processes and terminals die with
// the VM, and a new generation fences everything the old one held.
func (n *Node) HardResetTopic(command protocol.TopicResetCommand) error {
	operation := n.topicOperation(command.TopicID)
	operation.Lock()
	defer operation.Unlock()
	return n.hardResetTopic(command)
}

func (n *Node) hardResetTopic(command protocol.TopicResetCommand) error {
	manager, _, _, _, _, _, _ := n.sandboxManager()
	if manager == nil {
		return fmt.Errorf("%w: %s", ErrInvalid, ErrSandboxIncapable.Error())
	}
	if command.Mode != "hard" {
		return fmt.Errorf("%w: %q is not the hard reset this handles", ErrInvalid, command.Mode)
	}
	// Caller validation: only project sandboxes need a host checkout.
	if command.Dir == "" && command.Project != (protocol.ProjectDescriptor{}) {
		return fmt.Errorf("%w: a hard reset needs the topic's checkout directory", ErrInvalid)
	}
	if command.EffectiveSandboxConfig == nil {
		return fmt.Errorf("%w: a hard reset needs the hub's effective sandbox configuration", ErrInvalid)
	}
	if command.Generation == 0 || topicResourcesEmpty(command.Cleanup) {
		return fmt.Errorf("%w: a hard reset needs exact older-generation cleanup custody", ErrInvalid)
	}
	if command.Generation == 1 && !exactLegacyRecreateCustody(command.TopicID, command.Cleanup) {
		return fmt.Errorf("%w: a generation-one hard reset needs exact legacy generation-zero cleanup custody", ErrInvalid)
	}
	custody, held := n.heldOperation(command.TopicID)
	operationID := "hard-reset"
	if held != nil {
		if held.Generation != command.Generation {
			return fmt.Errorf("%w: a hard reset needs matching lifecycle custody", ErrInvalid)
		}
		if command.Generation == 1 && !exactLegacyRecreateCustody(command.TopicID, held.Cleanup) {
			return fmt.Errorf("%w: lifecycle custody does not hold exact legacy generation-zero cleanup", ErrInvalid)
		}
		operationID = held.OperationID
	}
	cleanup, err := n.cleanupExactResources(
		n.lifecycleCtx, command.TopicID, operationID, command.Generation, command.Generation-1, command.Cleanup,
	)
	if err != nil {
		return err
	}
	if err := completeCleanup(cleanup); err != nil {
		return fmt.Errorf("recreate cleanup failed: %w", err)
	}
	if held != nil {
		if err := custody.store.RecordCleanup(command.TopicID, held.OperationID, cleanup); err != nil {
			return fmt.Errorf("record recreate cleanup: %w", err)
		}
	}

	return n.startTopicReset(command, "hard-reset", protocol.PhaseCreatingVM, func(ctx context.Context, preparation *sandboxPrep) {
		n.prepareSandbox(ctx, command.TopicID, command.Dir, preparation)
	})
}

func exactLegacyRecreateCustody(topicID string, resources protocol.TopicResources) bool {
	identity := protocol.TopicResourceIdentity(topicID, 0)
	return slices.Equal(resources.VMs, []string{protocol.SandboxResourceIdentity(topicID, 0)}) &&
		slices.Equal(resources.Snapshots, []string{protocol.SandboxResourceIdentity(topicID, 0)}) &&
		slices.Equal(resources.Prepared, []string{identity}) &&
		slices.Equal(resources.Output, []string{identity}) &&
		slices.Equal(resources.Signing, []string{identity}) &&
		slices.Equal(resources.Sentinels, []string{identity}) &&
		slices.Equal(resources.Minted, []string{identity})
}

// SoftResetTopic stops a sandboxed topic's VM, snapshots its disk and boots a
// fresh VM from that snapshot with the project's current configuration —
// SBX-18's soft reset. The disk survives: dependencies, work in progress and
// harness conversations are all still there. Processes and screens are not:
// the topic's live guest work ends exactly as a hard reset ends it, records
// intact and resume as the recovery, and completion is observed through the
// topic's preparation.
//
// The hub stamps the effective config on the reset. Checkout fetching remains
// part of reset execution; it does not change the already stamped config.
func (n *Node) SoftResetTopic(command protocol.TopicResetCommand) error {
	manager, _, _, _, _, _, _ := n.sandboxManager()
	if manager == nil {
		return fmt.Errorf("%w: %s", ErrInvalid, ErrSandboxIncapable.Error())
	}
	if command.Mode != "soft" {
		return fmt.Errorf("%w: %q is not the soft reset this handles", ErrInvalid, command.Mode)
	}
	// Caller validation: only project sandboxes need a host checkout.
	if command.Dir == "" && command.Project != (protocol.ProjectDescriptor{}) {
		return fmt.Errorf("%w: a soft reset needs the topic's checkout directory", ErrInvalid)
	}
	if command.EffectiveSandboxConfig == nil {
		return fmt.Errorf("%w: a soft reset needs the hub's effective sandbox configuration", ErrInvalid)
	}

	return n.startTopicReset(command, "soft-reset", protocol.PhaseUpdatingCheckout, func(ctx context.Context, preparation *sandboxPrep) {
		preparation.fail = func(failure string) {
			n.failReset(ctx, command.TopicID, preparation, manager, failure)
		}
		n.softResetSandbox(ctx, command.TopicID, command.Dir, preparation)
	})
}

// startTopicReset is the lifecycle both resets share: publish a fresh
// preparing entry, end the topic's live guest work, and run the mode's own work on a
// goroutine chained behind the old preparation's — the same concurrency
// discipline everywhere, so a reset racing a preparation, a deletion or
// another reset serializes rather than interleaving.
// first is the coarse phase the entry is published at, before its goroutine
// gets to run: the mode's own first step, so a dialog that reads the topic
// between publication and the first report shows a step the operation walks.
func (n *Node) startTopicReset(command protocol.TopicResetCommand, mode, first string, run func(ctx context.Context, preparation *sandboxPrep)) error {
	// Caller validation precedes cancellation or cleanup of a retained VM: a
	// reset may not change the selected provider or supply unbound clone URLs.
	if command.Project != (protocol.ProjectDescriptor{}) {
		if err := command.Project.Validate(); err != nil {
			return fmt.Errorf("%w: reset project: %w", ErrInvalid, err)
		}
	}
	if command.Source != nil {
		if err := command.Source.ValidateProject(command.Project); err != nil {
			return fmt.Errorf("%w: reset repository source: %w", ErrInvalid, err)
		}
	} else if command.Project.Provider == "gitlab" {
		return fmt.Errorf("%w: GitLab reset requires repository source metadata", ErrInvalid)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var operationID string
	var managedStorage *protocol.SandboxStorageCommand
	var managedRevision uint64
	if _, held := n.heldOperation(command.TopicID); held != nil {
		operationID = held.OperationID
		managedStorage = held.SandboxStorage
		managedRevision = held.Revision
	}
	preparation := &sandboxPrep{
		project:          command.Project,
		mcpCredential:    newMCPCredential(),
		repositorySource: command.Source,
		effective:        command.EffectiveSandboxConfig,
		relay:            command.Relay,
		relayTLS:         command.RelayTLS,
		managedStorage:   managedStorage,
		managedRevision:  managedRevision,
		imageTag:         command.ImageTag,
		hubMCP:           command.MCP,
		claudeDesktop:    command.ClaudeDesktop,
		vaultOperationID: operationID,
		vaultIncarnation: newID("vmi"),
		status:           prepPreparing,
		generation:       command.Generation,
		phase:            first,
		checkout:         command.Dir,
		// A soft reset keeps the disk and the image behind it, so it claims
		// neither a profile nor a digest when it succeeds.
		retained: mode == "soft-reset",
		cancel:   cancel,
		done:     make(chan struct{}),
	}

	// The same lifecycle sequence ForgetTopic runs, under the same lock order:
	// cancel the old preparation before touching the terminal map.
	n.prepMu.Lock()
	old := n.prep[command.TopicID]
	if mode == "soft-reset" {
		preparation.resetPrior = old
	}
	if old != nil {
		old.cancel()
	}

	n.mu.Lock()
	// End the topic's live guest work — the reset destroys the VM under it.
	// The records stay, unlike ForgetTopic's: the topic goes on existing.
	doomed := []*pty.Process{}
	terminals := []*terminal{}
	// Every terminal of the topic: its shells run in the VM the reset destroys.
	for _, term := range n.topicTerminalsLocked(command.TopicID) {
		doomed = append(doomed, term.live)
		terminals = append(terminals, term)
	}
	// Published before any slow work: from this moment terminals in the topic
	// are refused (the VM is not ready) and the dialog sees "preparing".
	n.prep[command.TopicID] = preparation
	n.mu.Unlock()
	n.prepMu.Unlock()

	// Outside the locks: End waits for the process to be reaped, and watch
	// needs n.mu to record and report the exit.
	var endErr error
	for _, live := range doomed {
		endErr = errors.Join(endErr, live.End())
	}
	if endErr != nil {
		preparation.cancel()
		n.failPrep(command.TopicID, preparation, fmt.Sprintf("end host processes before reset: %v", endErr))
		close(preparation.done)
		return fmt.Errorf("end topic %s host processes before reset: %w", command.TopicID, endErr)
	}
	// End joins the PTY pump, not the node's terminal reaper. Successful reset
	// must retire its captured handles before returning, regardless of when
	// that reaper runs; failed termination above retains retry custody.
	n.mu.Lock()
	for _, term := range terminals {
		// Retire only the handle whose termination this reset checked.
		if n.terminals[term.ID] == term {
			delete(n.terminals, term.ID)
		}
	}
	n.mu.Unlock()

	n.preps.Add(1)
	go func() {
		defer n.preps.Done()
		defer close(preparation.done)
		// The old preparation's goroutine may still be winding down — its
		// canceled-cleanup delete must land before this reset's own work, or
		// it would remove the VM the reset just built.
		if old != nil && old.done != nil {
			<-old.done
		}
		run(ctx, preparation)
	}()

	return nil
}

// softResetSandbox is the soft reset's own work, on the reset's goroutine:
// fetch the host clone, decode the hub's stamp, re-fetch the
// credentials a boot registers, and have the manager snapshot-and-replace the
// VM. Every failure is fail-fast and visible through the preparation — never
// stale config applied silently, never a host fallback. Snapshot failure
// aborts inside the manager before anything durable is torn down: the disk is
// only replaced by a VM booted from the snapshot that succeeded.
func (n *Node) softResetSandbox(ctx context.Context, topicID, checkout string, preparation *sandboxPrep) {
	defer n.finishSSHPreparation(ctx, topicID, preparation)
	identity := protocol.TopicResourceIdentity(topicID, preparation.generation)
	n.mu.Lock()
	oldSSH := n.sshBindings[identity]
	if oldSSH != nil {
		// Revoke the old preparation's signing authority before fetching config;
		// process cleanup belongs to the VM restart phase below.
		oldSSH.retired.Store(true)
	}
	n.mu.Unlock()
	manager, catalog, sentinels, brokerSocket, clone, _, diagnosticsFetch := n.sandboxManager()
	// A canceled soft reset settles differently from a canceled first creation
	// or hard reset: their half-built VMs are disposable clones, so their
	// settle deletes the topic's sandbox resources whole. Here everything a
	// cancellation may leave behind — the running VM the reset never reached,
	// the snapshot it took, a replacement it may still have booted — is the
	// operator's preserved work, so nothing is deleted. A superseding reset
	// chains behind this goroutine's done channel and takes whatever state
	// stands (the manager resumes from an orphaned snapshot on its own), and a
	// topic deletion runs its own full cleanup.
	if ctx.Err() != nil {
		return
	}
	log := n.log().With("topic", topicID)

	// The operation's output file, exactly as a preparation opens one: the
	// restart replaces the previous operation's file and writes to it from its
	// first phase to whichever end it reaches. A restart produces no guest
	// output of its own, so what lands here is the node's own account of the
	// work — its phases, the fetch's words when the fetch fails, and the cause
	// of any failure (writeDiagnostic, called from failPrep).
	preparation.diagnostics = n.startOperationOutput(topicID, preparation.generation)
	defer n.finishOperationOutput(topicID, preparation.diagnostics)

	// Before the first phase, so the instrumentation switch governs every
	// phase marker of this restart.
	diagnostics, ok := n.fetchSandboxDiagnostics(ctx, diagnosticsFetch, topicID, preparation)
	if !ok {
		return
	}
	defer n.instrumentPreparation(topicID, preparation, diagnostics.Instrumentation)()

	// Ad-hoc sandboxes preserve their guest disk without reading or fetching a
	// host checkout. Project restarts retain the checkout lock through boot.
	if preparation.project != (protocol.ProjectDescriptor{}) {
		n.setResetPhase(topicID, preparation, protocol.PhaseUpdatingCheckout)

		// Fetch remains part of reset execution, before booting the stamped config.
		// The hub composed the stamp before this command was delivered; the node
		// does not reinterpret config after the fetch.
		// Caller validation: prove the held checkout before making a network request.
		// An edited origin or insteadOf rule must not redirect this reset's fetch.
		checkoutLock := n.checkoutLock(checkout)
		checkoutLock.Lock()
		if preparation.repositorySource != nil {
			evidence, failure, err := hostEvidence(ctx, protocol.LifecycleTopicQuery{Project: preparation.project, Repo: preparation.project.Namespace, Dir: checkout, Source: preparation.repositorySource})
			if ctx.Err() != nil {
				// Cancellation leaves the existing environment for the next operation.
				return
			}
			if err != nil {
				n.failPrep(topicID, preparation, err.Error())
				return
			}
			if evidence != protocol.LifecycleEvidenceReady {
				message := "the held project checkout is missing"
				if failure != nil {
					message = failure.Message
				}
				checkoutLock.Unlock()
				n.failPrep(topicID, preparation, message)
				return
			}
		}
		noFF, err := fetchHostClone(ctx, checkout, preparation.project)
		checkoutLock.Unlock()
		checkoutLock.RLock()
		defer checkoutLock.RUnlock()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			n.failPrep(topicID, preparation, fmt.Sprintf("could not fetch the host clone: %v", err))
			return
		}
		if noFF != nil {
			log.Info("soft reset proceeds with the checkout as it stands", "reason", noFF)
		}
	}
	if ctx.Err() != nil {
		return
	}

	n.setResetPhase(topicID, preparation, protocol.PhaseReadingConfig)
	cfg, ok := n.commandSandboxConfig(topicID, preparation)
	if !ok {
		return
	}
	// This reset reports the hub-stamped hash only after its boot succeeds.
	built := n.stampedProvenance(ctx, topicID, checkout, preparation)
	// Before the grants, for the reason the first preparation gives.
	approved, epoch, ok := n.selectInjections(ctx, topicID, cfg, catalog, preparation)
	if !ok {
		return
	}
	oauth, repoService, ok := n.composeGrants(ctx, topicID, cfg, catalog, sentinels, brokerSocket, preparation)
	if !ok {
		return
	}
	static, ok := n.composeStaticSecrets(ctx, topicID, cfg, checkout, approved, epoch, preparation)
	if !ok {
		return
	}
	n.allowGuestListener(cfg)

	if !n.composeVaultNetwork(ctx, topicID, cfg, preparation) {
		return
	}
	if !n.composeFleetNetwork(ctx, topicID, cfg, preparation) {
		return
	}

	// The same fetchers a first preparation uses: the runtime holds secrets
	// only per sandbox, so the snapshot boot re-registers the PAT behind the
	// placeholders the disk kept, and the node applies the captured SSH snapshot. No
	// registry credential and no image selection: a snapshot boot pulls
	// nothing (SBX-24), so the harness-default machinery has no place here.
	//
	// Failing the reset when the hub no longer holds a clone credential is a
	// chosen trade-off: the topic could boot with its now-dead placeholder and
	// merely lose authenticated git, but SBX-24's settings semantics make
	// credential deletion and replacement deliberate operator acts — so the
	// reset fails fast and names the fix, rather than degrading into a guest
	// whose fetch and push silently stopped working.
	token, ok := n.fetchCloneToken(ctx, topicID, clone, preparation)
	if !ok {
		return
	}
	if ctx.Err() != nil {
		return
	}

	log.Info("sandbox soft-resetting")

	n.setResetPhase(topicID, preparation, protocol.PhaseRestartingVM)
	if err := n.retireSSHBinding(ctx, identity, oldSSH); err != nil {
		var unknown *vm.RemoteCleanupUnknown
		// A lost exec stream cannot prove helper exit. Keep its retired binding
		// accounted for until this reset confirms replacement of the whole VM.
		if !errors.As(err, &unknown) {
			n.failPrep(topicID, preparation, err.Error())
			return
		}
		log.Warn("SSH helper cleanup unconfirmed; continuing VM replacement", "error", err)
		n.writeDiagnostic(preparation, "SSH helper cleanup unconfirmed; continuing VM replacement: "+err.Error())
	}
	// The stop, the snapshot and the boot, each announced as it starts. The
	// fine phase is what the dialog puts beneath the step and what the durable
	// record keeps, exactly as a preparation's setup command is.
	report := func(p vm.Progress) {
		if n.topicNotice(topicID, p) {
			return
		}
		n.setPrepPhase(topicID, preparation, protocol.PhaseRestartingVM, p.Phase, p.Output)
		n.writeDiagnostic(preparation, p.Phase)
		n.writeDiagnostic(preparation, p.Output)
		log.Info("sandbox restarting", "phase", p.Phase)
	}

	beforeSetup := func(ctx context.Context) error {
		// SoftReset invokes this only after replacing and booting the VM. That
		// settles the old helper even when its exec stream never reported exit.
		n.sshVMReplaced(identity, oldSSH)
		report(vm.Progress{Phase: vm.PhaseSSH})
		if err := n.startTopicSSH(ctx, topicID, preparation, false); err != nil {
			return err
		}
		return n.installGuestRelayTrust(ctx, topicID, preparation, cfg, report)
	}
	// From this handoff onward the manager may have replaced the VM even if
	// it returns an error. State alone cannot prove that
	// a running VM still has the prior runtime, so discard rollback authority.
	if !n.beginSandboxBoot(ctx, topicID, preparation) {
		return
	}
	preparation.resetPrior = nil
	if err := manager.SoftReset(ctx, topicID, preparation.generation, cfg, checkout, token, beforeSetup, oauth, repoService, static, diagnostics.LogLevel, preparation.hubMCP, report); err != nil {
		if ctx.Err() != nil {
			return
		}
		n.failPrep(topicID, preparation, fmt.Sprintf("%v", err))
		return
	}
	if ctx.Err() != nil {
		return
	}

	n.reportBuiltProvenance(built)

	n.finishPreparation(ctx, topicID, preparation)
}

// hostCloneFetchTimeout bounds the one network call a soft reset makes for
// itself. Without it, a remote that stalls — or a credential prompt git would
// otherwise wait on — parks the topic in "preparing" with no way out but the
// reset that is already stuck.
const hostCloneFetchTimeout = 2 * time.Minute

// fetchHostClone brings a topic's host checkout up to date before its config
// is re-read: `git fetch`, then a fast-forward-only update of the working
// tree. The argv is git's alone, but the authentication is not: against a
// private origin the fetch goes through whatever git credential helper the
// machine is configured with, including gh or glab's node-local helper. No hub
// account credential is imported into the host. Without a helper the fetch fails
// immediately rather than waiting, by the prompt-free environment gitIn sets.
//
// The two failures mean different things. A failed fetch fails the reset:
// the contract promises the fetch, and silently resetting on a checkout that
// could not even ask upstream would be stale config applied quietly. A failed
// fast-forward — divergence, local commits, a locally modified file the
// update would touch, no upstream at all — is not a failure: the file on disk
// is authoritative after the fetch, so the reset proceeds with the working
// tree as it stands, and the reason is returned for the log.
func fetchHostClone(ctx context.Context, dir string, project protocol.ProjectDescriptor) (noFF, err error) {
	// Bounded, because this daemon has no terminal to answer git on: an
	// origin whose credentials expired must fail the reset, not hang it.
	fetchCtx, cancel := context.WithTimeout(ctx, hostCloneFetchTimeout)
	defer cancel()
	if out, fetchErr := gitIn(fetchCtx, dir, "fetch", "--quiet"); fetchErr != nil {
		// Credential confidentiality: local Git helpers may print credentials.
		// GitLab fetch failures never forward their raw transport output.
		if project.Provider == "gitlab" {
			return nil, fmt.Errorf("git fetch in %s: %w; check the node user's configured Git transport and repository access", dir, fetchErr)
		}
		return nil, fmt.Errorf("git fetch in %s: %w: %s", dir, fetchErr, out)
	}
	if out, ffErr := gitIn(ctx, dir, "merge", "--ff-only", "--quiet", "@{u}"); ffErr != nil {
		if project.Provider == "gitlab" {
			return fmt.Errorf("checkout cannot be fast-forwarded: %w", ffErr), nil
		}
		return fmt.Errorf("no fast-forward: %w: %s", ffErr, out), nil
	}
	return nil, nil
}

// gitIn runs one git command against a checkout and answers with its combined
// output, trimmed for the error messages that carry it. Interactive credential
// prompts are disabled outright: this process has no terminal to answer them,
// so git must fail — bounded further by the caller's context — rather than
// wait on input that can never come.
func gitIn(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		// Credential boundary: trace output can expose helper credentials and
		// corrupt machine-readable Git answers forwarded to lifecycle checks.
		if strings.HasPrefix(key, "GIT_TRACE") || key == "GIT_CURL_VERBOSE" {
			continue
		}
		env = append(env, entry)
	}
	env = append(
		env,
		"GIT_TERMINAL_PROMPT=0",
		// An askpass that answers nothing, so a helper-less credential ask
		// fails immediately instead of falling back to any prompt.
		"GIT_ASKPASS=true",
		// The ssh transport prompts on its own channel; batch mode makes it
		// fail like the https one does.
		"GIT_SSH_COMMAND=ssh -oBatchMode=yes",
	)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// topicNotice delivers a preparation's notice for topicID and reports whether
// p was one; a notice carries no phase to record.
func (n *Node) topicNotice(topicID string, p vm.Progress) bool {
	if p.Notice == nil {
		return false
	}
	notice := *p.Notice
	notice.TopicID = topicID
	n.Notify(notice)
	return true
}
