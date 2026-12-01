package node_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/daemon/opencodetest"

	"github.com/SvenAndBits/distributed-sbx/daemon/claudecredentials"
	"github.com/SvenAndBits/distributed-sbx/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/daemon/opencodecredentials"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/guestshell"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/projectimage"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/protocol"
)

// logSink is everything the node logged, readable while the node writes it from
// the goroutine that prepares a sandbox.
type logSink struct {
	mu      sync.Mutex
	written strings.Builder
}

func (s *logSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.written.Write(p)
}

func (s *logSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.written.String()
}

// eventually waits for substr to appear in the log and returns the whole of it.
// Preparation runs on a goroutine, so the line the test is about arrives soon
// but not synchronously.
func (s *logSink) eventually(t *testing.T, substr string) string {
	t.Helper()

	deadline := time.Now().Add(callBudget)
	for {
		if got := s.String(); strings.Contains(got, substr) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %q in the log; got:\n%s", substr, s.String())

			return ""
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// recordingSandbox is a SandboxManager that records what the node asks of it,
// so a test can assert a topic event mapped to the right call without a real
// microVM. Each channel is buffered so a call never blocks the node.
type recordingSandbox struct {
	// guestShell answers GuestShell when set: a test that opens a terminal
	// in a sandboxed topic hands the shell resolution a real shell.
	guestShell guestshell.Shell
	// imageAbsent makes ImageDigest answer that the runtime holds no image,
	// which is what a first topic on a fresh node meets; uncached lists
	// single references it misses — the pull-first decision's cache miss.
	imageAbsent bool
	uncached    map[string]bool
	// holds overrides the digest ImageDigest answers per reference: a
	// runtime whose image under a reference was replaced.
	holds map[string]string
	// baseVersion is what the guest answers about its distributed-sbx base
	// version; empty is a guest that does not say.
	baseVersion   string
	removedImages chan string
	prepared      chan string
	// softResets is each topic SoftReset replaced, after its recordings.
	softResets chan string
	// archives is each topic Archive stopped and snapshotted — the seam
	// SBX-17's idle stop drives.
	archives    chan string
	tokens      chan string
	bootstrap   chan vm.BeforeSetup
	deleted     chan string
	deletes     chan string
	deleteCalls chan vm.TopicResources
	guest       chan guestArgvCall
	allows      chan []string
	// oauth is every OAuth grant one boot was composed, in the order the
	// project listed its services — a slice, because a topic that selects two
	// providers gets one grant each.
	oauth chan []sandbox.OAuthGrant
	// statics is the repo-service grant Prepare was handed — the catalog
	// entry's own data when the project listed the service, nil otherwise.
	statics chan *sandbox.StaticService
	// secrets is the project's own declared static secrets — one per name in
	// secrets.allow, already paired with the values the node read out of the
	// checkout's sources.
	secrets chan []*vm.StaticSecret
	// images and auths are the image Prepare was told to boot from and the
	// registry credential it was handed — the node's default selection, or the
	// project's explicit image with nil auth.
	images chan string
	auths  chan *vm.RegistryAuth
	levels chan protocol.SandboxLogLevel
	// hubMCP is the MCP setting each Prepare and SoftReset was handed.
	hubMCP chan bool
	// prepareStarted and releasePrepare make a preparation race deterministic.
	// Prepare deliberately finishes creating its fake VM after cancellation so
	// the node must perform its post-race delete.
	prepareStarted chan struct{}
	releasePrepare chan struct{}
	// prepareCancelled, when armed, is closed the moment Prepare's context is
	// cancelled — so a test can prove that something cancelled the preparation
	// rather than queueing behind it. Prepare still waits for releasePrepare
	// afterwards: unwinding a cancelled build is not instant, and whoever is
	// waiting for this preparation to be over still is.
	prepareCancelled chan struct{}
	cancelledOnce    sync.Once
	// guestArgvStarted and releaseGuestArgv pause after the manager has chosen a
	// runnable guest argv but immediately before the node enters its launch gate.
	guestArgvStarted chan struct{}
	releaseGuestArgv chan struct{}
	// softStarted and releaseSoft gate SoftReset the way prepareStarted gates
	// Prepare, so a racing second soft reset can land while the first is
	// genuinely mid-reset.
	softStarted chan struct{}
	releaseSoft chan struct{}
	// The gates close once: a hard reset runs a second Prepare through the
	// same manager, and a second pass must wait on the released gate rather
	// than close a closed channel.
	prepareOnce   sync.Once
	guestArgvOnce sync.Once
	softOnce      sync.Once
	// wrap, when set, is what GuestArgv returns; it stands in for a VM that is
	// already up before the test does anything. When nil, a topic's VM comes up
	// the way the real one does — Prepare brings it up — and GuestArgv then wraps
	// transparently so an in-guest terminal can start.
	wrap func(topic string, argv []string, cwd string) ([]string, bool)

	// files, when set, is what GuestFiles answers for a topic with a running
	// VM — a fake guest backend the routing tests hand out and assert against.
	files node.GuestFiles

	// archiveErr, when set, is what Archive fails with — a snapshot that
	// would not be taken, which the idle stop must retry rather than delete.
	archiveErr error
	// softErr fails a reset after moving the fake to softFailureState, so
	// lifecycle tests can distinguish retained ready from retained stopped.
	softErr          error
	softFailureState vm.State
	// archiveStarted and releaseArchive gate the first Archive the way the
	// other gates do, so a test can interleave work between the sweep's
	// stamp pass and the stop itself.
	archiveStarted chan string
	releaseArchive chan struct{}
	archiveOnce    sync.Once
	onArchive      func(string)

	// prepareErr, when set, is what Prepare fails with — a VM that would not
	// come up, a setup command that exited non-zero, a base image missing `gh`.
	// The node surfaces it as the topic's preparation failure and starts no
	// terminal on the host.
	prepareErr error
	onPrepare  func(string, uint64)
	// progress, when set, is what Prepare reports instead of the single
	// default clone chunk.
	progress []vm.Progress
	// resetProgress, when set, is what SoftReset reports instead of the three
	// default stop/snapshot/boot announcements.
	resetProgress []vm.Progress
	reconcileErr  error
	// reconcileTopics are the topics a reconcile answers with a running VM
	// reattached; reconcileArchived are the ones it answers with a snapshot
	// and no VM — the idle-stopped topics of SBX-16/17.
	reconcileTopics   []string
	reconcileArchived []string
	// reconcileMidRestore are the topics a reconcile answers with a running VM
	// and a snapshot behind it: a restore or a soft reset booted that snapshot
	// and this node went away before the boot was written down as finished.
	reconcileMidRestore []string
	// reconcileFound is answered verbatim, after the three lists above. The
	// only way to give a generation that is not 1, which is what a topic with
	// resources from more than one generation on the machine needs.
	reconcileFound []vm.Reconciled

	// inventory is what this machine holds, for the startup reap: one entry
	// per topic, naming what its sandbox and snapshot occupy. inventoryErr is
	// a runtime that will not list them — which the reap has to read as
	// "cannot tell", not as "nothing here".
	inventory    []vm.TopicResources
	inventoryErr error
	// onInventory, when set, runs at the top of Inventory. It exists so a test
	// can pin when the machine was enumerated relative to when the hub was
	// asked — the ordering the reap's race argument rests on.
	onInventory func()
	// deleteErr, when set, is a runtime that will not take a VM away: the
	// resources stay on the machine, and whoever asked has to say so rather
	// than count them gone.
	deleteErr error
	onDelete  func(string)

	mu    sync.Mutex
	ready map[string]bool
	// stopped holds the topics Archive stopped and snapshotted, which State
	// answers archived until the next boot.
	stopped map[string]bool
}

// markReady records that a topic's VM is up, as Prepare does once it has
// created and filled it. After this, Sandboxed reports true and GuestArgv wraps.
func (r *recordingSandbox) markReady(topic string, generation uint64) {
	r.mu.Lock()
	r.ready[protocol.TopicResourceIdentity(topic, generation)] = true
	delete(r.stopped, protocol.TopicResourceIdentity(topic, generation))
	r.mu.Unlock()
}

// markStopped is a VM going away under a live preparation entry — the state a
// crashed or stopped VM leaves behind, which every guest seam must refuse.
func (r *recordingSandbox) markStopped(topic string, generation uint64) {
	r.mu.Lock()
	delete(r.ready, protocol.TopicResourceIdentity(topic, generation))
	r.mu.Unlock()
}

func (r *recordingSandbox) isReady(topic string, generation uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.ready[protocol.TopicResourceIdentity(topic, generation)]
}

// guestArgvCall is one GuestArgv the node made, recorded so a test can assert
// the seam handed the wrapper the right inputs.
type guestArgvCall struct {
	topic    string
	argv     []string
	cwd      string
	endpoint string
	declared map[string]string
}

func newRecordingSandbox() *recordingSandbox {
	return &recordingSandbox{
		removedImages: make(chan string, 8),
		prepared:      make(chan string, 8),
		softResets:    make(chan string, 8),
		archives:      make(chan string, 8),
		tokens:        make(chan string, 8),
		bootstrap:     make(chan vm.BeforeSetup, 8),
		deleted:       make(chan string, 8),
		deletes:       make(chan string, 8),
		deleteCalls:   make(chan vm.TopicResources, 8),
		guest:         make(chan guestArgvCall, 8),
		allows:        make(chan []string, 8),
		oauth:         make(chan []sandbox.OAuthGrant, 8),
		statics:       make(chan *sandbox.StaticService, 8),
		secrets:       make(chan []*vm.StaticSecret, 8),
		images:        make(chan string, 8),
		auths:         make(chan *vm.RegistryAuth, 8),
		levels:        make(chan protocol.SandboxLogLevel, 8),
		hubMCP:        make(chan bool, 8),
		ready:         make(map[string]bool),
	}
}

func (r *recordingSandbox) GuestArgv(topic string, generation uint64, argv []string, cwd, endpoint string, declared map[string]string) ([]string, bool) {
	r.guest <- guestArgvCall{topic: topic, argv: append([]string{}, argv...), cwd: cwd, endpoint: endpoint, declared: maps.Clone(declared)}
	var wrapped []string
	var ok bool
	if r.wrap != nil {
		wrapped, ok = r.wrap(topic, argv, cwd)
	} else if r.isReady(topic, generation) {
		// The VM is up: run the harness "in the guest" transparently.
		wrapped, ok = append([]string{}, argv...), true
	}
	if r.guestArgvStarted != nil {
		r.guestArgvOnce.Do(func() { close(r.guestArgvStarted) })
		<-r.releaseGuestArgv
	}

	return wrapped, ok
}

// Sandboxed reports whether a topic has a running VM: one the test pre-armed
// with wrap, or one Prepare has brought up.
func (r *recordingSandbox) Sandboxed(topic string, generation uint64) bool {
	return r.wrap != nil || r.isReady(topic, generation)
}

// GuestFiles hands back whatever backend the test armed, under the same
// readiness rule the real manager applies: no running VM, no backend.
func (r *recordingSandbox) GuestFiles(topic string, generation uint64) (node.GuestFiles, bool) {
	if r.files == nil || !r.Sandboxed(topic, generation) {
		return nil, false
	}

	return r.files, true
}

// GuestRootShell is not ready: this fake runs no guest — its GuestArgv wraps
// transparently on this machine — so there is nothing to run a script in.
func (*recordingSandbox) GuestRootShell(string, uint64) (node.RootShell, bool) { return nil, false }

// GuestShell answers the shell a test set, and not ready otherwise.
func (r *recordingSandbox) GuestShell(string, uint64) (guestshell.Shell, bool) {
	if r.guestShell == nil {
		return nil, false
	}
	return r.guestShell, true
}

func (r *recordingSandbox) GuestRelay(string, uint64) (vm.RelayTarget, bool) { return nil, false }

func (r *recordingSandbox) Reconcile(context.Context) ([]vm.Reconciled, error) {
	found := []vm.Reconciled{}
	for _, topic := range r.reconcileTopics {
		found = append(found, vm.Reconciled{Topic: topic, Generation: 1})
	}
	for _, topic := range r.reconcileArchived {
		found = append(found, vm.Reconciled{Topic: topic, Generation: 1, Archived: true, Snapshot: true})
	}
	for _, topic := range r.reconcileMidRestore {
		found = append(found, vm.Reconciled{Topic: topic, Generation: 1, Snapshot: true})
	}
	found = append(found, r.reconcileFound...)

	return found, r.reconcileErr
}

// ImageDigest answers a digest derived from the reference, so a test can
// tell which image's identity the node reported without a runtime to ask —
// or, for a test about the pull, that the runtime does not hold it:
// wholesale via imageAbsent, or per reference via uncached, which is the
// cache miss the pull-first decision turns on.
func (r *recordingSandbox) ImageDigest(_ context.Context, ref string) (string, error) {
	if r.imageAbsent || r.uncached[ref] {
		return "", fmt.Errorf("no image %s in the runtime's cache", ref)
	}
	if held, ok := r.holds[ref]; ok {
		return held, nil
	}
	// A built image holds the digest its reference is named after.
	if name, ok := strings.CutPrefix(ref, sandbox.BuiltImagePrefix); ok {
		return strings.Replace(strings.TrimSuffix(name, ":latest"), "-", ":", 1), nil
	}
	return fakeDigest(ref), nil
}

// GuestBaseVersion is what the fake guest says it is: whatever the test set,
// which is how the preparation report's base version is asserted without a VM.
func (r *recordingSandbox) GuestBaseVersion(string, uint64) string {
	return r.baseVersion
}

// RemoveImage records the references the node asked to have removed, so a
// test can see a rebuild clear its predecessor.
func (r *recordingSandbox) RemoveImage(_ context.Context, ref string, _ bool) error {
	r.removedImages <- ref
	return nil
}

// fakeDigest is the recording sandbox's stand-in for the runtime's manifest
// digest: deterministic per reference, shaped like the real thing.
func fakeDigest(ref string) string {
	sum := sha256.Sum256([]byte(ref))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (r *recordingSandbox) Inventory(context.Context) ([]vm.TopicResources, error) {
	if r.onInventory != nil {
		r.onInventory()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.inventory), r.inventoryErr
}

func (r *recordingSandbox) Prepare(
	ctx context.Context, topic string, generation uint64, cfg *sandbox.Config, _, token string,
	beforeSetup vm.BeforeSetup, registry *vm.RegistryAuth, oauth []sandbox.OAuthGrant,
	service *sandbox.StaticService, static []*vm.StaticSecret,
	level protocol.SandboxLogLevel, hubMCP bool, report vm.ProgressFunc,
) error {
	// The create pulls whatever the runtime did not hold: from here the image
	// is there, and the digest the node records afterwards can be answered.
	r.imageAbsent = false
	if r.prepareStarted != nil {
		r.prepareOnce.Do(func() { close(r.prepareStarted) })
		// Still finishing its fake VM after cancellation, deliberately, so the
		// node must perform its post-race delete — the property the field above
		// exists for. What an armed prepareCancelled adds is only that the
		// cancellation becomes observable, so a test can prove something
		// cancelled this preparation rather than queueing behind it; the wait
		// and the completion are unchanged either way.
		select {
		case <-r.releasePrepare:
		case <-ctx.Done():
			if r.prepareCancelled != nil {
				r.cancelledOnce.Do(func() { close(r.prepareCancelled) })
			}
			<-r.releasePrepare
		}
	}
	// A real Prepare reports phases; exercise the callback so the node's wiring
	// of it is covered too. A test that cares which phases can arm its own.
	if report != nil {
		progress := r.progress
		if progress == nil {
			progress = []vm.Progress{{Phase: vm.PhaseCloning, Output: "Cloning into 'widgets'...\n"}}
		}
		for _, p := range progress {
			report(p)
		}
	}
	if r.prepareErr != nil {
		// A preparation that fails: the node marks the topic failed with this
		// cause and never starts a terminal on the host.
		return r.prepareErr
	}
	// The egress allowlist the node composed, so a test can assert the node's own
	// baseline — the guest-facing listener — was folded in.
	r.allows <- append([]string(nil), cfg.Network.Allow...)
	r.tokens <- token
	r.bootstrap <- beforeSetup
	r.oauth <- oauth
	r.statics <- service
	r.secrets <- static
	r.images <- cfg.ResolvedImage
	// The real runtime's create pulls the image into its cache; mirrored
	// here so the digest read after Prepare finds what was just pulled.
	delete(r.uncached, cfg.ResolvedImage)
	r.auths <- registry
	r.levels <- level
	r.hubMCP <- hubMCP
	// The VM is up and filled now, so later terminal commands run in the guest.
	r.markReady(topic, generation)
	if r.onPrepare != nil {
		r.onPrepare(topic, generation)
	}
	r.prepared <- topic

	return nil
}

// SoftReset records what the node composed for the snapshot boot — the same
// seams Prepare records, minus image and registry, which a snapshot boot never
// takes — and answers with a "running" VM, as the real manager does.
func (r *recordingSandbox) SoftReset(
	_ context.Context, topic string, generation uint64, cfg *sandbox.Config, _, token string,
	_ vm.BeforeSetup,
	oauth []sandbox.OAuthGrant, service *sandbox.StaticService, static []*vm.StaticSecret,
	level protocol.SandboxLogLevel,
	hubMCP bool, report vm.ProgressFunc,
) error {
	if r.softStarted != nil {
		r.softOnce.Do(func() { close(r.softStarted) })
		<-r.releaseSoft
	}
	// A real SoftReset announces its stop, its snapshot and its boot; exercise
	// the callback so the node's wiring of it is covered. A test that cares
	// which phases can arm its own through resetProgress.
	if report != nil {
		progress := r.resetProgress
		if progress == nil {
			progress = []vm.Progress{
				{Phase: vm.PhaseStopping}, {Phase: vm.PhaseSnapshotting}, {Phase: vm.PhaseBooting},
			}
		}
		for _, p := range progress {
			report(p)
		}
	}
	if r.prepareErr != nil {
		return r.prepareErr
	}
	if r.softErr != nil {
		r.mu.Lock()
		delete(r.ready, protocol.TopicResourceIdentity(topic, generation))
		if r.softFailureState == vm.StateRunning {
			r.ready[protocol.TopicResourceIdentity(topic, generation)] = true
		}
		r.mu.Unlock()
		return r.softErr
	}
	r.allows <- append([]string(nil), cfg.Network.Allow...)
	r.tokens <- token
	r.oauth <- oauth
	r.statics <- service
	r.secrets <- static
	r.levels <- level
	r.hubMCP <- hubMCP
	r.markReady(topic, generation)
	r.softResets <- topic

	return nil
}

func (r *recordingSandbox) State(_ context.Context, topic string, generation uint64) (vm.State, error) {
	if r.isReady(topic, generation) {
		return vm.StateRunning, nil
	}
	r.mu.Lock()
	archived := r.stopped[protocol.TopicResourceIdentity(topic, generation)]
	r.mu.Unlock()
	if archived || r.softFailureState == vm.StateArchived {
		return vm.StateArchived, nil
	}
	return vm.StateAbsent, nil
}

// tokenFor is a clone-credential source that hands back a fixed token for any
// topic, standing in for the hub. An empty token is the hub having none.
func tokenFor(token string) node.CloneCredentials {
	return func(context.Context, string) (node.CloneCredential, error) {
		return node.CloneCredential{Project: testProject("acme/widgets"), Source: testSource("acme/widgets"), Repo: "acme/widgets", Token: token, Present: token != ""}, nil
	}
}

// registryFor is a registry-credential source that hands back a fixed DHI PAT
// for any topic, standing in for the hub. An empty token is the hub having none.
func registryFor(token string) node.RegistryCredentials {
	return func(context.Context, string, string, string, bool) (node.RegistryCredential, error) {
		return node.RegistryCredential{Username: "docker-user", Token: token, Present: token != ""}, nil
	}
}

// Archive stops the topic's fake VM and keeps everything else, as the real
// manager's stop-and-snapshot does: after it, Sandboxed reports false and a
// SoftReset brings the topic back.
func (r *recordingSandbox) Archive(_ context.Context, topic string, generation uint64) error {
	if r.archiveStarted != nil {
		r.archiveOnce.Do(func() {
			r.archiveStarted <- topic
			<-r.releaseArchive
		})
	}
	if r.archiveErr != nil {
		return r.archiveErr
	}
	if r.onArchive != nil {
		r.onArchive(topic)
	}
	r.markStopped(topic, generation)
	r.mu.Lock()
	if r.stopped == nil {
		r.stopped = map[string]bool{}
	}
	r.stopped[protocol.TopicResourceIdentity(topic, generation)] = true
	r.mu.Unlock()
	r.archives <- topic

	return nil
}

func (r *recordingSandbox) Delete(_ context.Context, topic string, generation uint64) error {
	r.deleteCalls <- vm.TopicResources{Topic: topic, Generation: generation}
	if r.onDelete != nil {
		r.onDelete(topic)
	}
	if r.deleteErr != nil {
		// The delete was attempted and the resources are still there. Recorded
		// like any other, because "it was asked for and refused" is exactly
		// what a caller reporting stranded resources has to be able to see.
		r.deletes <- topic

		return r.deleteErr
	}
	r.mu.Lock()
	identity := protocol.TopicResourceIdentity(topic, generation)
	existed := r.ready[identity]
	delete(r.ready, identity)
	r.inventory = slices.DeleteFunc(r.inventory, func(resource vm.TopicResources) bool {
		return resource.Topic == topic && resource.Generation == generation
	})
	r.mu.Unlock()
	r.deletes <- topic
	if existed {
		r.deleted <- topic
	}

	return nil
}

func (r *recordingSandbox) Detach(context.Context) error { return nil }

// sandboxedCheckout is a directory with a project sandbox config in it —
// what preparation reads to build the VM.
func sandboxedCheckout(t *testing.T) string {
	return sandboxedCheckoutWithConfig(t, "# this project runs its topics in a microVM\n")
}

// writeSandboxConfig replaces a checkout's sandbox.yaml, the way an operator
// editing the project and pulling would.
func writeSandboxConfig(t *testing.T, dir, config string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Join(dir, ".distributed"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(dir, ".distributed", "sandbox.yaml"), []byte(config), 0o644,
	); err != nil {
		t.Fatalf("write sandbox.yaml: %v", err)
	}
}

func sandboxedCheckoutWithConfig(t *testing.T, config string) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".distributed"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(dir, ".distributed", "sandbox.yaml"),
		[]byte(config),
		0o644,
	); err != nil {
		t.Fatalf("write sandbox.yaml: %v", err)
	}

	return dir
}

func catalog(t *testing.T) *sandbox.Catalog {
	t.Helper()

	cat, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatalf("DefaultCatalog: %v", err)
	}

	return cat
}

