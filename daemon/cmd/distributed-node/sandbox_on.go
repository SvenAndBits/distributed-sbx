//go:build sandboxvm

package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/cgroup"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/fleetagent"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/guestshell"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

// sandboxCompiled feeds the capability report: this build carries the SDK, so
// health is decided by the machine — virtualization and the provisioned
// runtime — rather than by the build.
const sandboxCompiled = true

// sandboxCommands are the verbs that only exist in a sandbox-enabled build. The
// wrapper verb is one: it is the program a sandboxed terminal's PTY runs, and it
// needs the SDK, so it lives behind the same tag as the manager.
func sandboxCommands() []*cobra.Command {
	return []*cobra.Command{newRunInSandboxCommand()}
}

// useRuntime revalidates the executor-selected tree before the wrapper reaches
// the SDK. The tree can have been replaced since the node started; a different
// commit must fail rather than loading an ABI that did not create the VM.
func useRuntime() error {
	rt, trouble := sandboxRuntime()
	if trouble != "" {
		return fmt.Errorf("no sandbox runtime to run a guest terminal through: %s", trouble)
	}
	if rt.Commit != setup.MicrosandboxForkRef {
		return fmt.Errorf(
			"the sandbox runtime at %s is %s, not the pinned fork commit %s: "+
				"a terminal cannot be run through it — the FFI this node would load and the VM "+
				"it would attach to come from different builds",
			rt.Dir, rt.Commit, setup.MicrosandboxForkRef,
		)
	}

	return rt.Use()
}

