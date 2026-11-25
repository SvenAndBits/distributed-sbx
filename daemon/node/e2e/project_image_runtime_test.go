//go:build sandboxvm

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/dockerbuild"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/guestshell"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/projectimage"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/protocol"
	"github.com/SvenAndBits/distributed-sbx/setup"
	"github.com/SvenAndBits/distributed-sbx/sshkeys"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// Published packaging/sandbox-image output, 2.2.0, covering amd64 and arm64.
// The current guest layer is mounted separately by Manager, not inherited from
// this published node release. Keep any update to this userland pin explicit.
const projectBootBase = "ghcr.io/svenandbits/distributed-sandbox:2.2.0"

func TestProjectImagePreparationBootsExportedDigest(t *testing.T) {
	if projectImageTestProcess(t) {
		return
	}
	user, token := os.Getenv("DISTRIBUTED_GHCR_USER_NAME"), os.Getenv("DISTRIBUTED_GHCR_PAT")
	// Dependency validation: anonymous pulls do not prove CI's credential path.
	if user == "" || token == "" {
		t.Fatal("DISTRIBUTED_GHCR_USER_NAME and DISTRIBUTED_GHCR_PAT are required for the project-image boot proof")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()
	root, state := t.TempDir(), t.TempDir()
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(value), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	// A real local origin avoids a GitHub/model dependency. vm.Prepare still
	// performs the clone and guest setup using this image's own Git binary.
	write("README", "project-image boot fixture\n")
	git("init", "--initial-branch=main")
	git("add", "README")
	git("-c", "user.name=fixture", "-c", "user.email=fixture@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture")
	git("clone", "--bare", "--no-hardlinks", ".", "origin.git")
	id := time.Now().UnixNano()
	project := protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: fmt.Sprintf("fixture/export-boot-%d", id), UpstreamID: &id}
	source := &protocol.RepositorySource{SSHCloneURL: "git@github.com:" + project.Namespace + ".git", HTTPSCloneURL: "https://github.com/" + project.Namespace + ".git"}
	key, err := project.BuilderKey()
	if err != nil {
		t.Fatal(err)
	}
	b, err := projectimage.New(dockerbuild.Builder{StateDir: state}, filepath.Join(state, "staging"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Minute)
		defer stop()
		if err := (&dockerbuild.Builder{Project: key, StateDir: state}).Remove(cleanup); err != nil {
			t.Error(err)
		}
	})
	auth := func(context.Context) ([]dockerbuild.Auth, error) {
		return []dockerbuild.Auth{{Host: "ghcr.io", Username: user, Token: token}}, nil
	}
	write("Dockerfile", "FROM "+projectBootBase+"\n")
	// Resolve the registry pin inside the isolated docker-container builder
	// before the A/B body. A host-only vm-suite tag cannot establish this.
	if _, err := b.Digest(ctx, projectimage.Request{Project: key, Checkout: root, Dockerfile: "Dockerfile", AuthSource: auth, Progress: func(line string) { t.Log(line) }}); err != nil {
		t.Fatalf("resolve published boot base in the owned builder: %v", err)
	}
	write("Dockerfile", "FROM "+projectBootBase+"\nCOPY --chown=1000:1000 origin.git /fixture-origin.git\nCOPY payload /export-payload\n")
	write("payload", "A\n")
	counted := &bootProjectImages{Builder: b, probed: make(chan string, 1), resume: make(chan struct{})}
	var resume sync.Once
	release := func() { resume.Do(func() { close(counted.resume) }) }
	defer release()
	manager := &bootProjectManager{Manager: vm.NewManager(), selected: make(chan string, 2)}
	manager.UseLogRoot(filepath.Join(state, "logs"))
	manager.UseGuestImage(os.Getenv("DISTRIBUTED_GUEST_IMAGE"))
	index := &builtimage.Index{Path: filepath.Join(state, builtimage.FileName)}
	n, err := node.New(node.Config{ID: "nod_export_boot", Endpoint: "http://127.0.0.1:1", Env: []string{"PATH=" + os.Getenv("PATH")}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	var topics []string
	t.Cleanup(func() {
		release()
		if err := n.Close(); err != nil {
			t.Error(err)
		}
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Minute)
		defer stop()
		for _, topic := range topics {
			if err := manager.Delete(cleanup, topic, 1); err != nil {
				t.Error(err)
			}
			if err := index.Release(cleanup, topic, func(ref string) error { return manager.RemoveImage(cleanup, ref, true) }); err != nil {
				t.Error(err)
			}
		}
	})
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandbox(manager, catalog, func(context.Context, string) (node.CloneCredential, error) {
		return node.CloneCredential{Present: true, Token: "local-origin-placeholder", Project: project, Repo: project.Namespace, Source: source}, nil
	}, func(_ context.Context, _, _, host string, _ bool) (node.RegistryCredential, error) {
		if host != "ghcr.io" {
			return node.RegistryCredential{}, fmt.Errorf("unexpected registry %s", host)
		}
		return node.RegistryCredential{Present: true, Username: user, Token: token}, nil
	})
	n.UseProjectImages(counted)
	n.UseBuiltImages(index)
	n.UseSandboxDiagnostics(func(context.Context) (protocol.SandboxDiagnostics, error) {
		return protocol.SandboxDiagnostics{LogLevel: protocol.SandboxLogInfo}, nil
	})
	n.UseSandboxPreparations(&sandbox.PreparedStore{Dir: filepath.Join(state, "prepared")})
	n.UseOperationOutput(&oplog.Store{Dir: filepath.Join(state, "output")})
	ledger := &node.AcceptanceStore{Dir: filepath.Join(state, "custody")}
	terminal := make(chan protocol.LifecycleProgressReport, 2)
	n.UseLifecycleCustody(ledger, func(report protocol.LifecycleProgressReport) {
		if report.Status == protocol.OperationSucceeded || report.Status == protocol.OperationFailed {
			terminal <- report
		}
	})
	n.UseSSH(bootSSHAuthority{ledger: ledger, project: project})
	raw := []byte("harnesses: [claude-code]\ncpus: 1\nmemory: 1024\nbuild:\n  dockerfile: Dockerfile\n")
	hash, err := sandbox.RuntimeConfigHash(raw)
	if err != nil {
		t.Fatal(err)
	}
	accept := func(topic string) {
		t.Helper()
		topics = append(topics, topic)
		if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{TopicID: topic, OperationID: "opn_" + topic, Kind: protocol.OperationPrepare, Generation: 1, Project: project, Source: source, Repo: project.Namespace, Dir: root, ProfileHash: "fixture", EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: raw, RuntimeConfigHash: hash}}); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(topic string) protocol.LifecycleProgressReport {
		t.Helper()
		select {
		case result := <-terminal:
			if result.TopicID != topic || result.Status != protocol.OperationSucceeded {
				prep, _ := n.TopicPreparation(topic)
				t.Fatalf("node preparation: %s; %+v", projectImageReport(t, result), prep)
			}
			return result
		case <-ctx.Done():
			prep, _ := n.TopicPreparation(topic)
			t.Fatalf("node preparation did not finish: %v; %+v", ctx.Err(), prep)
			return protocol.LifecycleProgressReport{}
		}
	}
	const first, second = "tpc_export_boot_a", "tpc_export_boot_b"
	accept(first)
	var probe string
	select {
	case probe = <-counted.probed:
	case failed := <-terminal:
		t.Fatalf("node preparation finished before its real probe: %s", projectImageReport(t, failed))
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if !strings.HasPrefix(probe, "sha256:") {
		t.Fatalf("real probe returned %q", probe)
	}
	write("payload", "B\n")
	release()
	result := wait(first)
	counts := counted.snapshot()
	if counts.exports != 1 || counts.imports != 1 || counts.exported == probe || !strings.HasPrefix(counts.exported, "sha256:") {
		t.Fatalf("probe %s; real archive transfers: %+v", probe, counts)
	}
	ref := vm.BuiltImageRef(counts.exported)
	if result.Digest != counts.exported || counts.importRef != ref {
		t.Fatalf("node selected %s, importer selected %s, exported %s", result.Digest, counts.importRef, counts.exported)
	}
	assertGuest := func(topic string) {
		t.Helper()
		select {
		case selected := <-manager.selected:
			if selected != ref {
				t.Fatalf("node passed %s to VM manager, want %s", selected, ref)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		sb, err := manager.Sandbox(topic, 1)
		if err != nil {
			t.Fatal(err)
		}
		out, err := sb.Shell(ctx, "cat /export-payload")
		if err != nil || out.ExitCode() != 0 || out.Stdout() != "B\n" {
			t.Fatalf("guest did not boot B's payload: %v; %+v", err, out)
		}
	}
	assertGuest(first)
	// A second unchanged node preparation must discover the verified hit.
	// Both small guests remain owned until Node.Close joins their SSH bridges.
	accept(second)
	if again := wait(second); again.Digest != counts.exported {
		t.Fatalf("unchanged preparation selected %s, want %s", again.Digest, counts.exported)
	}
	if after := counted.snapshot(); after != counts {
		t.Fatalf("unchanged node preparation transferred an archive: before %+v, after %+v", counts, after)
	}
	assertGuest(second)
	data, err := os.ReadFile(index.Path)
	if err != nil {
		t.Fatal(err)
	}
	var held struct{ Digests map[string]builtimage.Entry }
	if err := json.Unmarshal(data, &held); err != nil {
		t.Fatal(err)
	}
	entry := held.Digests[counts.exported]
	if _, wrong := held.Digests[probe]; wrong || len(held.Digests) != 1 || entry.Ref != ref || !slices.Equal(entry.Topics, []string{first, second}) {
		t.Fatalf("node claimed probe A instead of exported B: %s", data)
	}
}

func projectImageReport(t *testing.T, report protocol.LifecycleProgressReport) string {
	t.Helper()
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// The native SDK caches its backend/home at first use. Changing MSB_HOME in
// this package's already-initialized process would split CLI imports from SDK
// inspection and VM creation. A fresh process owns one root for its lifetime,
// exactly as the production node does. Initializing the parent deliberately
// makes the regression independent of which other runtime test ran first.
func projectImageTestProcess(t *testing.T) bool {
	t.Helper()
	const childEnv = "DISTRIBUTED_PROJECT_IMAGE_TEST_CHILD"
	if os.Getenv(childEnv) == t.Name() {
		sandboxtest.Require(t)
		return false
	}
	sandboxtest.Require(t)
	if _, err := microsandbox.DefaultBackendInfo(); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), executable, "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.timeout=25m", "-test.v")
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case childEnv, setup.DataDirEnv, setup.RuntimeHomeEnv:
			continue // The child owns a new data root before any SDK operation.
		}
		command.Env = append(command.Env, entry)
	}
	command.Env = append(command.Env, childEnv+"="+t.Name(), setup.DataDirEnv+"="+sandboxtest.ShortDir(t))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated project-image test: %v\n%s", err, output)
	}
	t.Logf("%s", output)
	return true
}