// preparedMarks wires a node's prepared-mark store on a directory of its own
// and records the named topics as having finished preparation — the mark a
// real node writes where preparation ends. Reconciliation reads it to tell a
// finished VM from one a restart cut short, so a test that wants a reattached
// topic back as ready has to say that its preparation completed.
func preparedMarks(t *testing.T, n *node.Node, topics ...string) *sandbox.PreparedStore {
	t.Helper()

	store := &sandbox.PreparedStore{Dir: filepath.Join(t.TempDir(), "prepared")}
	n.UseSandboxPreparations(store)
	for _, topic := range topics {
		if _, err := store.Mark(protocol.TopicResourceIdentity(topic, 1), 0, []string{}, []string{}); err != nil {
			t.Fatalf("marking %s prepared: %v", topic, err)
		}
	}

	return store
}

// sandboxStores wires the operation output and the two OAuth stores that stand
// beside a node's prepared marks, which preparedMarks wires separately. The
// node daemon wires all four behind one `sandboxMgr != nil`, so a node that can
// run a sandboxed lifecycle command has every one of them; cleanup refuses a
// manifest naming a category whose store it does not have, and a fixture with
// only some of them is a node that cannot exist.
func sandboxStores(t *testing.T, n *node.Node) (*oplog.Store, *oauthgrant.SentinelStore, *oauthgrant.MintStore) {
	t.Helper()

	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatalf("sentinel store: %v", err)
	}
	minted := mintStoreAt(t, stateDir)
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), opencodeGrantStore(t, "{}"), minted)
	output := &oplog.Store{Dir: filepath.Join(stateDir, "output")}
	n.UseOperationOutput(output)

	return output, sentinels, minted
}

// callBudget bounds every wait for the node to reach the fake sandbox, to
// settle a terminal, or to report a preparation's phase. Most fixtures here
// clone a repository with real git, the whole file runs under the race
// detector, and the package runs its tests in parallel, so a test that
// clones nothing still waits behind the ones that do — on a loaded runner
// TestHardResetOfATopicWithNoVMStillPrepares missed a two-second wait on a
// branch with no Go in it. The negative checks in assertQuiet keep their
// short wait: they prove nothing arrives, and a long wait there only slows a
// passing suite.
const callBudget = 30 * time.Second

func awaitCall[T any](t *testing.T, ch chan T) T {
	t.Helper()

	select {
	case v := <-ch:
		return v
	case <-time.After(callBudget):
		t.Fatal("timed out waiting for a sandbox call")

		var zero T
		return zero
	}
}

func assertQuiet[T any](t *testing.T, ch chan T) {
	t.Helper()

	select {
	case v := <-ch:
		t.Fatalf("a sandbox call happened when none should have: %v", v)
	case <-time.After(200 * time.Millisecond):
	}
}

// TestSandboxedTopicIsPrepared is the whole point: a topic born sandboxed —
// the flag the hub chose at creation, carried on the request — gets its VM
// prepared when the topic first appears on the node.
func TestSandboxedTopicIsPrepared(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_sandboxed", checkout)

	if got := awaitCall(t, fake.tokens); got != "ghp_clone_token" {
		t.Fatalf("Prepare got token %q, want the hub's ghp_clone_token", got)
	}
	if got := awaitCall(t, fake.prepared); got != "tpc_sandboxed" {
		t.Fatalf("prepared %q, want tpc_sandboxed", got)
	}
	// Confirm lifecycle preparation settled before fixture cleanup.
	awaitPrep(t, n, "tpc_sandboxed", "ready")
}

func TestSandboxedTopicFetchesLoggingAtBoot(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxDiagnostics(loggingAt(protocol.SandboxLogDebug))

	prepareSandboxLifecycle(t, n, "tpc_logging", sandboxedCheckout(t))

	if got := <-fake.levels; got != protocol.SandboxLogDebug {
		t.Fatalf("Prepare got log level %q, want debug", got)
	}
	awaitPrep(t, n, "tpc_logging", "ready")
}

// recordingInstrumentation is the node's view of the sampler: which sandbox it
// was told to sample, the phases it was handed and how the preparation ended.
type recordingInstrumentation struct {
	mu      sync.Mutex
	begun   []string
	phases  []string
	ended   chan string
	stopped chan string
}

func newRecordingInstrumentation() *recordingInstrumentation {
	return &recordingInstrumentation{ended: make(chan string, 4), stopped: make(chan string, 4)}
}

func (r *recordingInstrumentation) Stop(sandbox string) {
	r.stopped <- sandbox
}

func (r *recordingInstrumentation) Begin(sandbox string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.begun = append(r.begun, sandbox)
}

func (r *recordingInstrumentation) Phase(sandbox, phase, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.phases = append(r.phases, sandbox+": "+phase+" / "+detail)
}

func (r *recordingInstrumentation) End(sandbox, outcome string) {
	r.ended <- sandbox + ": " + outcome
}

func TestAnInstrumentedPreparationRecordsItsPhases(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.progress = []vm.Progress{{Phase: vm.PhaseCloning}, {Phase: vm.PhaseCloning, Output: "Cloning...\n"}, {Phase: vm.SetupPhase(1, 1, "make")}}
	instrumentation := newRecordingInstrumentation()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxDiagnostics(diagnosticsAt(protocol.SandboxDiagnostics{LogLevel: protocol.SandboxLogOff, Instrumentation: true}))
	n.UseSandboxInstrumentation(instrumentation)

	prepareSandboxLifecycle(t, n, "tpc_instrumented", sandboxedCheckout(t))
	awaitPrep(t, n, "tpc_instrumented", "ready")

	sandbox := protocol.SandboxResourceIdentity("tpc_instrumented", 1)
	if got := awaitCall(t, instrumentation.ended); got != sandbox+": ready" {
		t.Fatalf("preparation end = %q, want %q", got, sandbox+": ready")
	}
	instrumentation.mu.Lock()
	defer instrumentation.mu.Unlock()
	if !slices.Equal(instrumentation.begun, []string{sandbox}) {
		t.Fatalf("sampling begun for %v, want [%s]", instrumentation.begun, sandbox)
	}
	for _, want := range []string{
		sandbox + ": " + protocol.PhaseCloning + " / " + vm.PhaseCloning,
		sandbox + ": " + protocol.PhaseRunningSetup + " / " + vm.SetupPhase(1, 1, "make"),
	} {
		if !slices.Contains(instrumentation.phases, want) {
			t.Fatalf("phases %q do not include %q", instrumentation.phases, want)
		}
	}
}

func TestAnUninstrumentedPreparationSamplesNothing(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	instrumentation := newRecordingInstrumentation()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxDiagnostics(diagnosticsAt(protocol.SandboxDiagnostics{LogLevel: protocol.SandboxLogOff}))
	n.UseSandboxInstrumentation(instrumentation)

	prepareSandboxLifecycle(t, n, "tpc_plain", sandboxedCheckout(t))
	awaitPrep(t, n, "tpc_plain", "ready")

	instrumentation.mu.Lock()
	defer instrumentation.mu.Unlock()
	if len(instrumentation.begun) != 0 {
		t.Fatalf("sampling begun for %v with instrumentation off", instrumentation.begun)
	}
}

func TestAFailedInstrumentedPreparationEndsFailed(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.prepareErr = errors.New("the guest refused the clone")
	instrumentation := newRecordingInstrumentation()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxDiagnostics(diagnosticsAt(protocol.SandboxDiagnostics{LogLevel: protocol.SandboxLogOff, Instrumentation: true}))
	n.UseSandboxInstrumentation(instrumentation)

	// The lifecycle helper waits for ready; this preparation fails instead.
	checkout := sandboxedCheckout(t)
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_failing", OperationID: "opn_tpc_failing", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag,
		Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "test-profile",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("prepare sandbox: %v", err)
	}

	sandbox := protocol.SandboxResourceIdentity("tpc_failing", 1)
	if got := awaitCall(t, instrumentation.ended); got != sandbox+": failed" {
		t.Fatalf("preparation end = %q, want %q", got, sandbox+": failed")
	}
	awaitPrep(t, n, "tpc_failing", "failed")
}

// A restart keeps the sandbox's name: turning instrumentation off stops the
// sampling an earlier preparation began, and a failed restart that keeps the
// earlier VM is recorded as failed.
func TestARestartFollowsTheInstrumentationSwitch(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	instrumentation := newRecordingInstrumentation()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxDiagnostics(diagnosticsAt(protocol.SandboxDiagnostics{LogLevel: protocol.SandboxLogOff, Instrumentation: true}))
	n.UseSandboxInstrumentation(instrumentation)

	checkout, _ := gitSandboxCheckout(t, "# no allows yet\n")
	prepareSandboxLifecycle(t, n, "tpc_restart", checkout)
	drainPreparation(t, fake)
	sandbox := protocol.SandboxResourceIdentity("tpc_restart", 1)
	if got := awaitCall(t, instrumentation.ended); got != sandbox+": ready" {
		t.Fatalf("preparation end = %q", got)
	}

	// Off: the restart stops the sampling the preparation began.
	n.UseSandboxDiagnostics(diagnosticsAt(protocol.SandboxDiagnostics{LogLevel: protocol.SandboxLogOff}))
	softResetGeneration(t, n, "tpc_restart", checkout, 1)
	if got := awaitCall(t, instrumentation.stopped); got != sandbox {
		t.Fatalf("stopped %q, want %q", got, sandbox)
	}
	if got := awaitCall(t, fake.softResets); got != "tpc_restart" {
		t.Fatalf("soft-reset %q", got)
	}
	<-fake.allows
	<-fake.tokens
	<-fake.oauth
	<-fake.statics
	<-fake.secrets
	<-fake.levels
	awaitPrep(t, n, "tpc_restart", "ready")
	assertQuiet(t, instrumentation.ended)

	// On again, and the restart fails with the VM still running.
	n.UseSandboxDiagnostics(diagnosticsAt(protocol.SandboxDiagnostics{LogLevel: protocol.SandboxLogOff, Instrumentation: true}))
	fake.mu.Lock()
	fake.softErr = errors.New("the snapshot boot did not come up")
	fake.softFailureState = vm.StateRunning
	fake.mu.Unlock()
	softResetGeneration(t, n, "tpc_restart", checkout, 1)
	if got := awaitCall(t, instrumentation.ended); got != sandbox+": failed" {
		t.Fatalf("restart end = %q, want %q", got, sandbox+": failed")
	}
	instrumentation.mu.Lock()
	defer instrumentation.mu.Unlock()
	if !slices.Equal(instrumentation.begun, []string{sandbox, sandbox}) {
		t.Fatalf("sampling begun for %v, want the preparation and the failed restart", instrumentation.begun)
	}
}