// newRunInSandboxCommand is the guest PTY wrapper, re-invoked by the node as a
// sandboxed terminal's argv. It runs the shell inside the topic's VM on a guest
// TTY and wires this process's terminal to it. Hidden and grouped with the
// operator's verbs because it is neither: nobody types it, the node does. It
// exits with the guest's exit code, which is what the node's exited-terminal logic
// reads.
func newRunInSandboxCommand() *cobra.Command {
	var sandboxName, cwd, endpoint string
	var runtime vm.WrapperRuntime
	var declared []string

	cmd := &cobra.Command{
		Use:    vm.WrapperVerb + " --sandbox <name> --cwd <dir> --endpoint <url> [--env NAME=value]... -- <argv...>",
		Hidden: true,
		Short:  "Run a harness inside a topic's VM on a guest TTY (internal)",
		Args:   cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := applyWrapperRuntime(runtime); err != nil {
				return err
			}
			if err := useRuntime(); err != nil {
				return err
			}
			code, err := vm.RunGuestSession(cmd.Context(), sandboxName, cwd, args, guestEnv(endpoint, declared))
			if err != nil {
				return err
			}
			os.Exit(code)
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVar(&runtime.Dir, "runtime-dir", "", "executor-selected host runtime directory")
	f.StringVar(&runtime.Home, "runtime-home", "", "executor-selected host runtime state directory")
	f.StringVar(&runtime.FFI, "runtime-ffi", "", "executor-selected host FFI library")
	f.StringVar(&runtime.MSB, "runtime-msb", "", "executor-selected host runtime executable")
	f.StringVar(&runtime.Libkrunfw, "runtime-libkrunfw", "", "executor-selected host kernel bundle")
	f.StringVar(&sandboxName, "sandbox", "", "the sandbox to run the harness inside")
	f.StringVar(&cwd, "cwd", "", "working directory inside the guest")
	f.StringVar(&endpoint, "endpoint", "", "the guest-reachable node address the harness reports to")
	f.StringArrayVar(&declared, "env", nil, "a declared topic environment entry, NAME=value, repeated")

	return noJSONCommand(cmd)
}

// captureWrapperRuntime runs after rt.Use and root.Use, before the manager
// boots anything. The runtime home is the node's own choice, root.Runtime, and
// the wrapper is handed it rather than resolving one of its own.
func captureWrapperRuntime(rt setup.Located, root setup.DataRoot) (vm.WrapperRuntime, error) {
	selected := vm.WrapperRuntime{
		Dir: rt.Dir, Home: root.Runtime(),
		FFI: os.Getenv(setup.FFIPathEnv), MSB: os.Getenv(setup.MSBPathEnv),
		Libkrunfw: os.Getenv(setup.LibkrunfwPathEnv),
	}
	for _, value := range []*string{&selected.Dir, &selected.Home, &selected.FFI, &selected.MSB, &selected.Libkrunfw} {
		// Defend the executor contract: rt.Use must have resolved every artifact.
		if *value == "" {
			return vm.WrapperRuntime{}, fmt.Errorf("executor has an unresolved wrapper runtime path")
		}
		absolute, err := filepath.Abs(*value)
		if err != nil {
			return vm.WrapperRuntime{}, fmt.Errorf("resolve wrapper runtime path: %w", err)
		}
		*value = absolute
	}
	return selected, nil
}

// applyWrapperRuntime overrides the filtered/terminal-supplied host environment
// with the executor's own selection. These options never join the guest --env
// declarations: only this host process loads the FFI and opens the runtime DB.
func applyWrapperRuntime(selected vm.WrapperRuntime) error {
	values := map[string]string{
		setup.RuntimeDirEnv: selected.Dir, setup.RuntimeHomeEnv: selected.Home,
		setup.FFIPathEnv: selected.FFI, setup.MSBPathEnv: selected.MSB,
		setup.LibkrunfwPathEnv: selected.Libkrunfw,
	}
	for name, value := range values {
		// Defend the internal caller: never rediscover paths relative to a terminal.
		if !filepath.IsAbs(value) {
			return fmt.Errorf("wrapper requires an absolute executor-selected %s", name)
		}
	}
	for name, value := range values {
		if err := os.Setenv(name, value); err != nil {
			return fmt.Errorf("configure wrapper %s: %w", name, err)
		}
	}
	return nil
}

// guestEnv is the environment the wrapper hands the guest process. It composes
// a deliberate, minimal set rather than forwarding the host environment: the
// guest gets the guest-reachable endpoint (from the node, on the wrapper's
// command line), the topic's Vault and MCP bearers and its terminal (carried in
// the wrapper's own environment, where the node set them), a GitHub token
// placeholder and the public process-attribution marker. Nothing else of the
// host node's environment — its loopback endpoint, its node id — leaks into the
// VM.
//
// The topic's declared environment arrives the other way, on the wrapper's own
// command line: it belongs to the topic rather than to this process, and the
// node composed it from the project's config and the host checkout. `--env`
// entries without an `=` are dropped rather than guessed at — the node writes
// them and nobody types this verb.
func guestEnv(endpoint string, declared []string) map[string]string {
	vars := make(map[string]string, len(declared))
	for _, entry := range declared {
		if name, value, ok := strings.Cut(entry, "="); ok {
			vars[name] = value
		}
	}
	return vm.GuestEnv(endpoint, os.Getenv(node.VaultTokenEnv), os.Getenv(node.MCPTokenEnv), os.Getenv("TERM"), os.Getenv("COLORTERM"), vars)
}

// newSandboxReaper is the manager `distributed-node reset` sweeps this machine
// with. It needs the runtime for the same reason the daemon does, and nothing
// else the daemon wires: no denial handler, no guest layer, no cap — it lists
// and deletes.
//
// Both ways of not having a usable runtime are refusals, and neither is an
// empty machine. This build carries the SDK, so a sandbox may well be sitting
// on this disk right now; a runtime the resolver cannot find is a node that
// cannot look, and a runtime at the wrong commit is a node whose FFI did not
// make what is here. "Nothing to reap" is a claim about the machine, and a
// node that cannot list it is not entitled to make one — it used to, and an
// operator who deleted their runtime before resetting was told their machine
// was clean while every VM stayed on it.
//
// The guard defends the operator's disk, and the sentence is the whole point of
// it: it names the runtime that could not be reached, so the fix is the
// operator's next command rather than their next guess.
func newSandboxReaper(_ context.Context, root setup.DataRoot) (sandboxReaper, error) {
	rt, trouble := sandboxRuntime()
	if trouble != "" {
		return nil, fmt.Errorf(
			"this node cannot tell what sandboxes are on this machine, so it reaped none: %s."+
				" A machine that cannot be listed is not an empty one — this build can create"+
				" sandboxes, and any it created are still here. Restore the runtime and run"+
				" `distributed-node reset` again",
			trouble,
		)
	}
	if rt.Commit != setup.MicrosandboxForkRef {
		return nil, fmt.Errorf(
			"the sandbox runtime at %s is %s, not the pinned fork commit %s: "+
				"this node's sandboxes cannot be reaped through it — "+
				"reinstall the node's package, or point %s at a tree from `make runtime`, then reset again",
			rt.Dir, rt.Commit, setup.MicrosandboxForkRef, setup.RuntimeDirEnv,
		)
	}
	if err := rt.Use(); err != nil {
		return nil, err
	}
	// Reset creates nothing — under sudo it would leave root-owned directories
	// in the daemon's root. A runtime home that is not there holds nothing.
	switch _, err := os.Stat(root.Runtime()); {
	case errors.Is(err, fs.ErrNotExist):
		return absentRuntimeHome{home: root.Runtime()}, nil
	case err != nil:
		return nil, fmt.Errorf("look at the sandbox runtime home %s: %w", root.Runtime(), err)
	}
	if err := root.Export(); err != nil {
		return nil, err
	}

	return vm.NewManager(), nil
}

// newSandboxManager turns sandbox support on when this node has the forked
// runtime, and leaves it off otherwise.
//
// Two switches gate a sandbox: this build carries the SDK (the tag above), and
// this machine has the fork runtime — a complete tree at the pinned commit,
// which a packaged node carries in its own package and a development machine
// names in DISTRIBUTED_SANDBOX_RUNTIME. Both are required. A build with the tag
// on a machine with no runtime can run no topic, exactly as an untagged build.
//
// The runtime is also where this process's environment is pointed, before any
// VM exists: the SDK dlopens the FFI named by MICROSANDBOX_FFI_PATH, and the
// runtime resolves msb and libkrunfw through MSB_PATH and MSB_LIBKRUNFW_PATH.
// A unit or a node.env that names them wins; this fills in what nobody said,
// which is what makes a packaged install work with no operator action.
func newSandboxManager(
	onDenials func(string, []protocol.DeniedHost, *protocol.DenialSaturation),
	logger *slog.Logger,
	maxVMs int,
	root setup.DataRoot,
	tree *cgroup.Tree,
) (node.SandboxManager, *sandbox.Catalog, error) {
	rt, trouble := sandboxRuntime()
	if trouble != "" {
		// No runtime on this machine: sandbox support is off, and this node
		// refuses every topic. Not a startup error — the node still enrolls and
		// reports its capability — and `distributed-node sandbox-capability`
		// prints this sentence rather than leaving the operator to guess at it.
		logger.Info("sandbox support is off", "reason", trouble)
		return nil, nil, nil
	}
	if rt.Commit != setup.MicrosandboxForkRef {
		// A runtime this node's build does not agree with: the FFI it would
		// dlopen and the msb it would spawn come from one commit and this
		// binary from another, which is the ABI mismatch that boots a VM
		// against the wrong launch schema. Off, and said out loud.
		logger.Info("sandbox support is off",
			"reason", "the runtime at "+rt.Dir+" is not the pinned fork commit",
			"found", rt.Commit, "pinned", setup.MicrosandboxForkRef)
		return nil, nil, nil
	}
	if err := rt.Use(); err != nil {
		return nil, nil, err
	}
	// The node's runtime home, never an inherited MSB_HOME: set before the SDK
	// loads, and inherited by msb and every other child from here on.
	if err := root.Use(); err != nil {
		return nil, nil, err
	}
	selected, err := captureWrapperRuntime(rt, root)
	if err != nil {
		return nil, nil, err
	}

	manager := vm.NewManager()
	manager.UseCgroup(tree)
	if err := manager.OpenManagedStorage(context.Background(), filepath.Join(selected.Home, "distributed-storage")); err != nil {
		return nil, nil, fmt.Errorf("open managed sandbox storage: %w", err)
	}

	// The /opt/distributed layer is found once, here, before any VM is created:
	// a raw read-only filesystem image holding the guest Linux build of
	// distributed-node and the SSH helper, mounted into every sandboxed topic
	// so the agent cannot replace the binary its own attention reports run
	// through.
	//
	// This used to stage the layer into ~/.distributed/guest-layer out of an
	// embed, rewriting it on every start so that a stale guest build could not
	// outlive the release that fixed it. That property is now the package's:
	// the image is a file the .deb owns, so an upgrade replaces it the way it
	// replaces the binary, and there is no host-side copy left over to go
	// stale. Nothing is written here at all — the node only locates it, and
	// says loudly where it looked when there is none.
	image, err := vm.LocateGuestImage()
	if err != nil {
		return nil, nil, err
	}
	manager.UseGuestImage(image)
	// Every VM's runtime logs, outside the runtime home so that they outlive
	// the sandbox; the node's log sweeper deletes them by age.
	manager.UseLogRoot(root.Logs())
	// The SBX-17 running-VM cap, before any VM is created. Zero is unlimited.
	manager.SetRunningCap(maxVMs)
	// Attached before any VM is created, so a denial can never precede its
	// handler. This is the production wiring the deny-loop end-to-end test
	// exercises against the real runtime.
	manager.SetDenyHandler(onDenials, logger)

	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		return nil, nil, fmt.Errorf("service catalog: %w", err)
	}

	return realManager{manager: manager, runtime: selected}, catalog, nil
}

