//go:build sandboxvm

// Package smoke is the sandbox's real-VM proof: one topic, booted once through
// the production manager, and every guest-facing path this repository owns
// walked over it in order — preparation, the read-only layer, the wrapper's
// terminal, the file browser, publishing, denials, SSH, native
// archives, a node restart, the relay, stats, both resets and the operator's
// reset sweep.
//
// One boot, because the subject is our side of the runtime boundary and not the
// runtime's: what the runtime does on its own — raw exec, TLS interception,
// OAuth wire substitution, stop routing — is the fork release's to prove. A
// boot per assertion made the suite an hour of hypervisor for the same few
// seams. The steps are ordered subtests and share the topic, so a step that
// fails stops the ones after it: they would be asserting on a guest the failure
// left behind.
//
// Nothing here is a stand-in for the runtime. The VM, the guest image this tree
// built, the clone, the policy, the node on the host and the distributed-node
// binary the wrapper and the reset run as are all real.
package smoke

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/cgroup"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/instrument"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relayca"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// smokeImage is loaded from this tree's Docker fixture project image: Alpine
// Git with the real distro trust updater, OpenSSL and the pinned native
// OpenCode, which the smoke declares (smokeHarnesses). Its local-cache prefix
// prevents pulls. It has no gh; preparation is handed the existing provideGH
// fixture.
const smokeImage = sandbox.BuiltImagePrefix + "smoke:latest"

// smokeHarnesses is what the smoke's project image installs and declares, so
// the topic has OpenCode work: the version check, the login plugin and the
// guest store run against the real CLI.
var smokeHarnesses = []string{string(protocol.HarnessOpenCode)}

// smokeTopic is the one topic the smoke boots. A fixed name, so a run killed
// half-way leaves something the next run's opening Delete takes away.
const smokeTopic = "tpc_0123456789abcdef"

// The VM's size. The stats step asserts both against the guest's own reading,
// so they are named rather than left to the manager's defaults.
const (
	smokeCPUs   = 2
	smokeMemory = 1024
)

// The budget of the whole walk, above every step's own work and inside the
// make target's package timeout, so a hang is reported by the step that hung.
const smokeBudget = 40 * time.Minute

// cloneWorkDir is the working directory preparation is handed: relative, the
// shape the production caller passes (the checkout's base name), which Prepare
// roots in the guest's home.
const cloneWorkDir = "smoke-topic"

const (
	unsignedCommitterName  = "Unsigned Smoke Committer"
	unsignedCommitterEmail = "unsigned-smoke@example.test"
)

// marker is a file on the guest's disk that the resets are asked about. Not
// under /tmp, which is tmpfs and which no snapshot carries.
const marker = "/root/smoke-marker"

// smoke is the state the steps share: the topic, the manager holding it, and
// the host side the guest talks to.
type smoke struct {
	relayCA *relayca.Authority
	ctx     context.Context
	// root is the whole walk's test: what a step makes for the steps after it
	// is cleaned up with the walk, not with the step.
	root *testing.T

	// m is the manager holding the topic. The reconcile step replaces it, the
	// way a restarted node's replaces the old one's.
	m    *vm.Manager
	tree *cgroup.Tree
	// cfg is the config the topic was created with; the soft reset narrows its
	// network policy.
	cfg *sandbox.Config

	// guestImage is the /opt/distributed layer this tree built.
	guestImage string
	// runtime is the host runtime selection the wrapper is told, as the
	// daemon captures it after pointing itself at the runtime.
	runtime vm.WrapperRuntime
	// nodeBinary is distributed-node built with the sandbox tags: the program
	// the wrapper and the reset are.
	nodeBinary string

	// checkout is the host checkout the topic exposes paths of.
	checkout string
	// repoURL is the loopback git server the clone comes from, and secret and
	// grant the clone credential and the explicit GitHub grant it rides on.
	repoURL string
	secret  *vm.CloneSecret
	grant   *vm.ServiceSecret
	// cloneDir is where the clone landed in the guest, as the guest spells it.
	cloneDir string

	// host is the node the guest reports to.
	host *hostNode
	// model is a local HTTP receiver for placeholder-bearing model requests.
	modelEndpoint string
	modelBodies   chan modelBody

	// restarted is the node that reconciled the topic after the first one went
	// away, oldDestination a resolved request held across the hard reset, and oldRun
	// what the relay server for that request announced.
	restarted      *node.Node
	oldDestination *node.RelayDestination
	oldRun         relayReady
}

