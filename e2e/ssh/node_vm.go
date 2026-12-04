//go:build sandboxvm

package sshproof

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/dockerbuild"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sharedir"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// stagedDefaultImage is the name the parent-built image archive is loaded into
// the isolated runtime under, and what the project's `image` names. Its host is
// deliberately not ghcr.io: the hub holds a ghcr.io credential — the create
// path settles an image version against the registry with it — and a credential
// for an image's host rides into the create as always-pull, which would send
// the runtime to the real registry for a reference that exists only here. A
// reserved host nothing can resolve keeps the archive the only source.
const stagedDefaultImage = "staged.invalid/distributed-ssh-default:proof"

// proofWorkingBytes is the topic's Docker working disk: 4 GiB, enough for an
// engine the proof never runs anything in.
const proofWorkingBytes = 4 << 30

// Project supplies test-owned project files and ordinary sandbox.yaml settings.
// It does not replace node preparation, network policy, or the SSH broker.
type Project struct {
	HubDockerfile string
	Allow         []string
	Expose        []string
	Setup         []string
	Env           map[string]string
	// Fleet machines are created after enrollment with only the real executing
	// node eligible, then explicitly selected at topic creation (approval policy).
	Fleet []store.FleetMachineSettings
	Stage func(*testing.T, context.Context, string)
}

type ProductionSandbox struct {
	Hub           *Hub
	NodeID        string
	TopicID       string
	ProjectID     int64
	Generation    uint64
	WorkDir       string
	Sandbox       *microsandbox.Sandbox
	FleetMachines []api.FleetMachine
	binary        string
	directory     string
	checkout      string
	environment   []string
	exited        chan struct{}
	stop          func(*testing.T)
	logs          *processLog
	redactions    []string
	nodeEndpoint  string
	nodeToken     string
	// logRoot is the node's sandbox log directory under the fixture's data
	// root, where the runtime's logs of its VMs are.
	logRoot string
}