// realManager adapts *vm.Manager to node.SandboxManager. The node speaks in
// topics, configs and checkouts; the VM package speaks in sandboxes and a
// clone source — this is where the two meet.
type realManager struct {
	manager *vm.Manager
	runtime vm.WrapperRuntime
}

func (r realManager) UseGoldenStorage(store *golden.Store) { r.manager.UseGoldenStorage(store) }

func (r realManager) UseGoldenImages(index *builtimage.Index) { r.manager.UseGoldenImages(index) }

func (r realManager) BuildGolden(ctx context.Context, req node.GoldenBuildRequest) (node.GoldenBuildResult, error) {
	result, err := r.manager.BuildGolden(ctx, vm.GoldenRequest{Command: req.Command, Config: req.Config, Refs: req.Refs, Build: req.Build, Bearer: req.VaultBearer, Endpoint: req.Endpoint, DefaultImage: req.DefaultImage})
	if err != nil {
		return node.GoldenBuildResult{}, fmt.Errorf("build golden Docker disk: %w", err)
	}
	return node.GoldenBuildResult{DiskPath: result.DiskPath, Skipped: result.Skipped, Tools: result.Tools, Deferred: result.Deferred}, nil
}

func (r realManager) CleanupGolden(ctx context.Context, build golden.Build) error {
	if err := r.manager.CleanupGolden(ctx, build); err != nil {
		return fmt.Errorf("clean up golden Docker builder: %w", err)
	}
	return nil
}