// step is one ordered subtest.
type step struct {
	name string
	run  func(t *testing.T, s *smoke)
}

// TestSmoke boots the topic and walks it. The steps run in the order listed and
// stop at the first failure.
func TestSmoke(t *testing.T) {
	requireOwnDataRoot(t)
	sandboxtest.Require(t)
	ctx, cancel := context.WithTimeout(t.Context(), smokeBudget)
	t.Cleanup(cancel)

	s := &smoke{ctx: ctx, root: t}
	s.begin(t)

	steps := []step{
		{"prepare", stepPrepare},
		{"guest-mcp-config", stepGuestMCPConfig},
		{"vm-cgroup", stepVMCgroup},
		{"guest-layer", stepGuestLayer},
		{"relay-trust", stepRelayTrust},
		{"wrapper-tty", stepWrapperTTY},
	}
	steps = append(steps, tcpFlowSteps()...)
	steps = append(
		steps,
		step{"file-read-save", stepFiles},
		step{"placeholder-passthrough", stepPlaceholderPassthrough},
		step{"browser-request", stepBrowserRequest},
		step{"deny-round-trip", stepDenyRoundTrip},
		step{"runtime-logs", stepRuntimeLogs},
	)
	steps = append(steps, sshConfigSteps()...)
	steps = append(
		steps,
		step{"soft-reset", stepSoftReset},
		step{"reset-vm-cgroup", stepVMCgroup},
		step{"reconcile", stepReconcile},
		step{"topic-terminal", stepTopicTerminal},
		step{"reattached-vm-cgroup", stepVMCgroup},
		step{"relay-rearm", stepRelayRearm},
		step{"node-stats", stepNodeStats},
		step{"node-relay", stepNodeRelay},
		step{"adhoc-fill", stepAdhocFill},
		step{"delete", stepDelete},
		step{"reset-sweep", stepResetSweep},
	)
	for _, st := range steps {
		if !t.Run(st.name, func(t *testing.T) { st.run(t, s) }) {
			t.FailNow()
		}
	}
}

// requireOwnDataRoot defends the operator's own sandboxes and volumes: the
// reset-sweep step runs `distributed-node reset` against the runtime home under
// this suite's data root, which sweeps every sandbox under the node's
// prefixes. Unset, DISTRIBUTED_DATA_DIR is the default data root, where a real
// node on this machine keeps its topics and their durable Docker volumes.
// `make sandbox-smoke` sets it to SANDBOX_DATA_DIR.
func requireOwnDataRoot(t *testing.T) {
	t.Helper()

	configured := os.Getenv(setup.DataDirEnv)
	if configured == "" {
		t.Fatal(setup.DataDirEnv + " is unset: the smoke's reset sweep would take the operator's own sandboxes and volumes out of the node's default data root; run `make sandbox-smoke`, or set " + setup.DataDirEnv + " to a directory of the suite's own")
	}
	user, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(configured) == string(setup.DefaultDataRoot(user)) {
		t.Fatalf("%s is the node's default data root %s: the smoke's reset sweep would take the operator's own sandboxes and volumes; set it to a directory of the suite's own", setup.DataDirEnv, configured)
	}
}

