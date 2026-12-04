package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// GoldenBuildRequest contains resolved inputs and durable VM ownership. Drivers
// must create only Build.VMName and keep all candidate disks in Build.Directory.
type GoldenBuildRequest struct {
	Command protocol.GoldenCheck
	Config  *sandbox.Config
	Refs    []string
	Build   golden.Build
	// VaultBearer is registry-only and valid until runtime cleanup completes.
	VaultBearer  string
	Endpoint     string
	DefaultImage string
}

type GoldenBuildResult struct {
	DiskPath string
	Skipped  []string
	// Tools is the same host e2fsprogs installation used to create the disk.
	// In particular Homebrew's keg-only tools need their explicit directory.
	Tools storage.E2FS
	// Deferred names a temporary refusal (image unavailable or disk admission).
	// It must not suppress another check of the same reference set.
	Deferred string
}

// GoldenBuildDriver is the VM boundary. Cleanup must stop/delete the VM and
// release the image holder even after cancellation or a daemon crash. A cleanup
// failure retains build ownership and disks; the worker never installs them.
// Cleanup leaves Build.Directory intact for the worker's shrink/install/finish.
type GoldenBuildDriver interface {
	BuildGolden(context.Context, GoldenBuildRequest) (GoldenBuildResult, error)
	CleanupGolden(context.Context, golden.Build) error
}

type cacheDesired struct {
	key     string
	command protocol.GoldenCheck
	config  *sandbox.Config
	refs    []string
	version uint64
}

type dockerCacheWorker struct {
	n           *Node
	store       *golden.Store
	driver      GoldenBuildDriver
	announce    func(protocol.DockerCacheReport)
	mu          sync.Mutex
	publication sync.Mutex
	blocked     error
	versions    map[int64]uint64
	desired     map[int64]*cacheDesired
	reports     map[int64]protocol.DockerCacheReport
	active      int64
	cancel      context.CancelFunc
	wake        chan struct{}
	done        chan struct{}
}

// UseDockerCache binds the same store used for working-disk seeds. A nil driver
// reports deferred, never successful builds. Called once before serving starts.
func (n *Node) UseDockerCache(store *golden.Store, driver GoldenBuildDriver, announce func(protocol.DockerCacheReport)) {
	w := &dockerCacheWorker{
		n: n, store: store, driver: driver, announce: announce,
		versions: map[int64]uint64{}, desired: map[int64]*cacheDesired{}, reports: map[int64]protocol.DockerCacheReport{}, wake: make(chan struct{}, 1), done: make(chan struct{}),
	}
	n.dockerCache = w
	n.preps.Add(1)
	go func() { defer n.preps.Done(); defer close(w.done); w.run() }()
}