// CLI import and SDK inspection must share the child process's root even
// after the parent initialized its native backend in another home. This real
// Docker/runtime boundary needs no private registry or VM boot.
func TestProjectImageImportAndInspectionUseTheSameRuntimeHome(t *testing.T) {
	if projectImageTestProcess(t) {
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	root, state := t.TempDir(), t.TempDir()
	for name, value := range map[string]string{"Dockerfile": "FROM scratch\nCOPY payload /payload\n", "payload": "runtime-home regression\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	project := fmt.Sprintf("runtime-home-%d", os.Getpid())
	builder, err := projectimage.New(dockerbuild.Builder{StateDir: state}, filepath.Join(state, "staging"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), time.Minute)
		defer stop()
		if err := (&dockerbuild.Builder{Project: project, StateDir: state}).Remove(cleanup); err != nil {
			t.Error(err)
		}
	})
	archive, err := builder.Export(ctx, projectimage.Request{Project: project, Checkout: root, Dockerfile: "Dockerfile"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := archive.Close(); err != nil {
			t.Error(err)
		}
	})
	ref := vm.BuiltImageRef(archive.Digest)
	manager := vm.NewManager()
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), time.Minute)
		defer stop()
		if err := manager.RemoveImage(cleanup, ref, true); err != nil {
			t.Error(err)
		}
	})
	if err := builder.Import(ctx, ref, archive.Path, nil); err != nil {
		t.Fatal(err)
	}
	if digest, err := manager.ImageDigest(ctx, ref); err != nil || digest != archive.Digest {
		t.Fatalf("CLI imported %s, SDK inspected %q: %v", archive.Digest, digest, err)
	}
}