// NewProductionSandbox runs the actual node command and operator lifecycle API.
// The archive must be the production default Dockerfile built by this CI job.
// Its fresh runtime home is critical: a real node reaps unclaimed VMs at startup.
func NewProductionSandbox(t *testing.T, ctx context.Context, hub *Hub, slug, pat string, project *Project) *ProductionSandbox {
	t.Helper()
	owner, repository, valid := strings.Cut(slug, "/")
	if !valid || owner == "" || repository == "" || strings.Contains(repository, "/") {
		t.Fatal("DISTRIBUTED_DEMO_REPO must be owner/name")
	}
	archive := RequireEnv(t, "DISTRIBUTED_TEST_SANDBOX_ARCHIVE")
	layer := RequireEnv(t, vm.GuestImageEnv)
	root := Root(t)
	relative, err := filepath.Rel(root, layer)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		t.Fatal("production SSH proof requires the guest layer built inside this checkout")
	}
	share := RequireEnv(t, sharedir.Env)
	if !filepath.IsAbs(share) {
		t.Fatal("DISTRIBUTED_SHARE_DIR must name an absolute directory inside this checkout")
	}
	checkoutRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	// The guest's OpenCode login plugin, one of Make's plugins-present
	// prerequisites. Resolve each file to defend fixture provenance even when a
	// share directory is a symlink.
	for _, bundle := range []string{"index.js", "package.json", "THIRD_PARTY_NOTICES.txt"} {
		file, err := filepath.EvalSymlinks(filepath.Join(share, vm.OpenCodeLoginDirectory, bundle))
		if err != nil {
			t.Fatalf("required checkout plugin %s: %v; build it with devbox run -- make plugins", bundle, err)
		}
		relative, err := filepath.Rel(checkoutRoot, file)
		if err != nil || !filepath.IsLocal(relative) {
			t.Fatalf("DISTRIBUTED_SHARE_DIR plugin %s resolves outside this checkout", bundle)
		}
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() {
			t.Fatalf("required checkout plugin %s is not a regular file: %v", bundle, err)
		}
		content, err := os.ReadFile(file)
		if err != nil || len(content) == 0 {
			t.Fatalf("required checkout plugin %s is unreadable or empty: %v; build it with devbox run -- make plugins", bundle, err)
		}
	}
	// The runtime's Unix socket paths include the runtime home under the data
	// root. TempDir's full test name makes this production proof exceed the
	// platform's path limit. MkdirTemp creates a private 0700 directory. Own
	// only this short data root: never reap VMs or remove state from the
	// operator's node.
	dataRoot, err := os.MkdirTemp("", "dssh-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dataRoot); err != nil {
			t.Error(err)
		}
	})
	t.Setenv(setup.DataDirEnv, dataRoot)
	if err := sandboxtest.UseRuntime(); err != nil {
		t.Fatal(err)
	}
	if resolved, err := sandboxtest.UseGuestImage(); err != nil || resolved != layer {
		t.Fatal("production proof did not resolve this checkout's full guest layer")
	}
	loaded, err := microsandbox.Image.Load(ctx, archive, stagedDefaultImage)
	if err != nil || len(loaded) == 0 {
		t.Fatal("cannot load parent-built default image archive into the isolated runtime")
	}
	if _, err := microsandbox.Image.Get(ctx, stagedDefaultImage); err != nil {
		t.Fatal(err)
	}
	p := &ProductionSandbox{Hub: hub, directory: t.TempDir(), logRoot: setup.DataRoot(dataRoot).Logs()}
	p.binary = filepath.Join(p.directory, "distributed-node")
	p.environment = processEnvironment()
	// Production resolves its helpers beside its own executable, never on PATH.
	// Build all host commands from this checkout into the fresh fixture directory.
	build := exec.CommandContext(ctx, "go", "build", "-tags", "sandboxvm,microsandbox_ffi_path", "-o", p.directory, "./daemon/cmd/distributed-node", "./daemon/cmd/distributed-mcp", "./fleet/cmd/distributed-fleet")
	build.Dir, build.Env = root, append(append([]string{}, p.environment...), "CGO_ENABLED=1")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("native CI node and helper build: %v\n%s", err, output)
	}
	for _, name := range []string{"distributed-node", "distributed-mcp", "distributed-fleet"} {
		info, err := os.Stat(filepath.Join(p.directory, name))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("fresh host build did not stage executable %s beside the node: %v", name, err)
		}
	}
	if len(pat) < 8 {
		t.Fatal("DISTRIBUTED_DEMO_PAT is not a plausible restricted repository PAT")
	}
	identity, err := hub.Store.ResolveProject(ctx, projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://github.com", Namespace: slug})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Store.SetProjectCredential(ctx, pat, store.ProjectCredentialMeta{ProjectID: identity.ProjectID, Login: owner, Last4: pat[len(pat)-4:], Read: true, Write: true, PR: true, Valid: true}); err != nil {
		t.Fatal(err)
	}
	p.ProjectID = identity.ProjectID
	// The proof runs no Docker in the guest. The production 32 GiB working disk
	// alone pushes the reservation past what a CI runner guest has free.
	docker, err := hub.Store.SandboxStorageDefaults(ctx)
	if err != nil {
		t.Fatal(err)
	}
	docker.Capacities.WorkingBytes = proofWorkingBytes
	if err := hub.Store.SetSandboxStorageDefaults(ctx, docker); err != nil {
		t.Fatal(err)
	}
	// The host's checkout credential is separate from guest delivery. The node's
	// normal fetch needs it on soft reset; no SSH private key enters node env.
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + pat))
	p.redactions = []string{pat, basic}
	p.environment = append(p.environment, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://github.com/.extraheader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+basic, "GIT_TERMINAL_PROMPT=0")
	p.checkout = filepath.Join(p.directory, "projects", "github.com", filepath.FromSlash(slug))
	if err := os.MkdirAll(filepath.Dir(p.checkout), 0o700); err != nil {
		t.Fatal(err)
	}
	clone := exec.CommandContext(ctx, "git", "clone", "--quiet", "https://github.com/"+slug+".git", p.checkout)
	clone.Env = p.environment
	if output, err := clone.CombinedOutput(); err != nil {
		t.Fatalf("restricted host checkout: %v\n%s", err, output)
	}
	if err := os.MkdirAll(filepath.Join(p.checkout, ".distributed"), 0o700); err != nil {
		t.Fatal(err)
	}
	if project != nil && project.Stage != nil {
		project.Stage(t, ctx, p.checkout)
	}
	encoded, err := productionSandboxYAML(project)
	if err != nil {
		t.Fatal(err)
	}
	if project != nil && project.HubDockerfile != "" {
		assertCompanionYAML(t, encoded)
		if _, err := hub.Store.SetProjectFavorite(ctx, identity.ProjectID); err != nil {
			t.Fatal(err)
		}
		saveCompanionBundle(t, ctx, hub, identity.ProjectID, store.ProjectConfig{YAML: string(encoded), Dockerfile: project.HubDockerfile, DockerfileEnabled: true})
		assertCompanionCheckout(t, p.checkout)
	} else {
		if err := os.WriteFile(filepath.Join(p.checkout, ".distributed", "sandbox.yaml"), encoded, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p.start(t, ctx, hub.EnrollmentToken(t, ctx))
	connected := p.connection(t, ctx)
	p.NodeID = connected.Record.ID
	t.Cleanup(func() {
		p.Stop(t)
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if project != nil && project.HubDockerfile != "" { // Only the companion fixture owns a host builder.
			// Preparation resolves the upstream ID; use that descriptor rather
			// than the unresolved identity created before the node started.
			resolved, err := hub.Store.Project(cleanup, p.ProjectID)
			if err != nil {
				t.Error(err)
			} else if key, err := resolved.Descriptor.BuilderKey(); err != nil {
				t.Error(err)
			} else {
				builder := &dockerbuild.Builder{Project: key, StateDir: filepath.Join(p.directory, "builder")}
				if err := builder.Remove(cleanup); err != nil {
					t.Error(err)
				}
			}
		}
		if p.Sandbox != nil {
			if err := p.Sandbox.Detach(cleanup); err != nil {
				t.Error(err)
			}
		}
		if p.TopicID != "" {
			if err := vm.NewManager().Delete(cleanup, p.TopicID, p.Generation); err != nil {
				t.Error(err)
			}
		}
	})
	// No version named: the hub pins the current one from its own listing, the
	// way the dialog leaves it to. What boots is the project's own image.
	var selected []string
	if project != nil {
		for _, settings := range project.Fleet {
			settings.NodeIDs = []string{p.NodeID}
			inventory, err := hub.Store.FleetInventory(ctx)
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(struct {
				Revision uint64                     `json:"revision"`
				Machine  store.FleetMachineSettings `json:"machine"`
			}{inventory.Revision, settings})
			if err != nil {
				t.Fatal(err)
			}
			var view api.FleetInventory
			if err := json.Unmarshal(hub.Request(t, ctx, http.MethodPost, "/api/fleet/machines", body, http.StatusOK), &view); err != nil {
				t.Fatal(err)
			}
			var created api.FleetMachine
			for _, machine := range view.Machines {
				if machine.Name == settings.Name {
					created = machine
				}
			}
			if created.ID == "" {
				t.Fatal("operator Fleet create returned no matching machine")
			}
			p.FleetMachines = append(p.FleetMachines, created)
			selected = append(selected, created.ID)
		}
	}
	body, err := json.Marshal(api.CreateTopicRequest{RequestID: "ssh-production", NodeID: p.NodeID, ProjectID: identity.ProjectID, Dir: p.checkout, Name: "SSH production proof", Fleet: selected})
	if err != nil {
		t.Fatal(err)
	}
	var accepted protocol.TopicCreateAccepted
	if err := json.Unmarshal(hub.Request(t, ctx, http.MethodPost, "/api/topics", body, http.StatusAccepted), &accepted); err != nil {
		t.Fatal(err)
	}
	p.TopicID, p.Generation = accepted.Topic.ID, accepted.Lifecycle.Generation
	if p.TopicID == "" || accepted.Lifecycle.Operation == nil {
		t.Fatal("operator create did not accept a preparation operation")
	}
	p.waitOperation(t, ctx, accepted.Lifecycle.Operation.ID)
	p.Attach(t, ctx)
	// Assert this is the shipped non-root default userland and full support layer,
	// not the tiny T1 helper image or a test helper replacing the node binary.
	p.Run(t, ctx, "test $(id -u) -ne 0 && test -s /etc/distributed-sandbox/versions && test -x "+vm.LayerBinary+" && test -x "+vm.LayerMCP+" && test -x "+vm.LayerVault+" && test -x "+vm.LayerDockerCredential+" && test -x "+vm.LayerSSHAgent)
	p.Run(t, ctx, "git verify-commit HEAD")
	return p
}

func (p *ProductionSandbox) start(t *testing.T, ctx context.Context, enrollment string) {
	t.Helper()
	args := []string{"serve", "--json", "--addr", "127.0.0.1:0", "--hub", "ws" + p.Hub.Server.URL[len("http"):] + nodes.Path, "--credentials", filepath.Join(p.directory, "credentials.json"), "--project-dir", filepath.Join(p.directory, "projects")}
	if enrollment != "" {
		args = append(args, "--enroll-token", enrollment)
	}
	life, cancel := context.WithCancel(context.WithoutCancel(ctx))
	process := exec.CommandContext(life, p.binary, args...)
	process.Dir, process.Env = Root(t), p.environment
	logs := &processLog{redactions: p.redactions, changed: make(chan struct{}, 1)}
	process.Stderr = logs
	stdout, err := process.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := process.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	finished := make(chan struct{})
	var processErr error
	var stopOnce sync.Once
	// One cleanup owner per successful Start. Every captured value belongs to
	// this incarnation, including its waiter and log. LIFO test cleanup must
	// never cancel a restarted daemon before giving it SIGTERM and joining it.
	stop := func(t *testing.T) {
		t.Helper()
		stopOnce.Do(func() {
			defer cancel() // Release CommandContext only after this process is joined.
			select {
			case <-finished:
				if processErr != nil {
					t.Errorf("node pid %d exited unexpectedly: %v\nnode log:\n%s", process.Process.Pid, processErr, logs.text())
				}
				return
			default:
			}
			if err := process.Process.Signal(syscall.SIGTERM); err != nil {
				t.Errorf("signal node pid %d for shutdown: %v\nnode log:\n%s", process.Process.Pid, err, logs.text())
			}
			select {
			case <-finished:
				if processErr != nil {
					t.Errorf("node pid %d did not stop cleanly: %v\nnode log:\n%s", process.Process.Pid, processErr, logs.text())
				}
			case <-time.After(Timeout):
				if err := process.Process.Kill(); err != nil {
					t.Errorf("kill node pid %d after shutdown deadline: %v", process.Process.Pid, err)
				}
				<-finished
				t.Errorf("node pid %d cleanup exceeded its deadline: %v\nnode log:\n%s", process.Process.Pid, processErr, logs.text())
			}
		})
	}
	t.Cleanup(func() { stop(t) })
	p.stop, p.exited, p.logs = stop, finished, logs
	announcements := make(chan []byte, 1)
	go func() {
		reader := bufio.NewReader(stdout)
		line, readErr := reader.ReadBytes('\n')
		if readErr == nil {
			announcements <- line
		}
		_, copyErr := io.Copy(io.Discard, reader)
		processErr = errors.Join(readErr, copyErr, process.Wait())
		close(finished)
	}()
	select {
	case line := <-announcements:
		var announced struct {
			Endpoint string `json:"endpoint"`
			Token    string `json:"token"`
		}
		if json.Unmarshal(line, &announced) != nil || announced.Endpoint == "" || announced.Token == "" {
			t.Fatal("real node announced no endpoint")
		}
		p.nodeEndpoint, p.nodeToken = announced.Endpoint, announced.Token
	case <-finished:
		t.Fatalf("real node exited before announcing its endpoint: %v\nnode log:\n%s", processErr, logs.text())
	case <-ctx.Done():
		t.Fatalf("real node startup exceeded its deadline: %v\nnode log:\n%s", ctx.Err(), logs.text())
	}
}

func (p *ProductionSandbox) Stop(t *testing.T) {
	t.Helper()
	p.stop(t)
}

func (p *ProductionSandbox) connection(t *testing.T, ctx context.Context) nodes.Connected {
	t.Helper()
	for {
		select {
		case connected := <-p.Hub.Connections:
			if p.NodeID == "" || connected.Record.ID == p.NodeID {
				return connected
			}
		case <-p.exited:
			t.Fatal("node exited before hub reconciliation completed")
		case <-ctx.Done():
			t.Fatal("hub did not observe a reconciled node connection")
		}
	}
}

// diagnostics is what the runtime and the guest have to say about this topic's
// VM, for a failure the node's own log can only report as a phase that did not
// finish — a stop the runtime would not confirm reads the same way whatever the
// guest did with it.
func (p *ProductionSandbox) diagnostics() string {
	name, err := vm.SandboxName(p.TopicID, p.Generation)
	if err != nil {
		return fmt.Sprintf("no sandbox name for topic %s generation %d: %v", p.TopicID, p.Generation, err)
	}
	return vm.SandboxDiagnostics(p.logRoot, name)
}

func (p *ProductionSandbox) waitOperation(t *testing.T, ctx context.Context, operation string) {
	t.Helper()
	for {
		select {
		case report := <-p.Hub.Progress:
			if report.TopicID != p.TopicID || report.OperationID != operation {
				continue
			}
			if report.Status != protocol.OperationSucceeded {
				t.Fatalf("production preparation/restart failed in phase %s: %s\n%s\n%s", report.Phase, p.logs.text(), p.Hub.lifecycleDiagnostics(ctx, p.TopicID, operation, p.redactions), p.diagnostics())
			}
			return
		case <-p.exited:
			t.Fatalf("node exited during production preparation: %s\n%s\n%s", p.logs.text(), p.Hub.lifecycleDiagnostics(ctx, p.TopicID, operation, p.redactions), p.diagnostics())
		case <-ctx.Done():
			t.Fatalf("production lifecycle did not complete: %s\n%s\n%s", p.logs.text(), p.Hub.lifecycleDiagnostics(ctx, p.TopicID, operation, p.redactions), p.diagnostics())
		}
	}
}

func (p *ProductionSandbox) Attach(t *testing.T, ctx context.Context) {
	t.Helper()
	if p.Sandbox != nil {
		if err := p.Sandbox.Detach(ctx); err != nil {
			t.Fatal(err)
		}
	}
	name, err := vm.SandboxName(p.TopicID, p.Generation)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := microsandbox.GetSandbox(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	p.Sandbox, err = handle.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	home, err := vm.NewShell(p.Sandbox).Home(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p.WorkDir = path.Join(home, filepath.Base(p.checkout))
}

func (p *ProductionSandbox) Run(t *testing.T, ctx context.Context, script string) string {
	t.Helper()
	stdout, stderr, code, err := vm.NewShell(p.Sandbox).Run(ctx, script, p.WorkDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		t.Fatalf("production guest command exited %d: %s", code, stderr)
	}
	return strings.TrimSpace(stdout)
}

func (p *ProductionSandbox) Application(t *testing.T) sshkeys.Application {
	t.Helper()
	state, err := p.Hub.Store.TopicSSHState(t.Context(), p.TopicID)
	if err != nil || state.Applied == nil || state.Applied.Binding.Epoch != state.Epoch {
		t.Fatal("production node did not apply an eligible SSH snapshot")
	}
	return *state.Applied
}

func (p *ProductionSandbox) Reconnect(t *testing.T, ctx context.Context) {
	t.Helper()
	p.Hub.Nodes.Disconnect(p.NodeID)
	p.connection(t, ctx)
}

func (p *ProductionSandbox) RestartNode(t *testing.T, ctx context.Context, expectSSH bool) {
	t.Helper()
	// Drain previous readiness events before waiting for the new node's bridge.
	for {
		select {
		case <-p.Hub.SSHReady:
			continue
		case <-p.Hub.SSHFailed:
			continue
		default:
			goto drained
		}
	}
drained:
	p.Stop(t)
	p.start(t, ctx, "")
	p.connection(t, ctx)
	events := p.Hub.SSHReady
	if !expectSSH {
		events = p.Hub.SSHFailed
	}
	for {
		select {
		case topic := <-events:
			if topic == p.TopicID {
				p.Attach(t, ctx)
				return
			}
		case <-ctx.Done():
			t.Fatal("reattached node did not report the expected SSH binding outcome")
		}
	}
}

func (p *ProductionSandbox) RestartVM(t *testing.T, ctx context.Context) {
	t.Helper()
	snapshot, found, err := p.Hub.Store.Lifecycle(ctx, p.TopicID)
	if err != nil || !found {
		t.Fatal("missing production lifecycle")
	}
	body, err := json.Marshal(api.ResetTopicRequest{Mode: "soft", ExpectedRevision: snapshot.Revision})
	if err != nil {
		t.Fatal(err)
	}
	// Certain delivery returns no content; 202 is reserved for uncertain custody.
	// Read the durable operation through the same lifecycle route the hub UI uses.
	p.Hub.Request(t, ctx, http.MethodPost, "/api/topics/"+p.TopicID+"/reset", body, http.StatusNoContent)
	var lifecycle protocol.TopicLifecycle
	if err := json.Unmarshal(p.Hub.Request(t, ctx, http.MethodGet, "/api/topics/"+p.TopicID+"/lifecycle", nil, http.StatusOK), &lifecycle); err != nil {
		t.Fatal(err)
	}
	if lifecycle.Operation == nil || lifecycle.Operation.ID == "" || lifecycle.Revision <= snapshot.Revision || (snapshot.Op != nil && lifecycle.Operation.ID == snapshot.Op.ID) {
		t.Fatal("restart did not create a new durable operation")
	}
	p.waitOperation(t, ctx, lifecycle.Operation.ID)
	p.Generation = lifecycle.Generation
	p.Attach(t, ctx)
}

// KillAndRestartVM loses the real runtime transport without a terminal cleanup
// acknowledgment. The node and its stale SDK handle remain alive throughout.
func (p *ProductionSandbox) KillAndRestartVM(t *testing.T, ctx context.Context) {
	t.Helper()
	if p.sshCleanupUnknown() {
		t.Fatal("runtime loss requires a bridge with no prior unknown-cleanup diagnostic")
	}
	name, err := vm.SandboxName(p.TopicID, p.Generation)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := microsandbox.GetSandbox(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if handle.Status() != microsandbox.SandboxStatusRunning {
		t.Fatal("runtime loss requires a running production VM")
	}
	// Drop only the test's observer before starting this name in its SDK again.
	// The separate node process retains its stale non-owning connection handle.
	if err := p.Sandbox.Detach(ctx); err != nil {
		t.Fatalf("detach test VM observer: %v", err)
	}
	p.Sandbox = nil
	// Kill sends SIGKILL to the runtime and proves process exit. Graceful Stop
	// may send a terminal failure acknowledgment and cannot exercise lost cleanup.
	if err := handle.Kill(ctx); err != nil {
		t.Fatalf("force-kill production VM runtime: %v\n%s", err, vm.SandboxDiagnostics(p.logRoot, name))
	}
	stopped, err := microsandbox.GetSandbox(ctx, name)
	if err != nil || stopped.Status() != microsandbox.SandboxStatusStopped {
		t.Fatalf("force-killed runtime did not reach stopped state: %v", err)
	}
	// Require the lost acknowledgment from the original runtime before any
	// replacement can affect the node's stale bridge or its cleanup outcome.
	p.WaitSSHCleanupUnknown(t, ctx)
	t.Log("force-killed runtime stopped; original SSH bridge cleanup is unknown")
	restarted, err := handle.StartDetached(ctx)
	if err != nil {
		t.Fatalf("external VM start: %v\n%s", err, vm.SandboxDiagnostics(p.logRoot, name))
	}
	// Nothing waits for the guest here. The node's next act is to stop this VM
	// moments after it started, which is the runtime's to deliver and the fork
	// release's to prove (its init and poweroff work).
	//
	// Release the test's detached connection before production replaces this
	// name. Never refresh the separate node process's old connection handle.
	if err := restarted.Detach(ctx); err != nil {
		t.Fatalf("detach external VM starter: %v", err)
	}
	p.Attach(t, ctx)
}

// WaitSSHCleanupUnknown observes completed asynchronous bridge cleanup, not just
// a changed boot or a failed command. A lost terminal acknowledgment is the
// precondition that used to make the production soft reset fail permanently.
func (p *ProductionSandbox) WaitSSHCleanupUnknown(t *testing.T, ctx context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	for {
		if p.sshCleanupUnknown() {
			return
		}
		select {
		case <-p.logs.changed:
		case <-p.exited:
			t.Fatalf("node exited before unknown SSH cleanup was observed:\n%s", p.logs.text())
		case <-ctx.Done():
			t.Fatalf("runtime transport loss produced no unknown SSH cleanup diagnostic for %s:\n%s", p, p.logs.text())
		}
	}
}

func (p *ProductionSandbox) sshCleanupUnknown() bool {
	identity := "identity=" + protocol.TopicResourceIdentity(p.TopicID, p.Generation) + " "
	for line := range strings.SplitSeq(p.logs.text(), "\n") {
		if strings.Contains(line, "SSH agent cleanup failed") && strings.Contains(line, identity) && strings.Contains(line, "guest TCP remote cleanup UNKNOWN:") {
			return true
		}
	}
	return false
}

func (p *ProductionSandbox) String() string {
	return fmt.Sprintf("topic %s generation %d", p.TopicID, p.Generation)
}

type processLog struct {
	mu         sync.Mutex
	data       []byte
	redactions []string
	changed    chan struct{}
}

func (l *processLog) Write(data []byte) (int, error) {
	const limit = 8192
	l.mu.Lock()
	defer l.mu.Unlock()
	size := len(data)
	if len(data) >= limit {
		l.data = append(l.data[:0], data[len(data)-limit:]...)
	} else {
		if len(l.data)+len(data) > limit {
			l.data = l.data[len(l.data)+len(data)-limit:]
		}
		l.data = append(l.data, data...)
	}
	select {
	case l.changed <- struct{}{}:
	default:
		// A pending notification already tells the reader to inspect the log.
	}
	return size, nil
}

func (l *processLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	text := string(l.data)
	for _, secret := range l.redactions {
		text = strings.ReplaceAll(text, secret, "[redacted]")
	}
	return text
}

type AgentSession struct {
	handle *microsandbox.ExecHandle
	input  io.WriteCloser
	closed bool
}

func (p *ProductionSandbox) AgentSession(t *testing.T, ctx context.Context, keyID string) *AgentSession {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "ssh-session-client")
	build := exec.CommandContext(ctx, "devbox", "run", "--", "env", "CGO_ENABLED=0", "GOOS=linux", "go", "build", "-o", binary, "./e2e/ssh/testdata/sessionclient")
	build.Dir, build.Env = Root(t), processEnvironment()
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build keyless CI test client: %v\n%s", err, output)
	}
	const guestBinary = "/tmp/ssh-session-client"
	if err := p.Sandbox.FS().CopyFromHost(ctx, binary, guestBinary); err != nil {
		t.Fatal(err)
	}
	permission, err := p.Sandbox.Shell(ctx, "chmod 755 "+guestBinary, microsandbox.WithExecUser("0"))
	if err != nil {
		t.Fatal(err)
	}
	if permission.ExitCode() != 0 {
		t.Fatal("test client is not executable")
	}
	handle, err := p.Sandbox.ExecStream(ctx, guestBinary, []string{vm.SSHConfigDir + "/" + keyID + ".pub"}, microsandbox.WithExecTTY(false), microsandbox.WithExecStdinPipe(), microsandbox.WithExecEnv(map[string]string{"SSH_AUTH_SOCK": vm.SSHSocket}))
	if err != nil {
		t.Fatal(err)
	}
	session := &AgentSession{handle: handle, input: handle.TakeStdin()}
	if session.input == nil {
		t.Fatal("test client has no control pipe")
	}
	t.Cleanup(func() { session.Close(t) })
	if session.line(t, ctx) != "client-ready" {
		t.Fatal("test client did not establish its persistent Unix connection")
	}
	return session
}

func (s *AgentSession) line(t *testing.T, ctx context.Context) string {
	t.Helper()
	var line strings.Builder
	for !strings.Contains(line.String(), "\n") {
		event, err := s.handle.Recv(ctx)
		if err != nil {
			t.Fatal(err)
		}
		switch event.Kind {
		case microsandbox.ExecEventStarted:
		case microsandbox.ExecEventStdout:
			if line.Len()+len(event.Data) > 64 {
				t.Fatal("test client exceeded its metadata bound")
			}
			line.Write(event.Data)
		default:
			t.Fatalf("test client terminated before its outcome: %v", event.Kind)
		}
	}
	return strings.TrimSpace(line.String())
}

func (s *AgentSession) Command(t *testing.T, ctx context.Context, command, want string) {
	t.Helper()
	if _, err := io.WriteString(s.input, command+"\n"); err != nil {
		t.Fatal(err)
	}
	if got := s.line(t, ctx); got != want {
		t.Fatalf("persistent agent %s = %q, want %q", command, got, want)
	}
}

func (s *AgentSession) Close(t *testing.T) {
	t.Helper()
	if s.closed {
		return
	}
	s.closed = true
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	if _, err := io.WriteString(s.input, "stop\n"); err != nil {
		t.Error(err)
	}
	if err := s.input.Close(); err != nil {
		t.Error(err)
	}
	code, err := s.handle.Wait(ctx)
	if err != nil || code != 0 {
		t.Error("persistent agent test client did not exit normally")
	}
	if err := s.handle.Close(); err != nil {
		t.Error(err)
	}
}