// begin builds what the steps need on the host and boots the topic.
func (s *smoke) begin(t *testing.T) {
	t.Helper()
	s.tree = cgroup.Open(slog.Default())
	if s.tree != nil { // Only delegated Linux smoke runs can protect VM processes.
		t.Cleanup(func() {
			if err := s.tree.Close(); err != nil {
				t.Error(err)
			}
		})
	}

	image, err := sandboxtest.UseGuestImage()
	if err != nil {
		t.Fatal(err)
	}
	s.guestImage = image
	s.runtime = wrapperRuntime(t)
	s.nodeBinary = buildNode(t, s.ctx)
	archive := os.Getenv("DISTRIBUTED_SMOKE_IMAGE_ARCHIVE")
	if archive == "" {
		t.Fatal("DISTRIBUTED_SMOKE_IMAGE_ARCHIVE is required; run make sandbox-smoke")
	}
	if _, err := microsandbox.Image.Load(s.ctx, archive, smokeImage); err != nil {
		t.Fatalf("load smoke image: %v", err)
	}

	// Whatever holds the topic when the run ends, a fresh manager can take it
	// away: Delete works by name. Its own context, because the run's is
	// cancelled by the time cleanup runs when the failure was a timeout.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := vm.NewManager().Delete(ctx, smokeTopic, 1); err != nil {
			name, _ := vm.SandboxName(smokeTopic, 1)
			t.Errorf("cleaning up %s: %v\n%s", smokeTopic, err, vm.SandboxDiagnostics(sandboxtest.LogRoot(t), name))
		}
	})

	s.host = startHostNode(t, s.ctx)

	s.m = vm.NewManager()
	s.m.UseCgroup(s.tree)
	s.m.UseGuestImage(image)
	s.m.UseLogRoot(sandboxtest.LogRoot(t))
	s.m.SetDenyHandler(s.host.node.ReportDenials, slog.Default())
	// A leftover from a killed run collides under the fixed name.
	if err := s.m.Delete(s.ctx, smokeTopic, 1); err != nil {
		t.Fatalf("clearing a leftover %s: %v", smokeTopic, err)
	}
	// The logs outlive the sandbox, and the data root is kept between runs:
	// what the log steps read is this run's.
	name, err := vm.SandboxName(smokeTopic, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(vm.LogDir(sandboxtest.LogRoot(t), name)); err != nil {
		t.Fatalf("clearing a leftover run's logs: %v", err)
	}

	s.checkout = exposedCheckout(t)
	s.repoURL = serveRepo(t, gitRepo(t), cloneToken)
	s.secret = cloneSecret(t, s.repoURL, cloneToken)
	s.grant = s.secret.ServiceSecret(sandbox.StaticService{
		Env: "GITHUB_TOKEN",
		// The catalog is data: the loopback fixture's host stands in for
		// github.com, the runtime substituting only toward destinations the
		// guest can prove.
		Inject: []sandbox.Inject{{Domain: vm.RuntimeHostAlias}},
	})

	cpus, memory := smokeCPUs, smokeMemory
	s.cfg = &sandbox.Config{ResolvedImage: smokeImage, Harnesses: smokeHarnesses, CPUs: &cpus, Memory: &memory}
	s.cfg.Host.Expose = []string{"compose.override.yaml", "compose.link.yaml", "scripts", "empty"}
	s.cfg.Setup = []string{
		"cp " + vm.HostMount + "/compose.override.yaml ./staged.yaml",
		"git rev-parse --abbrev-ref HEAD > ./branch",
		"git var GIT_AUTHOR_IDENT > ./setup-author && git var GIT_COMMITTER_IDENT > ./setup-committer && git config --get commit.gpgsign > ./setup-signing",
	}
	// The guest listener and local model receiver are explicit test routes.
	// The clone's route is granted by its secret declaration.
	s.cfg.Network.Allow = []string{s.host.allow}
	s.modelEndpoint, s.modelBodies = startModelReceiver(t)
	s.cfg.Network.Allow = append(s.cfg.Network.Allow, strings.TrimPrefix(s.modelEndpoint, "http://"))
	// Only the first boot registers this fixture secret. Later resets deliberately
	// remove interception; their config and secret lists remain independent.
	static, err := vm.NewStaticSecrets(smokeTopic, placeholderAllow(), map[string]string{"NPM_TOKEN": placeholderDummyToken})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.m.Create(s.ctx, smokeTopic, 1, s.cfg, s.checkout, nil, nil, s.secret, s.grant, static, protocol.SandboxLogOff); err != nil {
		t.Fatalf("creating the VM of %s: %v", smokeTopic, err)
	}
}

