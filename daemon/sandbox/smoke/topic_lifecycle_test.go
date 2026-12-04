//go:build sandboxvm

package smoke

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/guestshell"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/instrument"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandboxcap"
	sshproof "github.com/SvenAndBits/distributed-sbx/v2/e2e/ssh"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

const (
	// Reserved registry host: only the test's locally loaded archive can supply it.
	snapshotImage  = "staged.invalid/related-snapshot:proof"
	snapshotBudget = 10 * time.Minute
	// Leave time for private VM cleanup after the proof's operation budget expires.
	snapshotCleanupBudget = 2 * time.Minute
	// The production base and bash-only workload fit in 4 GiB. No Docker runs.
	snapshotRootBytes     = 4 << 30
	snapshotProofChildEnv = "DISTRIBUTED_SNAPSHOT_PROOF_CHILD"
)

// This is scheduled by `make sandbox-smoke`. The model is a real bash
// harness adapter; all hub, reverse-tunnel, node, wrapper and guest
// operations are production code against real dependencies.
func TestProjectSandboxRealLifecycle(t *testing.T) {
	runSnapshotSandboxProcess(t, false)
}

// The same real hub, node and guest fixture proves the topic lifecycle
// without the topic belonging to a project.
func TestAdhocSandboxRealLifecycle(t *testing.T) {
	runSnapshotSandboxProcess(t, true)
}