type bootTransfers struct {
	exports, imports    int
	exported, importRef string
}

type bootProjectImages struct {
	*projectimage.Builder
	mu     sync.Mutex
	counts bootTransfers
	probed chan string
	resume chan struct{}
	once   sync.Once
}

func (b *bootProjectImages) Digest(ctx context.Context, request projectimage.Request) (string, error) {
	digest, err := b.Builder.Digest(ctx, request)
	if err != nil {
		return "", err
	}
	var barrierErr error
	b.once.Do(func() {
		b.probed <- digest
		select {
		case <-b.resume:
		case <-ctx.Done():
			barrierErr = ctx.Err()
		}
	})
	return digest, barrierErr
}

func (b *bootProjectImages) Export(ctx context.Context, request projectimage.Request) (*projectimage.Archive, error) {
	b.mu.Lock()
	b.counts.exports++
	b.mu.Unlock()
	archive, err := b.Builder.Export(ctx, request)
	if err == nil {
		b.mu.Lock()
		b.counts.exported = archive.Digest
		b.mu.Unlock()
	}
	return archive, err
}

func (b *bootProjectImages) Import(ctx context.Context, ref, path string, progress func(string)) error {
	b.mu.Lock()
	b.counts.imports++
	b.counts.importRef = ref
	b.mu.Unlock()
	return b.Builder.Import(ctx, ref, path, progress)
}