func TestAStaticServiceComposesItsValueAndGrantsNoOAuth(t *testing.T) {
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	// A static service that is not the repo service. Every entry the shipped
	// catalog has of that kind is the repo service itself, so this test brings
	// its own — the rule it holds is about the class, not about one provider.
	cat := catalog(t)
	cat.Services["acme"] = sandbox.Service{Static: &sandbox.StaticService{
		Env: "ACME_TOKEN", Inject: []sandbox.Inject{{Domain: "api.acme.dev", Scheme: sandbox.SchemeBearer}},
	}}
	// A second entry nothing selects, so the "support hosts follow selection"
	// half below has something to be false about. It cannot be a harness's own
	// login any more: every shipped harness signs in through anthropic, so
	// every sandboxed topic opens that entry's support host.
	cat.Services["unpicked"] = sandbox.Service{
		Network: sandbox.ServiceNetwork{Allow: []string{"support.unpicked.dev"}},
		Static:  &sandbox.StaticService{Env: "UNPICKED_TOKEN"},
	}
	n.UseSandbox(fake, cat, tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), opencodeGrantStore(t, "{}"), mintStoreAt(t, stateDir))

	dir := sandboxedCheckoutWithConfig(t, "secrets:\n  sources: [.secrets.env]\n  services: [acme]\n")
	if err := os.WriteFile(filepath.Join(dir, ".secrets.env"), []byte("ACME_TOKEN=acme_the-real-thing\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prepareSandboxLifecycle(t, n, "tpc_static_only", dir, cat)
	for _, grant := range <-fake.oauth {
		// The topic's harnesses bring their own logins; a static service
		// brings none, and this is the one that would be its.
		if grant.Service == "acme" {
			t.Fatalf("the static acme entry composed an OAuth grant: %+v", grant)
		}
	}
	if allows := <-fake.allows; slices.Contains(allows, "support.unpicked.dev") {
		t.Fatalf("an unselected entry's support host was allowed: %v", allows)
	}
	// A static service that is not the repo service is provisioned from the
	// project's own sources, so it arrives as one of the project's declared
	// secrets — not as the repo-service grant, which carries the hub's PAT.
	if static := <-fake.statics; static != nil {
		t.Fatalf("the acme entry reached Prepare as the repo-service grant: %+v", static)
	}
	secrets := <-fake.secrets
	if len(secrets) != 1 || !strings.Contains(secrets[0].String(), "ACME_TOKEN") {
		t.Fatalf("Prepare got %v, want one wire secret for the acme service's value", secrets)
	}
	awaitPrep(t, n, "tpc_static_only", "ready")
}

// TestPreparationFailsOnASelectedServiceWithNoValue: selecting a static service
// the project provisions nothing for used to yield no value, no placeholder and
// no error — a guest that booted looking correct and could not authenticate.
// It now fails preparation naming the service and the value it needs, the way a
// service outside the catalog and a refused one already do.
func TestPreparationFailsOnASelectedServiceWithNoValue(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	cat := catalog(t)
	cat.Services["acme"] = sandbox.Service{Static: &sandbox.StaticService{
		Env: "ACME_TOKEN", Inject: []sandbox.Inject{{Domain: "api.acme.dev", Scheme: sandbox.SchemeBearer}},
	}}
	n.UseSandbox(fake, cat, tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	acceptSandboxPreparation(t, n, "tpc_no_service_value",
		sandboxedCheckoutWithConfig(t, "secrets:\n  services: [acme]\n"), cat)

	prep := awaitPrep(t, n, "tpc_no_service_value", "failed")
	for _, want := range []string{"ACME_TOKEN", "no secrets.sources"} {
		if !strings.Contains(prep.Failure, want) {
			t.Fatalf("the preparation failure %q does not name %q", prep.Failure, want)
		}
	}
	assertQuiet(t, fake.prepared)
}

// TestPreparationAllowsAHarnessLoginsSupportWithoutInjectingThere: a topic
// that can run Claude Code and says nothing at all about secrets gets the
// anthropic grant, because selecting a harness selects its logins. The
// catalog's support host for it — downloads.claude.ai — is ordinary egress and
// is opened; it never becomes an injection destination.
func TestPreparationAllowsAHarnessLoginsSupportWithoutInjectingThere(t *testing.T) {
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), nil, mintStoreAt(t, stateDir))

	prepareSandboxLifecycle(t, n, "tpc_anthropic_support",
		sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\n"))

	if allows := <-fake.allows; !slices.Contains(allows, "downloads.claude.ai") {
		t.Fatalf("selected anthropic support host is missing from %v", allows)
	}
	grants := <-fake.oauth
	if len(grants) != 1 || grants[0].Service != "anthropic" {
		t.Fatalf("the harness's anthropic grant reached Prepare as %+v, want exactly one grant", grants)
	}
	for _, inject := range grants[0].OAuth.Inject {
		if inject.Domain == "downloads.claude.ai" {
			t.Fatalf("network-only support host became an injection destination: %+v", grants[0].OAuth.Inject)
		}
	}
	awaitPrep(t, n, "tpc_anthropic_support", "ready")
}

// A default-image topic declares no harness, so neither its preparation nor
// its Restart composes a login or opens a login's support host (ADR 0062). The
// node host has an OpenCode store and, on macOS, no Claude Keychain item: the
// topic prepares anyway, because neither is consulted.
func TestADefaultImageTopicGrantsNoLoginOnPrepareAndRestart(t *testing.T) {
	t.Parallel()
	manager := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	services := catalog(t)
	const unselectedHost = "unlisted-harness.example"
	unselected := services.Services["anthropic"]
	unselected.Network = sandbox.ServiceNetwork{Allow: []string{unselectedHost}}
	services.Services["unlisted-harness"] = unselected
	state := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(state)
	if err != nil {
		t.Fatal(err)
	}
	keychain := &missingClaudeKeychain{}
	grants, err := oauthgrant.NewStore(services, t.TempDir(), keychain)
	if err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(t.TempDir(), "opencode.db")
	opencodetest.Store(t, database)
	var resolved atomic.Int32
	grants.ResolveOpenCodeDatabase = func(context.Context) (string, error) {
		resolved.Add(1)
		return database, nil
	}
	grants.ReadOpenCodeBinding = func(context.Context, string) (oauthgrant.OpenCodeBinding, bool, error) {
		return oauthgrant.OpenCodeBinding{}, false, nil
	}
	grants.PersistOpenCodeBinding = func(string, oauthgrant.OpenCodeBinding) error { return nil }
	n.UseSandbox(manager, services, tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(state, "oauth.sock"), grants, mintStoreAt(t, state))

	checkout, _ := gitSandboxCheckout(t, "# no harnesses declared\n")
	const topic = "tpc_baseline_grants"
	assertGrants := func() {
		t.Helper()
		var got []string
		for _, grant := range awaitCall(t, manager.oauth) {
			got = append(got, grant.Service)
		}
		if len(got) != 0 {
			t.Fatalf("broker grants = %v, want none", got)
		}
		if allow := awaitCall(t, manager.allows); slices.Contains(allow, "downloads.claude.ai") || slices.Contains(allow, unselectedHost) {
			t.Fatalf("composed egress = %v, want no login support host", allow)
		}
	}
	prepareSandboxLifecycle(t, n, topic, checkout, services)
	assertGrants()
	softResetGeneration(t, n, topic, checkout, 1)
	awaitCall(t, manager.softResets)
	awaitPrep(t, n, topic, "ready")
	assertGrants()
	if got := resolved.Load(); got != 0 {
		t.Errorf("the node host's OpenCode store was resolved %d times, want none", got)
	}
	if got := keychain.reads.Load(); got != 0 {
		t.Errorf("the Claude Keychain was read %d times, want none", got)
	}
}

// missingClaudeKeychain is a macOS node with no Claude Keychain item: every
// read fails, and reads are counted.
type missingClaudeKeychain struct{ reads atomic.Int32 }

func (k *missingClaudeKeychain) ReadNative(claudecredentials.Profile) (claudecredentials.Item, error) {
	k.reads.Add(1)
	return claudecredentials.Item{}, errors.New("the Claude Keychain item could not be found")
}

func (k *missingClaudeKeychain) UpdateOAuth(claudecredentials.Item, map[string]json.RawMessage) error {
	return errors.New("the Claude Keychain item could not be found")
}

// TestPreparationGrantsTheRepoServiceWhenListed: a project that explicitly
// lists the github catalog service hands Prepare that entry's own data — env
// name and inject domains from the catalog, nothing restated — alongside the
// same PAT the clone rides.
func TestPreparationGrantsTheRepoServiceWhenListed(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	shipped := catalog(t)
	n.UseSandbox(fake, shipped, tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	prepareSandboxLifecycle(t, n, "tpc_repo_grant",
		sandboxedCheckoutWithConfig(t, "secrets:\n  services: [github]\n"))

	want := shipped.Services[sandbox.RepoService].Static
	if want == nil {
		t.Fatalf("the shipped catalog has no static %s entry", sandbox.RepoService)
	}
	static := <-fake.statics
	if static == nil {
		t.Fatal("the explicit github grant never reached Prepare")
	}
	if static.Env != want.Env || !slices.Equal(static.Inject, want.Inject) {
		t.Fatalf("the grant reached Prepare as %+v, want the catalog entry %+v", static, want)
	}
	if got := awaitCall(t, fake.tokens); got != "ghp_clone_token" {
		t.Fatalf("Prepare got token %q, want the PAT the grant is backed by", got)
	}
	awaitPrep(t, n, "tpc_repo_grant", "ready")
}

// TestPreparationDoesNotGrantTheRepoServiceUnlessListed: without the explicit
// grant nothing static reaches Prepare — the clone stays the only substitution.
func TestPreparationDoesNotGrantTheRepoServiceUnlessListed(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	prepareSandboxLifecycle(t, n, "tpc_no_grant", sandboxedCheckout(t))

	if static := <-fake.statics; static != nil {
		t.Fatalf("an ungranted preparation carried the static grant %+v", static)
	}
	awaitPrep(t, n, "tpc_no_grant", "ready")
}

func TestPreparationGrantsTheRequestedOperatorOAuthService(t *testing.T) {
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	operatorCatalog := catalog(t)
	operatorCatalog.Services["operator-oauth"] = operatorCatalog.Services["anthropic"]
	n.UseSandbox(fake, operatorCatalog, tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), nil, mintStoreAt(t, stateDir))

	prepareSandboxLifecycle(t, n, "tpc_operator_oauth",
		sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nsecrets:\n  services: [operator-oauth]\n"), operatorCatalog)
	grants := <-fake.oauth
	// Two: the anthropic login the claude-code harness signs in through, and
	// the operator's own entry the project selected.
	if len(grants) != 2 {
		t.Fatalf("OAuth grants = %+v, want the harness's login and the operator's entry", grants)
	}
	grant := grantFor(t, grants, "operator-oauth")
	if grant.Service != "operator-oauth" || grant.BrokerSocket != filepath.Join(stateDir, "oauth.sock") {
		t.Fatalf("OAuth grant = %+v", grant)
	}
	if grant.AccessSentinel == "" || grant.RefreshSentinel == "" || grant.AccessSentinel == grant.RefreshSentinel {
		t.Fatalf("sentinels = %q %q", grant.AccessSentinel, grant.RefreshSentinel)
	}
	stored, err := sentinels.For(protocol.TopicResourceIdentity("tpc_operator_oauth", 1), "operator-oauth", sandbox.TokenShapeOpaque, oauthgrant.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if grant.AccessSentinel != stored.Access || grant.RefreshSentinel != stored.Refresh {
		t.Fatalf("grant sentinels do not match persisted values: %+v %+v", grant, stored)
	}
	awaitPrep(t, n, "tpc_operator_oauth", "ready")
}

// TestPreparationComposesOneGrantPerSelectedOAuthService: a topic with two
// OAuth services gets two grants — one per service, each with its own broker
// grant id, its own catalog entry and its own sentinels. One guest, two
// providers, and nothing shared between them but the broker socket.
//
// The two arrive by the two routes there are: anthropic is the login the
// claude-code harness signs in through, composed first because a harness's
// logins are the layer under the project's own, and acme-models is what the
// project selected.
func TestPreparationComposesOneGrantPerSelectedOAuthService(t *testing.T) {
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	// A second OAuth service with a source of its own — the shipped `opencode`
	// entry has none, and the catalog is data an operator extends.
	twoProviders := catalog(t)
	second := twoProviders.Services["anthropic"]
	oauth := *second.OAuth
	oauth.TokenEndpoint = "https://console.acme.internal/oauth/token"
	oauth.Inject = []sandbox.Inject{{Domain: "api.acme.internal", Scheme: sandbox.SchemeBearer}}
	second.OAuth = &oauth
	second.Network = sandbox.ServiceNetwork{}
	twoProviders.Services["acme-models"] = second
	n.UseSandbox(fake, twoProviders, tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), nil, mintStoreAt(t, stateDir))

	prepareSandboxLifecycle(t, n, "tpc_two_grants",
		sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nsecrets:\n  services: [acme-models]\n"), twoProviders)

	grants := <-fake.oauth
	if len(grants) != 2 {
		t.Fatalf("OAuth grants = %+v, want one per selected service", grants)
	}
	if grants[0].Service != "anthropic" || grants[1].Service != "acme-models" {
		t.Fatalf("grants = %q, %q; want the harness's login first and the project's selection after",
			grants[0].Service, grants[1].Service)
	}
	if got := grants[1].OAuth.TokenEndpoint; got != "https://console.acme.internal/oauth/token" {
		t.Errorf("the second grant carries %q; each grant carries its own catalog entry", got)
	}
	// Distinct sentinels per service, which is what the sentinel store's
	// topic+service key is for: one leaked placeholder must not be the other
	// provider's too.
	seen := map[string]string{}
	for _, grant := range grants {
		for role, sentinel := range map[string]string{"access": grant.AccessSentinel, "refresh": grant.RefreshSentinel} {
			if sentinel == "" {
				t.Fatalf("the %s grant has no %s sentinel", grant.Service, role)
			}
			if owner, clash := seen[sentinel]; clash {
				t.Fatalf("%s and %s share a sentinel", owner, grant.Service)
			}
			seen[sentinel] = grant.Service
		}
		stored, err := sentinels.For(protocol.TopicResourceIdentity("tpc_two_grants", 1), grant.Service, sandbox.TokenShapeOpaque, oauthgrant.Grant{})
		if err != nil {
			t.Fatal(err)
		}
		if grant.AccessSentinel != stored.Access || grant.RefreshSentinel != stored.Refresh {
			t.Fatalf("the %s grant's sentinels are not the persisted ones: %+v %+v", grant.Service, grant, stored)
		}
	}
	awaitPrep(t, n, "tpc_two_grants", "ready")
}

// mintStoreAt is the store of guest-minted secrets, beside the sentinel file in
// the same state directory a node keeps them in.
func mintStoreAt(t *testing.T, stateDir string) *oauthgrant.MintStore {
	t.Helper()
	store, err := oauthgrant.NewMintStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// grantStoreWith writes a host credential document for the shipped `anthropic`
// service under a home of its own and returns a store rooted there. It is the
// real oauthgrant.Store the node reads a grant's expiry through, on a real
// file — the node has no seam here to stand in for one.
func grantStoreWith(t *testing.T, document string) *oauthgrant.Store {
	t.Helper()

	home := t.TempDir()
	file := filepath.Join(home, ".claude", ".credentials.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := oauthgrant.NewStore(catalog(t), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// TestPreparationCarriesTheCatalogsMintEndpoints: the endpoints whose response
// hands the guest a secret nobody knew about travel to the runtime on the
// grant, straight from the catalog. Claude Code's `setup-token` is the one in
// the shipped entry, and a grant that reached Prepare without it would be a
// guest keeping the API key its own login created.
func TestPreparationCarriesTheCatalogsMintEndpoints(t *testing.T) {
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	cat := catalog(t)
	// The precondition, asserted rather than assumed: the check below can only
	// mean something if the catalog entry names a mint endpoint to begin with.
	if len(cat.Services["anthropic"].OAuth.Mint) != 1 {
		t.Fatalf("precondition: the anthropic entry must name one mint endpoint, got %+v",
			cat.Services["anthropic"].OAuth.Mint)
	}
	n.UseSandbox(fake, cat, tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), nil, mintStoreAt(t, stateDir))

	prepareSandboxLifecycle(t, n, "tpc_mint",
		sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\n"))

	grants := <-fake.oauth
	if len(grants) != 1 {
		t.Fatalf("OAuth grants = %+v, want exactly one", grants)
	}
	want := []sandbox.MintEndpoint{{
		Host: "api.anthropic.com", Path: "/api/oauth/claude_cli/create_api_key", Field: "raw_key",
	}}
	if !reflect.DeepEqual(grants[0].OAuth.Mint, want) {
		t.Fatalf("mint endpoints on the grant = %+v; want %+v", grants[0].OAuth.Mint, want)
	}
	if got := grants[0].OAuth.Mint[0].TCPPort(); got != 443 {
		t.Errorf("mint port = %d; want the 443 an absent port resolves to", got)
	}
	awaitPrep(t, n, "tpc_mint", "ready")
}

// TestPreparationSeedsTheHostDocumentsExpiry: the expiry a guest container is
// seeded with is the host document's, in milliseconds since the epoch, carried
// on the grant that reaches Prepare. Without it a harness reads a credential
// that looks like one that never expires.
func TestPreparationSeedsTheHostDocumentsExpiry(t *testing.T) {
	const expiresAt = uint64(1774000000000)

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), grantStoreWith(t, `{
  "claudeAiOauth": {"accessToken":"real-access","refreshToken":"real-refresh","expiresAt":1774000000000}
}`), mintStoreAt(t, stateDir))

	prepareSandboxLifecycle(t, n, "tpc_seed_expiry",
		sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\n"))

	grants := <-fake.oauth
	if len(grants) != 1 {
		t.Fatalf("OAuth grants = %+v, want exactly one", grants)
	}
	if grants[0].ExpiresAt != expiresAt {
		t.Fatalf("grant expiry = %d, want the host document's %d", grants[0].ExpiresAt, expiresAt)
	}
	// The date travels; the tokens beside it do not.
	if grants[0].AccessSentinel == "real-access" || grants[0].RefreshSentinel == "real-refresh" {
		t.Fatalf("a real token reached Prepare: %+v", grants[0])
	}
	awaitPrep(t, n, "tpc_seed_expiry", "ready")
}

// TestPreparationFailsOnAnUnreadableHostCredentialFile: a source that is there
// and cannot be parsed fails the topic, naming the service. Before this the
// malformed document passed preparation and surfaced as a guest that could not
// authenticate, with nothing anywhere naming the file.
func TestPreparationFailsOnAnUnreadableHostCredentialFile(t *testing.T) {
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), grantStoreWith(t, "{not json"), mintStoreAt(t, stateDir))

	acceptSandboxPreparation(t, n, "tpc_bad_source",
		sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\n"))

	failed := awaitPrep(t, n, "tpc_bad_source", "failed")
	if !strings.Contains(failed.Failure, "anthropic") ||
		!strings.Contains(failed.Failure, "could not be read") {
		t.Fatalf("preparation failure = %q, want it naming anthropic and the unreadable file", failed.Failure)
	}
	assertQuiet(t, fake.prepared)
}

// TestPreparationSeedsZeroWhenTheNodeHasNoHostDocumentYet: an operator who has
// not logged in yet has no credential file, and that is a state the design
// plans for rather than a fault — SBX-11.2's in-VM first login is what creates
// it. Preparation runs, and the seed carries a zero expiry.
//
// This is the Mac incident's shape: a project that says nothing about secrets,
// on a node with no credential on disk. The grant, the broker and the egress
// are composed anyway, so the login the person does inside the guest goes
// through the broker instead of writing real tokens to the guest's disk.
func TestPreparationSeedsZeroWhenTheNodeHasNoHostDocumentYet(t *testing.T) {
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := oauthgrant.NewStore(catalog(t), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), store, mintStoreAt(t, stateDir))

	prepareSandboxLifecycle(t, n, "tpc_no_document",
		sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\n"))

	grants := <-fake.oauth
	if len(grants) != 1 || grants[0].ExpiresAt != 0 {
		t.Fatalf("grants = %+v, want one grant with a zero expiry", grants)
	}
	awaitPrep(t, n, "tpc_no_document", "ready")
}

// grantFor is the one grant for a service among the several a topic composes:
// every login its harnesses sign in through, and then whatever the project
// selected. A test that means one provider says which, rather than indexing
// into a list whose length is the harness list's business.
func grantFor(t *testing.T, grants []sandbox.OAuthGrant, service string) sandbox.OAuthGrant {
	t.Helper()

	for _, grant := range grants {
		if grant.Service == service {
			return grant
		}
	}
	t.Fatalf("no %s grant among %+v", service, grants)
	return sandbox.OAuthGrant{}
}

// opencodeGrantStore uses native SQLite credentials and persisted non-secret
// topic custody. The document contains native values keyed by integration.
func opencodeGrantStore(t *testing.T, document string) *oauthgrant.Store {
	t.Helper()

	home := t.TempDir()
	file := filepath.Join(home, "opencode.db")
	opencodetest.Store(t, file)
	credentials, err := opencodecredentials.Open(t.Context(), file, opencodecredentials.ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal([]byte(document), &values); err != nil {
		t.Fatal(err)
	}
	for integration, raw := range values {
		value, err := opencodecredentials.ParseValue(string(raw))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := credentials.Create(t.Context(), opencodecredentials.CreateInput{IntegrationID: integration, Value: value, Activate: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := credentials.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := oauthgrant.NewStore(catalog(t), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.ResolveOpenCodeDatabase = func(context.Context) (string, error) { return file, nil }
	var custodyMu sync.Mutex
	bindings := make(map[string]string)
	bindingPath := func(id string) string {
		sum := sha256.Sum256([]byte(id))
		return filepath.Join(home, hex.EncodeToString(sum[:])+".binding")
	}
	store.ReadOpenCodeBinding = func(_ context.Context, id string) (oauthgrant.OpenCodeBinding, bool, error) {
		custodyMu.Lock()
		defer custodyMu.Unlock()
		var binding oauthgrant.OpenCodeBinding
		raw, err := os.ReadFile(bindingPath(id))
		if errors.Is(err, os.ErrNotExist) {
			return binding, false, nil
		} // A new fixture topic has no binding yet.
		if err != nil {
			return binding, false, err
		}
		err = json.Unmarshal(raw, &binding)
		return binding, err == nil, err
	}
	store.PersistOpenCodeBinding = func(id string, binding oauthgrant.OpenCodeBinding) error {
		custodyMu.Lock()
		defer custodyMu.Unlock()
		raw, err := json.Marshal(binding)
		if err != nil {
			return err
		}
		path := bindingPath(id)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			return err
		}
		bindings[id] = path
		return nil
	}
	store.RetireOpenCodeCustody = func(resource string) error {
		custodyMu.Lock()
		defer custodyMu.Unlock()
		for id, path := range bindings {
			identity, _, ok := sandbox.SplitGrantID(id)
			if ok && identity == resource {
				if err := os.Remove(path); err != nil {
					return err
				}
				delete(bindings, id)
			}
		}
		return nil
	}
	return store
}

// openCodeHarnessAllow prepares an opencode-harness topic on a fresh node with
// the grant store and returns the grants and egress allowlist its boot took.
func openCodeHarnessAllow(t *testing.T, topic string, store *oauthgrant.Store) ([]sandbox.OAuthGrant, []string) {
	t.Helper()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), store, mintStoreAt(t, stateDir))
	prepareSandboxLifecycle(t, n, topic, sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses: [opencode]\n"))
	awaitPrep(t, n, topic, "ready")
	return awaitCall(t, fake.oauth), awaitCall(t, fake.allows)
}

// TestPreparationSkipsOpenCodeGrantsWhenTheNodeHostHasNoOpenCode: a node host
// with no opencode on its PATH (IDL 0111) prepares an opencode-harness topic
// without its OpenCode grants and opens each skipped service's inject domains
// and token and device endpoint hosts as ordinary egress, and nothing else.
func TestPreparationSkipsOpenCodeGrantsWhenTheNodeHostHasNoOpenCode(t *testing.T) {
	brokeredGrants, brokeredAllow := openCodeHarnessAllow(t, "tpc_brokered", opencodeGrantStore(t, `{}`))
	// Precondition: with OpenCode on the host the same topic brokers the
	// harness's three logins, and their hosts are not ordinary egress.
	var brokered []string
	for _, grant := range brokeredGrants {
		brokered = append(brokered, grant.Service)
	}
	slices.Sort(brokered)
	if !slices.Equal(brokered, []string{"openai", "opencode-anthropic", "xai"}) {
		t.Fatalf("precondition: brokered services = %v", brokered)
	}
	want := []string{
		"api.anthropic.com", "platform.claude.com", // opencode-anthropic
		"chatgpt.com", "api.openai.com", "auth.openai.com", // openai
		"api.x.ai", "auth.x.ai", // xai
	}
	for _, host := range want {
		if slices.Contains(brokeredAllow, host) {
			t.Fatalf("precondition: %s is ordinary egress of a brokered topic", host)
		}
	}

	absent := opencodeGrantStore(t, `{}`)
	absent.ResolveOpenCodeDatabase = func(context.Context) (string, error) {
		return "", fmt.Errorf("locate opencode: %w", exec.ErrNotFound)
	}
	grants, allow := openCodeHarnessAllow(t, "tpc_skipped", absent)
	if len(grants) != 0 {
		t.Fatalf("a node without OpenCode composed grants %+v", grants)
	}
	gained := map[string]bool{}
	for _, host := range allow {
		if !slices.Contains(brokeredAllow, host) {
			gained[host] = true
		}
	}
	for _, host := range brokeredAllow {
		if !slices.Contains(allow, host) {
			t.Fatalf("the skipped topic lost egress %s", host)
		}
	}
	wanted := map[string]bool{}
	for _, host := range want {
		wanted[host] = true
	}
	if !maps.Equal(gained, wanted) {
		t.Fatalf("the skipped topic gained egress %v, want exactly %v", slices.Sorted(maps.Keys(gained)), want)
	}
}

// TestPreparationFailsWhenOpenCodeDatabaseResolutionFails: only an absent
// opencode skips the grants; any other resolver error fails preparation.
func TestPreparationFailsWhenOpenCodeDatabaseResolutionFails(t *testing.T) {
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	store := opencodeGrantStore(t, `{}`)
	store.ResolveOpenCodeDatabase = func(context.Context) (string, error) {
		return "", errors.New("OpenCode database path is not a regular file")
	}
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), store, mintStoreAt(t, stateDir))
	acceptSandboxPreparation(t, n, "tpc_unresolved", sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses: [opencode]\n"))

	failed := awaitPrep(t, n, "tpc_unresolved", "failed")
	if !strings.Contains(failed.Failure, "OpenCode database path is not a regular file") {
		t.Fatalf("preparation failure = %q, want the resolver error", failed.Failure)
	}
	assertQuiet(t, fake.prepared)
}

// TestPreparationSeedsZeroForAProviderWithNoRefreshGrant: GitHub Copilot issues
// one token and nothing to renew it with, so no proxy refresh can ever rotate
// it — only another device login by a person. The host document's date is
// therefore not a date the guest may trust, however recent it is, and the seed
// carries zero so the container asks the broker instead of discovering the
// truth on a 401 later.
func TestPreparationSeedsZeroForAProviderWithNoRefreshGrant(t *testing.T) {
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), opencodeGrantStore(t, `{
  "github-copilot": {"type":"oauth","methodID":"device","access":"gho_real","refresh":"gho_real","expires":1774000000000}
}`), mintStoreAt(t, stateDir))

	// opencode signs in through Copilot, and Copilot is the one login left out
	// of the automatic set — its flow runs on github.com, which the clone
	// secret already claims (open problem 33) — so a project that wants it
	// still selects it by hand, exactly as it did before harnesses selected
	// logins. That is what this configuration is.
	//
	// The harness's own three logins are composed beside it, and the document
	// above holds an object for none of them. That preparation reaches ready
	// at all is the missing-object rule at this seam: they are services nobody
	// has signed in to, and they are composed rather than failing the topic.
	prepareSandboxLifecycle(t, n, "tpc_no_refresh",
		sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses: [opencode]\nsecrets:\n  services: [github-copilot]\n"))

	grant := grantFor(t, <-fake.oauth, "github-copilot")
	// The precondition the assertion below would otherwise pass without: the
	// host document does carry a date, and it is the seed that drops it.
	if !grant.OAuth.NoRefresh() {
		t.Fatalf("precondition: github-copilot must be the no-refresh flavor, got %+v", grant.OAuth.Fields)
	}
	if grant.ExpiresAt != 0 {
		t.Fatalf("grant expiry = %d, want zero for a provider that cannot be refreshed", grant.ExpiresAt)
	}
	awaitPrep(t, n, "tpc_no_refresh", "ready")
}

// TestPreparationCarriesTheDeviceFlowAndAJWTSentinel: what a device-flow entry
// with a JWT-shaped sentinel puts on the grant that reaches Prepare — the
// endpoint pair the runtime needs to recognise the login, a sentinel carrying
// the real token's claims and not its signature, and a broker grant id naming
// the topic as well as the service.
func TestPreparationCarriesTheDeviceFlowAndAJWTSentinel(t *testing.T) {
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"acct_9","exp":1774000000}`))
	const signature = "c2lnbmF0dXJlLXRoYXQtdmVyaWZpZXM"
	access := claims + "." + signature

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), opencodeGrantStore(t, `{
  "xai": {"type":"oauth","methodID":"device","access":"`+access+`","refresh":"`+access+`","expires":1774000000000}
}`), mintStoreAt(t, stateDir))

	// xai is one of the logins the opencode harness signs in through, and the
	// document above holds an object for it alone — the other two logins this
	// topic composes are services nobody has signed in to.
	prepareSandboxLifecycle(t, n, "tpc_device",
		sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses: [opencode]\n"))

	grant := grantFor(t, <-fake.oauth, "xai")
	if grant.ID != "tpc_device-g1/xai" {
		t.Errorf("grant id = %q; the broker tells two topics of one provider apart by it", grant.ID)
	}
	device := grant.OAuth.Device
	if device == nil || device.CodeEndpoint != "https://auth.x.ai/oauth2/device/code" ||
		device.PollEndpoint != "https://auth.x.ai/oauth2/token" {
		t.Errorf("device endpoints = %+v; want the catalogued pair", device)
	}
	if !strings.HasPrefix(grant.AccessSentinel, claims+".") {
		t.Errorf("access sentinel = %q; want it mirroring the real token's claims", grant.AccessSentinel)
	}
	if strings.Contains(grant.AccessSentinel, signature) || grant.AccessSentinel == access {
		t.Errorf("access sentinel = %q; the real token reached Prepare", grant.AccessSentinel)
	}
	if grant.AccessSentinel == grant.RefreshSentinel {
		t.Error("one sentinel stands for both tokens; the runtime substitutes on exact bytes")
	}
	awaitPrep(t, n, "tpc_device", "ready")
}

func TestPreparationRejectsAnthropicOAuthWithoutAnAuthoritativeSource(t *testing.T) {
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	catalog := catalog(t)
	catalog.Services["anthropic"].OAuth.Source = nil
	n.UseSandbox(fake, catalog, tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), nil, mintStoreAt(t, stateDir))

	acceptSandboxPreparation(t, n, "tpc_oauth_no_source",
		sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\n"))
	failed := awaitPrep(t, n, "tpc_oauth_no_source", "failed")
	if !strings.Contains(failed.Failure, "no authoritative source") {
		t.Fatalf("preparation failure = %q, want missing authoritative source", failed.Failure)
	}
	select {
	case <-fake.oauth:
		t.Fatal("sandbox preparation ran without an authoritative OAuth source")
	default:
	}
}

func TestSandboxedTopicGetsSSHBootstrapBeforeSetup(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"),
		registryFor("dckr_pat_test"))

	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_signed", checkout)

	_ = awaitCall(t, fake.tokens)
	select {
	case got := <-fake.bootstrap:
		if got == nil {
			t.Fatal("Prepare received no SSH bootstrap")
		}
	case <-time.After(callBudget):
		t.Fatal("timed out waiting for SSH bootstrap")
	}
	awaitPrep(t, n, "tpc_signed", "ready")
}

// TestMissingCredentialFailsPreparation is the strict-doctrine fail-fast: a
// sandboxed topic whose repo has no valid PAT is never handed to Prepare, and
// the failure names the repo and the fix. No anonymous-clone fallback.
func TestMissingCredentialFailsPreparation(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	said := &logSink{}
	n := nodeWith(t, node.Config{
		Logger: slog.New(slog.NewTextHandler(said, nil)),
	})
	// The hub has no token for this repo: Present is false.
	n.UseSandbox(fake, catalog(t), tokenFor(""), registryFor("dckr_pat_test"))

	checkout := sandboxedCheckout(t)
	acceptSandboxPreparation(t, n, "tpc_no_pat", checkout)
	awaitPrep(t, n, "tpc_no_pat", "failed")

	// Prepare must never run: there is nothing to clone with.
	assertQuiet(t, fake.prepared)

	if got := said.eventually(t, "no credential stored"); !strings.Contains(got, "acme/widgets") {
		t.Fatalf("the failure did not name the repo: %q", got)
	}
}

// TestCloneTokenNeverReachesTheLog pins the property the credential's whole
// design rests on: the token the hub handed down is used, and it is nowhere in
// what the node logged.
func TestCloneTokenNeverReachesTheLog(t *testing.T) {
	t.Parallel()

	const token = "ghp_secret_never_logged_9f3a"
	fake := newRecordingSandbox()
	said := &logSink{}
	n := nodeWith(t, node.Config{
		Logger: slog.New(slog.NewTextHandler(said, nil)),
	})
	n.UseSandbox(fake, catalog(t), tokenFor(token), registryFor("dckr_pat_test"))

	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_secret", checkout)

	// The token reached Prepare — otherwise the absence below proves nothing.
	if got := awaitCall(t, fake.tokens); got != token {
		t.Fatalf("Prepare got token %q, want %q", got, token)
	}
	_ = awaitCall(t, fake.prepared)

	// Give the "sandbox ready" line time to land, then scan everything logged.
	said.eventually(t, "sandbox ready")
	if strings.Contains(said.String(), token) {
		t.Fatal("the clone token appeared in the node's log")
	}
}

// TestTheCombinedDefaultImageIsBooted: a config with no image of its own boots
// the one combined default image — the exact reference, nothing resolved — and
// carries the operator's ghcr.io credential into Prepare beside it.
func TestTheCombinedDefaultImageIsBooted(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_pull"))

	prepareSandboxLifecycle(t, n, "tpc_default", sandboxedCheckout(t))

	// prepared is written after images and auths, so both are readable now.
	_ = awaitCall(t, fake.prepared)
	if got := <-fake.images; got != testDefaultImage {
		t.Fatalf("Prepare got image %q, want the release default %q", got, testDefaultImage)
	}
	if auth := <-fake.auths; auth == nil || auth.Username != "docker-user" || auth.Password != "dckr_pat_pull" {
		t.Fatalf("Prepare got registry auth %+v, want the hub's pair", auth)
	}
	// Confirm lifecycle preparation settled before fixture cleanup.
	awaitPrep(t, n, "tpc_default", "ready")
}

// TestAnExplicitImageAsksForItsOwnHostsCredential: a project that names its
// own image gets exactly that image, pulled with the operator's exact-host
// credential when one is stored — the same rule a build's FROM pulls follow —
// and unauthenticated when none is, which stays a working pull for a public
// image.
func TestAnExplicitImageAsksForItsOwnHostsCredential(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	asked := make(chan string, 1)
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"),
		func(_ context.Context, _, _ string, host string, _ bool) (node.RegistryCredential, error) {
			asked <- host
			if host == "ghcr.io" {
				return node.RegistryCredential{Username: "gh-user", Token: "ghp_registry", Present: true}, nil
			}
			return node.RegistryCredential{}, nil
		})

	prepareSandboxLifecycle(t, n, "tpc_explicit_image",
		sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses:\n  - claude-code\n"))

	_ = awaitCall(t, fake.prepared)
	if host := awaitCall(t, asked); host != "ghcr.io" {
		t.Fatalf("the credential was fetched for %q, want the image's own host", host)
	}
	if got := <-fake.images; got != "ghcr.io/acme/dev:1" {
		t.Fatalf("Prepare got image %q, want the project's own", got)
	}
	auth := <-fake.auths
	if auth == nil || auth.Username != "gh-user" || auth.Password != "ghp_registry" {
		t.Fatalf("the stored exact-host credential did not reach Prepare: %+v", auth)
	}
	awaitPrep(t, n, "tpc_explicit_image", "ready")
}

// TestAnExplicitImageWithoutACredentialPullsUnauthenticated: a host the
// operator stored nothing for is not a failure — the pull runs without auth,
// as every public image needs.
func TestAnExplicitImageWithoutACredentialPullsUnauthenticated(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor(""))

	prepareSandboxLifecycle(t, n, "tpc_public_image",
		sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses:\n  - claude-code\n"))

	_ = awaitCall(t, fake.prepared)
	if got := <-fake.images; got != "ghcr.io/acme/dev:1" {
		t.Fatalf("Prepare got image %q, want the project's own", got)
	}
	if auth := <-fake.auths; auth != nil {
		t.Fatalf("a host with no stored credential was handed registry auth %+v", auth)
	}
	awaitPrep(t, n, "tpc_public_image", "ready")
}

// TestMissingRegistryCredentialFailsPreparation is the fail-fast for the
// default-image pull: with no pair stored on the hub, the topic fails before
// Prepare runs — no cached-image bypass, no unauthenticated pull — and the
// failure names the Hub Settings entry to add, never the values.
func TestMissingRegistryCredentialFailsPreparation(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	said := &logSink{}
	n := nodeWith(t, node.Config{
		Logger: slog.New(slog.NewTextHandler(said, nil)),
	})
	// The hub has no DHI credential: Present is false.
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor(""))

	acceptSandboxPreparation(t, n, "tpc_no_registry", sandboxedCheckout(t))
	awaitPrep(t, n, "tpc_no_registry", "failed")

	// Prepare must never run: there is nothing to pull the default image with.
	assertQuiet(t, fake.prepared)

	if got := said.eventually(t, "no registry credential stored for the default image"); !strings.Contains(got, "Hub Settings") {
		t.Fatalf("the failure did not name the Hub Settings credential: %q", got)
	}
}

// TestRegistryPATNeverReachesTheLog pins the redaction property for the second
// credential on this path: the PAT the hub handed down reaches Prepare, and it
// is nowhere in what the node logged.
func TestRegistryPATNeverReachesTheLog(t *testing.T) {
	t.Parallel()

	const pat = "dckr_pat_secret_never_logged_7c2e"
	fake := newRecordingSandbox()
	said := &logSink{}
	n := nodeWith(t, node.Config{
		Logger: slog.New(slog.NewTextHandler(said, nil)),
	})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor(pat))

	prepareSandboxLifecycle(t, n, "tpc_registry_secret", sandboxedCheckout(t))

	_ = awaitCall(t, fake.prepared)
	// The PAT reached Prepare — otherwise the absence below proves nothing.
	if auth := <-fake.auths; auth == nil || auth.Password != pat {
		t.Fatalf("Prepare got registry auth %+v, want the PAT handed down", auth)
	}

	// Give the "sandbox ready" line time to land, then scan everything logged.
	said.eventually(t, "sandbox ready")
	if strings.Contains(said.String(), pat) {
		t.Fatal("the DHI PAT appeared in the node's log")
	}
}

// TestTerminalArgvGoesThroughTheWrapper proves the spawn seam consults the
// manager for every terminal and spawns whatever argv it hands back. This is the
// node half of the guest-PTY-wrapper design: pty.Process is unchanged, and a
// terminal differs only in the argv the node hands it. The real wrapping
// (a guest TTY, winsize, signals, exit code) is proven in daemon/sandbox/vm.
func TestTerminalArgvGoesThroughTheWrapper(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.guestShell = hostShell{}
	// Stand in for a ready VM: wrap the shell argv the way the real manager
	// would, but keep it runnable so the terminal actually starts.
	fake.wrap = func(_ string, argv []string, _ string) ([]string, bool) {
		return argv, true
	}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_wrapped", checkout)
	drainGuestCalls(fake)
	openTopicTerminal(t, n, "tpc_wrapped")

	select {
	case call := <-fake.guest:
		if call.topic != "tpc_wrapped" {
			t.Fatalf("GuestArgv topic %q, want tpc_wrapped", call.topic)
		}
		if !slices.Equal(call.argv, []string{"/bin/sh", "-l"}) {
			t.Fatalf("GuestArgv argv %v, want the shell argv [/bin/sh -l]", call.argv)
		}
		// The guest cwd is the clone's own directory, not the host checkout path.
		if call.cwd != filepath.Base(checkout) {
			t.Fatalf("GuestArgv cwd %q, want the checkout base %q", call.cwd, filepath.Base(checkout))
		}
	case <-time.After(callBudget):
		t.Fatal("the spawn seam never consulted the manager for the terminal argv")
	}
	awaitPrep(t, n, "tpc_wrapped", "ready")
}

func TestCleanupTopicDeletesGenerationResources(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	identity := protocol.TopicResourceIdentity("tpc_gone", 1)
	before, err := sentinels.For(identity, "anthropic", sandbox.TokenShapeOpaque, oauthgrant.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	// A secret this topic's guest minted after login — an API key the provider
	// invented, which lives on the node and nowhere else. It belongs to the
	// topic, so deleting the topic has to take it.
	minted := mintStoreAt(t, stateDir)
	if _, err := minted.Mint(identity, "anthropic", "sk-ant-api03-the~guests~key", nil); err != nil {
		t.Fatal(err)
	}
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), opencodeGrantStore(t, "{}"), minted)

	checkout := sandboxedCheckout(t)
	acceptSandboxPreparation(t, n, "tpc_gone", checkout)
	awaitPrep(t, n, "tpc_gone", "ready")

	vmID, err := vm.SandboxName("tpc_gone", 1)
	if err != nil {
		t.Fatal(err)
	}
	fake.inventory = []vm.TopicResources{{Topic: "tpc_gone", Generation: 1, Sandbox: vmID}}
	ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
		TopicID: "tpc_gone", OperationID: "clup_gone", Generation: 1,
		Resources: protocol.TopicResources{
			VMs: []string{vmID}, Signing: []string{identity}, Sentinels: []string{identity},
			Minted: []string{identity},
		},
	})
	if err != nil {
		t.Fatalf("CleanupTopic: %v", err)
	}
	if ack.VMs.Outcome != protocol.CleanupRemoved || ack.Sentinels.Outcome != protocol.CleanupRemoved ||
		ack.Minted.Outcome != protocol.CleanupRemoved {
		t.Fatalf("cleanup acknowledgement = %+v", ack)
	}
	if got := awaitCall(t, fake.deleted); got != "tpc_gone" {
		t.Fatalf("deleted %q, want tpc_gone", got)
	}
	after, err := sentinels.For(identity, "anthropic", sandbox.TokenShapeOpaque, oauthgrant.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Fatal("topic deletion retained its OAuth sentinels")
	}
	held, err := minted.For(identity, "anthropic")
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 0 {
		t.Fatalf("topic deletion retained %d minted secrets; they are live provider credentials for a topic that is gone", len(held))
	}
}

func TestCleanupTopicWinsLaterTerminalPublication(t *testing.T) {
	fake := newRecordingSandbox()
	fake.guestShell = hostShell{}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_later_publication", checkout)

	openTopicTerminal(t, n, "tpc_later_publication")
	awaitPrep(t, n, "tpc_later_publication", "ready")

	fake.guestArgvStarted = make(chan struct{})
	fake.releaseGuestArgv = make(chan struct{})
	created := make(chan error, 1)
	go func() {
		_, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_later_publication", Shells: shellsOf("/bin/sh", "-l")})
		created <- err
	}()
	<-fake.guestArgvStarted

	_, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
		TopicID: "tpc_later_publication", OperationID: "clup_later_publication", Generation: 1,
	})
	if err != nil {
		t.Fatalf("CleanupTopic: %v", err)
	}
	close(fake.releaseGuestArgv)
	if err := <-created; err == nil {
		t.Fatal("later terminal published after its topic was deleted")
	}
	if got := len(n.Terminals()); got != 0 {
		t.Fatalf("%d terminals after deletion, want none", got)
	}
}

// TestCloseWaitsForARunningPreparation: a stopping node drains its running
// preparation before returning, so nothing of it is still persisting state
// once Close has answered. This was the CI flake where a
// preparation raced the test's directory cleanup.
func TestCloseWaitsForARunningPreparation(t *testing.T) {
	fake := newRecordingSandbox()
	fake.prepareStarted = make(chan struct{})
	fake.releasePrepare = make(chan struct{})
	releasePrepare := sync.OnceFunc(func() { close(fake.releasePrepare) })
	n := nodeWith(t, node.Config{})
	t.Cleanup(releasePrepare)
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	acceptSandboxPreparation(t, n, "tpc_close_waits", sandboxedCheckoutWithConfig(t, ""))
	<-fake.prepareStarted

	closed := make(chan struct{})
	go func() {
		_ = n.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Close returned while a preparation was still running")
	case <-time.After(200 * time.Millisecond):
	}

	releasePrepare()
	select {
	case <-closed:
	case <-time.After(callBudget):
		t.Fatal("Close did not return once the preparation finished")
	}
	select {
	case <-fake.prepared:
	default:
		t.Fatal("Close returned but Prepare never ran to completion")
	}
}

func TestCleanupTopicWaitsForPreparationAndDeletesItsGeneration(t *testing.T) {
	fake := newRecordingSandbox()
	fake.prepareStarted = make(chan struct{})
	fake.releasePrepare = make(chan struct{})
	releasePrepare := sync.OnceFunc(func() { close(fake.releasePrepare) })
	n := nodeWith(t, node.Config{})
	// Registered after nodeWith, so a failure between prepareStarted and the
	// release still unblocks the fake before the node's Close waits on it.
	t.Cleanup(releasePrepare)
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), nil, mintStoreAt(t, stateDir))

	acceptSandboxPreparation(t, n, "tpc_racing_delete",
		sandboxedCheckoutWithConfig(t, "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\n"))
	<-fake.prepareStarted

	vmID, err := vm.SandboxName("tpc_racing_delete", 1)
	if err != nil {
		t.Fatal(err)
	}
	fake.inventory = []vm.TopicResources{{Topic: "tpc_racing_delete", Generation: 1, Sandbox: vmID}}
	result := make(chan error, 1)
	go func() {
		identity := protocol.TopicResourceIdentity("tpc_racing_delete", 1)
		_, cleanupErr := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
			TopicID: "tpc_racing_delete", OperationID: "clup_racing_delete", Generation: 1,
			Resources: protocol.TopicResources{VMs: []string{vmID}, Sentinels: []string{identity}},
		})
		result <- cleanupErr
	}()
	if fake.isReady("tpc_racing_delete", 1) {
		t.Fatal("VM was created before the blocked preparation was released")
	}
	releasePrepare()
	if err := <-result; err != nil {
		t.Fatalf("CleanupTopic: %v", err)
	}

	if got := awaitCall(t, fake.deleted); got != "tpc_racing_delete" {
		t.Fatalf("deleted %q, want tpc_racing_delete", got)
	}
	if fake.isReady("tpc_racing_delete", 1) {
		t.Fatal("VM created after topic deletion remains ready")
	}
	if _, ok := n.TopicPreparation("tpc_racing_delete"); ok {
		t.Fatal("deleted topic retained preparation state")
	}
	select {
	case call := <-fake.guest:
		t.Fatalf("preparation attempted to start a process in the guest: %+v", call)
	default:
	}
	body, err := os.ReadFile(filepath.Join(stateDir, oauthgrant.SentinelFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "tpc_racing_delete") {
		t.Fatalf("deleted topic retained OAuth sentinels: %s", body)
	}
}

func TestCleanupAfterAcceptedRecreateRemovesRetainedAndIntendedGenerations(t *testing.T) {
	t.Parallel()

	topic := "tpc_recreate_delete"
	identity1 := protocol.TopicResourceIdentity(topic, 1)
	identity2 := protocol.TopicResourceIdentity(topic, 2)
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"),
		registryFor("dckr_pat_test"))
	prepared := preparedMarks(t, n)
	n.UseOperationOutput(&oplog.Store{Dir: filepath.Join(t.TempDir(), "output")})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	minted := mintStoreAt(t, stateDir)
	if _, err := sentinels.For(identity1, "anthropic", sandbox.TokenShapeOpaque, oauthgrant.Grant{}); err != nil {
		t.Fatal(err)
	}
	if _, err := minted.Mint(identity1, "anthropic", "sk-ant-retained", nil); err != nil {
		t.Fatal(err)
	}
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), opencodeGrantStore(t, "{}"), minted)

	custody := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	n.UseLifecycleCustody(custody, nil)
	checkout := sandboxedCheckout(t)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topic, OperationID: "op_prepare", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "profile-1",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept initial preparation: %v", err)
	}
	awaitPrep(t, n, topic, "ready")
	awaitCustodySettled(t, custody, topic)

	vm1, err := vm.SandboxName(topic, 1)
	if err != nil {
		t.Fatal(err)
	}
	vm2, err := vm.SandboxName(topic, 2)
	if err != nil {
		t.Fatal(err)
	}
	snapshot1, err := vm.SandboxName(topic, 1)
	if err != nil {
		t.Fatal(err)
	}
	snapshot2, err := vm.SandboxName(topic, 2)
	if err != nil {
		t.Fatal(err)
	}
	fake.inventory = []vm.TopicResources{{
		Topic: topic, Generation: 1, Sandbox: vm1, Snapshot: snapshot1,
	}}
	resources := protocol.TopicResources{
		VMs: []string{vm1, vm2}, Snapshots: []string{snapshot1, snapshot2},
		Prepared: []string{identity1, identity2}, Output: []string{identity1, identity2},
		Signing: []string{identity1, identity2}, Sentinels: []string{identity1, identity2},
	}
	if err := custody.Accept(topic, node.Acceptance{
		OperationID: "op_recreate", Kind: string(protocol.OperationRecreate), Generation: 2,
		ProfileHash: "profile-2", Resources: resources,
	}); err != nil {
		t.Fatalf("persist accepted recreate: %v", err)
	}

	ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
		TopicID: topic, OperationID: "clup_recreate", Generation: 2, Resources: resources,
	})
	if err != nil {
		t.Fatalf("cleanup accepted recreate: %v", err)
	}
	for category, result := range map[string]protocol.CleanupResult{
		"VMs": ack.VMs, "snapshots": ack.Snapshots, "prepared": ack.Prepared,
		"output": ack.Output, "sentinels": ack.Sentinels,
	} {
		if result.Outcome != protocol.CleanupRemoved || len(result.Leftovers) != 0 {
			t.Errorf("%s cleanup = %+v", category, result)
		}
	}
	if len(fake.inventory) != 0 {
		t.Fatalf("cleanup retained sandbox inventory: %+v", fake.inventory)
	}
	if ack.Signing.Outcome != protocol.CleanupAbsent {
		t.Fatal("cleanup invented an SSH bridge that was never booted")
	}
	for _, identity := range []string{identity1, identity2} {
		if _, present, err := prepared.Read(identity); err != nil || present {
			t.Fatalf("prepared %s after cleanup: present %v err %v", identity, present, err)
		}
	}
}

func TestCleanupTopicReportsSentinelCleanupFailure(t *testing.T) {
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), opencodeGrantStore(t, "{}"), mintStoreAt(t, stateDir))

	prepareSandboxLifecycle(t, n, "tpc_bad_sentinels", sandboxedCheckout(t))
	_ = awaitCall(t, fake.prepared)
	// The file goes bad after the topic was prepared, which is the only way
	// this cleanup is reachable: every sandboxed topic composes the logins its
	// harnesses sign in through, so a sentinel file that was already malformed
	// fails the preparation instead and there is nothing left to clean up.
	if err := os.WriteFile(filepath.Join(stateDir, oauthgrant.SentinelFileName), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	identity := protocol.TopicResourceIdentity("tpc_bad_sentinels", 1)
	ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
		TopicID: "tpc_bad_sentinels", OperationID: "clup_bad_sentinels", Generation: 1,
		Resources: protocol.TopicResources{Sentinels: []string{identity}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ack.Sentinels.Outcome != protocol.CleanupFailed || !strings.Contains(ack.Sentinels.Message, "malformed JSON") {
		t.Fatalf("sentinel cleanup = %+v", ack.Sentinels)
	}
}

func TestReconcileRestoresSandboxIdentityDespitePartialError(t *testing.T) {
	reconcileErr := errors.New("one VM could not be reattached")
	fake := newRecordingSandbox()
	fake.reconcileErr = reconcileErr
	fake.reconcileTopics = []string{"tpc_restored"}
	fake.markReady("tpc_restored", 1)
	fake.wrap = func(_ string, _ []string, _ string) ([]string, bool) { return []string{"cat"}, true }
	fake.guestShell = hostShell{}
	restarted := nodeWith(t, node.Config{})
	restarted.UseLifecycleCustody(&node.AcceptanceStore{Dir: t.TempDir()}, nil)
	restarted.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, restarted, "tpc_restored")

	if err := restarted.ReconcileSandboxes(t.Context()); !errors.Is(err, reconcileErr) {
		t.Fatalf("ReconcileSandboxes error = %v, want %v", err, reconcileErr)
	}
	if preparation, ok := restarted.TopicPreparation("tpc_restored"); !ok || preparation.Status != "ready" {
		t.Fatalf("restored preparation = %+v, %v; want ready", preparation, ok)
	}

	// A terminal lands in the guest: the restored preparation is what lets
	// the node open one.
	checkout := sandboxedCheckout(t)
	stamp := testSandboxStamp(t, checkout)
	restarted.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{{TopicID: "tpc_restored", Generation: 1, Dir: checkout, EffectiveSandboxConfig: stamp}}})
	drainGuestCalls(fake)
	openTopicTerminal(t, restarted, "tpc_restored")

	select {
	case call := <-fake.guest:
		if call.topic != "tpc_restored" {
			t.Fatalf("restored terminal went through the guest wrapper of %q", call.topic)
		}
	case <-time.After(callBudget):
		t.Fatal("restored terminal did not run through the guest wrapper")
	}
}

// TestReconcileNeverReapsOnARestart is the data-loss guard the state-file
// deletion makes load-bearing: the node restarts with no topic state at all,
// and the manager's inventory decides what survives. Every VM the inventory names is restored ready, and nothing is
// deleted.
func TestReconcileNeverReapsOnARestart(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.reconcileTopics = []string{"tpc_kept_a", "tpc_kept_b"}
	fake.markReady("tpc_kept_a", 1)
	fake.markReady("tpc_kept_b", 1)
	restarted := nodeWith(t, node.Config{})
	restarted.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, restarted, "tpc_kept_a", "tpc_kept_b")

	if err := restarted.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}
	for _, topic := range []string{"tpc_kept_a", "tpc_kept_b"} {
		if preparation, ok := restarted.TopicPreparation(topic); !ok || preparation.Status != "ready" {
			t.Fatalf("preparation for %s = %+v, %v; want ready", topic, preparation, ok)
		}
	}

	// Zero deletes: an empty in-memory state says nothing about what an
	// operator still wants, and only the hub's forget errands retire a VM.
	assertQuiet(t, fake.deletes)
	assertQuiet(t, fake.deleted)

	// And a topic the inventory did not name has no preparation, so a
	// terminal in it refuses rather than landing on the host.
	if _, ok := restarted.TopicPreparation("tpc_gone_vm"); ok {
		t.Fatal("a topic with no VM in the inventory has a preparation")
	}
	if _, err := restarted.OpenTerminal(protocol.TerminalOpenCommand{
		TopicID: "tpc_gone_vm", Shells: shellsOf("/bin/sh", "-l"),
	}); !errors.Is(err, node.ErrInvalid) {
		t.Fatalf("OpenTerminal into a missing VM = %v, want ErrInvalid", err)
	}
}

// TestReconcileWillNotCallAnUnfinishedPreparationReady is SBX-07's other half
// of the restart story: a topic whose VM exists because preparation created it,
// but whose clone, setup or harness launch never finished, must not come back
// ready. The manager's inventory cannot tell the two apart — a VM exists from
// the first moment of preparation — so the node's own prepared mark decides,
// and a topic without one comes back failed with a cause that names the
// restart. Reporting it ready would land the first terminal in a half-built VM.
func TestReconcileWillNotCallAnUnfinishedPreparationReady(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.reconcileTopics = []string{"tpc_finished", "tpc_interrupted"}
	fake.markReady("tpc_finished", 1)
	fake.markReady("tpc_interrupted", 1)
	restarted := nodeWith(t, node.Config{})
	restarted.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	// Only the first one got as far as writing its mark. The second is the VM
	// a restart caught mid-preparation.
	preparedMarks(t, restarted, "tpc_finished")

	if err := restarted.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}

	finished, ok := restarted.TopicPreparation("tpc_finished")
	if !ok || finished.Status != "ready" {
		t.Fatalf("the finished topic came back %+v, %v; want ready", finished, ok)
	}

	interrupted, ok := restarted.TopicPreparation("tpc_interrupted")
	if !ok {
		t.Fatal("the interrupted topic has no preparation: its VM is still this node's to sandbox")
	}
	if interrupted.Status != "failed" {
		t.Fatalf("the interrupted topic came back %q, want failed", interrupted.Status)
	}
	if !strings.Contains(interrupted.Failure, "restart") {
		t.Fatalf("the failure does not name what happened: %q", interrupted.Failure)
	}

	// Failed, not reaped: the VM is still there, and hard reset is the
	// operator's path — the node destroys nothing at startup.
	assertQuiet(t, fake.deletes)
	assertQuiet(t, fake.deleted)
}

// TestReconcileRestoresAnArchivedTopicFromItsSnapshot is the restart half of
// SBX-16 and SBX-17: an idle-stopped topic has no VM, only a snapshot, and the
// manager now names it. The node has to restore an archived entry for it, or a
// restart converts a preserved topic into a lost one — with no entry the next
// create prepares from scratch, over the snapshot holding the operator's work.
func TestReconcileRestoresAnArchivedTopicFromItsSnapshot(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.reconcileTopics = []string{"tpc_running"}
	fake.reconcileArchived = []string{"tpc_archived"}
	// A third shape: a running VM that also has a snapshot, which is every
	// topic that has ever been soft-reset or restored. Marked, so it is ready
	// — the snapshot on its own moves nothing.
	fake.reconcileMidRestore = []string{"tpc_running_over_a_snapshot"}
	fake.markReady("tpc_running", 1)
	fake.markReady("tpc_running_over_a_snapshot", 1)
	restarted := nodeWith(t, node.Config{})
	restarted.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	// Every preparation finished before the restart, which is what lets the
	// running ones come back ready — and the assertion below about the archived
	// one is then about the archive, not about a missing mark.
	preparedMarks(t, restarted, "tpc_running", "tpc_archived", "tpc_running_over_a_snapshot")

	if err := restarted.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}

	running, ok := restarted.TopicPreparation("tpc_running")
	if !ok || running.Status != "ready" {
		t.Fatalf("the reattached topic came back %+v, %v; want ready", running, ok)
	}
	overSnapshot, ok := restarted.TopicPreparation("tpc_running_over_a_snapshot")
	if !ok || overSnapshot.Status != "ready" {
		t.Fatalf("the reattached topic with a snapshot came back %+v, %v; want ready", overSnapshot, ok)
	}
	archived, ok := restarted.TopicPreparation("tpc_archived")
	if !ok {
		t.Fatal("the archived topic has no preparation: its snapshot is still this node's to sandbox")
	}
	if archived.Status != "archived" {
		t.Fatalf("the archived topic came back %q, want archived", archived.Status)
	}

	// Nothing was deleted and nothing was rebuilt: reconciliation reads.
	assertQuiet(t, fake.deletes)
	assertQuiet(t, fake.deleted)
	assertQuiet(t, fake.prepared)
	assertQuiet(t, fake.softResets)
}

// TestReconcileRestoresAnArchivedTopicWithoutItsMark is the mark decision at
// the one place it bites. A mark says the topic's disk is a finished
// preparation, and an archive preserves that disk — so the mark rides through
// an archive. What clears it is a rebuild, the restore included: a node that
// died between the restore clearing the mark and the restore finishing finds a
// snapshot and no mark.
//
// The snapshot is what decides where a missing mark sends the topic, and this
// test is the whole of that fork. Three topics come back unmarked: one with a
// VM and no snapshot, which is the half-built machine SBX-07 refuses to call
// ready; one with a snapshot and no VM, the restore that died before its boot;
// and one with both, the restore that died after its boot and before it was
// written down. The last two go back to the snapshot rather than to failed,
// whose offered recovery is the hard reset that deletes it.
func TestReconcileRestoresAnArchivedTopicWithoutItsMark(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.reconcileTopics = []string{"tpc_interrupted"}
	fake.reconcileArchived = []string{"tpc_mid_restore"}
	fake.reconcileMidRestore = []string{"tpc_booted_restore"}
	fake.markReady("tpc_interrupted", 1)
	fake.markReady("tpc_booted_restore", 1)
	restarted := nodeWith(t, node.Config{})
	restarted.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	// A mark store with none of the three marked: the store is wired, so the
	// rule is in force, and this is the strict node the marks were built for.
	preparedMarks(t, restarted)

	if err := restarted.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}

	// The VM without a mark and without a snapshot is the unfinished
	// preparation SBX-07 refuses to call ready — the rule is unchanged where
	// it applies, and the hard reset it offers destroys nothing that could
	// have been restored.
	interrupted, ok := restarted.TopicPreparation("tpc_interrupted")
	if !ok || interrupted.Status != "failed" {
		t.Fatalf("the unmarked VM came back %+v, %v; want failed", interrupted, ok)
	}
	// The snapshot without a mark is not that: it is a topic mid-restore.
	restoring, ok := restarted.TopicPreparation("tpc_mid_restore")
	if !ok || restoring.Status != "archived" {
		t.Fatalf("the unmarked snapshot came back %+v, %v; want archived", restoring, ok)
	}
	// And neither is a running VM with a snapshot behind it: the restore got
	// as far as booting the snapshot, so the snapshot is still the disk to
	// restore from, and this topic is restored again rather than hard reset.
	booted, ok := restarted.TopicPreparation("tpc_booted_restore")
	if !ok || booted.Status != "archived" {
		t.Fatalf("the unmarked VM over a snapshot came back %+v, %v; want archived", booted, ok)
	}
	assertQuiet(t, fake.deletes)
	assertQuiet(t, fake.deleted)
}

// TestReconcileReportsAPreparedStoppedVMAsStopped is the packaged node after a
// crash, a SIGKILL or a host reboot: the VM ended with the node and a topic
// that never had a snapshot comes back as a stopped VM alone. Its prepared mark
// and lifecycle custody prove it a whole sandbox the operator still has, so it
// comes back stopped, the state an idle stop leaves, for Start to boot.
//
// The same remnant is also what a deletion or a hard reset interrupted between
// its halves leaves (vm.Manager.deleteSteps), and that disk must never be
// offered back. Every such path clears the mark or fences the generation for
// deletion before it removes anything, and a recreate's accepted command names
// a newer generation; each of those comes back absent, named once in the log.
func TestReconcileReportsAPreparedStoppedVMAsStopped(t *testing.T) {
	t.Parallel()

	said := &logSink{}
	fake := newRecordingSandbox()
	fake.reconcileTopics = []string{"tpc_running"}
	fake.markReady("tpc_running", 1)
	fake.reconcileFound = []vm.Reconciled{
		{Topic: "tpc_stopped_with_node", Generation: 1, Stopped: true},
		{Topic: "tpc_unmarked", Generation: 1, Stopped: true},
		{Topic: "tpc_deleting", Generation: 1, Stopped: true},
		{Topic: "tpc_recreating", Generation: 1, Stopped: true},
		{Topic: "tpc_no_custody", Generation: 1, Stopped: true},
	}
	restarted := nodeWith(t, node.Config{
		Logger: slog.New(slog.NewTextHandler(said, nil)),
	})
	restarted.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, restarted, "tpc_running", "tpc_stopped_with_node", "tpc_deleting", "tpc_recreating", "tpc_no_custody")
	custody := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	restarted.UseLifecycleCustody(custody, nil)
	for _, topic := range []string{"tpc_running", "tpc_stopped_with_node", "tpc_unmarked", "tpc_deleting", "tpc_recreating"} {
		operation := "opn_prepare_" + topic
		if err := custody.Accept(topic, node.Acceptance{
			OperationID: operation, Kind: string(protocol.OperationPrepare), Generation: 1, Daemon: "ins_gone",
		}); err != nil {
			t.Fatalf("accept %s's preparation: %v", topic, err)
		}
		if err := custody.Run(topic, operation); err != nil {
			t.Fatalf("run %s's preparation: %v", topic, err)
		}
		if err := custody.Complete(topic, node.LastApplied{
			OperationID: operation, Generation: 1, Outcome: string(protocol.OperationSucceeded),
		}); err != nil {
			t.Fatalf("complete %s's preparation: %v", topic, err)
		}
	}
	// A deletion accepted and interrupted before its cleanup removed the mark.
	if err := custody.FenceCleanup("tpc_deleting", node.DeletionFence{OperationID: "opn_delete", Generation: 1}); err != nil {
		t.Fatalf("fence tpc_deleting: %v", err)
	}
	// A recreate accepted for generation 2 and interrupted before generation 1
	// was cleaned up.
	if err := custody.Accept("tpc_recreating", node.Acceptance{
		OperationID: "opn_recreate", Kind: string(protocol.OperationRecreate), Generation: 2, Daemon: "ins_gone",
	}); err != nil {
		t.Fatalf("accept tpc_recreating's recreate: %v", err)
	}

	if err := restarted.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}

	// Precondition: the running topic beside it is reattached as before.
	if preparation, ok := restarted.TopicPreparation("tpc_running"); !ok || preparation.Status != "ready" {
		t.Fatalf("the running topic came back %+v, %v; want ready", preparation, ok)
	}
	if preparation, ok := restarted.TopicPreparation("tpc_stopped_with_node"); !ok || preparation.Status != "archived" {
		t.Fatalf("the prepared stopped VM came back %+v, %v; want archived", preparation, ok)
	}
	// What the hub hears on reconnect: stopped, which it shows with Start.
	inventory := restarted.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{
		{TopicID: "tpc_stopped_with_node", Generation: 1},
	}})
	if len(inventory.Reports) != 1 || inventory.Reports[0].Evidence != protocol.LifecycleEvidenceStopped {
		t.Fatalf("reconnect inventory = %+v, want stopped evidence", inventory.Reports)
	}
	const line = "sandbox VM is stopped and has no snapshot"
	logged := said.eventually(t, "topic=tpc_no_custody")
	for _, topic := range []string{"tpc_unmarked", "tpc_deleting", "tpc_recreating", "tpc_no_custody"} {
		if preparation, ok := restarted.TopicPreparation(topic); ok {
			t.Fatalf("%s was restored as %+v; want no preparation", topic, preparation)
		}
		var named []string
		for _, entry := range strings.Split(logged, "\n") {
			if strings.Contains(entry, line) && strings.Contains(entry, "topic="+topic+" ") {
				named = append(named, entry)
			}
		}
		if len(named) != 1 || !strings.Contains(named[0], "level=WARN") {
			t.Fatalf("want one warning naming %s, got %q", topic, named)
		}
	}
	for _, entry := range strings.Split(logged, "\n") {
		if strings.Contains(entry, line) && strings.Contains(entry, "topic=tpc_stopped_with_node ") {
			t.Fatalf("the prepared stopped VM was logged as unrestorable: %s", entry)
		}
	}
	assertQuiet(t, fake.deletes)
	assertQuiet(t, fake.softResets)
}

// TestReconcileDropsAStoppedVMWhoseMarkCannotBeRead is the fail-closed side of
// the mark check: a mark that exists but cannot be read proves no finished
// preparation, so the stopped VM is dropped as an unmarked one is, and the
// warning names the read error.
func TestReconcileDropsAStoppedVMWhoseMarkCannotBeRead(t *testing.T) {
	t.Parallel()

	const topic = "tpc_unreadable_mark"
	said := &logSink{}
	fake := newRecordingSandbox()
	fake.reconcileFound = []vm.Reconciled{{Topic: topic, Generation: 1, Stopped: true}}
	restarted := nodeWith(t, node.Config{
		Logger: slog.New(slog.NewTextHandler(said, nil)),
	})
	restarted.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	marks := preparedMarks(t, restarted, topic)
	if err := os.WriteFile(filepath.Join(marks.Dir, protocol.TopicResourceIdentity(topic, 1)), []byte("{not a mark"), 0o600); err != nil {
		t.Fatalf("damage the prepared mark: %v", err)
	}
	custody := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	restarted.UseLifecycleCustody(custody, nil)
	if err := custody.Accept(topic, node.Acceptance{
		OperationID: "opn_prepare", Kind: string(protocol.OperationPrepare), Generation: 1, Daemon: "ins_gone",
	}); err != nil {
		t.Fatalf("accept the preparation: %v", err)
	}
	if err := custody.Run(topic, "opn_prepare"); err != nil {
		t.Fatalf("run the preparation: %v", err)
	}
	if err := custody.Complete(topic, node.LastApplied{
		OperationID: "opn_prepare", Generation: 1, Outcome: string(protocol.OperationSucceeded),
	}); err != nil {
		t.Fatalf("complete the preparation: %v", err)
	}

	if err := restarted.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}
	logged := said.eventually(t, "topic="+topic)
	if preparation, ok := restarted.TopicPreparation(topic); ok {
		t.Fatalf("the VM behind an unreadable mark was restored as %+v; want no preparation", preparation)
	}
	var named []string
	for _, entry := range strings.Split(logged, "\n") {
		if strings.Contains(entry, "sandbox VM is stopped and has no snapshot") && strings.Contains(entry, "topic="+topic+" ") {
			named = append(named, entry)
		}
	}
	if len(named) != 1 || !strings.Contains(named[0], "level=WARN") || !strings.Contains(named[0], "the prepared mark could not be read") {
		t.Fatalf("want one warning naming the unreadable mark, got %q", named)
	}
	assertQuiet(t, fake.deletes)
}

// TestReconcileWithoutAMarkStoreRestoresReadyAndSaysSo pins the other half of
// the rule, which keys on the store rather than on the mark: a node nothing
// wired a mark store into does not run the mechanism at all, so it restores
// ready exactly as it did before the marks existed — a missing mark is not a
// verdict about the operator's VM when this node was never going to write one.
// It is said in the log instead, which is the honest place for a fact about
// this node's own wiring.
func TestReconcileWithoutAMarkStoreRestoresReadyAndSaysSo(t *testing.T) {
	t.Parallel()

	said := &logSink{}
	fake := newRecordingSandbox()
	fake.reconcileTopics = []string{"tpc_unmarked_node"}
	fake.markReady("tpc_unmarked_node", 1)
	restarted := nodeWith(t, node.Config{
		Logger: slog.New(slog.NewTextHandler(said, nil)),
	})
	restarted.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	if err := restarted.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("ReconcileSandboxes: %v", err)
	}
	if preparation, ok := restarted.TopicPreparation("tpc_unmarked_node"); !ok || preparation.Status != "ready" {
		t.Fatalf("preparation = %+v, %v; want ready", preparation, ok)
	}
	if log := said.eventually(t, "keeps no record of finished preparations"); !strings.Contains(log, "WARN") {
		t.Fatalf("the node restored VMs it cannot vouch for without warning: %s", log)
	}
}

// And an unwired store changes nothing about a live preparation: the marks are
// a restart's evidence, not a step in bringing a VM up. A node with no store
// prepares and goes ready exactly as one with a store does.
func TestPreparationWithoutAMarkStoreStillReachesReady(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	prepareSandboxLifecycle(t, n, "tpc_unmarked_prep", sandboxedCheckout(t))
	if got := awaitCall(t, fake.prepared); got != "tpc_unmarked_prep" {
		t.Fatalf("prepared %q, want tpc_unmarked_prep", got)
	}
	awaitPrep(t, n, "tpc_unmarked_prep", "ready")
}

// TestPreparationMarksTheTopicPreparedForTheNextRestart closes the loop: a
// preparation that runs to the end writes the mark, so the restart above finds
// one and the topic comes back ready.
func TestPreparationMarksTheTopicPreparedForTheNextRestart(t *testing.T) {
	checkout := sandboxedCheckout(t)
	fake := newRecordingSandbox()
	fake.wrap = func(_ string, _ []string, _ string) ([]string, bool) { return []string{"cat"}, true }
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	marks := preparedMarks(t, n)

	// Nothing is marked before the preparation: the mark is written where
	// preparation ends, not where it starts.
	if done, err := marks.Prepared(protocol.TopicResourceIdentity("tpc_marked", 1)); err != nil || done {
		t.Fatalf("Prepared before preparation = %v, %v; want false", done, err)
	}

	prepareSandboxLifecycle(t, n, "tpc_marked", checkout)
	_ = awaitCall(t, fake.prepared)
	awaitPrep(t, n, "tpc_marked", "ready")

	if done, err := marks.Prepared(protocol.TopicResourceIdentity("tpc_marked", 1)); err != nil || !done {
		t.Fatalf("Prepared after a finished preparation = %v, %v; want true", done, err)
	}

	identity := protocol.TopicResourceIdentity("tpc_marked", 1)
	ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
		TopicID: "tpc_marked", OperationID: "clup_marked", Generation: 1,
		Resources: protocol.TopicResources{Prepared: []string{identity}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ack.Prepared.Outcome != protocol.CleanupRemoved {
		t.Fatalf("prepared cleanup = %+v", ack.Prepared)
	}
	if done, err := marks.Prepared(protocol.TopicResourceIdentity("tpc_marked", 1)); err != nil || done {
		t.Fatalf("Prepared after the topic was forgotten = %v, %v; want false", done, err)
	}
}

func TestSuccessfulPreparationPersistsAndReportsHubAllow(t *testing.T) {
	t.Parallel()

	reports := make(chan protocol.TopicNetworkApplied, 1)
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{
		AnnounceNetworkApplied: func(applied protocol.TopicNetworkApplied) {
			reports <- applied
		},
	})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	marks := preparedMarks(t, n)
	checkout := sandboxedCheckoutWithConfig(t, "network:\n  allow:\n    - project.example.com\n")
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	stamp := testSandboxStamp(t, checkout)
	stamp.HubGeneration = 42
	stamp.HubAllow = []string{"z.example.com", "a.example.com:8443"}
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_network_applied", OperationID: "opn_network_applied", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag,
		Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, EffectiveSandboxConfig: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	_ = awaitCall(t, fake.prepared)
	awaitPrep(t, n, "tpc_network_applied", "ready")

	var applied protocol.TopicNetworkApplied
	select {
	case applied = <-reports:
	case <-time.After(callBudget):
		t.Fatal("timed out waiting for the applied-network report")
	}
	wantAllow := []string{"a.example.com:8443", "z.example.com"}
	if applied.TopicID != "tpc_network_applied" || applied.Generation != 42 ||
		applied.AppliedAt.IsZero() || !slices.Equal(applied.Allow, wantAllow) {
		t.Fatalf("applied report = %+v, want hub generation 42 and hub rules %v", applied, wantAllow)
	}
	if slices.Contains(applied.Allow, "project.example.com") {
		t.Fatalf("applied report included the project policy: %v", applied.Allow)
	}

	record, found, err := marks.Read(protocol.TopicResourceIdentity("tpc_network_applied", 1))
	if err != nil || !found {
		t.Fatalf("Read prepared mark = found %v, error %v", found, err)
	}
	if int64(record.OverlayGeneration) != applied.Generation || !record.AppliedAt.Equal(applied.AppliedAt) ||
		!slices.Equal(record.OverlayAllow, applied.Allow) {
		t.Fatalf("prepared record %+v does not exactly match report %+v", record, applied)
	}
}

func TestPreparationFailsWhenItsDurableRecordCannotBeWritten(t *testing.T) {
	reports := make(chan protocol.TopicNetworkApplied, 1)
	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{
		AnnounceNetworkApplied: func(applied protocol.TopicNetworkApplied) {
			reports <- applied
		},
	})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	blockedParent := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedParent, []byte("file blocks prepared directory creation\n"), 0o600); err != nil {
		t.Fatalf("write blocking file: %v", err)
	}
	n.UseSandboxPreparations(&sandbox.PreparedStore{Dir: filepath.Join(blockedParent, "prepared")})

	acceptSandboxPreparation(t, n, "tpc_unrecorded", sandboxedCheckout(t))
	failed := awaitPrep(t, n, "tpc_unrecorded", "failed")
	if !strings.Contains(failed.Failure, "record sandbox replacement fence") {
		t.Fatalf("preparation failure = %q, want the pre-boot durable-fence failure", failed.Failure)
	}
	assertQuiet(t, fake.prepared)
	select {
	case applied := <-reports:
		t.Fatalf("failed preparation emitted an applied-network report: %+v", applied)
	default:
	}
}

func TestReconcileReportsOnlyDurableValidNetworkSnapshotsDespitePartialError(t *testing.T) {
	t.Parallel()

	reconcileErr := errors.New("one VM could not be reattached")
	reports := make(chan protocol.TopicNetworkApplied, 4)
	fake := newRecordingSandbox()
	fake.reconcileErr = reconcileErr
	fake.reconcileTopics = []string{"tpc_valid", "tpc_legacy", "tpc_invalid", "tpc_missing"}
	restarted := nodeWith(t, node.Config{
		AnnounceNetworkApplied: func(applied protocol.TopicNetworkApplied) {
			reports <- applied
		},
	})
	restarted.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	marks := preparedMarks(t, restarted)
	written, err := marks.Mark(protocol.TopicResourceIdentity("tpc_valid", 1), 8, []string{"z.example.com", "a.example.com"}, []string{})
	if err != nil {
		t.Fatalf("Mark valid topic: %v", err)
	}
	legacyAt := time.Date(2026, 8, 22, 10, 0, 0, 0, time.UTC)
	legacy := fmt.Sprintf(`{"version":1,"appliedAt":%q,"overlayGeneration":3,"overlayAllow":["legacy.example.com"]}`, legacyAt.Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(marks.Dir, protocol.TopicResourceIdentity("tpc_legacy", 1)), []byte(legacy), 0o600); err != nil {
		t.Fatalf("write legacy mark: %v", err)
	}
	if err := os.WriteFile(filepath.Join(marks.Dir, protocol.TopicResourceIdentity("tpc_invalid", 1)), []byte("not json\n"), 0o600); err != nil {
		t.Fatalf("write invalid mark: %v", err)
	}

	if err := restarted.ReconcileSandboxes(t.Context()); !errors.Is(err, reconcileErr) {
		t.Fatalf("ReconcileSandboxes error = %v, want %v", err, reconcileErr)
	}
	seen := make(map[string]protocol.TopicNetworkApplied)
	for range 2 {
		select {
		case applied := <-reports:
			seen[applied.TopicID] = applied
		default:
			t.Fatal("reconciliation did not re-emit both durable snapshots")
		}
	}
	valid := seen["tpc_valid"]
	if valid.Generation != 8 || !valid.AppliedAt.Equal(written.AppliedAt) ||
		!slices.Equal(valid.Allow, []string{"a.example.com", "z.example.com"}) {
		t.Fatalf("reconciled report = %+v", valid)
	}
	legacyReport := seen["tpc_legacy"]
	if legacyReport.Generation != 3 || !legacyReport.AppliedAt.Equal(legacyAt) ||
		!slices.Equal(legacyReport.Allow, []string{"legacy.example.com"}) {
		t.Fatalf("reconciled legacy report = %+v", legacyReport)
	}
	select {
	case applied := <-reports:
		t.Fatalf("reconciliation emitted invalid or missing mark: %+v", applied)
	default:
	}
}

func TestRestoredSandboxDeletionWinsLaterTerminalPublication(t *testing.T) {
	checkout := sandboxedCheckout(t)
	fake := newRecordingSandbox()
	fake.reconcileTopics = []string{"tpc_restored_race"}
	fake.markReady("tpc_restored_race", 1)
	fake.wrap = func(_ string, _ []string, _ string) ([]string, bool) { return []string{"cat"}, true }
	fake.guestShell = hostShell{}
	restarted := nodeWith(t, node.Config{})
	restarted.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	restarted.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, restarted, "tpc_restored_race")
	if err := restarted.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatal(err)
	}
	stamp := testSandboxStamp(t, checkout)
	restarted.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{{TopicID: "tpc_restored_race", Generation: 1, Dir: checkout, EffectiveSandboxConfig: stamp}}})

	fake.guestArgvStarted = make(chan struct{})
	fake.releaseGuestArgv = make(chan struct{})
	release := sync.OnceFunc(func() { close(fake.releaseGuestArgv) })
	defer release()
	created := make(chan error, 1)
	go func() {
		_, err := restarted.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_restored_race", Shells: shellsOf("/bin/sh", "-l")})
		created <- err
	}()
	select {
	case <-fake.guestArgvStarted:
	case err := <-created:
		t.Fatalf("launch failed before its publication race point: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("launch did not reach its publication race point")
	}

	if _, err := restarted.CleanupTopic(t.Context(), protocol.CleanupCommand{
		TopicID: "tpc_restored_race", OperationID: "clup_restored_race", Generation: 1,
	}); err != nil {
		t.Fatalf("CleanupTopic: %v", err)
	}
	release()
	if err := <-created; err == nil {
		t.Fatal("later terminal published after its restored sandbox was deleted")
	}
	if got := len(restarted.Terminals()); got != 0 {
		t.Fatalf("%d terminals published after deletion, want none", got)
	}
}

// TestGuestArgvReceivesTheGuestEndpoint: the address the node hands the wrapper is
// the guest-reachable endpoint, not the host loopback — the value the wrapper
// plants in the guest.
func TestGuestArgvReceivesTheGuestEndpoint(t *testing.T) {
	t.Parallel()

	const endpoint = "http://10.9.8.7:44444"
	fake := newRecordingSandbox()
	fake.wrap = func(_ string, argv []string, _ string) ([]string, bool) { return argv, true }
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseGuestEndpoint(endpoint)
	fake.guestShell = hostShell{}

	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_endpoint", checkout)
	drainGuestCalls(fake)
	openTopicTerminal(t, n, "tpc_endpoint")

	select {
	case call := <-fake.guest:
		if call.endpoint != endpoint {
			t.Fatalf("GuestArgv endpoint %q, want the guest-reachable %q", call.endpoint, endpoint)
		}
	case <-time.After(callBudget):
		t.Fatal("the spawn seam never consulted the manager for the terminal argv")
	}
	awaitPrep(t, n, "tpc_endpoint", "ready")
}

// TestPrepareAllowsTheGuestListener: the node's baseline egress allow — the
// guest-facing listener — is folded into a sandboxed topic's network policy
// before its VM is created, and folded in first. Without it the VM's
// default-deny egress would drop every report and signature the guest sends
// back, so the listener would be reachable by routing yet unreachable by policy.
func TestPrepareAllowsTheGuestListener(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseGuestEndpoint("http://host.microsandbox.internal:53991")

	prepareSandboxLifecycle(t, n, "tpc_allow", sandboxedCheckout(t))

	select {
	case allow := <-fake.allows:
		if len(allow) == 0 || allow[0] != "host.microsandbox.internal:53991" {
			t.Fatalf("egress allowlist handed to Prepare = %v, want the guest listener host.microsandbox.internal:53991 first", allow)
		}
	case <-time.After(callBudget):
		t.Fatal("the topic was never prepared")
	}
	awaitPrep(t, n, "tpc_allow", "ready")
}

// TestHardResetDeletesThenPrepares is SBX-18's hard reset at the node seam: the
// VM and its snapshots go first, and a fresh preparation follows — full config
// read, harness default-image selection, registry credential and all — with no
// method between the two, because the composition IS the reset.
func hardResetCommand(t *testing.T, topic, dir string) protocol.TopicResetCommand {
	identity := protocol.TopicResourceIdentity(topic, 1)
	return protocol.TopicResetCommand{
		Project: testProject("acme/widgets"),
		TopicID: topic, Generation: 2, Mode: "hard", Dir: dir, ImageTag: testImageTag,
		EffectiveSandboxConfig: testSandboxStamp(t, dir),
		Cleanup: protocol.TopicResources{
			VMs:       []string{protocol.SandboxResourceIdentity(topic, 1)},
			Snapshots: []string{protocol.SandboxResourceIdentity(topic, 1)},
			Prepared:  []string{identity}, Output: []string{identity}, Signing: []string{identity},
			Sentinels: []string{identity}, Minted: []string{identity},
		},
	}
}

func legacyHardResetCommand(t *testing.T, topic, dir string) protocol.TopicResetCommand {
	identity := protocol.TopicResourceIdentity(topic, 0)
	return protocol.TopicResetCommand{
		Project: testProject("acme/widgets"),
		TopicID: topic, Generation: 1, Mode: "hard", Dir: dir, ImageTag: testImageTag,
		EffectiveSandboxConfig: testSandboxStamp(t, dir),
		Cleanup: protocol.TopicResources{
			VMs:       []string{protocol.SandboxResourceIdentity(topic, 0)},
			Snapshots: []string{protocol.SandboxResourceIdentity(topic, 0)},
			Prepared:  []string{identity}, Output: []string{identity}, Signing: []string{identity},
			Sentinels: []string{identity}, Minted: []string{identity},
		},
	}
}

func TestHardResetDeletesThenPrepares(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, n)
	sandboxStores(t, n)

	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_reset", checkout)
	if got := awaitCall(t, fake.prepared); got != "tpc_reset" {
		t.Fatalf("prepared %q, want tpc_reset", got)
	}
	awaitPrep(t, n, "tpc_reset", "ready")
	fake.inventory = []vm.TopicResources{{
		Topic: "tpc_reset", Generation: 1, Sandbox: protocol.SandboxResourceIdentity("tpc_reset", 1),
	}}
	// Drain the first preparation's recordings so the assertions below are
	// about the reset's, not leftovers of the create's.
	<-fake.images
	<-fake.auths
	<-fake.tokens
	<-fake.levels
	n.UseSandboxDiagnostics(loggingAt(protocol.SandboxLogDebug))

	if err := n.HardResetTopic(hardResetCommand(t, "tpc_reset", checkout)); err != nil {
		t.Fatalf("HardResetTopic: %v", err)
	}

	// Delete strictly before the fresh prepare.
	if got := awaitCall(t, fake.deletes); got != "tpc_reset" {
		t.Fatalf("deleted %q, want tpc_reset", got)
	}
	if got := awaitCall(t, fake.prepared); got != "tpc_reset" {
		t.Fatalf("re-prepared %q, want tpc_reset", got)
	}
	// The fresh preparation runs the full path: the command's harness selects
	// the release default image, pulled with the hub's registry credential,
	// and the clone token is fetched again.
	if got := <-fake.images; got != testDefaultImage {
		t.Fatalf("reset prepared image %q, want the combined default", got)
	}
	if got := <-fake.auths; got == nil || got.Password != "dckr_pat_test" {
		t.Fatalf("reset prepared without the registry credential: %+v", got)
	}
	if got := <-fake.tokens; got != "ghp_clone_token" {
		t.Fatalf("reset cloned with token %q, want the hub's", got)
	}
	if got := <-fake.levels; got != protocol.SandboxLogDebug {
		t.Fatalf("hard reset got log level %q, want the current debug", got)
	}
	awaitPrep(t, n, "tpc_reset", "ready")
}

// TestHardResetEndsTheTopicsTerminals: the VM dies under the topic's live
// guest work, so the terminal is gone the moment the reset returns.
func TestHardResetEndsTheTopicsTerminals(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, n)
	sandboxStores(t, n)

	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_reset_live", checkout)
	if got := awaitCall(t, fake.prepared); got != "tpc_reset_live" {
		t.Fatalf("prepared %q, want tpc_reset_live", got)
	}
	awaitPrep(t, n, "tpc_reset_live", "ready")
	fake.guestShell = hostShell{}
	term, err := n.OpenTerminal(protocol.TerminalOpenCommand{TopicID: "tpc_reset_live", Shells: shellsOf("/bin/cat")})
	if err != nil {
		t.Fatalf("OpenTerminal: %v", err)
	}
	live, err := n.LiveTerminal(term.ID)
	if err != nil {
		t.Fatalf("the terminal is not live before the reset: %v", err)
	}

	if err := n.HardResetTopic(hardResetCommand(t, "tpc_reset_live", checkout)); err != nil {
		t.Fatalf("HardResetTopic: %v", err)
	}

	select {
	case <-live.Exited():
	default:
		t.Fatal("the terminal's shell was running when the reset returned")
	}
	if _, err := n.LiveTerminal(term.ID); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("terminal after reset = %v, want ErrNotFound", err)
	}
	if got := n.TopicTerminals("tpc_reset_live"); len(got) != 0 {
		t.Fatalf("the topic lists %d terminal(s) after the reset", len(got))
	}
	awaitPrep(t, n, "tpc_reset_live", "ready")
}

// TestHardResetOfATopicWithNoVMStillPrepares is SBX-07's retry after the worst
// failure: an earlier preparation that never made a VM (or a daemon restart
// that lost the failed entry). The node holds nothing for the topic, and the
// reset still deletes idempotently and prepares from the command's own dir and
// harness — never a host fallback.
func TestHardResetOfATopicWithNoVMStillPrepares(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, n)
	sandboxStores(t, n)

	checkout := sandboxedCheckout(t)
	if err := n.HardResetTopic(hardResetCommand(t, "tpc_reset_cold", checkout)); err != nil {
		t.Fatalf("HardResetTopic: %v", err)
	}

	if call := <-fake.deleteCalls; call.Topic != "tpc_reset_cold" || call.Generation != 1 {
		t.Fatalf("deleted %+v, want the manifest's image-owning generation", call)
	}
	if got := awaitCall(t, fake.deletes); got != "tpc_reset_cold" {
		t.Fatalf("deleted %q, want tpc_reset_cold", got)
	}
	if got := awaitCall(t, fake.prepared); got != "tpc_reset_cold" {
		t.Fatalf("prepared %q, want tpc_reset_cold", got)
	}
	if got := <-fake.images; got != testDefaultImage {
		t.Fatalf("prepared image %q, want the combined default", got)
	}
	awaitPrep(t, n, "tpc_reset_cold", "ready")
}

// TestHardResetRefusals: the modes and states a reset refuses outright, in the
// synchronous answer the hub propagates to the operator.
func TestHardResetRefusals(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})

	// No manager wired: sandbox support is off, and both resets say so.
	if err := n.HardResetTopic(protocol.TopicResetCommand{
		TopicID: "tpc_r", Mode: "hard", Dir: t.TempDir(),
	}); !errors.Is(err, node.ErrInvalid) {
		t.Fatalf("reset without a manager = %v, want ErrInvalid", err)
	}
	if err := n.SoftResetTopic(protocol.TopicResetCommand{
		TopicID: "tpc_r", Mode: "soft", Dir: t.TempDir(),
	}); !errors.Is(err, node.ErrInvalid) {
		t.Fatalf("soft reset without a manager = %v, want ErrInvalid", err)
	}

	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	// Each entry point handles exactly its own mode: a crossed or mistyped
	// mode is refused with the mode named, never quietly treated as the other.
	if err := n.HardResetTopic(protocol.TopicResetCommand{
		TopicID: "tpc_r", Mode: "soft", Dir: t.TempDir(),
	}); !errors.Is(err, node.ErrInvalid) {
		t.Fatalf("hard entry with soft mode = %v, want ErrInvalid", err)
	}
	if err := n.SoftResetTopic(protocol.TopicResetCommand{
		TopicID: "tpc_r", Mode: "hard", Dir: t.TempDir(),
	}); !errors.Is(err, node.ErrInvalid) {
		t.Fatalf("soft entry with hard mode = %v, want ErrInvalid", err)
	}
	if err := n.HardResetTopic(protocol.TopicResetCommand{
		TopicID: "tpc_r", Mode: "hard",
	}); !errors.Is(err, node.ErrInvalid) {
		t.Fatalf("reset without a dir = %v, want ErrInvalid", err)
	}
	if err := n.SoftResetTopic(protocol.TopicResetCommand{
		TopicID: "tpc_r", Mode: "soft",
	}); !errors.Is(err, node.ErrInvalid) {
		t.Fatalf("soft reset without a dir = %v, want ErrInvalid", err)
	}
	assertQuiet(t, fake.deletes)
	assertQuiet(t, fake.softResets)
}

func TestGenerationOneHardResetRefusesMissingOrIncorrectLegacyCustody(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	checkout := sandboxedCheckout(t)

	missing := legacyHardResetCommand(t, "tpc_legacy_missing", checkout)
	missing.Cleanup.Prepared = nil
	if err := n.HardResetTopic(missing); !errors.Is(err, node.ErrInvalid) {
		t.Fatalf("generation one reset with missing custody = %v, want ErrInvalid", err)
	}
	incorrect := legacyHardResetCommand(t, "tpc_legacy_incorrect", checkout)
	incorrect.Cleanup.VMs = []string{protocol.SandboxResourceIdentity(incorrect.TopicID, 1)}
	if err := n.HardResetTopic(incorrect); !errors.Is(err, node.ErrInvalid) {
		t.Fatalf("generation one reset with incorrect custody = %v, want ErrInvalid", err)
	}
	assertQuiet(t, fake.deletes)
	assertQuiet(t, fake.prepared)
}

// TestHardResetWithoutAHarnessBootsTheCombinedDefault: a topic arrives with no
// harness, and that no longer matters — the
// combined default image carries every shipped harness, so the preparation
// runs rather than failing over a word only image selection ever used.
func TestHardResetWithoutAHarnessBootsTheCombinedDefault(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, n)
	sandboxStores(t, n)

	checkout := sandboxedCheckout(t)
	if err := n.HardResetTopic(hardResetCommand(t, "tpc_reset_noharness", checkout)); err != nil {
		t.Fatalf("HardResetTopic: %v", err)
	}

	awaitPrep(t, n, "tpc_reset_noharness", "ready")
	if image := <-fake.images; image != testDefaultImage {
		t.Fatalf("the reset booted %q, want the combined default image", image)
	}
}

// TestHardResetRacingAHardResetSerializes pins the topic-operation lock: two
// direct resets wait for an in-flight lifecycle preparation, then only one may
// inspect and remove the predecessor's resources at a time.
func TestHardResetRacingAHardResetSerializes(t *testing.T) {
	fake := newRecordingSandbox()
	fake.prepareStarted = make(chan struct{})
	fake.releasePrepare = make(chan struct{})
	releasePrepare := sync.OnceFunc(func() { close(fake.releasePrepare) })
	t.Cleanup(releasePrepare)
	inventoryEntered := make(chan string, 2)
	releaseInventory := make(chan struct{})
	releaseCleanup := sync.OnceFunc(func() { close(releaseInventory) })
	t.Cleanup(releaseCleanup)
	fake.onInventory = func() {
		// Only observe the blocked cleanup window. OAuth retirement also
		// inventories resources after shutdown, once this gate is released.
		select {
		case <-releaseInventory:
			return
		default:
		}
		inventoryEntered <- "inventory"
		<-releaseInventory
	}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, n)
	sandboxStores(t, n)

	// Command-driven preparation holds the first run at the Prepare gate, so
	// both resets land while their predecessor is genuinely still running.
	checkout := sandboxedCheckout(t)
	acceptSandboxPreparation(t, n, "tpc_reset_reset", checkout)
	select {
	case <-fake.prepareStarted:
	case <-time.After(callBudget):
		t.Fatal("preparation never started")
	}

	results := make(chan error, 2)
	for range 2 {
		command := hardResetCommand(t, "tpc_reset_reset", checkout)
		go func() { results <- n.HardResetTopic(command) }()
	}
	assertQuiet(t, inventoryEntered)

	// Releasing the existing preparation admits exactly one reset to cleanup.
	releasePrepare()
	if got := awaitCall(t, fake.prepared); got != "tpc_reset_reset" {
		t.Fatalf("the released lifecycle command prepared %q, want tpc_reset_reset", got)
	}
	select {
	case <-inventoryEntered:
	case <-time.After(callBudget):
		t.Fatal("the first reset never entered cleanup")
	}
	assertQuiet(t, inventoryEntered)
	releaseCleanup()

	for reset := 1; reset <= 2; reset++ {
		if err := <-results; err != nil {
			t.Fatalf("hard reset %d: %v", reset, err)
		}
	}
	if got := awaitCall(t, fake.prepared); got != "tpc_reset_reset" {
		t.Fatalf("reset preparation = %q, want tpc_reset_reset", got)
	}
	awaitPrep(t, n, "tpc_reset_reset", "ready")
	assertQuiet(t, fake.prepared)
}

// ---------------------------------------------------------------------------
// Soft reset: SBX-18's other half. Fetch the host clone first, re-read the
// config from disk — the file on disk authoritative after the fetch — and
// snapshot-replace the VM through the manager, ending screens and keeping the
// disk. The git fixtures are real repositories, because the fetch is real git.
// ---------------------------------------------------------------------------

// runGit runs one git command in a fixture directory and fails the test on any
// error — fixtures are preconditions, never silently absent.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	// Committer identity for environments with none configured globally.
	cmd.Env = append(
		os.Environ(),
		"GIT_AUTHOR_NAME=suite", "GIT_AUTHOR_EMAIL=suite@example.com",
		"GIT_COMMITTER_NAME=suite", "GIT_COMMITTER_EMAIL=suite@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s in %s: %v: %s", strings.Join(args, " "), dir, err, out)
	}
}

// writeSandboxYAML writes the project config into a checkout, without
// committing it — committing is the test's own move.
func writeSandboxYAML(t *testing.T, dir, config string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Join(dir, ".distributed"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".distributed", "sandbox.yaml"), []byte(config), 0o644); err != nil {
		t.Fatalf("write sandbox.yaml: %v", err)
	}
}

// gitSandboxCheckout builds an upstream repository carrying the given config
// and a checkout cloned from it — the topic's host clone, with a real origin a
// soft reset can fetch.
func gitSandboxCheckout(t *testing.T, config string) (checkout, upstream string) {
	t.Helper()

	upstream = t.TempDir()
	runGit(t, upstream, "init", "--initial-branch=main")
	writeSandboxYAML(t, upstream, config)
	runGit(t, upstream, "add", ".")
	runGit(t, upstream, "commit", "-q", "-m", "the config the topic was born with")

	checkout = filepath.Join(t.TempDir(), "github.com", "acme", "widgets")
	runGit(t, upstream, "clone", "-q", upstream, checkout)
	return checkout, upstream
}

// commitUpstreamConfig replaces the upstream's config in a new commit, for the
// checkout's next fetch to find.
func commitUpstreamConfig(t *testing.T, upstream, config string) {
	t.Helper()

	writeSandboxYAML(t, upstream, config)
	runGit(t, upstream, "add", ".")
	runGit(t, upstream, "commit", "-q", "-m", "the config changed upstream")
}

// softReset issues the command the hub sends and fails the test on a refusal.
func softReset(t *testing.T, n *node.Node, topicID, dir string) {
	t.Helper()

	if err := n.SoftResetTopic(protocol.TopicResetCommand{
		Project: testProject("acme/widgets"), TopicID: topicID, Mode: "soft", Dir: dir, EffectiveSandboxConfig: testSandboxStamp(t, dir),
	}); err != nil {
		t.Fatalf("SoftResetTopic: %v", err)
	}
}

// softResetGeneration soft-resets the topic's environment of one generation,
// as the hub's command names it.
func softResetGeneration(t *testing.T, n *node.Node, topicID, dir string, generation uint64) {
	t.Helper()

	if err := n.SoftResetTopic(protocol.TopicResetCommand{
		Project: testProject("acme/widgets"), TopicID: topicID, Mode: "soft", Dir: dir, Generation: generation, EffectiveSandboxConfig: testSandboxStamp(t, dir),
	}); err != nil {
		t.Fatalf("SoftResetTopic: %v", err)
	}
}

// drainPreparation empties the recording channels one Prepare filled, so a
// test's assertions are about the reset's recordings, not the create's.
func drainPreparation(t *testing.T, fake *recordingSandbox) {
	t.Helper()

	<-fake.allows
	<-fake.tokens
	<-fake.bootstrap
	<-fake.oauth
	<-fake.statics
	<-fake.images
	<-fake.auths
	<-fake.levels
}

// TestSoftResetFetchesThenAppliesTheUpstreamConfig is the contract's ordering:
// Fetch can advance the checkout, but the boot executes the config the hub
// stamped before the command was delivered. Credentials are re-fetched and
// the disk is preserved.
func TestSoftResetFetchesButExecutesTheHubStamp(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout, upstream := gitSandboxCheckout(t, "# no allows yet\n")
	prepareSandboxLifecycle(t, n, "tpc_soft", checkout)
	if got := awaitCall(t, fake.prepared); got != "tpc_soft" {
		t.Fatalf("prepared %q, want tpc_soft", got)
	}
	awaitPrep(t, n, "tpc_soft", "ready")
	drainPreparation(t, fake)
	n.UseSandboxDiagnostics(loggingAt(protocol.SandboxLogInfo))

	commitUpstreamConfig(t, upstream, "network:\n  allow:\n    - changed.example\n")

	softReset(t, n, "tpc_soft", checkout)
	if got := awaitCall(t, fake.softResets); got != "tpc_soft" {
		t.Fatalf("soft-reset %q, want tpc_soft", got)
	}
	if allows := <-fake.allows; slices.Contains(allows, "changed.example") {
		t.Fatalf("the snapshot boot re-read the fetched config: %v", allows)
	}
	if got := <-fake.tokens; got != "ghp_clone_token" {
		t.Fatalf("the reset re-fetched token %q, want the hub's", got)
	}
	if got := <-fake.levels; got != protocol.SandboxLogInfo {
		t.Fatalf("soft reset got log level %q, want the current info", got)
	}
	<-fake.oauth
	<-fake.statics
	awaitPrep(t, n, "tpc_soft", "ready")

	// The fetch fast-forwarded the checkout itself: the file on disk carries
	// the upstream change now, independently of the already stamped boot.
	disk, err := os.ReadFile(filepath.Join(checkout, ".distributed", "sandbox.yaml"))
	if err != nil || !strings.Contains(string(disk), "changed.example") {
		t.Fatalf("the checkout was not fast-forwarded: %v, %q", err, disk)
	}
	// Soft never deletes: no VM teardown, no snapshot removal.
	assertQuiet(t, fake.deletes)
	assertQuiet(t, fake.prepared)
}

// TestSoftResetLetsALocalModificationWin: the file on disk is authoritative
// after the fetch, so an uncommitted local edit beats the version the fetch
// brought — the reset composes the local content and leaves the file alone.
func TestSoftResetLetsALocalModificationWin(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout, upstream := gitSandboxCheckout(t, "# no allows yet\n")
	prepareSandboxLifecycle(t, n, "tpc_soft_local", checkout)
	awaitCall(t, fake.prepared)
	awaitPrep(t, n, "tpc_soft_local", "ready")
	drainPreparation(t, fake)

	// Both sides change the same file: upstream commits, the operator edits.
	commitUpstreamConfig(t, upstream, "network:\n  allow:\n    - upstream.example\n")
	writeSandboxYAML(t, checkout, "network:\n  allow:\n    - local.example\n")

	softReset(t, n, "tpc_soft_local", checkout)
	awaitCall(t, fake.softResets)
	allows := <-fake.allows
	if !slices.Contains(allows, "local.example") || slices.Contains(allows, "upstream.example") {
		t.Fatalf("the reset composed allows %v, want the local edit winning over the fetch", allows)
	}
	<-fake.tokens
	<-fake.oauth
	<-fake.statics
	awaitPrep(t, n, "tpc_soft_local", "ready")
}

// TestSoftResetProceedsOnDivergence: a checkout with its own commits cannot be
// fast-forwarded, and the contract says proceed with the working tree rather
// than fail or force — the local commit's config is what the reset composes.
func TestSoftResetProceedsOnDivergence(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout, upstream := gitSandboxCheckout(t, "# no allows yet\n")
	prepareSandboxLifecycle(t, n, "tpc_soft_fork", checkout)
	awaitCall(t, fake.prepared)
	awaitPrep(t, n, "tpc_soft_fork", "ready")
	drainPreparation(t, fake)

	writeSandboxYAML(t, checkout, "network:\n  allow:\n    - committed-here.example\n")
	runGit(t, checkout, "add", ".")
	runGit(t, checkout, "commit", "-q", "-m", "a local commit the upstream does not have")
	commitUpstreamConfig(t, upstream, "network:\n  allow:\n    - upstream.example\n")

	softReset(t, n, "tpc_soft_fork", checkout)
	awaitCall(t, fake.softResets)
	allows := <-fake.allows
	if !slices.Contains(allows, "committed-here.example") || slices.Contains(allows, "upstream.example") {
		t.Fatalf("the reset composed allows %v, want the diverged checkout's own", allows)
	}
	<-fake.tokens
	<-fake.oauth
	<-fake.statics
	awaitPrep(t, n, "tpc_soft_fork", "ready")
}

// TestSoftResetFailsWhenTheFetchFails: the contract promises the fetch, so a
// checkout that cannot even ask upstream leaves the reset failed and visible —
// never a quiet reset on config that might be stale.
func TestSoftResetFailsWhenTheFetchFails(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	// A plain directory with a config but no repository: git fetch has nothing
	// to run against, which stands in for every unreachable origin.
	checkout := sandboxedCheckout(t)
	softReset(t, n, "tpc_soft_nofetch", checkout)

	failed := awaitPrep(t, n, "tpc_soft_nofetch", "failed")
	if !strings.Contains(failed.Failure, "could not fetch the host clone") {
		t.Fatalf("failure %q does not name the fetch", failed.Failure)
	}
	assertQuiet(t, fake.softResets)
}

// A local edit after the hub stamps the command cannot replace its declaration.
func TestSoftResetExecutesStampDespiteInvalidCheckoutFile(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout, _ := gitSandboxCheckout(t, "# valid at birth\n")
	stamp := testSandboxStamp(t, checkout)
	writeSandboxYAML(t, checkout, "network: [not, a, mapping]\n")

	if err := n.SoftResetTopic(protocol.TopicResetCommand{
		Project: testProject("acme/widgets"), TopicID: "tpc_soft_badcfg", Mode: "soft", Dir: checkout, EffectiveSandboxConfig: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	awaitCall(t, fake.softResets)
	awaitPrep(t, n, "tpc_soft_badcfg", "ready")
}

// TestSoftResetEndsTheTopicsTerminals: the screen dies with the VM, exactly as
// a hard reset treats it.
func TestSoftResetEndsTheTopicsTerminals(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout, _ := gitSandboxCheckout(t, "# a sandboxed project\n")
	prepareSandboxLifecycle(t, n, "tpc_soft_live", checkout)
	awaitCall(t, fake.prepared)
	awaitPrep(t, n, "tpc_soft_live", "ready")
	drainPreparation(t, fake)
	fake.guestShell = hostShell{}
	term, err := n.OpenTerminal(protocol.TerminalOpenCommand{
		TopicID: "tpc_soft_live",
		Shells:  shellsOf("/bin/cat"),
	})
	if err != nil {
		t.Fatalf("OpenTerminal: %v", err)
	}

	softReset(t, n, "tpc_soft_live", checkout)

	if _, err := n.LiveTerminal(term.ID); !errors.Is(err, node.ErrNotFound) {
		t.Fatalf("terminal after reset = %v, want ErrNotFound", err)
	}
	awaitCall(t, fake.softResets)
	awaitPrep(t, n, "tpc_soft_live", "ready")
}

// TestSoftResetRacingASoftResetSerializes is finding-shaped: a second soft
// reset landing while the first is mid-reset cancels it — and the canceled
// soft reset must delete NOTHING, because everything it may leave behind is
// the operator's preserved disk. The second reset chains behind the first's
// done channel and completes on whatever state stands.
func TestSoftResetRacingASoftResetSerializes(t *testing.T) {
	fake := newRecordingSandbox()
	fake.softStarted = make(chan struct{})
	fake.releaseSoft = make(chan struct{})
	releaseSoft := sync.OnceFunc(func() { close(fake.releaseSoft) })
	t.Cleanup(releaseSoft)
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout, _ := gitSandboxCheckout(t, "# a sandboxed project\n")
	softReset(t, n, "tpc_soft_race", checkout)
	select {
	case <-fake.softStarted:
	case <-time.After(callBudget):
		t.Fatal("the first soft reset never reached the manager")
	}

	// The second lands while the first is genuinely inside SoftReset.
	softReset(t, n, "tpc_soft_race", checkout)

	// Releasing the gate lets the first wind down canceled and the second run
	// to completion behind it.
	releaseSoft()
	if got := awaitCall(t, fake.softResets); got != "tpc_soft_race" {
		t.Fatalf("first soft reset replaced %q, want tpc_soft_race", got)
	}
	if got := awaitCall(t, fake.softResets); got != "tpc_soft_race" {
		t.Fatalf("second soft reset replaced %q, want tpc_soft_race", got)
	}
	awaitPrep(t, n, "tpc_soft_race", "ready")

	// The load-bearing assertion: at no point did the canceled soft reset
	// delete the topic's VM or snapshot — the disk is what soft preserves.
	assertQuiet(t, fake.deletes)
	assertQuiet(t, fake.softResets)
}

// A hub-only config executes even when the checkout has no sandbox.yaml.
func TestPreparationExecutesStampedConfigWithoutFile(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	checkout := t.TempDir()
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_stamped", OperationID: "opn_stamped", Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag,
		Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout,
		EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: []byte("network:\n  allow: [api.example.com]\n"), RuntimeConfigHash: "hub-hash"},
	}); err != nil {
		t.Fatal(err)
	}

	allows := awaitAllows(t, fake)
	if !slices.Contains(allows, "api.example.com") {
		t.Fatalf("the hub's allow was not applied: %v", allows)
	}
	drainPrepare(t, fake, "tpc_stamped")
	awaitPrep(t, n, "tpc_stamped", "ready")
}

// awaitAllows is the composed egress allowlist Prepare was handed.
func awaitAllows(t *testing.T, fake *recordingSandbox) []string {
	t.Helper()

	select {
	case allows := <-fake.allows:
		return allows
	case <-time.After(callBudget):
		t.Fatal("timed out waiting for Prepare's allowlist")

		return nil
	}
}

// drainPrepare consumes the rest of one Prepare's recordings, so a test that
// prepares twice reads the second preparation's allowlist and not leftovers.
func drainPrepare(t *testing.T, fake *recordingSandbox, topic string) {
	t.Helper()

	<-fake.tokens
	<-fake.bootstrap
	<-fake.oauth
	<-fake.statics
	<-fake.images
	<-fake.auths
	if got := awaitCall(t, fake.prepared); got != topic {
		t.Fatalf("prepared %q, want %s", got, topic)
	}
}

// declaredCheckout is a sandboxed checkout that declares an environment and one
// of its own secrets, with the env file and the operator's gitignored source
// beside the config — the shape SBX-04 describes, on real files.
func declaredCheckout(t *testing.T) string {
	t.Helper()

	dir := sandboxedCheckoutWithConfig(t, `
env:
  vars:
    TIER: paid
  files:
    - path: app.env
secrets:
  sources: [.secrets.env]
  allow:
    STRIPE_KEY: [api.stripe.com]
`)
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	// The node's own names among the project's, so every assertion about them
	// is made against a project that actually tried to set them.
	write("app.env", "REGION=eu\nTIER=free\nDISTRIBUTED_TOKEN=sst_the-projects-own-idea\n")
	write(".secrets.env", "STRIPE_KEY=sk_live_the-real-thing\nUNUSED_KEY=not-declared\n")

	return dir
}

// TestDeclaredSecretsReachPreparation: the node loads the operator's values out
// of the checkout and hands Prepare one wire secret per declared name, carrying
// the placeholder the guest will hold.
func TestDeclaredSecretsReachPreparation(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	prepareSandboxLifecycle(t, n, "tpc_declared", declaredCheckout(t))

	select {
	case secrets := <-fake.secrets:
		if len(secrets) != 1 {
			t.Fatalf("Prepare got %d declared secrets, want the one the project declared", len(secrets))
		}
		want := vm.StaticPlaceholder("tpc_declared", "STRIPE_KEY")
		if got := secrets[0].Placeholder(); got != want {
			t.Fatalf("the declared secret's placeholder is %q, want the topic's own %q", got, want)
		}
	case <-time.After(callBudget):
		t.Fatal("preparation never happened")
	}
	awaitPrep(t, n, "tpc_declared", "ready")
}

// TestDeclaredEnvironmentReachesTheGuestSpawn: a terminal in the topic is
// spawned with the declared plaintext environment — inline `env.vars` beating
// the file — and the secret's placeholder, never its value.
func TestDeclaredEnvironmentReachesTheGuestSpawn(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.wrap = func(_ string, argv []string, _ string) ([]string, bool) { return argv, true }
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	fake.guestShell = hostShell{}
	checkout := declaredCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_env", checkout)
	drainGuestCalls(fake)
	openTopicTerminal(t, n, "tpc_env")

	select {
	case call := <-fake.guest:
		if got := call.declared["REGION"]; got != "eu" {
			t.Errorf("REGION = %q, want the env file's value", got)
		}
		if got := call.declared["TIER"]; got != "paid" {
			t.Errorf("TIER = %q, want the inline var to win over the file", got)
		}
		if got := call.declared["STRIPE_KEY"]; got != vm.StaticPlaceholder("tpc_env", "STRIPE_KEY") {
			t.Errorf("STRIPE_KEY = %q, want the topic's placeholder", got)
		}
		if got := call.declared["UNUSED_KEY"]; got != "" {
			t.Errorf("UNUSED_KEY = %q, want the undeclared source value withheld", got)
		}
		for name, value := range call.declared {
			if strings.Contains(value, "sk_live_the-real-thing") {
				t.Errorf("%s carries the real secret value into the guest", name)
			}
		}
	case <-time.After(callBudget):
		t.Fatal("the spawn seam never consulted the manager for the terminal argv")
	}
	awaitPrep(t, n, "tpc_env", "ready")
}

// TestMissingRequiredEnvFileFailsPreparation: the project said the harness
// needs that file, so a checkout without it fails loudly, naming the file,
// rather than opening a terminal whose environment is quietly short.
func TestMissingRequiredEnvFileFailsPreparation(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	acceptSandboxPreparation(t, n, "tpc_no_env_file",
		sandboxedCheckoutWithConfig(t, "env:\n  files:\n    - path: app.env\n"))

	prep := awaitPrep(t, n, "tpc_no_env_file", "failed")
	if !strings.Contains(prep.Failure, "app.env") {
		t.Fatalf("the preparation failure %q does not name the missing env file", prep.Failure)
	}
	assertQuiet(t, fake.prepared)
}

// TestDeclaredSecretWithoutAValueFailsPreparation: a declared name with nothing
// behind it fails the preparation naming it, rather than booting a VM whose
// placeholder stands for nothing.
func TestDeclaredSecretWithoutAValueFailsPreparation(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	dir := sandboxedCheckoutWithConfig(t, `
secrets:
  sources: [.secrets.env]
  allow:
    STRIPE_KEY: [api.stripe.com]
`)
	if err := os.WriteFile(filepath.Join(dir, ".secrets.env"), []byte("OTHER=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	acceptSandboxPreparation(t, n, "tpc_no_value", dir)

	prep := awaitPrep(t, n, "tpc_no_value", "failed")
	if !strings.Contains(prep.Failure, "STRIPE_KEY") {
		t.Fatalf("the preparation failure %q does not name the declared secret", prep.Failure)
	}
	assertQuiet(t, fake.prepared)
}

// recordingImages is the project-image seam's test double: it records the
// request of every cache-only phase and the reference of every export, and
// answers what it was told to. The real pipeline is two processes (docker,
// msb) proven in their own suites.
type recordingImages struct {
	requests chan projectimage.Request
	// exports is the digest each successive export builds; when empty, each
	// export uses recordedDigest, independently of the probe.
	exports []string
	// loaded takes the reference each export was asked to import under. A
	// nil channel is a test that does not watch the second phase.
	loaded chan string
	err    error
	// unavailable is what the preflight's build dimension answers. Nil is a
	// builder that could run right now, which is the ordinary fixture.
	unavailable error
	mu          sync.Mutex
	onImport    func()
}

// recordedDigest is what every recorded build builds: one digest, so two
// builds of one fixture are the cache hit the node's second phase skips.
var recordedDigest = "sha256:" + strings.Repeat("b", 64)

func (r *recordingImages) Available() error { return r.unavailable }

func (r *recordingImages) Digest(ctx context.Context, req projectimage.Request) (string, error) {
	if req.AuthSource != nil {
		if _, err := req.AuthSource(ctx); err != nil {
			return "", err
		}
	}
	r.requests <- req
	if r.err != nil {
		return "", r.err
	}
	return recordedDigest, nil
}

func (r *recordingImages) Export(_ context.Context, req projectimage.Request) (*projectimage.Archive, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	digest := recordedDigest
	if len(r.exports) > 0 {
		digest = r.exports[0]
		r.exports = r.exports[1:]
	}
	dir, err := os.MkdirTemp(req.Checkout, "recorded-export-")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "image.oci.tar")
	if err := os.WriteFile(path, []byte(digest), 0o600); err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	return &projectimage.Archive{Path: path, Digest: digest}, nil
}

func (r *recordingImages) Import(_ context.Context, ref, path string, _ func(string)) error {
	if _, err := os.ReadFile(path); err != nil {
		return err
	}
	if r.loaded != nil {
		r.loaded <- ref
	}
	if r.onImport != nil {
		r.onImport()
	}
	return nil
}

// useProjectImages wires a build seam and the built-image record that goes
// with it: a node that can build must be able to say what the runtime's
// cache already holds, and every test starts with one that holds nothing.
func useProjectImages(t *testing.T, n *node.Node, images node.ProjectImages) {
	t.Helper()
	n.UseProjectImages(images)
	n.UseBuiltImages(&builtimage.Index{Path: filepath.Join(t.TempDir(), builtimage.FileName)})
}

// dockerfileCheckout is a sandboxed checkout declaring a Dockerfile that
// pulls from two registries, an env file the build must not see, and a
// harness list, as a custom image requires.
func dockerfileCheckout(t *testing.T) string {
	t.Helper()
	checkout := sandboxedCheckoutWithConfig(t,
		"build:\n  dockerfile: .distributed/Dockerfile\nharnesses:\n  - claude-code\nenv:\n  files:\n    - path: .env\n      optional: true\n")
	recipe := "FROM dhi.io/sbx-templates:claude-code AS base\nFROM ghcr.io/acme/tools\nCOPY --from=base /usr/local /usr/local\n"
	if err := os.WriteFile(filepath.Join(checkout, ".distributed", "Dockerfile"), []byte(recipe), 0o644); err != nil {
		t.Fatalf("write the Dockerfile: %v", err)
	}
	return checkout
}

// A declared Dockerfile is built through the node's pipeline and the VM
// boots from what the build loaded: the request carries the checkout, the
// forced exclusions, an exact-host credential per base registry the hub
// holds one for, and the topic's built-image reference — which is then the
// image Prepare receives, with no registry credential of its own.
func TestADeclaredDockerfileIsBuiltAndBooted(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	// The hub holds a credential for dhi.io alone; ghcr.io pulls
	// unauthenticated.
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"),
		func(_ context.Context, _, _ string, host string, _ bool) (node.RegistryCredential, error) {
			if host == "dhi.io" {
				return node.RegistryCredential{Username: "docker-user", Token: "dckr_pat_test", Present: true}, nil
			}
			return node.RegistryCredential{}, nil
		})
	images := &recordingImages{
		requests: make(chan projectimage.Request, 1), loaded: make(chan string, 1),
	}
	useProjectImages(t, n, images)

	checkout := dockerfileCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_df", checkout)
	awaitPrep(t, n, "tpc_df", "ready")

	req := <-images.requests
	if req.Checkout != checkout || req.Dockerfile != ".distributed/Dockerfile" {
		t.Fatalf("the build was asked for %q/%q, want the checkout's declared Dockerfile", req.Checkout, req.Dockerfile)
	}
	if req.Project != "github.com-101-widgets" {
		t.Fatalf("project = %q, want the instance, upstream ID and repository name", req.Project)
	}
	if got := <-images.loaded; got != vm.BuiltImageRef(recordedDigest) {
		t.Fatalf("the export loaded %q, want the digest's own reference", got)
	}
	if !slices.Equal(req.Exclusions.Files, []string{".env"}) {
		t.Fatalf("exclusions = %v, want the env file", req.Exclusions.Files)
	}
	auths, err := req.AuthSource(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(auths) != 1 || auths[0].Host != "dhi.io" || auths[0].Username != "docker-user" || auths[0].Token != "dckr_pat_test" {
		t.Fatal("build did not resolve exactly dhi.io's credential")
	}

	_ = awaitCall(t, fake.prepared)
	if got := <-fake.images; got != vm.BuiltImageRef(recordedDigest) {
		t.Fatalf("the VM booted %q, want the built image", got)
	}
	if got := <-fake.auths; got != nil {
		t.Fatalf("a built image was handed a registry credential: %+v", got)
	}
}

func TestProjectBuilderUsesUpstreamIdentity(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, provider, instance, namespace string
		id                                  int64
		want                                string
	}{
		{"first owner", "github", "https://github.com", "acme/api", 101, "github.com-101-api"},
		{"second owner", "github", "https://github.com", "other/api", 202, "github.com-202-api"},
		{"first GitLab", "gitlab", "https://gitlab.com", "group/api", 4711, "gitlab.com-4711-api"},
		{"second GitLab", "gitlab", "https://git.corp:8443/gitlab", "group/api", 4711, "git.corp_8443_gitlab-4711-api"},
		{"renamed", "github", "https://github.com", "acme/renamed", 101, "github.com-101-renamed"},
		{"missing ID", "github", "https://github.com", "acme/api", 0, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fake := newRecordingSandbox()
			n := nodeWith(t, node.Config{})
			images := &recordingImages{requests: make(chan projectimage.Request, 1)}
			useProjectImages(t, n, images)
			checkout := dockerfileCheckout(t)
			project := protocol.ProjectDescriptor{Provider: projectidentity.Provider(test.provider), Instance: test.instance, Namespace: test.namespace}
			if test.id != 0 {
				project.UpstreamID = &test.id
			}
			source := &protocol.RepositorySource{HTTPSCloneURL: project.Instance + "/" + project.Namespace + ".git", SSHCloneURL: "git@ssh.example:" + project.Namespace + ".git"}
			shipped := catalog(t)
			selected, err := shipped.ForProject(project)
			if err != nil {
				t.Fatal(err)
			}
			n.UseSandbox(fake, shipped, func(context.Context, string) (node.CloneCredential, error) {
				return node.CloneCredential{Project: project, Source: source, Repo: project.Namespace, Token: "clone-token", Present: true}, nil
			}, registryFor(""))
			custody := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
			n.UseLifecycleCustody(custody, nil)
			if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
				TopicID: "tpc_identity", OperationID: "opn_identity", Kind: protocol.OperationPrepare,
				Generation: 1, ImageTag: testImageTag,
				Project: project, Repo: project.Namespace, Source: source, Dir: checkout,
				EffectiveSandboxConfig: testSandboxStampWithCatalog(t, checkout, selected),
			}); err != nil {
				t.Fatal(err)
			}
			if test.want == "" {
				prep := awaitPrep(t, n, "tpc_identity", "failed")
				if !strings.Contains(prep.Failure, project.Namespace) || !strings.Contains(prep.Failure, "upstream project ID") {
					t.Fatalf("failure = %q; want the project and missing upstream ID", prep.Failure)
				}
				assertQuiet(t, images.requests)
				assertQuiet(t, fake.prepared)
				return
			}
			awaitPrep(t, n, "tpc_identity", "ready")
			if request := <-images.requests; request.Project != test.want {
				t.Fatalf("builder key = %q, want %q", request.Project, test.want)
			}
		})
	}
}

// A second topic building the same project builds again — the first phase
// is how the node learns the digest — but nothing is exported or imported: the
// runtime already holds those bytes, and both topics boot the one reference.
func TestASecondTopicBuildingTheSameProjectExportsNothing(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	images := &recordingImages{
		requests: make(chan projectimage.Request, 2), loaded: make(chan string, 2),
	}
	useProjectImages(t, n, images)

	checkout := dockerfileCheckout(t)
	for _, topic := range []string{"tpc_first", "tpc_second"} {
		prepareSandboxLifecycle(t, n, topic, checkout)
		awaitPrep(t, n, topic, "ready")
		_ = awaitCall(t, images.requests)
		if got := awaitCall(t, fake.images); got != vm.BuiltImageRef(recordedDigest) {
			t.Fatalf("%s booted %q, want the digest's own reference", topic, got)
		}
	}

	if got := awaitCall(t, images.loaded); got != vm.BuiltImageRef(recordedDigest) {
		t.Fatalf("the first build loaded %q", got)
	}
	assertQuiet(t, images.loaded)
}

// Destroy & recreate keeps the project's image. The recreate's cleanup takes
// the VM and removes nothing from the runtime's cache, and the preparation
// that follows finds its digest already recorded — so the second boot costs
// the build's cache lookup, not another export and import.
func TestARecreateKeepsTheProjectsImage(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, n)
	sandboxStores(t, n)
	images := &recordingImages{
		requests: make(chan projectimage.Request, 2), loaded: make(chan string, 2),
	}
	useProjectImages(t, n, images)

	checkout := dockerfileCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_recreate", checkout)
	awaitPrep(t, n, "tpc_recreate", "ready")
	_ = awaitCall(t, images.requests)
	if got := awaitCall(t, images.loaded); got != vm.BuiltImageRef(recordedDigest) {
		t.Fatalf("the first build loaded %q", got)
	}
	if got := awaitCall(t, fake.images); got != vm.BuiltImageRef(recordedDigest) {
		t.Fatalf("the first boot used %q", got)
	}
	fake.inventory = []vm.TopicResources{{
		Topic: "tpc_recreate", Generation: 1,
		Sandbox: protocol.SandboxResourceIdentity("tpc_recreate", 1),
	}}

	if err := n.HardResetTopic(hardResetCommand(t, "tpc_recreate", checkout)); err != nil {
		t.Fatalf("HardResetTopic: %v", err)
	}
	if got := awaitCall(t, fake.deletes); got != "tpc_recreate" {
		t.Fatalf("deleted %q, want tpc_recreate", got)
	}
	awaitPrep(t, n, "tpc_recreate", "ready")
	_ = awaitCall(t, images.requests)
	if got := awaitCall(t, fake.images); got != vm.BuiltImageRef(recordedDigest) {
		t.Fatalf("the recreate booted %q, want the image it already had", got)
	}
	assertQuiet(t, images.loaded)
	assertQuiet(t, fake.removedImages)
}

// Deleting the topic is what takes its images away: the hub's cleanup errand
// drops the topic's claim, and an image nothing else wants leaves the
// runtime's cache.
func TestDeletingATopicTakesItsProjectImage(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	preparedMarks(t, n)
	sandboxStores(t, n)
	images := &recordingImages{
		requests: make(chan projectimage.Request, 1), loaded: make(chan string, 1),
	}
	useProjectImages(t, n, images)

	prepareSandboxLifecycle(t, n, "tpc_deleted", dockerfileCheckout(t))
	awaitPrep(t, n, "tpc_deleted", "ready")
	_ = awaitCall(t, images.requests)
	_ = awaitCall(t, images.loaded)
	_ = awaitCall(t, fake.images)

	identity := protocol.TopicResourceIdentity("tpc_deleted", 1)
	ack, err := n.CleanupTopic(t.Context(), protocol.CleanupCommand{
		TopicID: "tpc_deleted", OperationID: "clup_deleted", Generation: 1,
		Resources: protocol.TopicResources{
			VMs:       []string{protocol.SandboxResourceIdentity("tpc_deleted", 1)},
			Snapshots: []string{protocol.SandboxResourceIdentity("tpc_deleted", 1)},
			Prepared:  []string{identity}, Output: []string{identity},
		},
	})
	if err != nil {
		t.Fatalf("CleanupTopic: %v", err)
	}
	if ack.VMs.Outcome == protocol.CleanupFailed {
		t.Fatalf("the cleanup did not remove the VM: %+v", ack.VMs)
	}
	removed := []string{awaitCall(t, fake.removedImages), awaitCall(t, fake.removedImages)}
	slices.Sort(removed)
	want := []string{vm.BuiltImageRef(recordedDigest), vm.PreviousTopicImageRef("tpc_deleted")}
	slices.Sort(want)
	if !slices.Equal(removed, want) {
		t.Fatalf("the deletion removed %v, want %v", removed, want)
	}
}

// A recorded image the runtime no longer holds is built again rather than
// booted: the record is the node's and the cache is the runtime's, and an
// image pruned behind the node's back would otherwise be a boot from
// nothing, forever.
func TestAPrunedProjectImageIsBuiltAgain(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	images := &recordingImages{
		requests: make(chan projectimage.Request, 2), loaded: make(chan string, 2),
	}
	useProjectImages(t, n, images)

	checkout := dockerfileCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_pruned_first", checkout)
	awaitPrep(t, n, "tpc_pruned_first", "ready")
	_ = awaitCall(t, images.requests)
	if got := awaitCall(t, images.loaded); got != vm.BuiltImageRef(recordedDigest) {
		t.Fatalf("the first build loaded %q", got)
	}

	// The runtime's cache loses it — an operator pruning images, a runtime
	// home replaced — while the node's record still names it.
	fake.uncached = map[string]bool{vm.BuiltImageRef(recordedDigest): true}
	images.onImport = func() { fake.uncached = nil }

	prepareSandboxLifecycle(t, n, "tpc_pruned_second", checkout)
	awaitPrep(t, n, "tpc_pruned_second", "ready")
	_ = awaitCall(t, images.requests)
	if got := awaitCall(t, images.loaded); got != vm.BuiltImageRef(recordedDigest) {
		t.Fatalf("the second build loaded %q, want the image the runtime lost", got)
	}
}

// A recorded image the runtime holds as a different digest is built again,
// not booted: the reference no longer names the bytes behind it.
func TestARecordedImageHeldAsAnotherDigestIsBuiltAgain(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	images := &recordingImages{
		requests: make(chan projectimage.Request, 2), loaded: make(chan string, 2),
	}
	useProjectImages(t, n, images)

	checkout := dockerfileCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_replaced_first", checkout)
	awaitPrep(t, n, "tpc_replaced_first", "ready")
	_ = awaitCall(t, images.requests)
	_ = awaitCall(t, images.loaded)

	fake.holds = map[string]string{vm.BuiltImageRef(recordedDigest): "sha256:" + strings.Repeat("e", 64)}
	images.onImport = func() { fake.holds = nil }

	prepareSandboxLifecycle(t, n, "tpc_replaced_second", checkout)
	awaitPrep(t, n, "tpc_replaced_second", "ready")
	_ = awaitCall(t, images.requests)
	if got := awaitCall(t, images.loaded); got != vm.BuiltImageRef(recordedDigest) {
		t.Fatalf("the second build loaded %q, want the image the runtime holds as another digest", got)
	}
}

// A probe/export difference uses one export and one import under the actual
// digest, without claiming or importing the probe.
func TestAMismatchedExportIsImportedUnderItsOwnDigest(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	exported := "sha256:" + strings.Repeat("c", 64)
	images := &recordingImages{
		requests: make(chan projectimage.Request, 1), loaded: make(chan string, 2),
		exports: []string{exported},
	}
	useProjectImages(t, n, images)

	prepareSandboxLifecycle(t, n, "tpc_mismatch", dockerfileCheckout(t))
	awaitPrep(t, n, "tpc_mismatch", "ready")
	_ = awaitCall(t, images.requests)
	if got := awaitCall(t, images.loaded); got != vm.BuiltImageRef(exported) {
		t.Fatalf("import loaded %q, want the exported digest's reference", got)
	}
	if got := awaitCall(t, fake.images); got != vm.BuiltImageRef(exported) {
		t.Fatalf("the VM booted %q, want the exported image", got)
	}
	assertQuiet(t, images.loaded)
	assertQuiet(t, fake.removedImages)
}

// Every preparation adopts its sole export, even if successive builds change.
func TestRepeatedPreparationsUseEachActualExport(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	digests := []string{
		"sha256:" + strings.Repeat("1", 64), "sha256:" + strings.Repeat("2", 64),
		"sha256:" + strings.Repeat("3", 64), "sha256:" + strings.Repeat("4", 64),
	}
	images := &recordingImages{
		requests: make(chan projectimage.Request, 4), loaded: make(chan string, 4), exports: slices.Clone(digests),
	}
	useProjectImages(t, n, images)

	for i, digest := range digests {
		topic := fmt.Sprintf("tpc_changed_%d", i)
		prepareSandboxLifecycle(t, n, topic, dockerfileCheckout(t))
		awaitPrep(t, n, topic, "ready")
		if got := awaitCall(t, images.loaded); got != vm.BuiltImageRef(digest) {
			t.Fatalf("import = %s, want %s", got, digest)
		}
		if got := awaitCall(t, fake.images); got != vm.BuiltImageRef(digest) {
			t.Fatalf("boot = %s, want %s", got, digest)
		}
	}
	assertQuiet(t, images.loaded)
}

// Without the built-image record, a declared Dockerfile refuses: a node that
// cannot say what the runtime's cache holds would either re-import every
// build or boot an image that is not there.
func TestADeclaredDockerfileNeedsTheBuiltImageRecord(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	n.UseProjectImages(&recordingImages{requests: make(chan projectimage.Request, 1)})

	acceptSandboxPreparation(t, n, "tpc_noindex", dockerfileCheckout(t))
	prep := awaitPrep(t, n, "tpc_noindex", "failed")
	if !strings.Contains(prep.Failure, "no built-image index is wired") {
		t.Fatalf("failure = %q, want the loud refusal", prep.Failure)
	}
	assertQuiet(t, fake.prepared)
}

// Without a builder wired, a declared Dockerfile still refuses loudly —
// nothing may silently boot a different image than the project asked for.
func TestADeclaredDockerfileNeedsABuilder(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))

	acceptSandboxPreparation(t, n, "tpc_nobuilder", dockerfileCheckout(t))
	prep := awaitPrep(t, n, "tpc_nobuilder", "failed")
	if !strings.Contains(prep.Failure, "no host Docker builder is configured") {
		t.Fatalf("failure = %q, want the loud refusal", prep.Failure)
	}
	assertQuiet(t, fake.prepared)
}

// A build that fails fails the preparation in the builder's own words — the
// operator's one debugging surface, unredacted on this path by ruling.
func TestABuildFailureSpeaksInTheBuildersWords(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	images := &recordingImages{
		requests: make(chan projectimage.Request, 1),
		err:      errors.New("the Dockerfile build failed: exit status 1\n#5 [2/2] RUN make\n#5 0.212 make: *** No rule to make target 'all'"),
	}
	useProjectImages(t, n, images)

	acceptSandboxPreparation(t, n, "tpc_badbuild", dockerfileCheckout(t))
	prep := awaitPrep(t, n, "tpc_badbuild", "failed")
	if !strings.Contains(prep.Failure, "No rule to make target 'all'") {
		t.Fatalf("failure = %q, want BuildKit's own words", prep.Failure)
	}
	assertQuiet(t, fake.prepared)
}

// A topic can have resources from two generations on this machine at once: a
// recreate advances the generation, and the hub's cleanup errand for the one it
// replaced may not have landed before this node restarted. The runtime's
// inventory answers one row per generation, and the node keeps one entry per
// topic — the newest of them, whichever order the rows arrive in.
//
// Read through the prepared marks, which is the only thing that tells the two
// apart from outside: only the newer generation is marked finished, so a node
// that took the older row would bring the topic back failed instead of ready.
func TestReconcileTakesATopicsNewestGenerationWhateverTheOrder(t *testing.T) {
	t.Parallel()

	for _, order := range []struct {
		name  string
		found []vm.Reconciled
	}{
		{"oldest first", []vm.Reconciled{
			{Topic: "tpc_two_generations", Generation: 1},
			{Topic: "tpc_two_generations", Generation: 2},
		}},
		{"newest first", []vm.Reconciled{
			{Topic: "tpc_two_generations", Generation: 2},
			{Topic: "tpc_two_generations", Generation: 1},
		}},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()

			fake := newRecordingSandbox()
			fake.reconcileFound = order.found
			fake.markReady("tpc_two_generations", 2)
			restarted := nodeWith(t, node.Config{})
			restarted.UseSandbox(
				fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"),
			)

			store := &sandbox.PreparedStore{Dir: filepath.Join(t.TempDir(), "prepared")}
			restarted.UseSandboxPreparations(store)
			identity := protocol.TopicResourceIdentity("tpc_two_generations", 2)
			if _, err := store.Mark(identity, 0, []string{}, []string{}); err != nil {
				t.Fatalf("marking the newest generation prepared: %v", err)
			}

			if err := restarted.ReconcileSandboxes(t.Context()); err != nil {
				t.Fatalf("ReconcileSandboxes: %v", err)
			}
			preparation, held := restarted.TopicPreparation("tpc_two_generations")
			if !held || preparation.Status != "ready" {
				t.Fatalf("preparation = %+v, %v; want the newest generation, restored ready",
					preparation, held)
			}

			// The older generation is the hub's cleanup errand to remove, not
			// this node's to reap the moment it notices it.
			assertQuiet(t, fake.deletes)
			assertQuiet(t, fake.deleted)
		})
	}
}

// pullFirstConfig is an image-and-build config pointing the image at host —
// the pull-first shape, with an argument and a target the build must carry.
func pullFirstConfig(host string) string {
	return "image: " + host + "/acme/devbox:cfg-abc\n" +
		"build:\n" +
		"  dockerfile: .distributed/Dockerfile\n" +
		"  target: harness\n" +
		"  args:\n" +
		"    BASE_IMAGE: " + host + "/acme/devbox:base\n" +
		"harnesses:\n  - claude-code\n"
}

func pullFirstCheckout(t *testing.T, host string) string {
	t.Helper()
	checkout := sandboxedCheckoutWithConfig(t, pullFirstConfig(host))
	recipe := "ARG BASE_IMAGE\nFROM ${BASE_IMAGE} AS harness\nRUN true\nFROM scratch\n"
	if err := os.WriteFile(filepath.Join(checkout, ".distributed", "Dockerfile"), []byte(recipe), 0o644); err != nil {
		t.Fatalf("write the Dockerfile: %v", err)
	}
	return checkout
}

// manifestRegistry is a real distribution API on loopback answering HEAD
// /v2/…/manifests/… — 200 for the references it holds, 404 otherwise.
func manifestRegistry(t *testing.T, held ...string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, ref := range held {
			if r.URL.Path == ref {
				w.WriteHeader(http.StatusOK)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://")
}

// An image beside a build, already in the runtime's cache: nothing is built
// and no registry is asked — the VM boots the cached image.
func TestPullFirstBootsTheCachedImageWithoutBuilding(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	// A stored credential for every host: the cached path must not let it
	// ride into the create, where it would set always-pull and ask the
	// registry after all.
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_test"))
	images := &recordingImages{requests: make(chan projectimage.Request, 1)}
	useProjectImages(t, n, images)

	// The registry would answer not-found for everything; a cached image must
	// keep the node from asking it at all.
	host := manifestRegistry(t)
	prepareSandboxLifecycle(t, n, "tpc_pullfirst_cached", pullFirstCheckout(t, host))

	_ = awaitCall(t, fake.prepared)
	if got := <-fake.images; got != host+"/acme/devbox:cfg-abc" {
		t.Fatalf("Prepare got image %q, want the cached project image", got)
	}
	if auth := <-fake.auths; auth != nil {
		t.Fatalf("the cached fast path handed the create registry auth %+v, which would ask the registry after all", auth)
	}
	assertQuiet(t, images.requests)
	awaitPrep(t, n, "tpc_pullfirst_cached", "ready")
}

// An uncached image whose registry serves the manifest: pulled, not built.
func TestPullFirstPullsWhenTheRegistryHasTheImage(t *testing.T) {
	t.Parallel()

	host := manifestRegistry(t, "/v2/acme/devbox/manifests/cfg-abc")
	image := host + "/acme/devbox:cfg-abc"

	fake := newRecordingSandbox()
	fake.uncached = map[string]bool{image: true}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor(""))
	images := &recordingImages{requests: make(chan projectimage.Request, 1)}
	useProjectImages(t, n, images)

	prepareSandboxLifecycle(t, n, "tpc_pullfirst_pull", pullFirstCheckout(t, host))

	_ = awaitCall(t, fake.prepared)
	if got := <-fake.images; got != image {
		t.Fatalf("Prepare got image %q, want the registry's", got)
	}
	assertQuiet(t, images.requests)
	awaitPrep(t, n, "tpc_pullfirst_pull", "ready")
}

// An uncached image the registry answers not-found for: the build runs as
// the fallback, carrying the config's argument and target, and the VM boots
// the minted reference — never the image's name.
func TestPullFirstFallsBackToTheBuildOnNotFound(t *testing.T) {
	t.Parallel()

	host := manifestRegistry(t)
	image := host + "/acme/devbox:cfg-abc"

	fake := newRecordingSandbox()
	fake.uncached = map[string]bool{image: true}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor(""))
	images := &recordingImages{requests: make(chan projectimage.Request, 1)}
	useProjectImages(t, n, images)

	prepareSandboxLifecycle(t, n, "tpc_pullfirst_build", pullFirstCheckout(t, host))

	request := awaitCall(t, images.requests)
	if request.Target != "harness" {
		t.Fatalf("the build's target = %q, want the config's", request.Target)
	}
	if got := request.Args["BASE_IMAGE"]; got != host+"/acme/devbox:base" {
		t.Fatalf("the build's BASE_IMAGE = %q, want the config's", got)
	}
	_ = awaitCall(t, fake.prepared)
	if got := <-fake.images; got != vm.BuiltImageRef(recordedDigest) {
		t.Fatalf("Prepare got image %q, want the minted built reference", got)
	}
	awaitPrep(t, n, "tpc_pullfirst_build", "ready")
}

// A registry that cannot be asked fails the preparation: an unreachable host
// or refused credential must never quietly become a build.
func TestPullFirstFailsLoudlyWhenTheRegistryCannotBeAsked(t *testing.T) {
	t.Parallel()

	// A loopback port nothing listens on.
	image := "127.0.0.1:1/acme/devbox:cfg-abc"
	fake := newRecordingSandbox()
	fake.uncached = map[string]bool{image: true}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor(""))
	images := &recordingImages{requests: make(chan projectimage.Request, 1)}
	useProjectImages(t, n, images)

	checkout := sandboxedCheckoutWithConfig(t,
		"image: "+image+"\nbuild:\n  dockerfile: .distributed/Dockerfile\nharnesses:\n  - claude-code\n")
	if err := os.WriteFile(filepath.Join(checkout, ".distributed", "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatalf("write the Dockerfile: %v", err)
	}
	acceptSandboxPreparation(t, n, "tpc_pullfirst_refused", checkout)
	awaitPrep(t, n, "tpc_pullfirst_refused", "failed")
	assertQuiet(t, images.requests)
	assertQuiet(t, fake.prepared)
}

// A computed image expression: $concat and $hashFiles over the checkout's
// tracked files resolve to the reference Prepare receives, byte for byte the
// recipe a CI job computes.
func TestAComputedImageExpressionResolvesAtPreparation(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor(""))

	checkout := sandboxedCheckoutWithConfig(t,
		"image:\n"+
			"  $concat:\n"+
			"    - ghcr.io/acme/devbox:cfg-\n"+
			"    - $hashFiles:\n"+
			"        files: [devbox.lock]\n"+
			"        length: 12\n"+
			"harnesses:\n  - claude-code\n")
	if err := os.WriteFile(filepath.Join(checkout, "devbox.lock"), []byte("lock-contents"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "--quiet"}, {"add", "."}} {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", checkout}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	prepareSandboxLifecycle(t, n, "tpc_computed_image", checkout)

	_ = awaitCall(t, fake.prepared)
	sum := sha256.Sum256([]byte("lock-contents"))
	want := "ghcr.io/acme/devbox:cfg-" + hex.EncodeToString(sum[:])[:12]
	if got := <-fake.images; got != want {
		t.Fatalf("Prepare got image %q, want the computed %q", got, want)
	}
	awaitPrep(t, n, "tpc_computed_image", "ready")
}

// TestTheDefaultImageIsBootedAtTheVersionTheHubPinned: the node composes the
// reference from the repository constant and the version its command carried,
// and nothing about it moves. The guest's own base version comes back on the
// preparation report beside the digest.
func TestTheDefaultImageIsBootedAtTheVersionTheHubPinned(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	fake.baseVersion = "2.0.1"
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_pull"))

	reports := make(chan protocol.LifecycleProgressReport, 16)
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	n.UseLifecycleCustody(store, func(report protocol.LifecycleProgressReport) {
		reports <- report
	})
	checkout := sandboxedCheckout(t)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_pinned", OperationID: "opn_pinned", Kind: protocol.OperationPrepare,
		Generation: 1, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout,
		ProfileHash: "test-profile", ImageTag: "2.0.1",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept the preparation: %v", err)
	}

	_ = awaitCall(t, fake.prepared)
	if got := <-fake.images; got != "ghcr.io/svenandbits/distributed-sandbox:2.0.1" {
		t.Fatalf("prepared image %q, want the repository at the pinned version", got)
	}
	awaitPrep(t, n, "tpc_pinned", "ready")

	deadline := time.After(callBudget)
	for {
		select {
		case report := <-reports:
			if report.Status != protocol.OperationSucceeded {
				continue
			}
			if report.BaseVersion != "2.0.1" {
				t.Fatalf("report base version = %q, want the guest's own answer", report.BaseVersion)
			}

			return
		case <-deadline:
			t.Fatal("no success report carried the guest's base version")
		}
	}
}

// TestADefaultImageTopicWithNoVersionIsRefused: the hub pins every topic that
// boots the default image, so a command without a version is a bug on the
// hub's side. The node refuses it by name rather than composing a moving
// reference of its own.
func TestADefaultImageTopicWithNoVersionIsRefused(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_pull"))
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)

	checkout := sandboxedCheckout(t)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_unpinned", OperationID: "opn_unpinned", Kind: protocol.OperationPrepare,
		Generation: 1, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout,
		ProfileHash:            "test-profile",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept the preparation: %v", err)
	}

	prep := awaitPrep(t, n, "tpc_unpinned", "failed")
	if !strings.Contains(prep.Failure, "no sandbox image version") {
		t.Fatalf("failure = %q, want the missing version named", prep.Failure)
	}
	// And nothing was booted: a refusal here is before the VM.
	select {
	case image := <-fake.images:
		t.Fatalf("a topic with no version booted %q", image)
	default:
	}
}

// A project that declares its own image needs no version, and a command that
// carries none still prepares it.
func TestAProjectImageTopicNeedsNoVersion(t *testing.T) {
	t.Parallel()

	fake := newRecordingSandbox()
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("ghp_clone_token"), registryFor("dckr_pat_pull"))
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)

	checkout := sandboxedCheckoutWithConfig(t,
		"image: ghcr.io/acme/widgets:7\nharnesses: [claude-code]\n")
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: "tpc_own_image", OperationID: "opn_own_image", Kind: protocol.OperationPrepare,
		Generation: 1, Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout,
		ProfileHash:            "test-profile",
		EffectiveSandboxConfig: testSandboxStamp(t, checkout),
	}); err != nil {
		t.Fatalf("accept the preparation: %v", err)
	}

	_ = awaitCall(t, fake.prepared)
	if got := <-fake.images; got != "ghcr.io/acme/widgets:7" {
		t.Fatalf("prepared image %q, want the project's own", got)
	}
	awaitPrep(t, n, "tpc_own_image", "ready")
}
