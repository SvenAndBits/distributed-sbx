//go:build sandboxvm

package vm

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

type goldenTestRuntime struct {
	*fakeRuntime
	digest, asked string
	guest         *goldenTestGuest
	options       microsandbox.SandboxConfig
	bootErr       error
}

func (r *goldenTestRuntime) ImageDigest(_ context.Context, ref string) (string, error) {
	r.asked = ref
	return r.digest, nil
}

func (r *goldenTestRuntime) GoldenGuest(attachedSandbox) (goldenGuest, error) { return r.guest, nil }

func (r *goldenTestRuntime) CreateSandbox(ctx context.Context, name string, opts ...microsandbox.SandboxOption) (attachedSandbox, error) {
	if r.bootErr != nil {
		return nil, r.bootErr
	}
	for _, opt := range opts {
		opt(&r.options)
	}
	return r.fakeRuntime.CreateSandbox(ctx, name, opts...)
}

type goldenTestGuest struct {
	config      *sandbox.Config
	commands    []string
	args        [][]string
	outputs     map[string]goldenOutput
	onPull      func()
	failCommand string
	failErr     error
	prepareErr  error
}

func (g *goldenTestGuest) Prepare(_ context.Context, cfg *sandbox.Config) error {
	g.config = cfg
	return g.prepareErr
}

func TestGoldenBootAndPreparationErrorsKeepCauses(t *testing.T) {
	for _, phase := range []string{"boot", "prepare"} {
		t.Run(phase, func(t *testing.T) {
			m, rt, _, req := goldenFixture(t)
			cause := errors.New("runtime readiness diagnostic")
			if phase == "boot" {
				rt.bootErr = cause
			} else {
				rt.guest.prepareErr = cause
			}
			if _, err := m.BuildGolden(t.Context(), req); !errors.Is(err, cause) {
				t.Fatalf("%s error lost cause: %v", phase, err)
			}
			if len(rt.guest.commands) != 0 {
				t.Fatal("guest received registry capability before preparation succeeded")
			}
		})
	}
}

func (g *goldenTestGuest) Run(ctx context.Context, command string, args []string, env map[string]string, root bool) (goldenOutput, error) {
	g.commands = append(g.commands, command)
	g.args = append(g.args, args)
	if command == g.failCommand {
		return goldenOutput{code: 1, stderr: "private-bearer"}, g.failErr
	}
	if command == "docker" {
		if env["DISTRIBUTED_VAULT_TOKEN"] != "private-bearer" || root {
			return goldenOutput{}, errors.New("wrong registry capability or user")
		}
		if _, ok := ctx.Deadline(); !ok {
			return goldenOutput{}, errors.New("pull is not bounded")
		}
		if g.onPull != nil {
			g.onPull()
		}
		return g.outputs[args[2]], ctx.Err()
	}
	if !root || len(env) != 0 {
		return goldenOutput{}, errors.New("finalization must run as root without registry capability")
	}
	return goldenOutput{}, nil
}

func TestGoldenFinalizationFailureRetainsCandidate(t *testing.T) {
	m, rt, _, req := goldenFixture(t)
	rt.guest.failCommand = "systemctl"
	result, err := m.BuildGolden(t.Context(), req)
	if err == nil || !strings.Contains(err.Error(), "exit 1") || strings.Contains(err.Error(), req.Bearer) {
		t.Fatalf("%+v %v", result, err)
	}
	if slices.Contains(rt.guest.commands, "rm") || slices.Contains(rt.guest.commands, "sync") {
		t.Fatal(rt.guest.commands)
	}
	if err := m.CleanupGolden(t.Context(), req.Build); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(result.DiskPath); err != nil {
		t.Fatal(err)
	}
}

func TestGoldenFinalizationTransportErrorKeepsCause(t *testing.T) {
	m, rt, _, req := goldenFixture(t)
	rt.guest.failCommand = "sync"
	rt.guest.failErr = errors.New("guest connection closed")
	_, err := m.BuildGolden(t.Context(), req)
	if !errors.Is(err, rt.guest.failErr) || !strings.Contains(err.Error(), "exit 1") || strings.Contains(err.Error(), req.Bearer) {
		t.Fatalf("finalization lost transport cause or exposed guest output: %v", err)
	}
}

