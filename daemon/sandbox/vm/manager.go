//go:build sandboxvm

package vm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/cgroup"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/instrument"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Manager owns the microVMs a node runs its topics in. One VM per topic, named
// from the topic id, and nothing else on the machine tells the manager what it
// owns: the names are the record, so a daemon that restarted knows what it left
// behind without having written anything down.
//
// VMs are detached, so they outlive the daemon process. What does not survive
// is the connection to them — Reconcile is how a fresh manager takes hold of
// the VMs the last one booted, and how VMs whose topics have gone are reaped.
//
// Every operation on one topic is serialised against every other operation on
// that topic. Different topics do not wait for each other.
type Manager struct {
	locks *topicLocks
	// runtime is where every lifecycle call goes: the SDK in a node, a fake in
	// the tagged unit tests. Set once at construction.
	runtime vmRuntime

	// onDenials, when set, receives a topic's summed network denials each time
	// its reader observes a change. It is set once before any VM is created and
	// then only read, so it needs no lock of its own.
	onDenials func(topic string, hosts []protocol.DeniedHost, saturation *protocol.DenialSaturation)
	onNotice  func(protocol.Notice)
	log       *slog.Logger
	cgroup    *cgroup.Tree

	// guestImage is the host path to the raw /opt/distributed filesystem image,
	// mounted read-only into every VM this manager creates. Set once by
	// UseGuestImage before any VM is created and then only read, so it needs no
	// lock. Empty leaves the layer off — a VM with no /opt/distributed — which
	// is a manager that was never given an image.
	guestImage string
	// logRoot is the directory each VM's runtime logs go to, one directory per
	// sandbox (setup.DataRoot.Logs). Set once by UseLogRoot before any VM is
	// created and then only read.
	logRoot            string
	storage            *storage.Store
	golden             *golden.Store
	goldenImages       *builtimage.Index
	goldenReservations map[string]int64
	managed            map[string]managedBinding
	rootReservations   map[string]int64
	// storagePrepared, when set, is told about verified Docker disks before a
	// boot can expose them to a guest workload; its error keeps the VM off. Set
	// once by SetStoragePreparedHandler before any VM is created, then only read.
	storagePrepared func(context.Context, string, uint64, protocol.SandboxStorageObservation) error

	// cap bounds how many VMs run at once — SBX-17. Configured once by
	// SetRunningCap before any VM is created; zero is unlimited.
	cap runningCap

	mu sync.Mutex
	// attached holds the live connection to each running VM. It is the handle
	// a caller execs through, and it is what the manager releases (without
	// stopping the VM) at shutdown.
	attached map[string]attachedSandbox
	// readers holds the deny reader tailing each attached VM's log, one per
	// running topic. A topic in `attached` has one here exactly when a deny
	// or notice handler is set.
	readers      map[string]*denyReader
	relayTargets map[*guestRelay]struct{}
	// baseVersions is what each running guest said its distributed-sbx base
	// version is, read at the boot that created it.
	baseVersions map[string]string
}

// SetDenyHandler wires where a topic's aggregated network denials are delivered,
// and the logger used for stream trouble and lifecycle diagnostics. Call it
// before any VM is created; a manager with neither handler set reads no logs.
func (m *Manager) SetDenyHandler(
	onDenials func(topic string, hosts []protocol.DeniedHost, saturation *protocol.DenialSaturation),
	logger *slog.Logger,
) {
	m.onDenials = onDenials
	m.log = logger
}

// SetNoticeHandler delivers policy rejections to the node's existing notice path.
// Call before attaching any VM; each reader supplies its owning topic ID.
func (m *Manager) SetNoticeHandler(notify func(protocol.Notice)) {
	m.onNotice = notify
}

// UseGuestImage sets the raw filesystem image mounted read-only at LayerMount
// in every VM this manager creates — the /opt/distributed additive layer, built
// at the node's build time and found by LocateGuestImage. Call it before any VM
// is created; a manager with no image set boots VMs without /opt/distributed.
func (m *Manager) UseGuestImage(path string) {
	m.guestImage = path
}

// UseLogRoot sets the directory the runtime writes each VM's logs under, in a
// directory named after the sandbox, outside the runtime home so that the logs
// outlive the sandbox; the node deletes them by age. Call it before any VM is
// created; a manager without one refuses to create a VM.
func (m *Manager) UseLogRoot(dir string) {
	m.logRoot = dir
}

// UseCgroup sets the delegated workloads tree before boot or reconciliation.
// Nil leaves VMs unprotected on non-Linux or undelegated nodes.
func (m *Manager) UseCgroup(tree *cgroup.Tree) {
	m.cgroup = tree
}

func (m *Manager) adoptMachine(name string) {
	if m.cgroup == nil { // No delegated tree: preserve ordinary VM lifecycle.
		return
	}
	pid, err := instrument.MachinePID(name)
	if err == nil {
		err = m.cgroup.Adopt(pid)
	}
	if err != nil { // Scheduling protection must not prevent a usable VM attaching.
		logger := m.log
		if logger == nil { // Managers without a deny reader have no configured logger.
			logger = slog.Default()
		}
		logger.Warn("could not move sandbox VM into workloads cgroup", "sandbox", name, "error", err)
	}
}

// SetRunningCap bounds how many VMs this manager runs at once — SBX-17's
// resource bound. Call it before any VM is created; zero (the default) is
// unlimited. A create or snapshot boot beyond the cap is refused loudly with
// the cap identified, and the topic keeps whatever it had.
func (m *Manager) SetRunningCap(max int) {
	m.cap.limit(max)
}

// NewManager returns a manager with nothing attached. Call Reconcile next: a
// manager that has not reconciled does not know about the VMs already running.
//
// It readies nothing. The runtime a VM boots through is the fork's, complete on
// disk and named by the three variables `setup.Located.Use` exports before this
// is called, and the SDK reads its FFI library from MICROSANDBOX_FFI_PATH at
// the first call that needs it — caching a copy of it under the home directory,
// which is the only thing there a VM still depends on. A node whose runtime
// LocateRuntime could not find never gets here: `serve` turns sandbox support
// off and says why, and `reset` refuses rather than call the machine empty.
func NewManager() *Manager {
	return newManagerOn(sdkRuntime{})
}

// newManagerOn is NewManager over any runtime: the SDK's, or a test's fake.
func newManagerOn(rt vmRuntime) *Manager {
	return &Manager{
		locks:              newTopicLocks(),
		runtime:            rt,
		attached:           make(map[string]attachedSandbox),
		readers:            make(map[string]*denyReader),
		managed:            make(map[string]managedBinding),
		rootReservations:   make(map[string]int64),
		goldenReservations: make(map[string]int64),
	}
}

// Create boots a topic's VM from the config's image and holds the connection to
// it. It fails if the topic already has a sandbox — replacing one is what the
// resets are for.
//
// `checkout` is the host checkout the config's host.expose allowlist is
// resolved against, and it is needed at every boot rather than once: the
// exposed paths are mounts, and the runtime takes mounts only when a sandbox is
// created. An allowlist that does not resolve fails here, before a VM exists.
//
// An archived topic has no sandbox, so Create succeeds there and boots a fresh
// VM from the image while the archive snapshot stays where it is. That is a
// different outcome from Resume and the caller chooses between them: this one
// is "start again", Resume is "carry on".
//
// registry is the credential the image is pulled with when the node selected a
// release default; nil is an explicit project image, pulled unauthenticated.
//
// clone is the repository credential the topic's fresh clone rides on. It is a
// create-time option because the runtime substitutes it on the wire: the real
// PAT is registered here, host-side, and the guest is only ever handed the
// placeholder. nil is a VM that will clone nothing.
//
// service is the explicit repo-service grant: the same PAT registered a second
// time, behind the guest's GITHUB_TOKEN placeholder, substituted toward the
// catalog entry's inject domains so in-guest fetch, push and gh work after the
// clone. nil is a project that did not grant the service — the placeholder
// stays inert and later GitHub traffic is honestly unauthenticated.
//
// static are the project's own declared secrets — `secrets.allow` paired with
// the values an operator provisioned in the checkout's `secrets.sources`. They
// ride the same wire substitution the two above do, one entry per declared
// name, and declaring a destination for one is what opens the egress to it.
func (m *Manager) Create(ctx context.Context, topic string, generation uint64, cfg *sandbox.Config, checkout string, oauth []sandbox.OAuthGrant, registry *RegistryAuth, clone *CloneSecret, service *ServiceSecret, static []*StaticSecret, logLevel protocol.SandboxLogLevel) error {
	identity := protocol.TopicResourceIdentity(topic, generation)
	release, err := m.locks.acquire(ctx, identity)
	if err != nil {
		return err
	}
	defer release()

	return m.create(ctx, topic, generation, cfg, checkout, "", oauth, registry, clone, service, static, logLevel)
}