// CheckDockerCache accepts updates independently of the serialized builder.
// In particular remove cancels immediately while a driver is still running.
func (n *Node) CheckDockerCache(command protocol.GoldenCheck) error {
	w := n.dockerCache
	if w == nil { // Caller validation: this node cannot own a sandbox cache.
		return errors.New("docker cache is unavailable on this node")
	}
	if command.ProjectID <= 0 { // Caller validation: deletion must never select unbound cache entries.
		return errors.New("docker cache requires a positive project ID")
	}
	if command.Action != "check" && command.Action != "force" && command.Action != "remove" {
		return errors.New("docker cache action must be check, force or remove")
	}
	key := ""
	if command.Action != "remove" { // Removal uses durable ownership, not a potentially unavailable repository identity.
		if command.Dir == "" {
			return errors.New("docker cache requires a checkout directory")
		}
		if err := command.Project.Validate(); err != nil {
			return fmt.Errorf("validate cache project: %w", err)
		}
		if command.RepositorySource != nil {
			if err := command.RepositorySource.ValidateProject(command.Project); err != nil {
				return fmt.Errorf("validate cache repository source: %w", err)
			}
		}
		var err error
		key, err = command.Project.BuilderKey()
		if err != nil {
			return fmt.Errorf("resolve cache builder key: %w", err)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if n.lifecycleCtx.Err() != nil {
		return fmt.Errorf("check docker cache: %w", n.lifecycleCtx.Err())
	}
	if command.Action != "remove" {
		if err := w.store.BindProject(key, command.ProjectID); err != nil {
			return fmt.Errorf("bind cache project ownership: %w", err)
		}
	}
	w.versions[command.ProjectID]++
	version := w.versions[command.ProjectID]
	if command.Action == "remove" {
		w.removeLocked(command.ProjectID, key, version)
		return nil
	}
	n.preps.Add(1)
	go func() {
		defer n.preps.Done()
		cfg, refs, err := w.resolve(command)
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.versions[command.ProjectID] != version {
			return
		} // A newer command owns the desired list.
		if err != nil {
			w.reportLocked(command.ProjectID, key, "failed", err)
			return
		}
		if len(refs) == 0 {
			w.removeLocked(command.ProjectID, key, version)
			return
		}
		w.desired[command.ProjectID] = &cacheDesired{key: key, command: command, config: cfg, refs: refs, version: version}
		if w.active == command.ProjectID {
			w.reportLocked(command.ProjectID, key, "stale", nil)
		}
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}()
	return nil
}

// Removal accepts and cancels before waiting for host post-processing. Publication
// is serialized so cancellation cannot race the final rename and resurrect a disk.
func (w *dockerCacheWorker) removeLocked(project int64, key string, version uint64) {
	delete(w.desired, project)
	if w.active == project && w.cancel != nil {
		w.cancel()
	}
	w.n.preps.Add(1)
	go func() {
		defer w.n.preps.Done()
		w.publication.Lock()
		defer w.publication.Unlock()
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.versions[project] != version {
			return
		} // A newer check owns the published state.
		err := w.store.RemoveProject(project)
		w.reportLocked(project, key, "current", err)
	}()
}

func (w *dockerCacheWorker) resolve(command protocol.GoldenCheck) (*sandbox.Config, []string, error) {
	lock := w.n.checkoutLock(command.Dir)
	lock.Lock()
	defer lock.Unlock()
	ctx := w.n.lifecycleCtx
	if w.n.projects == nil {
		return nil, nil, errors.New("docker cache has no project checkout manager")
	}
	if _, _, err := w.n.projects.EnsureAt(ctx, command.Project, command.RepositorySource, command.Dir); err != nil {
		return nil, nil, fmt.Errorf("ensure cache checkout: %w", err)
	}
	if command.RepositorySource != nil { // Caller validation: edited origins cannot redirect a cache hook's fetch.
		evidence, failure, err := hostEvidence(ctx, protocol.LifecycleTopicQuery{Project: command.Project, Repo: command.Project.Namespace, Dir: command.Dir, Source: command.RepositorySource})
		if err != nil {
			return nil, nil, fmt.Errorf("inspect cache checkout: %w", err)
		}
		if evidence != protocol.LifecycleEvidenceReady {
			message := "cache project checkout is missing"
			if failure != nil {
				message = failure.Message
			}
			return nil, nil, errors.New(message)
		}
	}
	cfg, err := cacheSandboxConfig(command)
	// Cache checks must not advance unrelated projects' checkouts. A forced
	// rebuild is an explicit request to refresh even a newly declared cache.
	// Malformed local configuration does not prove cache absence: fetch an
	// upstream correction before decoding and reporting the final configuration.
	if err == nil && command.Action == "check" && len(cfg.Docker.Cache.Images) == 0 && len(cfg.Docker.Cache.Compose) == 0 {
		return cfg, nil, nil
	}
	noFF, err := fetchHostClone(ctx, command.Dir, command.Project)
	if err != nil || noFF != nil { // Cache refresh is optional: use the validated checkout as it stands.
		w.n.log().Warn("could not advance Docker cache checkout", "dir", command.Dir, "error", errors.Join(err, noFF))
	}
	cfg, err = cacheSandboxConfig(command)
	if err != nil {
		return nil, nil, err
	}
	refs, err := sandbox.ResolveCacheRefs(ctx, command.Dir, cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve cache image refs: %w", err)
	}
	return cfg, refs, nil
}

func cacheSandboxConfig(command protocol.GoldenCheck) (*sandbox.Config, error) {
	file, err := os.ReadFile(filepath.Join(command.Dir, ".distributed", "sandbox.yaml"))
	if errors.Is(err, os.ErrNotExist) {
		file = nil
	} else if err != nil {
		return nil, fmt.Errorf("read cache sandbox config: %w", err)
	}
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		return nil, fmt.Errorf("read cache service catalog: %w", err)
	}
	catalog, err = catalog.ForProject(command.Project)
	if err != nil {
		return nil, fmt.Errorf("select cache project services: %w", err)
	}
	cfg, err := sandbox.Compose(file, command.HubLayerYAML, catalog)
	if err != nil {
		return nil, fmt.Errorf("compose cache sandbox config: %w", err)
	}
	return cfg, nil
}

func (w *dockerCacheWorker) reportLocked(project int64, key, state string, failure error) {
	r := protocol.DockerCacheReport{Project: project, Node: w.n.ID(), State: state, Refs: []string{}, Skipped: []string{}}
	g, src, err := w.store.Current(key)
	if src != nil {
		err = errors.Join(err, src.Close())
	}
	if g != nil {
		r.GoldenID = g.ID
		r.Refs = g.Refs
		r.SizeBytes = g.SizeBytes
		r.AllocatedBytes = g.AllocatedBytes
		r.Skipped = g.Skipped
		if !g.BuiltAt.IsZero() {
			r.BuiltAt = &g.BuiltAt
		}
	}
	if err != nil {
		state = "failed"
	}
	if failure = errors.Join(failure, err); failure != nil {
		// Deferral explains an unavailable image or admission, not a failed set.
		if state != "deferred" {
			r.State = "failed"
		}
		r.Failure = failure.Error()
	}
	w.reports[project] = r
	if w.announce != nil {
		w.announce(r)
	}
}

// ReplayDockerCacheReports resends whole snapshots after a tunnel reconnect.
func (n *Node) ReplayDockerCacheReports() {
	if w := n.dockerCache; w != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, r := range w.reports {
			if w.announce != nil {
				w.announce(r)
			}
		}
	}
}