func runSnapshotSandboxProcess(t *testing.T, adhoc bool) {
	t.Helper()
	if root := os.Getenv(snapshotProofChildEnv); root != "" {
		// Fixture isolation: the manager, FFI and wrapper must select the same
		// private data root from process startup, not after another test loaded
		// FFI. The parent strips its own MSB_HOME, so only this root can name one.
		if !filepath.IsAbs(root) || os.Getenv(setup.DataDirEnv) != root {
			t.Fatal("snapshot proof child requires its executor-selected data root")
		}
		runSandboxRealLifecycle(t, setup.DataRoot(root), adhoc)
		return
	}
	root, err := os.MkdirTemp("", "rps-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The native runtime may retain its environment after first initialization.
	// A fresh process also isolates this proof from TestSmoke's reset sweep.
	childBudget := snapshotBudget + snapshotCleanupBudget
	ctx, cancel := context.WithTimeout(t.Context(), childBudget)
	defer cancel()
	command := exec.CommandContext(ctx, exe, "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout="+childBudget.String())
	outerRoot, outerSet := os.LookupEnv(setup.DataDirEnv)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name != setup.DataDirEnv && name != setup.RuntimeHomeEnv && name != snapshotProofChildEnv {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, setup.DataDirEnv+"="+root, snapshotProofChildEnv+"="+root)
	out, err := command.CombinedOutput()
	t.Logf("snapshot proof subprocess:\n%s", out)
	if err != nil {
		t.Fatalf("snapshot proof subprocess failed: %v", err)
	}
	if after, set := os.LookupEnv(setup.DataDirEnv); after != outerRoot || set != outerSet {
		t.Fatal("snapshot proof changed the outer smoke data root")
	}
}

func runSandboxRealLifecycle(t *testing.T, root setup.DataRoot, adhoc bool) {
	home := root.Runtime()
	sandboxtest.Require(t)
	ctx, cancel := context.WithTimeout(t.Context(), snapshotBudget)
	defer cancel()
	guestListener, err := vm.ListenHostAlias(ctx)
	if err != nil {
		t.Fatalf("listen for sandbox consumer requests: %v", err)
	}
	t.Cleanup(func() {
		if err := guestListener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})
	guestPort := strconv.Itoa(guestListener.Addr().(*net.TCPAddr).Port)
	guestAllow := net.JoinHostPort(vm.RuntimeHostAlias, guestPort)
	archive := os.Getenv("DISTRIBUTED_SNAPSHOT_IMAGE_ARCHIVE")
	if archive == "" {
		t.Fatal("DISTRIBUTED_SNAPSHOT_IMAGE_ARCHIVE is required; run make sandbox-smoke")
	}
	source := newSnapshotSource(t)
	configureSnapshotTransport(t, source)
	if _, err := microsandbox.Image.Load(ctx, archive, snapshotImage); err != nil {
		t.Fatal("load snapshot smoke image:", err)
	}
	hub := sshproof.NewHub(t)
	hub.API.GithubAPI, hub.API.GithubWeb = source.url, source.url
	hub.API.Client = source.client
	storage, err := hub.Store.SandboxStorageDefaults(ctx)
	if err != nil {
		t.Fatal(err)
	}
	storage.Capacities.RootBytes = snapshotRootBytes
	if err := hub.Store.SetSandboxStorageDefaults(ctx, storage); err != nil {
		t.Fatal(err)
	}
	hub.Request(t, ctx, http.MethodPut, "/api/github", []byte(`{"token":"`+snapshotToken+`"}`), http.StatusOK)
	projectDir := t.TempDir()
	main := filepath.Join(projectDir, projectidentity.InstanceFolder(source.url), "owner", "main")
	if err := os.MkdirAll(filepath.Dir(main), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(source.main, main); err != nil {
		t.Fatal(err)
	}
	checkouts := &projects.Checkout{Dir: projectDir}
	mainID := int64(100)
	mainProject, err := hub.Store.ResolveProject(ctx, protocol.ProjectDescriptor{Provider: "github", Instance: source.url, Namespace: "owner/main", UpstreamID: &mainID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Store.SetProjectCredential(ctx, cloneToken, store.ProjectCredentialMeta{ProjectID: mainProject.ProjectID, Login: "owner", Last4: "fixture", Read: true, Valid: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(main, ".distributed"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A project-owned fixture key on the default image, which declares no
	// harness and so brokers no login. No model endpoint is called, and no
	// operator provider account is read.
	if err := os.WriteFile(filepath.Join(main, ".distributed", "proof.env"), []byte("ANTHROPIC_API_KEY=snapshot-proof-no-model-service\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("image: %s\ncpus: 2\nmemory: 1024\nsecrets:\n  sources: [.distributed/proof.env]\n  allow:\n    ANTHROPIC_API_KEY: [api.anthropic.com]\nnetwork:\n  allow:\n    - %s\n    - %s\n    - %s\n", snapshotImage, strings.TrimPrefix(source.url, "https://"), strings.TrimPrefix(source.guestURL, "http://"), guestAllow)
	if adhoc {
		config = fmt.Sprintf("image: %s\ncpus: 2\nmemory: 1024\nenv:\n  vars: {ADHOC_CONFIG_REVISION: first}\nnetwork:\n  allow: [%s, %s, %s]\n", snapshotImage, strings.TrimPrefix(source.url, "https://"), strings.TrimPrefix(source.guestURL, "http://"), guestAllow)
		if _, err := hub.Store.PutAdhocSandboxConfig(ctx, store.AdhocSandboxConfig{YAML: config}); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.WriteFile(filepath.Join(main, ".distributed", "sandbox.yaml"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manager := &snapshotManager{Manager: vm.NewManager(), binary: buildNode(t, ctx), runtime: wrapperRuntime(t)}
	// What Require pointed the SDK at, against the home the wrapper is handed.
	if sdkHome := os.Getenv(setup.RuntimeHomeEnv); sdkHome != home || manager.runtime.Home != home {
		t.Fatalf("SDK runtime home %q and wrapper runtime home %q differ from private home %q", sdkHome, manager.runtime.Home, home)
	}
	image, err := sandboxtest.UseGuestImage()
	if err != nil {
		t.Fatal(err)
	}
	manager.UseGuestImage(image)
	manager.UseLogRoot(sandboxtest.LogRoot(t))
	if err := manager.OpenManagedStorage(ctx, filepath.Join(home, "distributed-storage")); err != nil {
		t.Fatal(err)
	}
	var topicID string
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if topicID != "" {
			if err := manager.Delete(cleanup, topicID, 1); err != nil {
				t.Error(err)
			}
		}
		if err := manager.Detach(cleanup); err != nil {
			t.Error(err)
		}
	})
	up := &tunnel.Uplink{}
	control := hublink.NewControl(up)
	lifecycleReporter := hublink.NewLifecycleReporter(ctx, control, up, slog.Default())
	t.Cleanup(lifecycleReporter.Close)
	n, err := node.New(node.Config{ID: "nod_snapshot_smoke", Endpoint: "http://127.0.0.1:" + guestPort, Env: os.Environ(), Cols: 120, Rows: 40})
	if err != nil {
		t.Fatal(err)
	}
	n.UseGuestEndpoint("http://" + guestAllow)
	t.Cleanup(func() {
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	state := t.TempDir()
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(state, "lifecycle")}, lifecycleReporter.Report)
	n.UseSandboxPreparations(&sandbox.PreparedStore{Dir: filepath.Join(state, "prepared")})
	n.UseOperationOutput(&oplog.Store{Dir: filepath.Join(state, "output")})
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandbox(manager, catalog, snapshotCloneCredentials(t, up), snapshotRegistryCredentials(t, up))
	if adhoc {
		// The real broker starts with an empty private account home. The bash
		// workload makes no provider request and needs no operator credentials.
		grants, err := oauthgrant.NewStore(catalog, t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		sentinels, err := oauthgrant.NewSentinelStore(state)
		if err != nil {
			t.Fatal(err)
		}
		minted, err := oauthgrant.NewMintStore(state)
		if err != nil {
			t.Fatal(err)
		}
		socket := filepath.Join(string(root), oauthgrant.SocketName)
		broker, err := oauthgrant.Listen(ctx, socket, grants, sentinels, minted)
		if err != nil {
			t.Fatal(err)
		}
		brokerDone := make(chan error, 1)
		go func() { brokerDone <- broker.Serve(ctx) }()
		t.Cleanup(func() {
			if err := broker.Close(); err != nil {
				t.Error(err)
			}
			if err := <-brokerDone; err != nil {
				t.Error(err)
			}
		})
		n.UseSandboxOAuth(sentinels, socket, grants, minted)
	}
	n.UseSandboxDiagnostics(snapshotDiagnostics(t, up))
	// Instrumentation is turned on at the hub and reaches the node through the
	// same tunnel fetch; the recorder samples the real VM's runtime process.
	if err := hub.Store.SetSandboxInstrumentation(ctx, true); err != nil {
		t.Fatal(err)
	}
	recorder, err := instrument.New(root.Instrumentation(), root.Runtime(), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandboxInstrumentation(recorder)
	recording, stopRecording := context.WithCancel(ctx)
	recorded := make(chan struct{})
	go func() {
		defer close(recorded)
		recorder.Run(recording)
	}()
	// Registered after state's TempDir, so it runs first: the recorder has
	// stopped writing before the directory is removed.
	t.Cleanup(func() { stopRecording(); <-recorded })
	n.UseProjects(checkouts)
	n.UseSSH(control)
	n.UseMCP(control.MCP)
	if err := n.UseSandboxStoragePersistence(control.ReportSandboxStorage); err != nil {
		t.Fatal(err)
	}
	runtime, err := setup.LocateRuntime()
	if err != nil {
		t.Fatal(err)
	}
	probe := sandboxcap.Probe{Compiled: true, Runtime: runtime, FFIPath: os.Getenv("MICROSANDBOX_FFI_PATH"), GuestImage: image}
	capability := probe.Report()
	if !capability.Healthy {
		t.Fatalf("real sandbox capability: %+v", capability)
	}
	n.UseSandboxCapability(probe.Report)
	consumer := &httpapi.Server{Node: n, Token: "snapshot-node-token", Projects: checkouts}
	guestServer := &http.Server{Handler: consumer.GuestHandler(), ReadHeaderTimeout: 30 * time.Second}
	go func() {
		if err := guestServer.Serve(guestListener); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	}()
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := guestServer.Shutdown(cleanup); err != nil {
			t.Error(err)
		}
	})
	server := httptest.NewServer(consumer.Handler())
	t.Cleanup(server.Close)
	ready := make(chan struct{}, 1)
	credentials := filepath.Join(state, "credentials.json")
	link := &hublink.Link{
		Hub: "ws" + strings.TrimPrefix(hub.Server.URL, "http") + nodes.Path, Target: server.Listener.Addr().String(), Token: hub.EnrollmentToken(t, ctx), CredentialPath: credentials, Uplink: up,
		Describe: protocol.EnrollRequest{Name: "snapshot smoke", InstanceID: n.InstanceID(), Token: "snapshot-node-token", Platform: "linux", Version: "test"}, Ready: func(context.Context) { ready <- struct{}{} },
	}
	life, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := link.Run(life); err != nil && life.Err() == nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() { stop(); <-done })
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	credential, err := hublink.LoadCredentials(credentials)
	if err != nil {
		t.Fatal(err)
	}
	n.Adopt(credential.NodeID)
	select {
	case <-hub.Connections:
	case <-ctx.Done():
		t.Fatal("node reconciliation:", ctx.Err())
	}
	off := false
	request := api.CreateTopicRequest{RequestID: "snapshot-smoke", NodeID: credential.NodeID, ProjectID: mainProject.ProjectID, Dir: main, Docker: &off}
	if adhoc {
		request.ProjectID, request.Dir = 0, ""
		request.Docker = nil // The ad-hoc default must be off, even with the hub default on.
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var accepted protocol.TopicCreateAccepted
	if err := json.Unmarshal(hub.Request(t, ctx, http.MethodPost, "/api/topics", body, http.StatusAccepted), &accepted); err != nil {
		t.Fatal(err)
	}
	topicID = accepted.Topic.ID
	if topicID == "" || accepted.Lifecycle.Operation == nil {
		t.Fatal("topic creation did not accept a lifecycle operation")
	}
	if adhoc {
		settings, err := hub.Store.TopicSandboxStorage(ctx, topicID)
		if err != nil || settings.Desired.Enabled {
			t.Fatalf("ad-hoc Docker default = %+v, %v", settings.Desired, err)
		}
	}
	progressTick := time.NewTicker(snapshotPollInterval)
	defer progressTick.Stop()
	for {
		select {
		case <-progressTick.C:
			state, found, err := hub.Store.Lifecycle(ctx, topicID)
			if err != nil || !found {
				t.Fatalf("topic lifecycle: %+v, %v", state, err)
			}
			if state.Op != nil && string(state.Op.Status) == "failed" {
				t.Fatalf("hub rejected preparation: %+v; failure: %+v", state.Op, state.Op.Failure)
			}
			continue
		case progress := <-hub.Progress:
			if progress.TopicID != topicID {
				continue
			}
			if progress.Status != protocol.OperationSucceeded {
				t.Fatalf("preparation failed: %+v", progress)
			}
		case <-ctx.Done():
			t.Fatal("environment preparation:", ctx.Err())
		}
		break
	}
	assertSandboxInstrumented(t, ctx, recorder, protocol.SandboxResourceIdentity(topicID, 1))
	firstCtx, firstCancel := context.WithTimeout(ctx, terminalWait)
	defer firstCancel()
	process := openSnapshotTerminal(t, firstCtx, hub, n, topicID, snapshotScript(source.guestURL, adhoc))
	first := awaitSnapshotProof(t, firstCtx, source, "first", process)
	if adhoc {
		proveClipboardImageInGuest(t, ctx, hub, source, credential.NodeID, topicID, process)
	}
	assertSnapshotMCP(t, ctx, hub, source, manager, topicID, process)
	select {
	case <-process.Exited():
		t.Fatalf("active terminal exited %d", process.ExitCode())
	default:
	}
	if terminals := snapshotTerminals(n, topicID); len(terminals) != 1 {
		t.Fatalf("the terminal list changed: %+v", terminals)
	}
	if adhoc {
		writeSnapshotCommand(t, process, `test "$ADHOC_CONFIG_REVISION" = first; printf retained > "$HOME/adhoc-retained"; callback initial-config`)
		awaitSnapshotProof(t, ctx, source, "initial-config", process)
	}
	writeSnapshotCommand(t, process, "exit 0")
	select {
	case <-process.Exited():
		if process.ExitCode() != 0 {
			t.Fatalf("bash exited %d", process.ExitCode())
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	t.Logf("real sandbox %s: guest bash PID %s kept through the terminal", topicID, first.pid)
	if adhoc {
		proveAdhocRestartAndDelete(t, ctx, hub, n, manager, source, topicID)
		topicID = "" // The operator API has already removed the guest and its topic.
	}
}

func proveClipboardImageInGuest(t *testing.T, ctx context.Context, hub *sshproof.Hub, source *snapshotSource, nodeID, topicID string, process *pty.Process) {
	t.Helper()
	// The node copies binary bytes, not text (this sample includes NUL and non-UTF8 bytes).
	content := []byte("\x89PNG\r\n\x1a\n\x00\xff\x15")
	token, err := hub.Store.CreateOperatorSession(ctx, auth.SessionLifetime)
	if err != nil {
		t.Fatal(err)
	}
	query := url.Values{"topic": {topicID}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		hub.Server.URL+"/api/nodes/"+nodeID+"/files/clipboard-image?"+query.Encode(), bytes.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "image/png")
	res, err := hub.Server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("guest clipboard upload = %s, want 201", res.Status)
	}
	var posted struct{ Path string }
	if err := json.NewDecoder(res.Body).Decode(&posted); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^/tmp/distributed-paste-[a-z0-9]+\.png$`).MatchString(posted.Path) {
		t.Fatalf("guest clipboard path = %q", posted.Path)
	}
	if _, err := os.Lstat(posted.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("guest clipboard path exists on the host or could not be checked: %v", err)
	}
	writeSnapshotCommand(t, process, fmt.Sprintf(
		`image=%q; test "$(id -u)" != 0; test "$(stat -c '%%u:%%g:%%a' "$image")" = "$(id -u):$(id -g):600"; printf '%%s  %%s\n' %x "$image" | sha256sum -c -; rm -- "$image"; callback clipboard-image`,
		posted.Path, sha256.Sum256(content),
	))
	awaitSnapshotProof(t, ctx, source, "clipboard-image", process)
}

// Adapt only the test's bash launch. Creation,
// source preparation, managed storage, placement and wrapper are the production
// implementations. No acquisition or mount synchronization response is stubbed.
type snapshotManager struct {
	*vm.Manager
	binary  string
	runtime vm.WrapperRuntime
}

func (m *snapshotManager) Prepare(ctx context.Context, topic string, generation uint64, cfg *sandbox.Config, checkout, token string, before vm.BeforeSetup, registry *vm.RegistryAuth, oauth []sandbox.OAuthGrant, service *sandbox.StaticService, static []*vm.StaticSecret, level protocol.SandboxLogLevel, hubMCP bool, report vm.ProgressFunc) error {
	if service != nil {
		return errors.New("snapshot fixture unexpectedly received service grants")
	}
	repoURL, secret, grant, err := vm.ProjectCloneSecrets(cfg, token, nil)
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
	if before == nil {
		return errors.New("snapshot fixture requires production pre-setup SSH bootstrap")
	}
	if err := before(ctx); err != nil {
		return err
	}
	declared, err := vm.TopicGuestEnv(topic, cfg, checkout)
	if err != nil {
		return fmt.Errorf("read fixture project environment: %w", err)
	}
	src := vm.Source{RepoURL: repoURL, Env: vm.ManagedSSHEnv(declared)}
	if checkout != "" { // Fixture source: only project topics have a clone destination.
		src.WorkDir = path.Base(checkout)
		src.Placeholder = secret.Placeholder()
	}
	return vm.Prepare(ctx, sb, cfg, src, oauth, vm.OpenCodeWork(cfg.Harnesses), hubMCP, report)
}

func (m *snapshotManager) SoftReset(ctx context.Context, topic string, generation uint64, cfg *sandbox.Config, checkout, token string, before vm.BeforeSetup, oauth []sandbox.OAuthGrant, service *sandbox.StaticService, static []*vm.StaticSecret, level protocol.SandboxLogLevel, hubMCP bool, report vm.ProgressFunc) error {
	// Fixture contract: only the ad-hoc proof restarts, without a checkout or project secrets.
	if checkout != "" || token != "" || service != nil || len(static) != 0 {
		return errors.New("ad-hoc restart received project credentials")
	}
	if before == nil {
		return errors.New("ad-hoc restart requires production SSH bootstrap")
	}
	if err := m.Manager.SoftReset(ctx, topic, generation, cfg, checkout, oauth, nil, nil, nil, level, report); err != nil {
		return err
	}
	if err := before(ctx); err != nil {
		return err
	}
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return err
	}
	return vm.RefreshGuestHarness(ctx, sb, cfg, vm.OpenCodeWork(cfg.Harnesses), hubMCP, report, oauth...)
}

func (m *snapshotManager) Sandboxed(topic string, generation uint64) bool {
	_, err := m.Sandbox(topic, generation)
	return err == nil
}

func (m *snapshotManager) GuestArgv(topic string, generation uint64, argv []string, cwd, endpoint string, declared map[string]string) ([]string, bool) {
	if !m.Sandboxed(topic, generation) {
		return nil, false
	}
	name, err := vm.SandboxName(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.WrapperArgv(m.binary, name, cwd, endpoint, m.runtime, declared, argv), true
}

func (m *snapshotManager) GuestFiles(topic string, generation uint64) (node.GuestFiles, bool) {
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.NewFiles(sb), true
}

func (m *snapshotManager) GuestShell(topic string, generation uint64) (guestshell.Shell, bool) {
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.NewShell(sb), true
}

func (m *snapshotManager) GuestRootShell(topic string, generation uint64) (node.RootShell, bool) {
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.NewShell(sb), true
}

var _ node.SandboxManager = (*snapshotManager)(nil)

func snapshotCloneCredentials(t *testing.T, up *tunnel.Uplink) node.CloneCredentials {
	t.Helper()
	transport := &http.Transport{DialContext: up.DialContext}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	return func(ctx context.Context, topic string) (node.CloneCredential, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://hub/clone-credential?topic="+url.QueryEscape(topic), nil)
		if err != nil {
			return node.CloneCredential{}, fmt.Errorf("clone request: %w", err)
		}
		response, err := client.Do(req)
		if err != nil {
			return node.CloneCredential{}, fmt.Errorf("clone credential: %w", err)
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			return node.CloneCredential{}, fmt.Errorf("clone credential status %d", response.StatusCode)
		}
		var credential struct {
			Project protocol.ProjectDescriptor `json:"project"`
			Source  *protocol.RepositorySource `json:"source"`
			Token   string                     `json:"token"`
		}
		if err := json.NewDecoder(response.Body).Decode(&credential); err != nil {
			return node.CloneCredential{}, fmt.Errorf("clone credential body: %w", err)
		}
		return node.CloneCredential{Project: credential.Project, Source: credential.Source, Repo: credential.Project.Namespace, Token: credential.Token, Present: credential.Token != ""}, nil
	}
}

func snapshotRegistryCredentials(t *testing.T, up *tunnel.Uplink) node.RegistryCredentials {
	t.Helper()
	transport := &http.Transport{DialContext: up.DialContext}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	return func(ctx context.Context, topic, operation, host string, requireVault bool) (node.RegistryCredential, error) {
		query := url.Values{"topic": {topic}, "operationId": {operation}, "host": {host}}
		if requireVault {
			query.Set("requireVault", "true")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://hub/registry-credential?"+query.Encode(), nil)
		if err != nil {
			return node.RegistryCredential{}, fmt.Errorf("registry request: %w", err)
		}
		response, err := client.Do(req)
		if err != nil {
			return node.RegistryCredential{}, fmt.Errorf("registry credential: %w", err)
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			return node.RegistryCredential{}, fmt.Errorf("registry credential status %d", response.StatusCode)
		}
		var credential struct {
			Username  string    `json:"username"`
			Token     string    `json:"token"`
			ExpiresAt time.Time `json:"expiresAt"`
		}
		if err := json.NewDecoder(response.Body).Decode(&credential); err != nil {
			return node.RegistryCredential{}, fmt.Errorf("registry credential body: %w", err)
		}
		return node.RegistryCredential{Username: credential.Username, Token: credential.Token, Present: credential.Token != "", ExpiresAt: credential.ExpiresAt}, nil
	}
}

func snapshotDiagnostics(t *testing.T, up *tunnel.Uplink) node.SandboxDiagnostics {
	t.Helper()
	transport := &http.Transport{DialContext: up.DialContext}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	return func(ctx context.Context) (protocol.SandboxDiagnostics, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://hub/sandbox-diagnostics", nil)
		if err != nil {
			return protocol.SandboxDiagnostics{}, fmt.Errorf("diagnostics request: %w", err)
		}
		response, err := client.Do(req)
		if err != nil {
			return protocol.SandboxDiagnostics{}, fmt.Errorf("diagnostics setting: %w", err)
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			return protocol.SandboxDiagnostics{}, fmt.Errorf("diagnostics setting status %d", response.StatusCode)
		}
		var setting protocol.SandboxDiagnostics
		if err := json.NewDecoder(response.Body).Decode(&setting); err != nil {
			return protocol.SandboxDiagnostics{}, fmt.Errorf("diagnostics setting body: %w", err)
		}
		return setting, nil
	}
}

// snapshotScript is the guest proof the operator's terminal runs: it checks the
// guest it runs in, reports to callback, then evaluates one command per line.
func snapshotScript(callback string, adhoc bool) string {
	checks := ""
	if adhoc {
		checks = `test "$PWD" = "$HOME"
test ! -e "$HOME/.git"
test -x /opt/distributed/bin/distributed-mcp
test -x "$(command -v distributed-fleet)"
test "$(readlink /usr/local/bin/distributed-fleet)" = /opt/distributed/bin/distributed-fleet
test "$(readlink /usr/local/bin/distributed-node)" = /opt/distributed/bin/distributed-node
test -x "$(command -v distributed-node)"
`
	}
	script := `set -Eeuo pipefail
trap 'printf "snapshot assertion failed at line %s: %s\n" "$LINENO" "$BASH_COMMAND" >&2' ERR
` + checks + `
printf 'guest uid=%s\n' "$(id -u)"
test "$(id -u)" = 1000
callback() { curl --fail --silent --show-error -X POST --data "pid=$$" '` + callback + `/proof/'"$1"; }
callback first
while IFS= read -r command; do eval "$command"; done
`
	return script
}

func awaitSnapshotProof(t *testing.T, ctx context.Context, source *snapshotSource, stage string, process *pty.Process) snapshotProof {
	t.Helper()
	var exited <-chan struct{}
	if process != nil {
		exited = process.Exited()
	}
	select {
	case got := <-source.proof:
		if got.stage != stage || got.pid == "" {
			t.Fatalf("guest proof = %+v, want %s", got, stage)
		}
		return got
	case <-exited:
		view := process.Attach()
		defer view.Detach()
		t.Fatalf("guest bash exited %d before %s:\n%s", process.ExitCode(), stage, view.Snapshot().Data)
	case <-ctx.Done():
		t.Fatalf("guest did not acknowledge %s: %v", stage, ctx.Err())
	}
	return snapshotProof{}
}

const snapshotPollInterval = 50 * time.Millisecond

// openSnapshotTerminal opens a topic terminal through the hub's operator API
// and replaces its shell with bash running script. The script travels base64
// encoded so no shell quoting of the operator's login shell applies to it.
func openSnapshotTerminal(t *testing.T, ctx context.Context, hub *sshproof.Hub, n *node.Node, topic, script string) *pty.Process {
	t.Helper()
	var opened protocol.TerminalCreationResult
	if err := json.Unmarshal(hub.Request(t, ctx, http.MethodPost, "/api/topics/"+topic+"/terminals", nil, http.StatusCreated), &opened); err != nil {
		t.Fatal(err)
	}
	if opened.ID == "" || opened.TopicID != topic {
		t.Fatalf("terminal API returned %+v for topic %s", opened, topic)
	}
	process, err := n.LiveTerminal(opened.ID)
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(script))
	writeSnapshotCommand(t, process, `exec bash -c "$(printf %s `+encoded+` | base64 -d)"`)
	return process
}

func snapshotTerminals(n *node.Node, topic string) []protocol.Terminal {
	var matching []protocol.Terminal
	for _, terminal := range n.Terminals() {
		if terminal.TopicID == topic {
			matching = append(matching, terminal)
		}
	}
	return matching
}

func writeSnapshotCommand(t *testing.T, process *pty.Process, command string) {
	t.Helper()
	input := command + "\n"
	n, err := process.Write([]byte(input))
	if err != nil || n != len(input) {
		t.Fatalf("write to active terminal: %d/%d, %v", n, len(input), err)
	}
}