var _ node.GoldenBuildDriver = realManager{}

func (r realManager) SetNoticeHandler(notify func(protocol.Notice)) {
	r.manager.SetNoticeHandler(notify)
}

func (r realManager) GuestRelay(topic string, generation uint64) (vm.RelayTarget, bool) {
	return r.manager.GuestRelay(topic, generation)
}

func (r realManager) EnsureGuestSSHD(ctx context.Context, topic string, generation uint64, authorizedKey string, env map[string]string, startDir string) (vm.GuestSSHD, error) {
	return r.manager.EnsureGuestSSHD(ctx, topic, generation, authorizedKey, env, startDir)
}

var _ node.GuestSSHDManager = realManager{}

func (r realManager) Reconcile(ctx context.Context) ([]vm.Reconciled, error) {
	return r.manager.Reconcile(ctx)
}

func (r realManager) ImageDigest(ctx context.Context, ref string) (string, error) {
	return r.manager.ImageDigest(ctx, ref)
}

func (r realManager) GuestBaseVersion(topic string, generation uint64) string {
	return r.manager.GuestBaseVersion(topic, generation)
}

func (r realManager) RemoveImage(ctx context.Context, ref string, force bool) error {
	return r.manager.RemoveImage(ctx, ref, force)
}

func (r realManager) Inventory(ctx context.Context) ([]vm.TopicResources, error) {
	return r.manager.Inventory(ctx)
}

func (r realManager) Archive(ctx context.Context, topic string, generation uint64) error {
	return r.manager.Archive(ctx, topic, generation)
}

func (r realManager) ConfigureStorage(ctx context.Context, topic string, generation, revision uint64, command protocol.SandboxStorageCommand) error {
	return r.manager.ConfigureStorage(ctx, topic, generation, revision, command)
}

func (r realManager) SetStoragePreparedHandler(handler func(context.Context, string, uint64, protocol.SandboxStorageObservation) error) {
	r.manager.SetStoragePreparedHandler(handler)
}

func (r realManager) ObserveStorage(ctx context.Context, topic string, generation uint64) (protocol.SandboxStorageObservation, error) {
	return r.manager.ObserveStorage(ctx, topic, generation)
}