func stepVMCgroup(t *testing.T, s *smoke) {
	if s.tree == nil { // The ordinary smoke target need not have cgroup delegation.
		t.Log("VM cgroup assertion requires a delegated Linux scope")
		return
	}
	name, err := vm.SandboxName(smokeTopic, 1)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := instrument.MachinePID(name)
	if err != nil {
		t.Fatal(err)
	}
	procs, err := os.ReadFile(fmt.Sprintf("/proc/self/fd/%d/cgroup.procs", s.tree.WorkloadsFD()))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Fields(string(procs)), strconv.Itoa(pid)) {
		t.Fatalf("VM %s PID %d absent from workloads cgroup: %s", name, pid, procs)
	}
	score, err := os.ReadFile(fmt.Sprintf("/proc/%d/oom_score_adj", pid))
	if err != nil || strings.TrimSpace(string(score)) != strconv.Itoa(cgroup.WorkloadOOMScore) {
		t.Fatalf("VM OOM score = %q, %v; want %d", score, err, cgroup.WorkloadOOMScore)
	}
}

// sandbox is the topic's VM as the current manager holds it.
func (s *smoke) sandbox(t *testing.T) *microsandbox.Sandbox {
	t.Helper()

	sb, err := s.m.Sandbox(smokeTopic, 1)
	if err != nil {
		t.Fatalf("no VM attached for %s: %v", smokeTopic, err)
	}
	return sb
}

// sh runs a command in the guest and answers its stdout, trimmed, and its exit
// code. A transport failure fails the step.
func (s *smoke) sh(t *testing.T, command string) (string, int) {
	t.Helper()

	out, err := s.sandbox(t).Shell(s.ctx, command)
	if err != nil {
		t.Fatalf("running %q in the guest: %v", command, err)
	}
	return strings.TrimSpace(out.Stdout()), out.ExitCode()
}

// probe is sh with stderr kept: where busybox says whether a fetch was refused
// or never resolved.
func (s *smoke) probe(t *testing.T, command string) (string, int) {
	t.Helper()

	out, err := s.sandbox(t).Shell(s.ctx, command)
	if err != nil {
		t.Fatalf("running %q in the guest: %v", command, err)
	}
	return strings.TrimSpace(out.Stdout() + "\n" + out.Stderr()), out.ExitCode()
}

// must runs a fixture command in the guest and fails the step unless it
// succeeds: a fixture that half-landed proves nothing.
func (s *smoke) must(t *testing.T, command string) string {
	t.Helper()

	out, err := s.sandbox(t).Shell(s.ctx, command)
	if err != nil {
		t.Fatalf("running %q in the guest: %v", command, err)
	}
	if out.ExitCode() != 0 {
		t.Fatalf("%q exited %d in the guest: %s%s", command, out.ExitCode(), out.Stdout(), out.Stderr())
	}
	return out.Stdout()
}

// requireState asserts the topic's state as the current manager reads it.
func (s *smoke) requireState(t *testing.T, want vm.State) {
	t.Helper()

	got, err := s.m.State(s.ctx, smokeTopic, 1)
	if err != nil {
		t.Fatalf("state of %s: %v", smokeTopic, err)
	}
	if got != want {
		t.Fatalf("state of %s = %q, want %q", smokeTopic, got, want)
	}
}

// wrapperRuntime is the host runtime selection the daemon captures after
// pointing itself at the runtime and its data root (captureWrapperRuntime),
// which the wrapper is handed on its command line. Require has already pointed
// this process there.
func wrapperRuntime(t *testing.T) vm.WrapperRuntime {
	t.Helper()

	rt, err := setup.LocateRuntime()
	if err != nil {
		t.Fatal(err)
	}
	root, err := setup.DataRootFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	selected := vm.WrapperRuntime{
		Dir: rt.Dir, Home: root.Runtime(),
		FFI: os.Getenv(setup.FFIPathEnv), MSB: os.Getenv(setup.MSBPathEnv),
		Libkrunfw: os.Getenv(setup.LibkrunfwPathEnv),
	}
	for _, path := range []string{selected.Dir, selected.Home, selected.FFI, selected.MSB, selected.Libkrunfw} {
		if !filepath.IsAbs(path) {
			t.Fatalf("the runtime selection has a path that is not absolute: %q", path)
		}
	}
	return selected
}