func TestGoldenRecoveryRemovesRootSnapshotsBeforeFinishing(t *testing.T) {
	m, rt, store, req := goldenFixture(t)
	if _, err := m.BuildGolden(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.groups[req.Build.VMName] = &fakeGroup{head: "head", members: map[string]fakeSnapshot{"head": {}, "older": {}}}
	rt.mu.Unlock()
	rt.fail("Snapshot.Remove", errors.New("snapshot removal failed"))
	// Failure must retain durable ownership, candidate disks and reservations.
	err := m.CleanupGolden(t.Context(), req.Build)
	if err == nil {
		t.Fatal("snapshot cleanup unexpectedly succeeded")
	}
	builds, err := store.Recover()
	if err != nil || len(builds) != 1 {
		t.Fatalf("lost ownership: %v %v", builds, err)
	}
	if err := m.CleanupGolden(t.Context(), builds[0]); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishBuild(builds[0]); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, group := range rt.groups {
		if len(group.members) != 0 {
			t.Fatal(rt.groups)
		}
	}
}

func goldenFixture(t *testing.T) (*Manager, *goldenTestRuntime, *golden.Store, GoldenRequest) {
	t.Helper()
	rt := &goldenTestRuntime{fakeRuntime: newFakeRuntime(), digest: "sha256:cached", guest: &goldenTestGuest{outputs: map[string]goldenOutput{}}}
	manager := newManagerOn(rt)
	manager.UseLogRoot(t.TempDir())
	manager.UseGoldenImages(&builtimage.Index{Path: filepath.Join(t.TempDir(), "images.json")})
	tools, err := e2fsprogsDir()
	if err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(t.TempDir(), storage.Options{Inventory: manager.managedInventory, Backend: storage.E2FS{Dir: tools}})
	if err != nil {
		t.Fatal(err)
	}
	manager.UseManagedStorage(store)
	if err := store.SetReserve(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	goldens, err := golden.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	build, err := goldens.BeginBuild("project-key")
	if err != nil {
		t.Fatal(err)
	}
	cpus, memory := 2, 512
	req := GoldenRequest{Build: *build, Refs: []string{"one:latest", "two:latest"}, Bearer: "private-bearer", Endpoint: "http://127.0.0.1:12345", DefaultImage: "default:tag", Config: &sandbox.Config{CPUs: &cpus, Memory: &memory}, Command: protocol.GoldenCheck{WorkingBytes: 32 << 20, GuestRegistries: []string{"registry.example"}, Image: protocol.GoldenImage{Digest: rt.digest}}}
	upstream := int64(71)
	req.Command.Project = protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "acme/api", UpstreamID: &upstream}
	t.Cleanup(func() {
		if err := manager.CleanupGolden(context.Background(), *build); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	return manager, rt, goldens, req
}

func TestGoldenPullResult(t *testing.T) {
	for _, tc := range []struct {
		name            string
		out             goldenOutput
		err             error
		skipped, failed bool
	}{
		{name: "success"},
		{name: "exit", out: goldenOutput{code: 1, stderr: "token=private"}, skipped: true},
		{name: "timeout", err: context.DeadlineExceeded, skipped: true},
		{name: "capacity", out: goldenOutput{code: 1, stderr: "No space left on device private-bearer"}, failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			skipped, err := goldenPullResult(tc.out, tc.err, 1234)
			if skipped != tc.skipped || (err != nil) != tc.failed {
				t.Fatalf("%v %v", skipped, err)
			}
			if err != nil && (!strings.Contains(err.Error(), "1234") || strings.Contains(err.Error(), "private")) {
				t.Fatal(err)
			}
		})
	}
}

func TestGoldenBuildSequence(t *testing.T) {
	m, rt, store, req := goldenFixture(t)
	req.Config.Host.Expose = []string{"must-not-mount-checkout"}
	req.Config.Env.Vars = map[string]string{"SECRET": "must-not-inherit"}
	req.Config.Setup = []string{"must-not-run"}
	req.Config.GuestRegistries = []string{"not-approved.example"}
	rt.guest.outputs["two:latest"] = goldenOutput{code: 1, stderr: "private-bearer rejected"}
	result, err := m.BuildGolden(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Skipped, []string{"two:latest"}) {
		t.Fatal(result)
	}
	want := []string{"docker", "docker", "/bin/sh", "systemctl", "rm", "sync"}
	if !reflect.DeepEqual(rt.guest.commands, want) {
		t.Fatal(rt.guest.commands)
	}
	if !reflect.DeepEqual(rt.guest.args[3], []string{"stop", "docker.service", "docker.socket", "containerd.service"}) {
		t.Fatal(rt.guest.args)
	}
	var marker struct {
		ID   string
		Refs []string
	}
	if err := json.Unmarshal([]byte(rt.guest.args[2][3]), &marker); err != nil || marker.ID != req.Build.ID || !slices.Equal(marker.Refs, req.Refs) {
		t.Fatalf("marker: %+v %v", marker, err)
	}
	if rt.options.PullPolicy != microsandbox.PullPolicyNever || len(rt.options.Secrets) != 0 || len(rt.options.OAuthSecrets) != 0 || rt.options.RegistryAuth != nil || len(rt.options.Env) != 0 {
		t.Fatalf("builder options: %+v", rt.options)
	}
	if rt.guest.config.Project != req.Command.Project || !slices.Equal(rt.guest.config.GuestRegistries, req.Command.GuestRegistries) || *rt.guest.config.CPUs != 2 || *rt.guest.config.Memory != 512 {
		t.Fatal(rt.guest.config)
	}
	inv, err := m.managedInventory(t.Context())
	if err != nil || inv.AdditionalReservedBytes != goldenRootBytes+goldenVolumeBytes+req.Command.WorkingBytes {
		t.Fatalf("inventory: %+v %v", inv, err)
	}
	if err := m.CleanupGolden(t.Context(), req.Build); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(result.DiskPath); err != nil {
		t.Fatalf("cleanup removed candidate: %v", err)
	}
	debugfs := "debugfs"
	if result.Tools.Dir != "" {
		debugfs = filepath.Join(result.Tools.Dir, debugfs)
	}
	for _, directory := range storage.Layout(storage.Working) {
		out, err := exec.CommandContext(t.Context(), debugfs, "-R", "stat /"+directory, result.DiskPath).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "Type: directory") {
			t.Fatalf("working disk layout %s: %s %v", directory, out, err)
		}
	}
	inv, err = m.managedInventory(t.Context())
	if err != nil || inv.AdditionalReservedBytes != 0 {
		t.Fatalf("released: %+v %v", inv, err)
	}
	if err := store.FinishBuild(req.Build); err != nil {
		t.Fatal(err)
	}
}

func TestGoldenImageMappingAndDeferral(t *testing.T) {
	for _, kind := range []string{"built", "declared", "default", "mismatch"} {
		t.Run(kind, func(t *testing.T) {
			m, rt, _, req := goldenFixture(t)
			want := req.DefaultImage
			switch kind {
			case "built":
				want = "built:ref"
				if err := m.goldenImages.Add("topic", req.Command.Image.Digest, want); err != nil {
					t.Fatal(err)
				}
			case "declared":
				req.Command.Image.DeclaredImage = "declared:tag"
				want = "declared:tag"
			case "mismatch":
				rt.digest = "sha256:wrong"
			}
			result, err := m.BuildGolden(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if rt.asked != want {
				t.Fatalf("reference %s != %s", rt.asked, want)
			}
			if (result.Deferred != "") != (kind == "mismatch") {
				t.Fatal(result)
			}
			if kind == "mismatch" && len(rt.ledger()) != 0 {
				t.Fatal(rt.ledger())
			}
			if kind == "built" {
				if err := m.goldenImages.Release(t.Context(), "topic", func(string) error {
					return errors.New("topic release removed builder image")
				}); err != nil {
					t.Fatalf("builder did not hold image: %v", err)
				}
				if err := m.CleanupGolden(t.Context(), req.Build); err != nil {
					t.Fatal(err)
				}
				if _, held, err := m.goldenImages.Holds(req.Command.Image.Digest); err != nil || held {
					t.Fatalf("holder leaked: %v %v", held, err)
				}
			}
		})
	}
}

func TestGoldenAdmissionBeforeDiskCreation(t *testing.T) {
	m, rt, _, req := goldenFixture(t)
	if err := m.storage.SetReserve(t.Context(), math.MaxInt64/2); err != nil {
		t.Fatal(err)
	}
	result, err := m.BuildGolden(t.Context(), req)
	if err != nil || result.Deferred == "" {
		t.Fatalf("%+v %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(req.Build.Directory, "working.ext4")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created disk before admission: %v", err)
	}
	for _, call := range rt.ledger() {
		if strings.HasPrefix(call, "create ") {
			t.Fatal(call)
		}
	}
}

func TestGoldenFailureCancelAndRecovery(t *testing.T) {
	for _, mode := range []string{"all-failed", "capacity", "cancel", "cleanup-failed", "crash"} {
		t.Run(mode, func(t *testing.T) {
			m, rt, store, req := goldenFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch mode {
			case "all-failed":
				for _, ref := range req.Refs {
					rt.guest.outputs[ref] = goldenOutput{code: 1, stderr: "private-bearer"}
				}
			case "capacity":
				rt.guest.outputs[req.Refs[0]] = goldenOutput{code: 1, stderr: "no space left on device private-bearer"}
			case "cancel":
				rt.guest.onPull = cancel
			case "crash":
				if err := m.goldenImages.Add("topic", req.Command.Image.Digest, "built:cached"); err != nil {
					t.Fatal(err)
				}
			}
			result, err := m.BuildGolden(ctx, req)
			if mode == "all-failed" || mode == "capacity" || mode == "cancel" {
				if err == nil || strings.Contains(err.Error(), req.Bearer) {
					t.Fatalf("result %+v error %v", result, err)
				}
				if slices.Contains(rt.guest.commands, "sync") {
					t.Fatal("finalized failed build")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if mode == "cleanup-failed" {
				rt.fail("handle.Stop", errors.New("cannot stop"))
				if err := m.CleanupGolden(t.Context(), req.Build); err == nil {
					t.Fatal("cleanup succeeded")
				}
				if _, err := os.Stat(result.DiskPath); err != nil {
					t.Fatal(err)
				}
				inv, err := m.managedInventory(t.Context())
				if err != nil || inv.AdditionalReservedBytes == 0 {
					t.Fatalf("lost reservation: %+v %v", inv, err)
				}
			}
			if mode == "crash" {
				// A fresh manager has neither live handles nor in-memory reservations.
				index := m.goldenImages
				if err := index.Release(t.Context(), "topic", func(string) error {
					return errors.New("crashed builder image was removed")
				}); err != nil {
					t.Fatalf("crash lost holder: %v", err)
				}
				m = newManagerOn(rt)
				m.UseGoldenImages(index)
				inventory, err := m.managedInventory(t.Context())
				if err != nil || inventory.AdditionalReservedBytes != goldenRootBytes+goldenVolumeBytes+req.Command.WorkingBytes {
					t.Fatalf("crash reservations: %+v %v", inventory, err)
				}
				builds, err := store.Recover()
				if err != nil || len(builds) != 1 {
					t.Fatalf("recover %v %v", builds, err)
				}
				if _, err := os.Stat(result.DiskPath); err != nil {
					t.Fatal("recovery removed attached disk", err)
				}
				if err := m.CleanupGolden(t.Context(), builds[0]); err != nil {
					t.Fatal(err)
				}
				if _, held, err := index.Holds(req.Command.Image.Digest); err != nil || held {
					t.Fatalf("recovery leaked holder: %v %v", held, err)
				}
				if err := store.FinishBuild(builds[0]); err != nil {
					t.Fatal(err)
				}
			} else if err := m.CleanupGolden(t.Context(), req.Build); err != nil {
				t.Fatal(err)
			}
		})
	}
}