func (r realManager) ReclaimDockerWorking(ctx context.Context, topic string, generation uint64) error {
	return r.manager.ReclaimDockerWorking(ctx, topic, generation)
}

func (r realManager) PurgeDockerData(ctx context.Context, topic string, generation uint64) error {
	return r.manager.PurgeDockerData(ctx, topic, generation)
}

func (r realManager) ForceStop(ctx context.Context, topic string, generation uint64) error {
	return r.manager.ForceStop(ctx, topic, generation)
}

func (r realManager) CleanupDockerStorage(ctx context.Context, topic string, generation uint64, working, volumes []string) (protocol.CleanupResult, protocol.CleanupResult) {
	return r.manager.CleanupDockerStorage(ctx, topic, generation, working, volumes)
}

var _ node.ManagedSandboxStorage = realManager{}

func (r realManager) ReplaceSecretValues(ctx context.Context, topic string, generation uint64, values map[string]string) error {
	return r.manager.ReplaceSecretValues(ctx, topic, generation, values)
}

func (r realManager) RemoveSecrets(ctx context.Context, topic string, generation uint64, names []string) error {
	return r.manager.RemoveSecrets(ctx, topic, generation, names)
}

func (r realManager) RegisteredMintedSecrets(ctx context.Context, topic string, generation uint64) ([]string, bool, error) {
	return r.manager.RegisteredMintedSecrets(ctx, topic, generation)
}

var _ node.MintedSecretWriter = realManager{}

func (r realManager) Delete(ctx context.Context, topic string, generation uint64) error {
	return r.manager.Delete(ctx, topic, generation)
}

func (r realManager) Detach(ctx context.Context) error {
	return r.manager.Detach(ctx)
}

// GuestArgv wraps a shell argv so it runs inside the topic's VM on a guest TTY.
// It reports ok=false when the manager holds no running VM for the topic; the
// node refuses a sandboxed topic until its VM is ready. The wrapper is the
// node's own binary re-invoked, so a sandboxed terminal needs nothing the node
// did not already ship.
func (r realManager) GuestArgv(topic string, generation uint64, adapterArgv []string, guestCwd, endpoint string, declared map[string]string) ([]string, bool) {
	if !r.Sandboxed(topic, generation) {
		return nil, false
	}
	name, err := vm.SandboxName(topic, generation)
	if err != nil {
		return nil, false
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, false
	}
	return vm.WrapperArgv(exe, name, guestCwd, endpoint, r.runtime, declared, adapterArgv), true
}

// GuestFiles is the hub file browser over the topic's running VM, or ok=false
// when the manager holds none — the node then refuses the request.
func (r realManager) GuestFiles(topic string, generation uint64) (node.GuestFiles, bool) {
	sb, err := r.manager.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}

	return vm.NewFiles(sb), true
}

// GuestShell runs one shell script inside the topic's running VM, or ok=false
// when the manager holds none. A topic whose VM is down is not booted for it.
func (r realManager) GuestShell(topic string, generation uint64) (guestshell.Shell, bool) {
	sb, err := r.manager.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}

	return vm.NewShell(sb), true
}

// GuestRootShell is GuestShell as the guest's root, for the stats reading.
func (r realManager) GuestRootShell(topic string, generation uint64) (node.RootShell, bool) {
	sb, err := r.manager.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}

	return vm.NewShell(sb), true
}

// Sandboxed reports whether this topic has a running VM. It is the check
// GuestArgv makes.
func (r realManager) Sandboxed(topic string, generation uint64) bool {
	_, err := r.manager.Sandbox(topic, generation)
	return err == nil
}