func (w *dockerCacheWorker) run() {
	if w.driver != nil {
		builds, err := w.store.Recover()
		if err == nil {
			for _, build := range builds {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(w.n.lifecycleCtx), time.Minute)
				cleanupErr := w.driver.CleanupGolden(ctx, build)
				cancel()
				if cleanupErr != nil {
					err = cleanupErr
					break
				}
				if err = w.store.FinishBuild(build); err != nil {
					break
				}
			}
		}
		if err == nil {
			err = w.store.Sweep()
		}
		if err != nil {
			w.n.log().Error("could not recover Docker cache builders", "error", err)
			w.mu.Lock()
			w.blocked = err
			w.mu.Unlock()
		}
	}
	for {
		select {
		case <-w.n.lifecycleCtx.Done():
			return
		case <-w.wake:
		}
		for w.buildNext() {
		}
	}
}

func (w *dockerCacheWorker) buildNext() bool {
	w.mu.Lock()
	if w.n.lifecycleCtx.Err() != nil { // Shutdown cannot admit another builder from the pending queue.
		w.mu.Unlock()
		return false
	}
	var desired *cacheDesired
	for project, d := range w.desired {
		desired = d
		delete(w.desired, project)
		break
	}
	if desired == nil {
		w.mu.Unlock()
		return false
	}
	d := *desired
	project := d.command.ProjectID
	if w.versions[project] != d.version {
		w.mu.Unlock()
		return true
	} // Only the latest resolved command may start work.
	key := d.key
	if w.blocked != nil {
		w.reportLocked(project, key, "failed", w.blocked)
		w.mu.Unlock()
		return true
	}
	g, src, err := w.store.Current(key)
	if src != nil {
		err = errors.Join(err, src.Close())
	}
	if err != nil {
		w.reportLocked(project, key, "failed", err)
		w.mu.Unlock()
		return true
	}
	if d.command.Action != "force" && g != nil {
		if g.ID != "" && slices.Equal(g.Refs, d.refs) {
			w.reportLocked(project, key, "current", nil)
			w.mu.Unlock()
			return true
		}
		if slices.Equal(g.FailedRefs, d.refs) {
			w.reportLocked(project, key, "failed", errors.New("docker cache build previously failed for this image list"))
			w.mu.Unlock()
			return true
		}
	}
	w.reportLocked(project, key, "stale", nil)
	if w.driver == nil || d.command.Image.Digest == "" {
		reason := "Docker cache builder is unavailable"
		if d.command.Image.Digest == "" {
			reason = "Docker cache VM image has no cached digest"
		}
		w.reportLocked(project, key, "deferred", errors.New(reason))
		w.mu.Unlock()
		return true
	}
	b, err := w.store.BeginBuild(key)
	if err != nil {
		w.reportLocked(project, key, "failed", err)
		w.mu.Unlock()
		return true
	}
	ctx, cancel := context.WithCancel(w.n.lifecycleCtx)
	bearer, revoke, mintErr := w.n.MintGoldenVaultBearer(project)
	if mintErr != nil {
		cancel()
		finishErr := w.store.FinishBuild(*b) // No driver ran, so no VM can own the candidate directory.
		w.reportLocked(project, key, "failed", errors.Join(mintErr, finishErr))
		w.mu.Unlock()
		return true
	}
	w.active = project
	w.cancel = cancel
	w.reportLocked(project, key, "building", nil)
	w.mu.Unlock()
	result, buildErr := w.driver.BuildGolden(ctx, GoldenBuildRequest{Command: d.command, Config: d.config, Refs: slices.Clone(d.refs), Build: *b, VaultBearer: bearer, Endpoint: w.n.guestEndpointURL(), DefaultImage: defaultImageRef(d.command.Image.ImageTag)})
	cleanupCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	cleanupErr := w.driver.CleanupGolden(cleanupCtx, *b)
	stop()
	revoke()
	w.publication.Lock()
	defer w.publication.Unlock()
	if cleanupErr == nil && ctx.Err() == nil && buildErr == nil && result.Deferred == "" {
		buildErr = w.store.ShrinkAndInstall(ctx, *b, result.DiskPath, result.Tools, d.refs, result.Skipped)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.active = 0
	w.cancel = nil
	canceled := ctx.Err() != nil
	cancel()
	if cleanupErr != nil {
		w.blocked = cleanupErr
		w.reportLocked(project, key, "failed", cleanupErr)
		return true
	}
	finishErr := w.store.FinishBuild(*b)
	if canceled { // Remove/shutdown owns the outcome; never resurrect its disk or report.
		if finishErr != nil {
			w.n.log().Error("could not finish canceled Docker cache build", "error", finishErr)
		}
		return true
	}
	if buildErr != nil {
		buildErr = errors.Join(buildErr, w.store.RecordFailure(key, d.refs))
	}
	if err := errors.Join(buildErr, finishErr); err != nil {
		w.reportLocked(project, key, "failed", fmt.Errorf("build Docker cache: %w", err))
		return true
	}
	if result.Deferred != "" {
		w.reportLocked(project, key, "deferred", errors.New(result.Deferred))
		return true
	}
	state := "current"
	if w.versions[project] != d.version {
		state = "stale"
	}
	w.reportLocked(project, key, state, nil)
	return true
}