// Archive stops a topic's VM, snapshots its disk and takes the sandbox away.
// What is left is the snapshot Resume boots from.
//
// Archiving a topic with no VM — one already archived, or one that never
// existed — is an error: the runtime's own not-found is returned rather than a
// separate check of the same state.
func (m *Manager) Archive(ctx context.Context, topic string, generation uint64) error {
	identity := protocol.TopicResourceIdentity(topic, generation)
	release, err := m.locks.acquire(ctx, identity)
	if err != nil {
		return err
	}
	defer release()

	m.closeRelayTargets(ctx, identity)

	if err := m.archiveManagedRoot(ctx, topic, generation, true); err != nil {
		return err
	}
	// An idle or ordinary stop keeps the Docker working disk: images and
	// containers come back on the next boot. Only Stop and Archive reclaim it,
	// through ReclaimDockerWorking.
	return m.releaseManagedDisks(ctx, topic, generation)
}

// Resume boots a fresh VM from the topic's archive snapshot, with the config
// supplied now. The snapshot pins the rootfs, so the image in the config is not
// applied — everything else (sizing, network policy) is. A topic with no
// snapshot has nothing to resume from, and the runtime says so.
//
// clone, service and static are the same wire-substitution secrets Create
// takes: the
// snapshot's disk still holds the placeholders — the durable credential helper,
// the GH_TOKEN every guest terminal carries — and the runtime holds secrets only
// per sandbox, so a boot that does not re-register them boots a guest whose
// placeholders answer nothing. What a snapshot boot never takes is a registry
// credential: nothing is pulled from a snapshot (SBX-24), and the two concerns
// are separate — these secrets substitute on the guest's own wire, they are not
// pull auth.
func (m *Manager) Resume(ctx context.Context, topic string, generation uint64, cfg *sandbox.Config, checkout string, oauth []sandbox.OAuthGrant, clone *CloneSecret, service *ServiceSecret, static []*StaticSecret, logLevel protocol.SandboxLogLevel) error {
	identity := protocol.TopicResourceIdentity(topic, generation)
	release, err := m.locks.acquire(ctx, identity)
	if err != nil {
		return err
	}
	defer release()

	snapshot, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	// The snapshot group's head carries the rootfs, so nothing is pulled and
	// no registry credential is ever passed here.
	return m.create(ctx, topic, generation, cfg, checkout, snapshot, oauth, nil, clone, service, static, logLevel)
}

// SoftReset stops the topic's VM, snapshots its disk and boots a new sandbox
// from that snapshot under the same name, with the config supplied now. The
// disk survives — conversations, installed dependencies, work in progress — and
// the new config (network policy, sizing) applies. The screen does not survive:
// the VM is a new one.
//
// This is the allowlist loop's tool. The image is pinned by the snapshot; a
// changed image needs a hard reset — Delete, then a fresh preparation, which
// is how the node composes it: preparation is where the registry credential,
// the clone secret and a default image are fetched, so there is no manager
// method for it.
//
// clone, service and static ride for the reason Resume's do: the snapshot's disk keeps
// the placeholders, so the new VM re-registers the secrets behind them — and,
// like Resume, a snapshot boot never takes a registry credential, because it
// pulls nothing (SBX-24).
//
// report is told which of the three steps is running, so a restart's progress
// reaches the operator's dialog the way a preparation's does. It may be nil.
func (m *Manager) SoftReset(ctx context.Context, topic string, generation uint64, cfg *sandbox.Config, checkout string, oauth []sandbox.OAuthGrant, clone *CloneSecret, service *ServiceSecret, static []*StaticSecret, logLevel protocol.SandboxLogLevel, report ProgressFunc) error {
	identity := protocol.TopicResourceIdentity(topic, generation)
	release, err := m.locks.acquire(ctx, identity)
	if err != nil {
		return err
	}
	defer release()

	m.closeRelayTargets(ctx, identity)

	name, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	// A soft reset whose create failed — a bad new config, a boot that did
	// not happen — leaves no sandbox and the snapshot it had just taken.
	// Snapshotting again would fail on the absent sandbox and make that
	// failure permanent, so the state resumes from the last snapshot instead:
	// the disk it holds is the topic's newest, written by the reset that
	// failed. A soft reset is therefore softly retryable. Anything the
	// runtime still knows — running, or a reboot-stopped remnant — takes the
	// ordinary stop-and-snapshot path.
	_, lookupErr := m.runtime.GetSandbox(ctx, name)
	switch {
	case lookupErr == nil:
		if err := m.stopAndCapture(ctx, topic, generation, report); err != nil {
			return err
		}
		if err := m.removeSandbox(ctx, topic, generation); err != nil {
			return err
		}
	case microsandbox.IsKind(lookupErr, microsandbox.ErrSandboxNotFound):
		has, err := m.hasSnapshot(ctx, topic, generation)
		if err != nil {
			return err
		}
		if !has {
			return MissingEnvironment(topic, generation)
		}
	default:
		return fmt.Errorf("looking up the VM of topic %s: %w", topic, lookupErr)
	}

	snapshot, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	// From a snapshot, as Resume: no pull and no registry credential, but the
	// wire-substitution secrets ride, for the placeholders the disk kept.
	report.report(PhaseBooting, "")
	return m.create(ctx, topic, generation, cfg, checkout, snapshot, oauth, nil, clone, service, static, logLevel)
}

// Delete takes a topic's VM and its snapshot away. A topic with neither is
// already deleted, and deleting it again succeeds.
func (m *Manager) Delete(ctx context.Context, topic string, generation uint64) error {
	identity := protocol.TopicResourceIdentity(topic, generation)
	release, err := m.locks.acquire(ctx, identity)
	if err != nil {
		return err
	}
	defer release()

	m.closeRelayTargets(ctx, identity)

	// A project-built image is not deleted here: it is keyed by its digest,
	// shared by every topic that builds the same context, and kept so that a
	// recreate — or the next topic of this project — boots it without
	// building and importing it again. The node drops an image when the last
	// topic that wanted it is deleted, out of its built-image index.
	return m.delete(ctx, topic, generation)
}

// State reports what the machine holds for a topic.
func (m *Manager) State(ctx context.Context, topic string, generation uint64) (State, error) {
	name, err := SandboxName(topic, generation)
	if err != nil {
		return "", err
	}
	handle, err := m.runtime.GetSandbox(ctx, name)
	if err == nil {
		state, err := stateOfStatus(string(handle.Status()))
		if err != nil {
			return "", fmt.Errorf("state of topic %s: %w", topic, err)
		}
		return state, nil
	}
	if !microsandbox.IsKind(err, microsandbox.ErrSandboxNotFound) {
		return "", fmt.Errorf("looking up the VM of topic %s: %w", topic, err)
	}

	// No sandbox. A snapshot in its place is an archived topic.
	has, err := m.hasSnapshot(ctx, topic, generation)
	if err != nil {
		return "", err
	}
	if has {
		return StateArchived, nil
	}
	return StateAbsent, nil
}

// Sandbox returns the live connection to a topic's VM, for the caller that runs
// something in it. A topic whose VM this manager is not attached to — never
// created, stopped, archived, or created by a manager that has not reconciled —
// is an error.
//
// The connection is not held against the topic's lock, deliberately: a terminal
// runs in a VM for hours and cannot hold a lock every reset needs. So a handle
// taken here goes invalid under an archive or a reset — the runtime answers
// with its invalid-handle error, and the caller asks for the VM again.
func (m *Manager) Sandbox(topic string, generation uint64) (*microsandbox.Sandbox, error) {
	sb, err := m.attachedTo(topic, generation)
	if err != nil {
		return nil, err
	}
	return sdkSandbox(sb)
}

// attachedTo is Sandbox as the manager holds it, for the callers that need
// only the lifecycle's narrow surface.
func (m *Manager) attachedTo(topic string, generation uint64) (attachedSandbox, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	sb, ok := m.attached[protocol.TopicResourceIdentity(topic, generation)]
	if !ok {
		return nil, fmt.Errorf("no VM attached for topic %s", topic)
	}
	return sb, nil
}

