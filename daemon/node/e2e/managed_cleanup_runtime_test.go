//go:build sandboxvm

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/guestshell"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	sshproof "github.com/SvenAndBits/distributed-sbx/v2/e2e/ssh"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

// The boot proof lives in vm.TestManagedCleanupRealRuntime. This proof adds the
// real authenticated reverse tunnel, hub deletion/backlog and node acceptance
// store. Real ext4 artifacts are retained after a filesystem failure; the retry
// uses the original durable multigeneration manifest after reopening the node.
func TestManagedCleanupTransportRestart(t *testing.T) {
	sandboxtest.Require(t)
	const childEnv = "DISTRIBUTED_MANAGED_CLEANUP_TEST_CHILD"
	const cleanupBudget = 3 * time.Minute
	// Caller isolation: the native SDK caches its backend/home on first use.
	// Freeze the parent deliberately, then give the entire restart proof one
	// fresh process and one data root, as the production node has. Changing
	// MSB_HOME inside a process cannot isolate it from an earlier test's backend.
	if os.Getenv(childEnv) != t.Name() {
		if _, err := microsandbox.DefaultBackendInfo(); err != nil {
			t.Fatal(err)
		}
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(t.Context(), executable, "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.timeout="+cleanupBudget.String(), "-test.v")
		for _, entry := range os.Environ() {
			name, _, _ := strings.Cut(entry, "=")
			switch name {
			case childEnv, setup.DataDirEnv, setup.RuntimeHomeEnv:
				continue // Select the child's root before Require or any SDK call.
			}
			command.Env = append(command.Env, entry)
		}
		command.Env = append(command.Env, childEnv+"="+t.Name(), setup.DataDirEnv+"="+sandboxtest.ShortDir(t))
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated managed cleanup test: %v\n%s", err, output)
		}
		t.Logf("%s", output)
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), cleanupBudget)
	defer cancel()
	catalog := filepath.Join(os.Getenv(setup.RuntimeHomeEnv), "db", "msb.db")
	if _, err := os.Stat(catalog); !os.IsNotExist(err) {
		t.Fatalf("cleanup fixture requires a fresh native catalog: %v", err)
	}
	page, err := microsandbox.ListSandboxes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Sandboxes) != 0 || page.NextCursor != nil {
		t.Fatal("cleanup fixture requires an empty native runtime inventory")
	}
	// The first real inventory read must open this fixture's SQLite catalog,
	// not a backend captured by an earlier test under a different MSB_HOME.
	catalogInfo, err := os.Stat(catalog)
	if err != nil || !catalogInfo.Mode().IsRegular() {
		t.Fatalf("native SDK did not open the fixture's runtime catalog: %v", err)
	}
	hub := sshproof.NewHub(t)
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	hub.API.Now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	directory, acceptance, state := t.TempDir(), t.TempDir(), t.TempDir()
	// Fixture creation uses the real E2FS backend. Admission is based on an
	// actual empty runtime inventory, never on a fabricated deletion response.
	disks, err := storage.Open(directory, storage.Options{Backend: storage.E2FS{}, Inventory: func(ctx context.Context) (storage.Inventory, error) {
		page, err := microsandbox.ListSandboxes(ctx)
		if err != nil {
			return storage.Inventory{}, err
		}
		return storage.Inventory{Known: len(page.Sandboxes) == 0 && page.NextCursor == nil}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	const topic = "tpc_transport_cleanup"
	seed := func(id string) storage.Resources {
		t.Helper()
		token, err := disks.Claim(ctx, id, 1, 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		resources, err := disks.Ensure(ctx, token, storage.Capacities{Working: 32 << 20, Volumes: 32 << 20}, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := disks.BindMetadata(ctx, token, storage.Metadata{Version: 1, WorkingIdentity: protocol.DockerWorkingResourceIdentity(id, 1), VolumeIdentity: protocol.DockerVolumeResourceIdentity(id, 1), VolumeIncarnation: 1, AppliedSettings: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
		return resources
	}
	original, unrelated := seed(topic), seed("tpc_transport_retained")
	volumePath, err := disks.Path(*original.Volumes)
	if err != nil {
		t.Fatal(err)
	}
	commands := make(chan protocol.CleanupCommand, 8)
	newNode := func() (*node.Node, *httptest.Server) {
		t.Helper()
		manager := vm.NewManager()
		manager.UseLogRoot(sandboxtest.LogRoot(t))
		if err := manager.OpenManagedStorage(ctx, directory); err != nil {
			t.Fatal(err)
		}
		n, err := node.New(node.Config{ID: "nod_cleanup_proof", Endpoint: "http://127.0.0.1:1", Env: []string{"PATH=" + os.Getenv("PATH")}, Cols: 80, Rows: 24})
		if err != nil {
			t.Fatal(err)
		}
		n.UseLifecycleCustody(&node.AcceptanceStore{Dir: acceptance}, nil)
		n.UseSandbox(cleanupManager{manager}, nil, nil, nil)
		n.UseSandboxPreparations(&sandbox.PreparedStore{Dir: filepath.Join(state, "prepared")})
		n.UseOperationOutput(&oplog.Store{Dir: filepath.Join(state, "output")})
		sentinels, err := oauthgrant.NewSentinelStore(state)
		if err != nil {
			t.Fatal(err)
		}
		minted, err := oauthgrant.NewMintStore(state)
		if err != nil {
			t.Fatal(err)
		}
		n.UseSandboxOAuth(sentinels, filepath.Join(state, "oauth.sock"), nil, minted)
		handler := (&httpapi.Server{Node: n, Token: "cleanup-proof"}).Handler()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/topic-cleanup" {
				// Observe the command without changing the handler or its result.
				var command protocol.CleanupCommand
				if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				body, err := json.Marshal(command)
				if err != nil {
					t.Error(err)
					return
				}
				if err := r.Body.Close(); err != nil {
					t.Error(err)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				handler.ServeHTTP(w, r)
				commands <- command
				return
			}
			handler.ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)
		t.Cleanup(func() {
			if err := n.Close(); err != nil {
				t.Error(err)
			}
		})
		return n, server
	}
	n, target := newNode()
	credentials := filepath.Join(t.TempDir(), "credentials.json")
	connect := func(target *httptest.Server, instance string) (string, func()) {
		t.Helper()
		up := &tunnel.Uplink{}
		ready := make(chan struct{}, 1)
		link := &hublink.Link{
			Hub: "ws" + strings.TrimPrefix(hub.Server.URL, "http") + nodes.Path, Target: target.Listener.Addr().String(), Token: hub.EnrollmentToken(t, ctx), CredentialPath: credentials, Uplink: up,
			Describe: protocol.EnrollRequest{Name: "managed cleanup proof", InstanceID: instance, Token: "cleanup-proof", Platform: "linux", Version: "test"}, Ready: func(context.Context) { ready <- struct{}{} },
		}
		life, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := link.Run(life); err != nil && life.Err() == nil {
				t.Error(err)
			}
		}()
		disconnect := func() { stop(); <-done }
		t.Cleanup(disconnect)
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		credential, err := hublink.LoadCredentials(credentials)
		if err != nil {
			t.Fatal(err)
		}
		// sshproof emits Connections only after API.NodeConnected's ready
		// barrier closes. That barrier joins reconciliation AND the cleanup
		// drain, including hub settlement; the node handler's commands channel
		// alone cannot synchronize a subsequent hub-store assertion.
		select {
		case connected := <-hub.Connections:
			if connected.Record.ID != credential.NodeID || connected.InstanceID != instance {
				t.Fatalf("hub finished a different connection: %+v", connected)
			}
		case <-ctx.Done():
			t.Fatal("hub did not finish reconciliation and cleanup settlement")
		}
		return credential.NodeID, disconnect
	}
	nodeID, disconnect := connect(target, n.InstanceID())
	project, err := hub.Store.ResolveProject(ctx, projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://github.com", Namespace: "acme/cleanup"})
	if err != nil {
		t.Fatal(err)
	}
	create := func(id string) store.LifecycleSnapshot {
		t.Helper()
		created, err := hub.Store.CreateTopicLifecycle(ctx, store.Topic{ID: id, NodeID: nodeID, Name: id, NameSource: store.NameDefault, ProjectID: project.ProjectID, Dir: t.TempDir()}, "opn_create_"+id, store.ExecutionProfile{})
		if err != nil {
			t.Fatal(err)
		}
		ready, err := hub.Store.ApplyLifecycleProgress(ctx, id, lifecycle.Progress{OperationID: created.Op.ID, Generation: created.Generation, Daemon: n.InstanceID(), Seq: 1, Status: lifecycle.StatusSucceeded}, n.InstanceID())
		if err != nil {
			t.Fatal(err)
		}
		return ready
	}
	current := create(topic)
	create("tpc_transport_sibling")
	for _, operation := range []string{"opn_recreate_2", "opn_recreate_3"} {
		current, err = hub.Store.IntendLifecycle(ctx, topic, lifecycle.KindRecreate, operation, current.Revision)
		if err != nil {
			t.Fatal(err)
		}
		current, err = hub.Store.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{OperationID: operation, Generation: current.Generation, Daemon: n.InstanceID(), Seq: 1, Status: lifecycle.StatusFailed, Failure: &lifecycle.Failure{Category: lifecycle.FailureInfrastructure, Code: "fixture-preparation", Message: "preparation failed before cleanup", Retryable: true}}, n.InstanceID())
		if err != nil {
			t.Fatal(err)
		}
	}
	// A missing physical artifact is an actual inventory failure, not a stubbed
	// cleanup method. Restore the same file for the restart/retry.
	if err := os.Rename(volumePath, volumePath+".held"); err != nil {
		t.Fatal(err)
	}
	hub.Request(t, ctx, http.MethodDelete, "/api/topics/"+topic, nil, http.StatusNoContent)
	failed, err := hub.Store.Forget(ctx, topic)
	if err != nil || failed.Results == nil || failed.Results.DockerVolumes.Outcome != protocol.CleanupFailed || failed.Attempts != 1 {
		t.Fatalf("filesystem failure did not retain backlog: %+v: %v", failed, err)
	}
	working := []string{protocol.DockerWorkingResourceIdentity(topic, 1), protocol.DockerWorkingResourceIdentity(topic, 2), protocol.DockerWorkingResourceIdentity(topic, 3)}
	if failed.Generation != 3 || !slices.Equal(failed.Manifest.DockerWorking, working) || !slices.Equal(failed.Manifest.DockerVolumes, []string{protocol.DockerVolumeResourceIdentity(topic, 1)}) {
		t.Fatalf("original durable multigeneration manifest = %+v", failed)
	}
	first := awaitCleanupCommand(t, ctx, commands)
	if !reflect.DeepEqual(first.Resources, failed.Manifest) {
		t.Fatal("transport changed the durable manifest")
	}
	// Failed observation must not delete either real disk or clear the durable
	// command. The absent volume is parked under the same test-owned pathname.
	workingPath, err := disks.Path(*original.Working)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{workingPath, volumePath + ".held"} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("failure removed a disk: %v", err)
		}
	}
	disconnect()
	// Join the old registry connection's removal before advancing the clock.
	// Otherwise an enrollment request's automatic drain could claim the retry
	// against the old, already-closed node server and postpone the real retry.
	hub.Nodes.Disconnect(nodeID)
	target.Close()
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(volumePath+".held", volumePath); err != nil {
		t.Fatal(err)
	}
	clock.Add(int64(api.ForgetRetry + time.Second))
	restarted, next := newNode()
	connect(next, restarted.InstanceID())
	retry := awaitCleanupCommand(t, ctx, commands)
	if !reflect.DeepEqual(retry, first) {
		t.Fatalf("restart changed cleanup command: %+v -> %+v", first, retry)
	}
	pending, err := hub.Store.UnfinishedForgets(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("terminal proof did not settle backlog: %+v: %v", pending, err)
	}
	if after, err := os.Stat(catalog); err != nil || !os.SameFile(catalogInfo, after) {
		t.Fatalf("node reconnect did not retain the original native catalog: %v", err)
	}
	observation, err := disks.Observe(ctx, topic)
	if err != nil || observation.Resources.Working != nil || observation.Resources.Volumes != nil {
		t.Fatalf("production cleanup left artifacts: %+v: %v", observation, err)
	}
	for _, path := range []string{workingPath, volumePath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("terminal proof left physical disk %s: %v", path, err)
		}
	}
	other, err := disks.Observe(ctx, "tpc_transport_retained")
	if err != nil || !reflect.DeepEqual(other.Resources.Working, unrelated.Working) || !reflect.DeepEqual(other.Resources.Volumes, unrelated.Volumes) {
		t.Fatalf("cleanup changed unrelated storage: %+v: %v", other, err)
	}
	for _, artifact := range []*storage.Artifact{unrelated.Working, unrelated.Volumes} {
		path, err := disks.Path(*artifact)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("cleanup removed unrelated physical disk: %v", err)
		}
	}
	if _, found, err := hub.Store.Lifecycle(ctx, "tpc_transport_sibling"); err != nil || !found {
		t.Fatalf("cleanup removed another topic's control: %v %v", found, err)
	}
}