// Prepare creates the topic's VM and then fills it. Create resolves the
// host-expose mounts and boots; Prepare clones and runs setup.
func (r realManager) Prepare(
	ctx context.Context,
	topic string,
	generation uint64,
	cfg *sandbox.Config,
	checkout, token string,
	beforeSetup vm.BeforeSetup,
	registry *vm.RegistryAuth,
	oauth []sandbox.OAuthGrant,
	service *sandbox.StaticService,
	static []*vm.StaticSecret,
	logLevel protocol.SandboxLogLevel,
	hubMCP bool,
	report vm.ProgressFunc,
) error {
	repoURL, secret, grant, err := vm.ProjectCloneSecrets(cfg, token, service)
	if err != nil {
		return err
	}

	src := vm.Source{
		RepoURL: repoURL,
	}
	// Ad-hoc sandboxes have neither a clone secret nor a checkout basename.
	if secret != nil {
		src.Placeholder = secret.Placeholder()
		src.WorkDir = path.Base(checkout)
	}
	if service != nil {
		src.TokenEnv = service.Env
	}
	// The declared environment the setup commands run with — read from the
	// checkout, the same composition a terminal gets. The node has already
	// loaded it once to fail the preparation on a missing required file, so a
	// failure here is a file that went away between the two reads.
	declared, err := vm.TopicGuestEnv(topic, cfg, checkout)
	if err != nil {
		return fmt.Errorf("the declared environment could not be read: %w", err)
	}
	src.Env = vm.ManagedSSHEnv(declared)
	// Defend the production caller's pre-setup SSH wiring contract.
	if beforeSetup == nil {
		return fmt.Errorf("SSH bootstrap is required before preparation")
	}

	if err := r.manager.Create(ctx, topic, generation, cfg, checkout, oauth, registry, secret, grant, static, logLevel); err != nil {
		return err
	}
	sb, err := r.manager.Sandbox(topic, generation)
	if err != nil {
		return err
	}
	if err := beforeSetup(ctx); err != nil {
		return err
	}
	return vm.Prepare(ctx, sb, cfg, src, oauth, vm.OpenCodeWork(cfg.Harnesses), hubMCP, report)
}

func (r realManager) ProvisionSSH(ctx context.Context, topic string, generation uint64, snapshot sshkeys.Snapshot) (vm.SSHUser, error) {
	return r.manager.ProvisionSSH(ctx, topic, generation, snapshot)
}

func (r realManager) StartSSHAgent(ctx context.Context, topic string, generation uint64, config vm.SSHAgentConfig) (vm.SSHAgentBridge, error) {
	return r.manager.StartSSHAgent(ctx, topic, generation, config)
}

func (r realManager) StartFleetAgent(ctx context.Context, topic string, generation uint64, user vm.SSHUser, validate func(context.Context) error, apply func(context.Context, string) error, open fleetagent.Open) (vm.FleetAgentBridge, error) {
	bridge, err := r.manager.StartFleetAgent(ctx, topic, generation, user, validate, apply, open)
	if err != nil {
		return nil, fmt.Errorf("start Fleet guest service: %w", err)
	}
	return bridge, nil
}

// SoftReset snapshot-replaces the topic's VM with the config supplied now,
// re-registering the same wire-substitution secrets Prepare registers: the
// snapshot's disk kept the placeholders, so the new VM needs the values behind
// them. No registry credential and no image reach the manager here — a
// snapshot boot pulls nothing. Node-owned harness files on the writable disk
// are refreshed after boot, before new terminals use them.
func (r realManager) SoftReset(
	ctx context.Context,
	topic string,
	generation uint64,
	cfg *sandbox.Config,
	checkout, token string,
	beforeSetup vm.BeforeSetup,
	oauth []sandbox.OAuthGrant,
	service *sandbox.StaticService,
	static []*vm.StaticSecret,
	logLevel protocol.SandboxLogLevel,
	hubMCP bool,
	report vm.ProgressFunc,
) error {
	repoURL, secret, grant, err := vm.ProjectCloneSecrets(cfg, token, service)
	if err != nil {
		return err
	}
	if beforeSetup == nil {
		return fmt.Errorf("SSH bootstrap is required after restart")
	}

	if err := r.manager.SoftReset(ctx, topic, generation, cfg, checkout, oauth, secret, grant, static, logLevel, report); err != nil {
		return err
	}
	sb, err := r.manager.Sandbox(topic, generation)
	if err != nil {
		return err
	}
	if err := beforeSetup(ctx); err != nil {
		return err
	}
	src := vm.Source{RepoURL: repoURL}
	// Only project sandboxes have a retained clone directory.
	if repoURL != "" {
		src.WorkDir = path.Base(checkout)
	}
	if service != nil {
		src.TokenEnv = service.Env
	}
	if err := vm.ConfigureGrantHelper(ctx, sb, src); err != nil {
		return err
	}
	return vm.RefreshGuestHarness(ctx, sb, cfg, vm.OpenCodeWork(cfg.Harnesses), hubMCP, report, oauth...)
}

func (r realManager) State(ctx context.Context, topic string, generation uint64) (vm.State, error) {
	return r.manager.State(ctx, topic, generation)
}