// Reconcile takes hold of the VMs already on the machine and answers with the
// topics this node still holds: the running ones, now reattached, and the
// archived ones, whose disk is a snapshot with no VM behind it. Stopped VMs
// without a snapshot are listed as Stopped and left untouched.
//
// It preserves the newest disks, pruning superseded snapshot members only
// after a completed boot or sandbox removal. The node keeps no terminal state
// across restarts, so an empty in-memory terminal map says nothing about what
// an operator still wants
// — the one authority on a topic being gone is the hub, and its forget errands
// are what retire a VM and its snapshots, redelivered on reconnect when the
// node was away for the deletion. A sweep keyed on local memory here is how a
// restart would destroy every running conversation on the machine.
//
// What does reap at startup asks that authority instead, after this has run
// and after the tunnel is up: node.ReapUnclaimedSandboxes takes the Inventory
// below, asks the hub which of those topics still exist, and removes the ones
// missing from the answer. Reconciliation retains every topic, so it can run
// before there is a hub to ask.
//
// Only running VMs are attached: a stopped VM cannot open a terminal, and there
// is no half-alive handle to hold. The snapshots are read for the same reason
// the VMs are — the names on this machine are the node's whole record, and a
// snapshot is half of it. Without them an idle-stopped topic came back as
// nothing at all, and its next create prepared from scratch on top of the
// snapshot holding the operator's work (SBX-16, SBX-17).
func (m *Manager) Reconcile(ctx context.Context) ([]Reconciled, error) {
	owned, running, err := m.survey(ctx)
	if err != nil {
		return nil, err
	}

	// One unreachable VM must not cost the node every other topic, so the sweep
	// finishes and the failures are reported together.
	var errs []error
	found := []Reconciled{}
	for _, entry := range Reconciliation(owned, running) {
		if entry.Stopped {
			// Reported only: a stopped VM without a snapshot is neither
			// reattached nor restored, and its disk custody is settled by the
			// topic's next lifecycle operation.
			found = append(found, entry)
			continue
		}
		if err := m.reconcileManagedStorage(ctx, entry.Topic, entry.Generation, entry.Archived); err != nil {
			errs = append(errs, err)
			continue
		}
		if !entry.Archived {
			if err := m.attach(ctx, entry.Topic, entry.Generation); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if entry.Snapshot {
			if err := m.recoverSnapshotPrune(ctx, entry.Topic, entry.Generation); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		found = append(found, entry)
	}
	return found, errors.Join(errs...)
}

// recoverSnapshotPrune finishes pruning interrupted after a boot or archive.
// The topic lock and fresh runtime lookup keep lifecycle changes from turning
// an old survey result into permission to remove a still-needed member.
func (m *Manager) recoverSnapshotPrune(ctx context.Context, topic string, generation uint64) error {
	release, err := m.locks.acquire(ctx, protocol.TopicResourceIdentity(topic, generation))
	if err != nil {
		return err
	}
	defer release()
	name, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	handle, err := m.runtime.GetSandbox(ctx, name)
	if microsandbox.IsKind(err, microsandbox.ErrSandboxNotFound) {
		return m.pruneSnapshots(ctx, topic, generation)
	}
	if err != nil {
		return fmt.Errorf("find VM before recovering snapshot prune: %w", err)
	}
	// A stopped VM may hold a newer disk than the head, or a capture whose
	// dependent boot/removal never completed. Keep its members until capture
	// and removal complete on the next resume or archive.
	if handle.Status() != microsandbox.SandboxStatusRunning {
		return nil
	}
	return m.pruneSnapshots(ctx, topic, generation)
}

// Inventory is everything on this machine that belongs to this node: one entry
// per topic, naming the sandbox and its snapshot group under the topic prefix.
// It attaches to nothing and deletes nothing — it is a listing.
//
// Two readers, and both of them delete on what it says (SBX-19):
// `distributed-node reset`, which takes the whole machine, and the startup
// reap, which takes the topics the hub says it no longer has
// (node.ReapUnclaimedSandboxes). So a topic id mis-derived here is somebody
// else's VM removed, which is why the names are parsed and grouped in
// inventory.go where a test can reach them without a runtime.
//
// Every sandbox is listed, running or not, which is what separates this from
// Reconcile: a stopped VM cannot open a terminal but it is still storage on the
// machine that a reset is asked to take away.
func (m *Manager) Inventory(ctx context.Context) ([]TopicResources, error) {
	owned, _, err := m.survey(ctx)
	if err != nil {
		return nil, err
	}
	return owned, nil
}

// survey reads the machine once: every sandbox and every snapshot under this
// node's two prefixes, grouped by topic, plus the set of sandbox names the
// runtime reports as running. Both readers of the inventory go through it, so
// a reconcile and a reset are looking at the same two listings.
func (m *Manager) survey(ctx context.Context) ([]TopicResources, map[string]bool, error) {
	sandboxes, snapshots, running, err := m.inventoryNames(ctx)
	if err != nil {
		return nil, nil, err
	}
	return GroupByTopic(sandboxes, snapshots), running, nil
}

func (m *Manager) inventoryNames(ctx context.Context) ([]string, []string, map[string]bool, error) {
	handles, err := m.runtime.ListSandboxes(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("listing sandboxes: %w", err)
	}
	sandboxes := make([]string, 0, len(handles))
	running := map[string]bool{}
	for _, handle := range handles {
		sandboxes = append(sandboxes, handle.Name())
		if handle.Status() == microsandbox.SandboxStatusRunning {
			running[handle.Name()] = true
		}
	}

	snapshotHandles, err := m.runtime.SnapshotList(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("listing snapshots: %w", err)
	}
	// One name per snapshot group: a group is a topic's snapshot whatever
	// number of members it holds between a capture and its prune. A snapshot
	// outside any group is one this node did not take.
	snapshots := make([]string, 0, len(snapshotHandles))
	for _, handle := range snapshotHandles {
		if group := handle.Group(); group != nil && !slices.Contains(snapshots, *group) {
			snapshots = append(snapshots, *group)
		}
	}

	return sandboxes, snapshots, running, nil
}

// Detach releases every connection this manager holds without stopping a single
// VM. A daemon shutting down calls it after the node stopped every VM it could
// (node.Node.StopSandboxes); what is still attached then is a VM that did not
// stop in time, which the service manager kills, or one that outlives the
// daemon where nothing kills it, and the next manager reconciles back onto it.
func (m *Manager) Detach(ctx context.Context) error {
	m.mu.Lock()
	attached := m.attached
	m.attached = make(map[string]attachedSandbox)
	readers := m.readers
	m.readers = make(map[string]*denyReader)
	m.mu.Unlock()

	// Readers hold log streams on these sandboxes; stop them before detaching.
	for _, r := range readers {
		r.stop()
	}

	var errs []error
	m.closeRelayTargets(ctx, "")
	for topic, sb := range attached {
		if err := sb.Detach(ctx); err != nil {
			errs = append(errs, fmt.Errorf("detaching from the VM of topic %s: %w", topic, err))
		}
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// The topic lock is held for everything below.
// ---------------------------------------------------------------------------

// create boots the topic's VM, from the config's image when `snapshot` is empty
// and from that snapshot otherwise, and attaches to it.
func (m *Manager) create(ctx context.Context, topic string, generation uint64, cfg *sandbox.Config, checkout, snapshot string, oauth []sandbox.OAuthGrant, registry *RegistryAuth, clone *CloneSecret, service *ServiceSecret, static []*StaticSecret, logLevel protocol.SandboxLogLevel) (resultErr error) {
	identity := protocol.TopicResourceIdentity(topic, generation)
	name, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	if cfg.ManagedStorage != nil {
		defer func() {
			if resultErr != nil {
				resultErr = errors.Join(resultErr, m.releaseFailedBoot(ctx, topic, generation))
			}
		}()
	}
	// A stopped VM the runtime still knows: a host reboot kills every microVM
	// but leaves its definition and disk behind, and Reconcile attaches
	// running VMs only. The conversation died with the reboot and a sandbox
	// workspace is a disposable clone, so the remnant is removed and the
	// topic boots fresh rather than staying a dead end. Probed rather than
	// matched off CreateSandbox's error, whose kind depends on the runtime
	// build. Only a non-running remnant is removed: a running VM still
	// refuses the create below, because replacing one is what the resets
	// are for.
	handle, lookupErr := m.runtime.GetSandbox(ctx, name)
	held := lookupErr == nil
	running := held && handle.Status() == microsandbox.SandboxStatusRunning
	if lookupErr != nil && !microsandbox.IsKind(lookupErr, microsandbox.ErrSandboxNotFound) {
		return fmt.Errorf("looking up VM before boot: %w", lookupErr)
	}
	if held && !running {
		// A managed root is retained operator data even after a host reboot,
		// and a stopped VM beside a snapshot group is newer than the group's
		// head: it booted from that head, or it is the VM a capture was
		// interrupted on. Either way its disk is captured before it goes.
		if cfg.ManagedStorage != nil || snapshot != "" {
			if err := m.stopAndCapture(ctx, topic, generation, nil); err != nil {
				return err
			}
			snapshot = name
		}
		if removeErr := m.removeSandbox(ctx, topic, generation); removeErr != nil {
			return fmt.Errorf("removing the reboot-stopped VM of topic %s: %w", topic, removeErr)
		}
	}
	opts, err := createOptions(cfg, checkout, snapshot, m.guestImage, oauth, registry, clone, service, static, logLevel)
	if err != nil {
		return fmt.Errorf("the VM of topic %s: %w", topic, err)
	}
	logs, err := m.logDir(name)
	if err != nil {
		return fmt.Errorf("the VM of topic %s: %w", topic, err)
	}
	opts = append(opts, microsandbox.WithLogDir(logs))
	if cfg.ManagedStorage != nil {
		// An existing live VM owns these writable disks; never grow or reattach them.
		if running {
			return fmt.Errorf("topic %s already has a running VM", topic)
		}
		m.mu.Lock()
		m.rootReservations[name] = cfg.ManagedStorage.Settings.Capacities.RootBytes
		m.mu.Unlock()
		managedOpts, err := m.managedBootOptions(ctx, topic, generation, cfg.ManagedStorageRevision, *cfg.ManagedStorage, snapshot, cfg.Project)
		if err != nil {
			m.mu.Lock()
			delete(m.rootReservations, name)
			m.mu.Unlock()
			return fmt.Errorf("managed storage for topic %s: %w", topic, err)
		}
		opts = append(opts, managedOpts...)
	}

	// The capacity check, last before the boot: everything above only reads
	// or removes a remnant, and a refusal here leaves the topic's snapshot
	// exactly as it was (SBX-17). The slot is a reservation, released below if
	// anything after it fails.
	if err := m.cap.admit(identity); err != nil {
		return fmt.Errorf("the VM of topic %s was not started: %w", topic, err)
	}

	// A boot from the image is a rebuild, and a rebuild abandons the topic's
	// old disk — so the snapshot of that disk goes with it, before the new VM
	// exists. Leaving it is not a harmless orphan: reconciliation reads a
	// snapshot as a disk to restore from, so a rebuild interrupted before it
	// could be marked finished would come back archived and hand the next
	// terminal the very disk the rebuild was replacing. This is what lets
	// ReconcileSandboxes send an unmarked topic with a snapshot to the restore
	// instead of to a hard reset: the snapshots that outlive a boot are only
	// ever snapshots of the disk that boot came from.
	//
	// Not for a running VM: CreateSandbox refuses to replace one below, and a
	// refusal must not have destroyed anything on the way to it.
	if snapshot == "" && !running {
		if err := m.discardSnapshots(ctx, topic, generation); err != nil {
			m.cap.release(identity)
			return err
		}
	}

	sb, err := m.runtime.CreateSandbox(ctx, name, opts...)
	if err != nil {
		// Managed boot errors may leave a live VM; releaseFailedBoot proves exit
		// before releasing its slot and disk reservations.
		if cfg.ManagedStorage == nil {
			m.cap.release(identity)
		}
		if cfg.ManagedStorage != nil {
			// A managed boot hands PID 1 to the image's init; an image from
			// before base 2.0.0 has none, and the guest dies before the relay
			// with nothing the node could read. Name the likely cause.
			return fmt.Errorf("booting the VM of topic %s: %w (a managed sandbox needs distributed-sbx base %s, contract %s, or a derivative; see docs/sandbox-docker-storage.md)", topic, err, ManagedSandboxBaseVersion, ManagedSandboxContractVersion)
		}
		return fmt.Errorf("booting the VM of topic %s: %w", topic, err)
	}
	m.adoptMachine(name)

	m.mu.Lock()
	m.attached[identity] = sb
	delete(m.rootReservations, name)
	m.startReader(identity, topic, sb)
	m.mu.Unlock()
	if cfg.ManagedStorage != nil {
		// Readiness is asked of the guest, so it needs the SDK's own handle.
		vm, err := sdkSandbox(sb)
		if err != nil {
			return err
		}
		base, err := managedReadiness(ctx, vm, cfg.ManagedStorage.Settings.Enabled)
		if err != nil {
			return err
		}
		// Kept for the preparation report: the guest's own word about which
		// base booted, asked once here rather than again later, because the
		// answer cannot change while this VM runs.
		m.mu.Lock()
		if m.baseVersions == nil {
			m.baseVersions = map[string]string{}
		}
		m.baseVersions[identity] = base
		m.mu.Unlock()
	}
	if snapshot != "" {
		// The boot from the group's head is what the older members were kept
		// for until now.
		return m.pruneSnapshots(ctx, topic, generation)
	}
	return nil
}

// logDir creates the sandbox's log directory under the log root. The runtime
// records it as the sandbox's logs link at creation, and every start of the
// sandbox writes there. A directory an earlier sandbox of the same name left
// is reused: its logs continue.
//
// The directory's modification time is set to now: the node's log sweeper
// keeps the live files of a directory changed within its period, so the
// sandbox about to start in it, which the runtime does not list yet, keeps
// the lock and logs it opens.
func (m *Manager) logDir(name string) (string, error) {
	// Caller validation: without a log root the runtime would keep the logs
	// inside the sandbox's directory, which goes with the sandbox.
	if m.logRoot == "" {
		return "", errors.New("no sandbox log directory is configured")
	}
	dir := LogDir(m.logRoot, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create the sandbox log directory %s: %w", dir, err)
	}
	now := time.Now()
	if err := os.Chtimes(dir, now, now); err != nil {
		return "", fmt.Errorf("mark the sandbox log directory %s in use: %w", dir, err)
	}
	return dir, nil
}

// GuestBaseVersion is the distributed-sbx base version the topic's guest reported
// when this manager booted it. Empty for a topic this process did not boot, and
// for a boot that ran no managed contract — no answer, rather than a wrong one.
func (m *Manager) GuestBaseVersion(topic string, generation uint64) string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.baseVersions[protocol.TopicResourceIdentity(topic, generation)]
}

// attach connects to a running VM the manager is not already holding.
func (m *Manager) attach(ctx context.Context, topic string, generation uint64) error {
	identity := protocol.TopicResourceIdentity(topic, generation)
	release, err := m.locks.acquire(ctx, identity)
	if err != nil {
		return err
	}
	defer release()

	m.mu.Lock()
	_, already := m.attached[identity]
	m.mu.Unlock()
	if already {
		return nil
	}

	name, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	handle, err := m.runtime.GetSandbox(ctx, name)
	if err != nil {
		return fmt.Errorf("looking up the VM of topic %s: %w", topic, err)
	}
	sb, err := handle.Connect(ctx)
	if err != nil {
		return fmt.Errorf("reconnecting to the VM of topic %s: %w", topic, err)
	}
	m.adoptMachine(name)
	// Counted without refusing: a VM that survived a restart is already
	// running whatever the cap says now, and it fills a slot for the next
	// start rather than being orphaned.
	m.cap.note(identity)

	m.mu.Lock()
	m.attached[identity] = sb
	m.startReader(identity, topic, sb)
	m.mu.Unlock()
	return nil
}

// startReader launches the log reader for a freshly attached VM with a configured
// consumer. Called with mu held; launching a reader does not block.
func (m *Manager) startReader(identity, topic string, sb attachedSandbox) {
	if m.onDenials == nil && m.onNotice == nil { // No configured log consumer needs a reader.
		return
	}
	if _, running := m.readers[identity]; running {
		return
	}
	m.readers[identity] = startDenyReader(topic, sb, m.onDenials, m.onNotice, m.log)
}

// takeReader removes a topic's reader from the map under mu and returns it, for
// the caller to stop outside the lock — stopping waits for the reader's
// goroutine, which must not happen while mu is held.
func (m *Manager) takeReader(identity string) *denyReader {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.readers[identity]
	delete(m.readers, identity)
	// The guest's reported base version goes with its reader: both belong to
	// one running VM, and every path that stops or replaces one comes through
	// here. Keeping it would grow a map for the life of the daemon and answer
	// for a VM that no longer exists.
	delete(m.baseVersions, identity)
	return r
}

// stopAndCapture stops the topic's VM and captures its disk into the topic's
// snapshot group. Snapshots require a stopped sandbox, which is why archive and
// soft reset both cost a stop.
//
// report is the soft reset's progress seam; archive passes nil, because an
// idle stop has no operation and nobody is watching it.
func (m *Manager) stopAndCapture(ctx context.Context, topic string, generation uint64, report ProgressFunc) error {
	// Every label this boot left, carried onto the snapshot unchanged: the
	// storage association and the minted secrets the boot registered are both
	// facts about the disk the next boot re-attaches to.
	labels, err := m.rootLabels(ctx, topic, generation)
	if err != nil {
		return err
	}
	report.report(PhaseStopping, "")
	if err := m.stop(ctx, topic, generation); err != nil {
		return err
	}
	report.report(PhaseSnapshotting, "")
	return m.captureRoot(ctx, topic, generation, labels)
}

// captureRoot publishes the stopped VM's disk as a new member of the topic's
// snapshot group, then makes that member the group's head. Members are
// immutable, so a capture never replaces one: the group holds the older head
// beside the new one until pruneSnapshots runs after the step that depends on
// the new head, and an interruption anywhere in between leaves a group whose
// head is a complete disk of this topic.
//
// The runtime advances the head itself when the capture descends from it,
// which a VM booted from the head does. A capture it did not advance to — the
// VM booted from the image beside an older group — is selected here.
func (m *Manager) captureRoot(ctx context.Context, topic string, generation uint64, labels map[string]string) error {
	group, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	capture, err := m.runtime.SnapshotCreate(ctx, microsandbox.SnapshotCreateOptions{
		// Unique per capture and never reused: members are immutable.
		Name:        "root-" + strconv.FormatInt(time.Now().UnixNano(), 10),
		Group:       group,
		FromSandbox: group,
		Labels:      labels,
	})
	if err != nil {
		return fmt.Errorf("snapshotting the VM of topic %s: %w", topic, err)
	}
	if !capture.HeadChanged {
		if _, err := m.runtime.SnapshotHead(ctx, group+":"+capture.ID); err != nil {
			return fmt.Errorf("selecting the new snapshot of topic %s: %w", topic, err)
		}
	}
	return nil
}

// snapshotMembers is the topic's snapshot group: the head's ID, empty when the
// group has none, and every member's ID. The members are listed first: the
// runtime answers a head read for a group it never created with an I/O error
// rather than a not-found one, and a group without members has no head to
// read.
func (m *Manager) snapshotMembers(ctx context.Context, topic string, generation uint64) (string, []string, error) {
	group, err := SandboxName(topic, generation)
	if err != nil {
		return "", nil, err
	}
	handles, err := m.runtime.SnapshotList(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("listing snapshots: %w", err)
	}
	var members []string
	for _, handle := range handles {
		if in := handle.Group(); in != nil && *in == group {
			members = append(members, handle.ID())
		}
	}
	if len(members) == 0 {
		return "", nil, nil
	}
	head, err := m.runtime.SnapshotHead(ctx, group)
	if err != nil && !microsandbox.IsKind(err, microsandbox.ErrSnapshotNotFound) {
		return "", nil, fmt.Errorf("reading the snapshot head of topic %s: %w", topic, err)
	}
	return head, members, nil
}

// pruneSnapshots removes every member of the topic's snapshot group but its
// head, leaving the one snapshot a topic keeps. It runs only after the step
// that depended on the head succeeded — the boot from it, or the sandbox's
// removal on an archive — so the members it takes are never the disk that
// step still needed.
func (m *Manager) pruneSnapshots(ctx context.Context, topic string, generation uint64) error {
	head, members, err := m.snapshotMembers(ctx, topic, generation)
	if err != nil {
		return err
	}
	if head == "" {
		return nil
	}
	group, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	for _, id := range members {
		if id == head {
			continue
		}
		if err := m.runtime.SnapshotRemove(ctx, group+":"+id); err != nil && !microsandbox.IsKind(err, microsandbox.ErrSnapshotNotFound) {
			return fmt.Errorf("pruning a superseded snapshot of topic %s: %w", topic, err)
		}
	}
	return nil
}

// vmStopTimeout bounds how long stop waits for a VM to shut down. The runtime
// waits on the guest without a deadline of its own and gives a guest whose
// init took over PID 1 — systemd in the managed image — up to 120 seconds to
// flush and power off; the rest is margin for the runtime's own teardown.
// Reaching it ends the wait and kills nothing, so the VM may still be running.
const vmStopTimeout = 150 * time.Second

// stop stops the topic's VM and releases the manager's connection to it. A
// sandbox that is not there is not an error — delete calls this, and deleting
// what is already gone is the point.
func (m *Manager) stop(ctx context.Context, topic string, generation uint64) error {
	identity := protocol.TopicResourceIdentity(topic, generation)
	name, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	// The reader holds the sandbox's log stream, so it goes before the sandbox
	// is stopped or its handle released.
	if r := m.takeReader(identity); r != nil {
		r.stop()
	}

	m.mu.Lock()
	sb, attached := m.attached[identity]
	m.mu.Unlock()

	if attached {
		stopCtx, cancel := context.WithTimeout(ctx, vmStopTimeout)
		err := sb.Stop(stopCtx)
		cancel()
		if err != nil {
			// A stop deadline does not prove the VM stopped. Keep its handle and
			// capacity reservation so retry and explicit force-stop remain possible.
			m.mu.Lock()
			m.startReader(identity, topic, sb)
			m.mu.Unlock()
			return fmt.Errorf("stopping the VM of topic %s: %w", topic, err)
		}
		// The handle has to go before anything creates this name again: the
		// runtime refuses to replace a sandbox whose live handle is still held.
		// Close on a stopped sandbox stops nothing.
		if err := sb.Close(); err != nil {
			return fmt.Errorf("releasing the VM of topic %s: %w", topic, err)
		}
		m.mu.Lock()
		delete(m.attached, identity)
		m.mu.Unlock()
		m.cap.release(identity)
		return nil
	}

	// Not attached: it may still be running, booted by a previous daemon that
	// this manager has not reconciled onto.
	handle, err := m.runtime.GetSandbox(ctx, name)
	if err != nil {
		if microsandbox.IsKind(err, microsandbox.ErrSandboxNotFound) {
			m.cap.release(identity)
			return nil
		}
		return fmt.Errorf("looking up the VM of topic %s: %w", topic, err)
	}
	if handle.Status() == microsandbox.SandboxStatusStopped || handle.Status() == microsandbox.SandboxStatusCrashed {
		m.cap.release(identity)
		return nil
	}
	stopCtx, cancel := context.WithTimeout(ctx, vmStopTimeout)
	defer cancel()
	if err := handle.Stop(stopCtx); err != nil {
		return fmt.Errorf("stopping the VM of topic %s: %w", topic, err)
	}
	m.cap.release(identity)
	return nil
}

// deleteStep is one half of a delete, named so a test that stops between the
// halves can say which one it ran.
type deleteStep struct {
	what string
	run  func(ctx context.Context, topic string, generation uint64) error
}

// deleteSteps is a delete, in the order the halves have to happen in. It is a
// list rather than two statements in delete because the order is the whole
// safety property, and a list is something a test can walk one half at a time.
//
// The snapshot goes first, and nothing before it may stop the VM. A delete can
// be interrupted — the node killed between the halves, the second half simply
// erroring — and reconciliation reads whatever that leaves:
//
//   - snapshot gone, VM still running: a running unmarked topic, which comes
//     back failed. The mark is cleared before the delete is called
//     (Node.ForgetTopic, Node.HardResetTopic), so failed is the honest read,
//     and its recovery is the hard reset that was interrupted in the first
//     place.
//   - snapshot gone, VM stopped or gone: absent. The next create boots fresh
//     from the image, which is what the delete was for.
//
// Every other order passes through "a snapshot and no running VM", and that is
// an archived topic (Reconciliation): the operator who hard reset a topic
// because a credential leaked into its disk, or because the disk is broken,
// would be offered that disk back on the topic's next attachment. Stopping
// first is enough to produce it, so the stop belongs in the second half with
// the removal it serves.
//
// Removing a snapshot out from under a running VM is safe, and the runtime is
// where that is settled rather than here: a snapshot boot copies the captured
// upper into the sandbox rather than referencing it.
//
// A topic with managed storage is the exception: delete stops its VM before
// these steps, because managed data is not deleted after an unacknowledged
// shutdown. A delete interrupted between that stop and the snapshot's removal
// leaves a stopped VM and its snapshot, which Reconciliation reports as
// archived, with no mark or fence check. For a deleted topic, the removal of
// the hub's row, the forget errand and the node's startup reap of unclaimed
// sandboxes keep it from being offered back. For an interrupted Destroy &
// recreate, the pending Recreate at the new generation, the node's refusal of
// the generation mismatch and the cleanup proof a Recreate needs keep it from
// being offered back (docs/idl/0112).
func (m *Manager) deleteSteps() []deleteStep {
	return []deleteStep{
		{"removing the snapshot", m.discardSnapshots},
		{"removing the sandbox", m.removeSandbox},
	}
}

// delete removes the topic's snapshot and its sandbox, in that order.
func (m *Manager) delete(ctx context.Context, topic string, generation uint64) error {
	// Managed data is not deleted after an unacknowledged shutdown. The node's
	// durable destructive intent fences reuse of the retained root during retry.
	if m.storage != nil {
		if err := m.stop(ctx, topic, generation); err != nil {
			return err
		}
	}
	for _, step := range m.deleteSteps() {
		if err := step.run(ctx, topic, generation); err != nil {
			return err
		}
	}
	return nil
}

// discardSnapshots takes the topic's snapshot group away and touches nothing
// else — in particular it does not stop the VM, for deleteSteps' reason. The
// runtime refuses to remove a head while other members remain, so the other
// members go first and the head last; an interruption leaves the head, which
// is still a complete disk of the topic and is discarded again on retry.
//
// A topic with no snapshot is not an error: deleting what is already gone is
// the point. The runtime keeps the emptied group's directory, which holds no
// member and so lists as nothing.
func (m *Manager) discardSnapshots(ctx context.Context, topic string, generation uint64) error {
	head, members, err := m.snapshotMembers(ctx, topic, generation)
	if err != nil {
		return err
	}
	group, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	if head != "" {
		members = append(slices.DeleteFunc(members, func(id string) bool { return id == head }), head)
	}
	for _, id := range members {
		if err := m.runtime.SnapshotRemove(ctx, group+":"+id); err != nil && !microsandbox.IsKind(err, microsandbox.ErrSnapshotNotFound) {
			return fmt.Errorf("removing the snapshot of topic %s: %w", topic, err)
		}
	}
	return nil
}

// removeSandbox stops the topic's VM if it is running and takes its persisted
// state away. The snapshot, if there is one, is untouched.
func (m *Manager) removeSandbox(ctx context.Context, topic string, generation uint64) error {
	if err := m.stop(ctx, topic, generation); err != nil {
		return err
	}
	name, err := SandboxName(topic, generation)
	if err != nil {
		return err
	}
	if err := m.runtime.RemoveSandbox(ctx, name); err != nil &&
		!microsandbox.IsKind(err, microsandbox.ErrSandboxNotFound) {
		return fmt.Errorf("removing the VM of topic %s: %w", topic, err)
	}
	if m.storage != nil {
		observed, err := m.storage.Observe(ctx, topic)
		if err != nil {
			return err
		}
		if observed.Resources.Token.Topic != "" && observed.Resources.Token.Generation == generation {
			if err := m.storage.Release(ctx, storage.Stopped{Token: observed.Resources.Token, Acknowledged: true}); err != nil {
				return err
			}
		}
	}
	return nil
}

// hasSnapshot reports whether the topic's snapshot group has a head to boot
// from.
func (m *Manager) hasSnapshot(ctx context.Context, topic string, generation uint64) (bool, error) {
	head, _, err := m.snapshotMembers(ctx, topic, generation)
	if err != nil {
		return false, err
	}
	return head != "", nil
}

// createOptions maps a resolved sandbox config onto the runtime's options for
// the topic's boot.
func createOptions(cfg *sandbox.Config, checkout, snapshot, guestImage string, grants []sandbox.OAuthGrant, registry *RegistryAuth, clone *CloneSecret, service *ServiceSecret, static []*StaticSecret, logLevel protocol.SandboxLogLevel) ([]microsandbox.SandboxOption, error) {
	policy, declared := networkPolicy(cfg, grants, clone, service, static)
	for _, rule := range policy.Rules {
		// Application TCP rules select IPv4 listeners for both guest families.
		// The runtime's combined UDP/TCP DNS rule keeps its gateway handling.
		if rule.Destination != hostGroup || len(rule.Protocols) != 1 || rule.Protocols[0] != microsandbox.PolicyProtocolTCP {
			continue
		}
		port, err := strconv.ParseUint(rule.Port, 10, 16)
		// Caller validation: never boot a partially mapped host-alias policy.
		if err != nil || port == 0 {
			return nil, fmt.Errorf("host-alias TCP port must be between 1 and 65535, got %q", rule.Port)
		}
		policy.HostAliasIPv4Ports = append(policy.HostAliasIPv4Ports, uint16(port))
	}
	claims := interceptClaims(grants, clone, service, static)
	applyTLSBypass(policy, declared, claims, logLevel)
	if len(claims) > 0 {
		bundle, err := upstreamCertificateBundle()
		if err != nil {
			return nil, err
		}
		if bundle != "" {
			if policy.TLS == nil {
				policy.TLS = &microsandbox.TLSConfig{}
			}
			verify := true
			policy.TLS.VerifyUpstream = &verify
			// Host-side trust only: this path is not mounted into the guest or
			// added to its environment, and carries no repository credential.
			policy.TLS.UpstreamCACerts = []string{bundle}
		}
	}
	if clone != nil && clone.requireTLS {
		cloneURL, err := url.Parse("https://" + clone.egress)
		if err != nil {
			return nil, fmt.Errorf("parse clone TLS authority: %w", err)
		}
		port := cloneURL.Port()
		if port == "" {
			port = "443"
		}
		number, err := strconv.ParseUint(port, 10, 16)
		// Caller validation: an HTTPS credential cannot be registered behind a
		// port that the TLS interceptor does not inspect or cannot represent.
		if err != nil || number == 0 {
			return nil, errors.New("clone HTTPS port must be between 1 and 65535")
		}
		if number != 443 {
			if policy.TLS == nil {
				policy.TLS = &microsandbox.TLSConfig{}
			}
			verify := true
			policy.TLS.VerifyUpstream = &verify
			policy.TLS.InterceptedPorts = []uint16{443, uint16(number)}
		}
	}
	opts := []microsandbox.SandboxOption{
		// Detached, so the VM outlives the daemon process that booted it.
		microsandbox.WithDetached(),
		microsandbox.WithNetwork(policy),
	}
	labels, err := mintedSecretsLabels(cfg.MintedSecretNames)
	if err != nil {
		return nil, err
	}
	if cfg.ManagedStorage != nil {
		managed, err := managedLabels(*cfg.ManagedStorage, false)
		if err != nil {
			return nil, err
		}
		maps.Copy(labels, managed)
		capacity := cfg.ManagedStorage.Settings.Capacities.RootBytes
		// The hub command is validated again at the runtime's integer boundary.
		if capacity <= 0 || capacity%(1<<20) != 0 || capacity/(1<<20) > math.MaxUint32 {
			return nil, errors.New("managed root capacity must be positive whole MiB")
		}
		docker := cfg.ManagedStorage.Settings.Enabled
		opts = append(opts, microsandbox.WithInit(microsandbox.Init.Cmd(ManagedSandboxInit, microsandbox.InitOptions{Args: []string{DockerInitArgument(docker)}})))
		if snapshot == "" {
			opts = append(opts, microsandbox.WithRootDisk(microsandbox.RootDisk.Managed(uint32(capacity/(1<<20)))))
		}
	}
	if len(labels) > 0 {
		opts = append(opts, microsandbox.WithLabels(labels))
	}
	if logLevel == protocol.SandboxLogOff {
		opts = append(opts, microsandbox.WithQuietLogs())
	} else {
		opts = append(opts, microsandbox.WithLogLevel(microsandbox.LogLevel(logLevel)))
	}
	if clone != nil {
		// Placeholders may travel in tool output and model requests unchanged;
		// only Allow grants substitution of the real credential.
		// The clone credential, registered host-side: the runtime's proxy swaps
		// the placeholder for the real PAT on the wire toward the repo host
		// alone, so the value below never crosses into the VM. The env var is
		// the one the clone's credential helper reads — the runtime injects it
		// into the guest holding the placeholder.
		requireTLS := clone.requireTLS
		opts = append(opts, microsandbox.WithSecrets(microsandbox.SecretEntry{
			EnvVar:             tokenVar,
			Value:              clone.token,
			Allow:              []string{clone.host},
			Placeholder:        clone.placeholder,
			Passthrough:        []string{"*"},
			RequireTLSIdentity: &requireTLS,
		}))
	}
	if service != nil {
		// The explicit repo-service grant: the same PAT a second time, behind
		// the placeholder every guest terminal already carries in GH_TOKEN —
		// injected here again under the catalog entry's own env var — allowed
		// toward the entry's inject domains alone. Two entries, one value: the
		// runtime substitutes whichever placeholder appears.
		requireTLS := service.requireTLS
		opts = append(opts, microsandbox.WithSecrets(microsandbox.SecretEntry{
			EnvVar:             service.envVar,
			Value:              service.token,
			Allow:              service.hosts,
			Placeholder:        service.placeholder,
			Passthrough:        []string{"*"},
			RequireTLSIdentity: &requireTLS,
		}))
	}
	for _, secret := range static {
		// The project's own declared secrets, on the same wire path as the two
		// above: the operator's value host-side, the per-topic placeholder in
		// the guest under the declared name, substitution only toward the
		// destinations `secrets.allow` named. TLS is required — these are
		// third-party API credentials bound to hostnames the config refuses to
		// let be IP literals, so there is no case where handing one to an
		// unverified peer is what the operator asked for.
		requireTLS := true
		opts = append(opts, microsandbox.WithSecrets(microsandbox.SecretEntry{
			EnvVar:             secret.envVar,
			Value:              secret.value,
			Allow:              secret.allow,
			Placeholder:        secret.placeholder,
			Passthrough:        []string{"*"},
			RequireTLSIdentity: &requireTLS,
		}))
	}
	grantVars := make(map[string]string, 2*len(grants))
	for _, grant := range grants {
		// One runtime grant per selected OAuth service: its own broker grant
		// id, its own inject hosts, its own token endpoint and its own
		// sentinels. The env vars the runtime injects the sentinels into carry
		// the service name for the same reason — the guest has one environment,
		// and two grants under one name would leave a topic holding whichever
		// grant happened to be composed last.
		//
		// A collision refuses the boot. Catalog.Validate refuses the same
		// catalog at load, so a node an operator runs never reaches this — it
		// stands because createOptions is the one place runtime options are
		// built, and a VM that booted with two grants under one variable would
		// be the silent last-one-wins this naming exists to end.
		access, refresh := sandbox.OAuthEnvVar("ACCESS", grant.Service), sandbox.OAuthEnvVar("REFRESH", grant.Service)
		for _, name := range []string{access, refresh} {
			if owner, taken := grantVars[name]; taken {
				return nil, fmt.Errorf(
					"oauth: services %q and %q both need the guest variable %s; rename one in the service catalog",
					owner, grant.Service, name,
				)
			}
			grantVars[name] = grant.Service
		}
		inject := make([]string, 0, len(grant.OAuth.Inject))
		for _, target := range grant.OAuth.Inject {
			inject = append(inject, target.Domain)
		}
		secret := microsandbox.OAuthSecretConfig{
			BrokerEndpoint: grant.BrokerSocket, GrantID: grant.ID,
			TokenEndpoint: grant.OAuth.TokenEndpoint, InjectHosts: inject,
			AccessTokenField: grant.OAuth.Fields.Access, RefreshTokenField: grant.OAuth.Fields.Refresh,
			OmitTokenResponseFields: slices.Clone(grant.OAuth.OmitTokenResponseFields),
			AccessEnvVar:            access,
			RefreshEnvVar:           refresh,
			AccessSentinel:          grant.AccessSentinel, RefreshSentinel: grant.RefreshSentinel,
			// Caller identity: OpenCode and Claude share the Anthropic endpoint,
			// but only OpenCode's native login emits the explicit grant marker.
			RequireGrantMarker: grant.OAuth.OpenCode != nil && grant.OAuth.OpenCode.Integration == "anthropic",
		}
		for _, endpoint := range grant.OAuth.Mint {
			// An endpoint whose response carries a secret nothing else in this
			// grant knows about. Catalog.Validate has already refused any whose
			// host and port are not opened by the service's own network.allow
			// lines, inject domains or endpoints, so networkPolicy needs no
			// entry for it — and a mint endpoint the firewall would have denied
			// is a catalog error rather than a widening made here.
			secret.MintEndpoints = append(secret.MintEndpoints, microsandbox.OAuthMintEndpoint{
				Host: endpoint.Host, Path: endpoint.Path, Field: endpoint.Field,
				Port: uint16(endpoint.TCPPort()), //nolint:gosec // the catalog holds the port to 1..65535
			})
		}
		if device := grant.OAuth.Device; device != nil {
			// The device pair travels only for a device flow. Left set on a
			// code-flow grant the runtime would treat two more URLs as part of
			// the protocol it reads tokens out of, which is the catalog's
			// business to decide and not this function's.
			secret.DeviceCodeEndpoint = device.CodeEndpoint
			secret.PollEndpoint = device.PollEndpoint
			secret.PollSecretFields = slices.Clone(device.PollSecrets)
		}
		opts = append(opts, microsandbox.WithOAuthSecrets(secret))
	}

	if snapshot != "" {
		// The snapshot carries the rootfs and the image it was pinned to, so
		// the config's image is deliberately not applied here — changing the
		// image means a hard reset, and everything else in the config still
		// applies over the restored disk.
		opts = append(opts, microsandbox.WithFromSnapshot(snapshot))
	} else {
		if cfg.ResolvedImage == "" {
			return nil, errors.New("image: no image to boot from")
		}
		opts = append(opts, microsandbox.WithImage(cfg.ResolvedImage))
		if IsBuiltImage(cfg.ResolvedImage) {
			// A project Dockerfile's image lives in this runtime's cache and
			// nowhere else — there is no registry to pull it from, and a
			// runtime that went looking would fail on a name it cannot
			// resolve rather than boot the image it already holds.
			opts = append(opts, microsandbox.WithPullPolicy(microsandbox.PullPolicyNever))
		}
		if registry != nil {
			// A pulled image — the default, or a project image whose host the
			// operator stored a credential for: pulled with the hub's
			// credential, and always pulled, so revoked access and image
			// updates take effect on the next image-based creation even when
			// the image is cached.
			opts = append(
				opts,
				microsandbox.WithRegistryAuth(microsandbox.RegistryAuth{
					Username: registry.Username,
					Password: registry.Password,
				}),
				microsandbox.WithPullPolicy(microsandbox.PullPolicyAlways),
			)
		}
	}

	// The sizes are ints a project wrote and sandbox.Config.Validate checked
	// for being positive and nothing else, so a project asking for 4000 CPUs is
	// a config that reaches here — and the runtime's own field is a uint8, which
	// would take that number and boot a VM with 160. Refused instead, naming the
	// key, which is how the rest of a bad config is reported.
	if cfg.CPUs != nil {
		if *cfg.CPUs > math.MaxUint8 {
			return nil, fmt.Errorf("cpus: %d is more than a VM can have", *cfg.CPUs)
		}
		opts = append(opts, microsandbox.WithCPUs(uint8(*cfg.CPUs)))
	}
	if cfg.Memory != nil {
		if *cfg.Memory > math.MaxUint32 {
			return nil, fmt.Errorf("memory: %d MiB is more than a VM can have", *cfg.Memory)
		}
		opts = append(opts, microsandbox.WithMemory(uint32(*cfg.Memory)))
	}

	mounts, err := hostMounts(cfg, checkout)
	if err != nil {
		return nil, err
	}
	// The /opt/distributed layer: one raw filesystem image, attached as a block
	// device and mounted read-only. Read-only is the guest's own kernel refusing
	// the write, so the agent — guest root — cannot replace the binary its own
	// attention reports run through, nor the keyless SSH agent helper.
	//
	// A disk rather than a bind mount of a host directory, which is what this
	// was: the image is built once at the node's build time and is the same
	// bytes on every machine, so there is no host-side tree for a running node
	// to have written into and nothing for virtiofs to translate. nosuid and
	// nodev on top, because the layer carries two ordinary executables and has
	// no business carrying a setuid bit or a device node — noexec is
	// deliberately NOT set, since running those two executables is the point.
	if mounts == nil {
		mounts = map[string]microsandbox.MountConfig{}
	}
	if guestImage != "" {
		mounts[LayerMount] = microsandbox.Mount.Disk(guestImage, microsandbox.DiskOptions{
			Format:   "raw",
			Fstype:   "ext4",
			Readonly: true,
			Nosuid:   true,
			Nodev:    true,
		})
	}
	opts = append(opts, microsandbox.WithMounts(mounts))
	return opts, nil
}

// hostMounts turns the config's host.expose allowlist into one read-only bind
// mount per entry, under HostMount.
//
// Read-only here is the guest's kernel refusing the write, not a mode the guest
// could take off again: the runtime mounts the virtiofs share MS_RDONLY and the
// host-side daemon rejects every mutating operation on top of that. The guest
// runs as root and a copy it owned would be its to chmod; this is not.
//
// The mounts are per entry rather than per file, so an exposed directory is one
// mount and the guest sees the directory as the host has it now. What that
// costs is stated where the allowlist is designed: /mnt/host itself is an
// ordinary directory in the guest's own rootfs, so the guest can make files
// beside the mount points — on its own disk, reaching nothing on the host.
func hostMounts(cfg *sandbox.Config, checkout string) (map[string]microsandbox.MountConfig, error) {
	// Caller validation: an ad-hoc sandbox must never expose a host directory.
	if checkout == "" {
		return nil, nil
	}
	paths, err := exposedPaths(checkout, cfg.Host.Expose)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, nil
	}

	mounts := make(map[string]microsandbox.MountConfig, len(paths))
	for _, p := range paths {
		mounts[p.Guest] = microsandbox.Mount.Bind(p.Host, microsandbox.MountOptions{Readonly: true})
	}
	return mounts, nil
}

// allowlistNetwork is the base both boots build their allowlist on: deny in
// both directions, DNS open.
//
// Strict hostname mode is off. The runtime turns it on by default, and then
// refuses HTTPS it does not intercept whenever only a hostname rule allows it,
// because it will not take the TLS SNI as the request's authority. Every
// `network.allow` entry is a hostname rule, and a boot intercepts only the
// destinations a secret is substituted into (applyTLSBypass), so strict mode
// would deny HTTPS to every other allowed host — and to all of them on a boot
// that registers no secret. Off, the runtime matches the SNI against the rule,
// the allowlist's contract since the sandbox shipped.
func allowlistNetwork() *microsandbox.NetworkConfig {
	return &microsandbox.NetworkConfig{
		DefaultEgress:  microsandbox.PolicyActionDeny,
		DefaultIngress: microsandbox.PolicyActionDeny,
		Rules:          []microsandbox.PolicyRule{microsandbox.Rule.AllowDNS()},
		DisableStrict:  true,
	}
}

// networkPolicy turns the config's egress allowlist into the runtime's ordered
// rule list: DNS, then the allowed hosts, then deny everything in both
// directions. Ingress is denied too — the node reaches a VM through the SDK,
// not over the network.
//
// One destination is one rule: a selected service's support host, the clone's
// repo host, a grant's inject domain and an operator's own allow line collapse
// rather than stack when they name the same place — a GitHub repository with
// the repo-service grant would otherwise carry github.com twice.
func networkPolicy(cfg *sandbox.Config, grants []sandbox.OAuthGrant, clone *CloneSecret, service *ServiceSecret, static []*StaticSecret) (*microsandbox.NetworkConfig, []string) {
	net := allowlistNetwork()
	seen := map[string]struct{}{}
	var declared []string
	allow := func(entry string) { addNetworkAllow(net, seen, &declared, entry) }
	if cfg.ManagedStorage != nil && cfg.ManagedStorage.Settings.Enabled {
		// Public Docker Hub, and every registry the operator approved this
		// topic's guest to pull from. The hub's own static pull credentials
		// still reach no guest: a private registry is open here because an
		// approved mapping mints the guest its own token for that host.
		// An approved authority carries its own port when it has one, and the
		// allow rule's own 443 default covers the ones that do not.
		for _, host := range cfg.GuestRegistries {
			allow(host)
		}
		for _, entry := range []string{
			"registry-1.docker.io:443", "auth.docker.io:443", "production.cloudflare.docker.com:443",
			"production.cloudfront.docker.com:443",
			"docker-images-prod.6aa30f8b08e16409b46e0173d6de2f56.r2.cloudflarestorage.com:443",
		} {
			allow(entry)
		}
	}
	for _, entry := range cfg.Network.Allow {
		allow(entry)
	}
	for _, grant := range grants {
		for _, inject := range grant.OAuth.Inject {
			allow(inject.Domain)
		}
		// Every endpoint of the flow, not the token endpoint alone: a device
		// login whose code or poll endpoint the firewall never opened is a
		// guest sitting on a request that times out, with the catalog entry
		// that configured it looking entirely correct.
		for _, endpoint := range grant.OAuth.Endpoints() {
			if parsed, err := url.Parse(endpoint); err == nil {
				allow(parsed.Host)
			}
		}
	}
	if clone != nil {
		// The system bootstrap destination: declaring the clone secret is what
		// grants the egress its substitution needs, so the repo host is never
		// duplicated into network.allow by hand.
		allow(clone.egress)
	}
	if service != nil {
		// The explicit grant's destinations, under the same rule as the clone:
		// declaring where the secret may travel is what opens the route there.
		for _, host := range service.hosts {
			allow(host)
		}
	}
	for _, secret := range static {
		// SBX-09's rule, for the project's own secrets: declaring a destination
		// grants the network access for it, so `secrets.allow` never has to be
		// copied into `network.allow`. The entries are the project's own text —
		// ports and leading-dot suffixes intact — so the firewall reads them
		// exactly as it reads a `network.allow` line.
		for _, entry := range secret.egress {
			allow(entry)
		}
	}
	return net, declared
}

// interceptClaims is every destination this boot's registered secrets may be
// substituted into: the clone's repository host, the repo-service grant's
// inject domains, each project secret's own destinations in the form it was
// registered under, every OAuth grant's inject domains
// and the endpoints of its flow. Read from the same values the secret registrations below are
// built from, so a destination cannot be claimed in one and forgotten in the
// other.
func interceptClaims(grants []sandbox.OAuthGrant, clone *CloneSecret, service *ServiceSecret, static []*StaticSecret) []interceptClaim {
	var claims []interceptClaim
	add := func(destination string) {
		if claim, ok := claimOf(destination); ok {
			claims = append(claims, claim)
		}
	}
	if clone != nil {
		add(clone.host)
	}
	if service != nil {
		for _, host := range service.hosts {
			add(host)
		}
	}
	for _, secret := range static {
		for _, host := range secret.allow {
			add(host)
		}
	}
	for _, grant := range grants {
		for _, inject := range grant.OAuth.Inject {
			add(inject.Domain)
		}
		for _, endpoint := range grant.OAuth.Endpoints() {
			if parsed, err := url.Parse(endpoint); err == nil {
				add(parsed.Hostname())
			}
		}
		for _, endpoint := range grant.OAuth.Mint {
			add(endpoint.Host)
		}
	}
	return claims
}

// applyTLSBypass leaves the policy's own allowed destinations unintercepted
// wherever no claim reaches them, which is what lets a client with a trust
// store of its own — a Docker build step above all — verify the chain it is
// handed. The destinations are the names addNetworkAllow recorded, so whatever
// opened a route decides its interception too and neither list can drift from
// the other.
func applyTLSBypass(net *microsandbox.NetworkConfig, declared []string, claims []interceptClaim, logLevel protocol.SandboxLogLevel) {
	if len(claims) == 0 {
		// Defends the boot that registers no secret: the runtime turns
		// interception on because a secret was registered, so a bypass list
		// handed to a boot without one would switch it on to then switch it
		// off per host — and drop the QUIC that is flowing today.
		return
	}
	if logLevel == protocol.SandboxLogTrace {
		// Defends the trace capture, which is documented as recording complete
		// intercepted requests and responses: a spliced connection is recorded
		// nowhere, so the one level that exists to read traffic intercepts all
		// of it.
		return
	}
	if bypass := tlsBypass(declared, claims); len(bypass) > 0 {
		net.TLS = &microsandbox.TLSConfig{Bypass: bypass}
	}
}

// addNetworkAllow turns one destination into one rule, whoever declared it:
// project, operator and selected-service `network.allow` lines, a grant's
// inject domain, the clone's repo host or a project secret's destination all
// arrive here as the text they were written as, and leave as the rule the
// firewall reads. egressDestination is applied here rather than at any one of
// those callers, because "declaring a destination opens the route to it" has
// to be true for all of them or it is a rule with exceptions nobody can see.
//
// The name is recorded beside the rule for the same reason: what interception
// a destination gets is decided from the name it was declared under, which the
// rule no longer holds once the alias has become a group.
func addNetworkAllow(net *microsandbox.NetworkConfig, seen map[string]struct{}, declared *[]string, entry string) {
	if name, _ := sandbox.SplitHost(strings.ToLower(entry)); name != "" && !slices.Contains(*declared, name) {
		*declared = append(*declared, name)
	}
	destination, port := splitAllow(egressDestination(entry))
	key := destination + ":" + port
	if _, dup := seen[key]; dup {
		return
	}
	seen[key] = struct{}{}
	net.Rules = append(net.Rules, microsandbox.PolicyRule{
		Action: microsandbox.PolicyActionAllow, Direction: microsandbox.PolicyDirectionEgress,
		Destination: destination, Protocols: []microsandbox.PolicyProtocol{microsandbox.PolicyProtocolTCP}, Port: port,
	})
}