func (b *bootProjectImages) snapshot() bootTransfers {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.counts
}

// Test-local command adapter: Manager and vm.Prepare perform every runtime
// and guest operation. Only the clone URL selects our baked Git origin instead
// of a network repository. No terminal is opened.
type bootProjectManager struct {
	*vm.Manager
	selected chan string
}

func (m *bootProjectManager) Prepare(ctx context.Context, topic string, generation uint64, cfg *sandbox.Config, checkout, token string, before vm.BeforeSetup, registry *vm.RegistryAuth, oauth []sandbox.OAuthGrant, service *sandbox.StaticService, static []*vm.StaticSecret, level protocol.SandboxLogLevel, _ bool, report vm.ProgressFunc) error {
	m.selected <- cfg.ResolvedImage
	_, secret, grant, err := vm.ProjectCloneSecrets(cfg, token, service)
	if err != nil {
		return err
	}
	if err := m.Create(ctx, topic, generation, cfg, checkout, oauth, registry, secret, grant, static, level); err != nil {
		return err
	}
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return err
	}
	if err := before(ctx); err != nil {
		return err
	}
	env, err := vm.TopicGuestEnv(topic, cfg, checkout)
	if err != nil {
		return err
	}
	err = vm.Prepare(ctx, sb, cfg, vm.Source{RepoURL: "file://localhost/fixture-origin.git", Placeholder: secret.Placeholder(), WorkDir: filepath.Base(checkout), Env: vm.ManagedSSHEnv(env)}, oauth, false, false, report)
	return err
}

func (*bootProjectManager) SoftReset(context.Context, string, uint64, *sandbox.Config, string, string, vm.BeforeSetup, []sandbox.OAuthGrant, *sandbox.StaticService, []*vm.StaticSecret, protocol.SandboxLogLevel, bool, vm.ProgressFunc) error {
	return errors.New("project-image boot fixture does not request soft reset")
}

func (*bootProjectManager) GuestArgv(string, uint64, []string, string, string, map[string]string) ([]string, bool) {
	return nil, false
}

func (m *bootProjectManager) Sandboxed(topic string, generation uint64) bool {
	_, err := m.Sandbox(topic, generation)
	return err == nil
}

func (m *bootProjectManager) GuestFiles(topic string, generation uint64) (node.GuestFiles, bool) {
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.NewFiles(sb), true
}

func (m *bootProjectManager) GuestShell(topic string, generation uint64) (guestshell.Shell, bool) {
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.NewShell(sb), true
}

func (m *bootProjectManager) GuestRootShell(topic string, generation uint64) (node.RootShell, bool) {
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.NewShell(sb), true
}

// Public-only control-plane snapshot; the actual guest SSH provisioner and
// agent bridge are Manager's. This fixture grants no signing identities.
type bootSSHAuthority struct {
	ledger  *node.AcceptanceStore
	project protocol.ProjectDescriptor
}

func (a bootSSHAuthority) SSHContext(_ context.Context, topic string, generation uint64) (sshkeys.TopicState, error) {
	record, _, err := a.ledger.Read(topic)
	if err != nil {
		return sshkeys.TopicState{}, err
	}
	if record.Current == nil {
		return sshkeys.TopicState{}, errors.New("fixture has no accepted lifecycle command")
	}
	endpoint, _, err := protocol.SSHRepositoryURL(record.Current.Source.SSHCloneURL)
	if err != nil {
		return sshkeys.TopicState{}, err
	}
	app := sshkeys.Application{Binding: sshkeys.Binding{OperationID: record.Current.OperationID, Generation: generation, Epoch: 1, Revision: 1}, Snapshot: sshkeys.Snapshot{Revision: 1, Keys: []sshkeys.Key{}, KnownHosts: sshkeys.BundledKnownHosts(), Source: record.Current.Source, Project: &a.project, RepositoryEndpoint: &endpoint}}
	return sshkeys.TopicState{Epoch: 1, Pending: &app}, nil
}

func (a bootSSHAuthority) ApplySSH(ctx context.Context, topic string, binding sshkeys.Binding) (sshkeys.Application, error) {
	state, err := a.SSHContext(ctx, topic, binding.Generation)
	if err != nil {
		return sshkeys.Application{}, err
	}
	app := *state.Pending
	app.Binding = binding
	return app, nil
}

func (bootSSHAuthority) SSHIdentities(context.Context, string, sshkeys.Binding) ([]sshkeys.Key, error) {
	return []sshkeys.Key{}, nil
}

func (bootSSHAuthority) SignSSH(context.Context, string, sshkeys.Binding, string, []byte, agent.SignatureFlags) (*ssh.Signature, error) {
	return nil, errors.New("project-image fixture grants no signing identities")
}