func awaitCleanupCommand(t *testing.T, ctx context.Context, commands <-chan protocol.CleanupCommand) protocol.CleanupCommand {
	t.Helper()
	select {
	case command := <-commands:
		return command
	case <-ctx.Done():
		t.Fatal("real transport did not deliver cleanup", ctx.Err())
		return protocol.CleanupCommand{}
	}
}

// The command adapter's preparation and PTY-wrapper methods are outside this
// cleanup-only fixture. Fail if reconciliation unexpectedly tries to launch
// work. All inventory, runtime deletion and managed-disk methods are promoted
// directly from the production Manager, including its real storage backend.
type cleanupManager struct{ *vm.Manager }

func (cleanupManager) Prepare(context.Context, string, uint64, *sandbox.Config, string, string, vm.BeforeSetup, *vm.RegistryAuth, []sandbox.OAuthGrant, *sandbox.StaticService, []*vm.StaticSecret, protocol.SandboxLogLevel, bool, vm.ProgressFunc) error {
	panic("cleanup transport fixture must not prepare a topic")
}

func (cleanupManager) SoftReset(context.Context, string, uint64, *sandbox.Config, string, string, vm.BeforeSetup, []sandbox.OAuthGrant, *sandbox.StaticService, []*vm.StaticSecret, protocol.SandboxLogLevel, bool, vm.ProgressFunc) error {
	panic("cleanup transport fixture must not restart a topic")
}

func (cleanupManager) GuestArgv(string, uint64, []string, string, string, map[string]string) ([]string, bool) {
	panic("cleanup transport fixture must not launch a guest PTY")
}

func (m cleanupManager) Sandboxed(topic string, generation uint64) bool {
	_, err := m.Sandbox(topic, generation)
	return err == nil
}

func (m cleanupManager) GuestFiles(topic string, generation uint64) (node.GuestFiles, bool) {
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.NewFiles(sb), true
}

func (m cleanupManager) GuestShell(topic string, generation uint64) (guestshell.Shell, bool) {
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.NewShell(sb), true
}

func (m cleanupManager) GuestRootShell(topic string, generation uint64) (node.RootShell, bool) {
	sb, err := m.Sandbox(topic, generation)
	if err != nil {
		return nil, false
	}
	return vm.NewShell(sb), true
}