// buildNode builds distributed-node with the sandbox tags, the way the package
// ships it: the binary a terminal's wrapper and `distributed-node reset` are.
func buildNode(t *testing.T, ctx context.Context) string {
	t.Helper()

	binary := filepath.Join(t.TempDir(), "distributed-node")
	build := exec.CommandContext(ctx, "go", "build", "-tags", "sandboxvm microsandbox_ffi_path",
		"-o", binary, "../../cmd/distributed-node")
	build.Env = append(os.Environ(), "CGO_ENABLED=1")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the sandbox-capable distributed-node: %v\n%s", err, out)
	}
	return binary
}

// buildGuestFixture builds one of testdata's programs for the guest and copies
// it in, executable, at at.
func (s *smoke) buildGuestFixture(t *testing.T, name, at string) {
	t.Helper()

	binary := filepath.Join(t.TempDir(), name)
	build := exec.CommandContext(s.ctx, "go", "build", "-o", binary, "./testdata/"+name)
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the guest fixture %s: %v\n%s", name, err, out)
	}
	if err := s.sandbox(t).FS().CopyFromHost(s.ctx, binary, at); err != nil {
		t.Fatalf("copying %s into the guest: %v", name, err)
	}
	s.must(t, "chmod 755 "+at)
}

// exposedCheckout is the host checkout the topic exposes: a file, a symlink to
// it, a directory with a script in it, and an empty directory.
func exposedCheckout(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	for name, content := range map[string]string{
		"compose.override.yaml": "services: {}\n",
		"scripts/setup.sh":      "echo setup\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("compose.override.yaml", filepath.Join(dir, "compose.link.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// hostNode is the node on the host the guest reaches: a real node behind its
// guest API, on the loopback listeners the runtime's host alias lands on.
type hostNode struct {
	node *node.Node
	// endpoint is the node as the guest reaches it, and allow the policy entry
	// that opens it.
	endpoint string
	allow    string

	denials chan protocol.TopicDenials
}

// reachableBody is what the node's listener answers at reachablePath, and what
// a guest that got through has read.
const (
	reachablePath = "/smoke/reachable"
	reachableBody = "reachable"
)

func startHostNode(t *testing.T, ctx context.Context) *hostNode {
	t.Helper()

	listener, err := vm.ListenHostAlias(ctx)
	if err != nil {
		t.Fatalf("listening where a guest can reach: %v", err)
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	h := &hostNode{
		endpoint: "http://" + net.JoinHostPort(vm.RuntimeHostAlias, port),
		allow:    net.JoinHostPort(vm.RuntimeHostAlias, port),
		denials:  make(chan protocol.TopicDenials, 32),
	}

	n, err := node.New(node.Config{
		ID:              "nod_smoke",
		Endpoint:        "http://127.0.0.1:7777",
		Env:             os.Environ(),
		Cols:            80,
		Rows:            24,
		AnnounceDenials: func(d protocol.TopicDenials) { offer(h.denials, d) },
	})
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })
	h.node = n

	server := &httpapi.Server{Node: n, Token: "tok_smoke"}
	mux := http.NewServeMux()
	mux.Handle("/", server.GuestHandler())
	mux.HandleFunc(reachablePath, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, reachableBody)
	})
	guestSrv := &http.Server{Handler: mux, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = guestSrv.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = guestSrv.Shutdown(ctx)
	})

	return h
}

// offer hands the step waiting on a channel what the node announced, and
// drops it when nobody is: a node blocked on a full channel would hold up the
// reader that announced it long after the step it was for.
func offer[T any](c chan T, v T) {
	select {
	case c <- v:
	default:
	}
}

// errNotInSmoke is what the parts of the node's hub seam nothing here calls
// answer: a call would be the bug worth failing on.
var errNotInSmoke = errors.New("not in the smoke")
