//go:build sandboxvm

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
	"golang.org/x/sys/unix"
)

// This adapter changes only Go request types, like the installed node's adapter.
// Both the builder and topic disks use the production runtime and E2FS backend.
type goldenManager struct{ *vm.Manager }

func (m goldenManager) BuildGolden(ctx context.Context, req node.GoldenBuildRequest) (node.GoldenBuildResult, error) {
	r, err := m.Manager.BuildGolden(ctx, vm.GoldenRequest{Command: req.Command, Config: req.Config, Refs: req.Refs, Build: req.Build, Bearer: req.VaultBearer, Endpoint: req.Endpoint, DefaultImage: req.DefaultImage})
	return node.GoldenBuildResult{DiskPath: r.DiskPath, Skipped: r.Skipped, Tools: r.Tools, Deferred: r.Deferred}, err
}

func TestGoldenDockerCacheRealRuntime(t *testing.T) {
	sandboxtest.Require(t)
	archive := os.Getenv("DISTRIBUTED_MANAGED_IMAGE_ARCHIVE")
	if archive == "" {
		t.Fatal("DISTRIBUTED_MANAGED_IMAGE_ARCHIVE must name the managed image archive")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Minute)
	defer cancel()
	// Runtime socket paths must stay short; disks follow TMPDIR so the same
	// proof can run on a native copy-only or reflink-capable filesystem.
	home := sandboxtest.ShortDir(t)
	t.Setenv("MSB_HOME", home)
	root := t.TempDir()
	assertGoldenCloneMode(t, root)
	m := vm.NewManager()
	m.UseLogRoot(sandboxtest.LogRoot(t))
	guest, err := vm.LocateGuestImage()
	if err != nil {
		t.Fatal(err)
	}
	m.UseGuestImage(guest)
	m.SetStoragePreparedHandler(func(context.Context, string, uint64, protocol.SandboxStorageObservation) error { return nil })
	if err := m.OpenManagedStorage(ctx, filepath.Join(root, "storage")); err != nil {
		t.Fatal(err)
	}
	golds, err := golden.Open(filepath.Join(root, "golden"))
	if err != nil {
		t.Fatal(err)
	}
	m.UseGoldenStorage(golds)
	m.UseGoldenImages(&builtimage.Index{Path: filepath.Join(root, "images.json")})
	const image = "distributed-sandbox:golden-proof"
	if _, err := microsandbox.Image.Load(ctx, archive, image); err != nil {
		t.Fatal(err)
	}
	digest, err := m.ImageDigest(ctx, image)
	if err != nil || digest == "" {
		t.Fatalf("loaded image digest = %q: %v", digest, err)
	}
	upstream := int64(71)
	project := protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "acme/golden-proof", UpstreamID: &upstream}
	const cached = "docker.io/library/busybox:1.38.0"
	origin, checkout := filepath.Join(root, "origin"), filepath.Join(root, "checkout")
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(ctx, "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", origin)
	if err := os.MkdirAll(filepath.Join(origin, ".distributed"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(origin, ".distributed", "sandbox.yaml"), []byte("cpus: 2\nmemory: 2048\ndocker:\n  cache:\n    images: ["+cached+"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("-C", origin, "add", ".")
	git("-C", origin, "-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "-qm", "declare cache")
	git("clone", "-q", origin, checkout)
	n, err := node.New(node.Config{ID: "golden-proof", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	n.UseProjects(&projects.Checkout{Dir: root})
	reports := make(chan protocol.DockerCacheReport, 32)
	n.UseDockerCache(golds, goldenManager{m}, func(r protocol.DockerCacheReport) { reports <- r })
	await := func() protocol.DockerCacheReport {
		t.Helper()
		for {
			select {
			case r := <-reports:
				t.Logf("golden-check: state=%s id=%s bytes=%d failure=%s", r.State, r.GoldenID, r.SizeBytes, r.Failure)
				if r.State == "failed" || r.State == "deferred" {
					t.Fatalf("golden-check did not succeed: %+v", r)
				}
				if r.State == "current" {
					return r
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	boot := func(topic string, capacity int64) *microsandbox.Sandbox {
		t.Helper()
		t.Cleanup(func() {
			cleanup, stop := context.WithTimeout(context.Background(), 2*time.Minute)
			defer stop()
			if err := m.Delete(cleanup, topic, 1); err != nil {
				t.Error(err)
			}
		})
		cpus, memory := 2, 2048
		cfg := &sandbox.Config{ResolvedImage: image, Project: project, CPUs: &cpus, Memory: &memory, ManagedStorageRevision: 1, ManagedStorage: &protocol.SandboxStorageCommand{
			Settings:        protocol.SandboxDockerSettings{Enabled: true, Capacities: protocol.SandboxStorageCapacities{RootBytes: 8 << 30, WorkingBytes: capacity, VolumeBytes: 32 << 20}},
			WorkingIdentity: protocol.DockerWorkingResourceIdentity(topic, 1), VolumeIdentity: protocol.DockerVolumeResourceIdentity(topic, 1), VolumeIncarnation: 1,
		}}
		if err := m.Create(ctx, topic, 1, cfg, "", nil, nil, nil, nil, nil, protocol.SandboxLogOff); err != nil {
			t.Fatalf("boot %s: %v", topic, err)
		}
		sb, err := m.Sandbox(topic, 1)
		if err != nil {
			t.Fatal(err)
		}
		return sb
	}
	run := func(sb *microsandbox.Sandbox, script string) string {
		t.Helper()
		out, stderr, code, err := vm.NewShell(sb).RunAsRoot(ctx, script, "/", nil)
		if err != nil || code != 0 {
			t.Fatalf("guest %s: exit %d: %v\n%s", script, code, err, stderr)
		}
		return strings.TrimSpace(out)
	}
	first := boot("tpc_golden_first", 1<<30)
	if got := run(first, "docker image ls -q; test ! -e /var/lib/distributed-docker/golden.json"); got != "" {
		t.Fatalf("first topic is not empty: %s", got)
	}
	if err := m.Delete(ctx, "tpc_golden_first", 1); err != nil {
		t.Fatal(err)
	}
	command := protocol.GoldenCheck{Project: project, ProjectID: 7, Dir: checkout, WorkingBytes: 1 << 30, Image: protocol.GoldenImage{Digest: digest, DeclaredImage: image}, Action: "check"}
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	report := await()
	if report.GoldenID == "" || !slices.Equal(report.Refs, []string{cached}) || len(report.Skipped) != 0 || report.SizeBytes <= 32<<20 {
		t.Fatalf("invalid installed cache: %+v", report)
	}
	seeded := boot("tpc_golden_seeded", 1<<30)
	imageID := run(seeded, "docker image inspect --format '{{.Id}}' "+cached)
	if !strings.HasPrefix(imageID, "sha256:") {
		t.Fatalf("cached image missing without pull: %q", imageID)
	}
	t.Logf("cached image inspected without pull: %s %s", cached, imageID)
	var marker struct {
		ID   string   `json:"id"`
		Refs []string `json:"refs"`
	}
	if err := json.Unmarshal([]byte(run(seeded, "cat /var/lib/distributed-docker/golden.json")), &marker); err != nil || marker.ID != report.GoldenID || !slices.Equal(marker.Refs, report.Refs) {
		t.Fatalf("wrong guest golden marker: %+v: %v", marker, err)
	}
	observation, err := m.ObserveStorage(ctx, "tpc_golden_seeded", 1)
	if err != nil || observation.WorkingSeed == nil || observation.WorkingSeed.GoldenID != report.GoldenID || observation.WorkingSeed.Reason != "" {
		t.Fatalf("seed observation: %+v: %v", observation.WorkingSeed, err)
	}
	if err := m.Delete(ctx, "tpc_golden_seeded", 1); err != nil {
		t.Fatal(err)
	}
	small := boot("tpc_golden_small", 32<<20)
	if got := run(small, "docker image ls -q; test ! -e /var/lib/distributed-docker/golden.json"); got != "" {
		t.Fatalf("oversized fallback is not empty: %s", got)
	}
	observation, err = m.ObserveStorage(ctx, "tpc_golden_small", 1)
	if err != nil || observation.WorkingSeed == nil || observation.WorkingSeed.GoldenID != "" || !strings.Contains(observation.WorkingSeed.Reason, "capacity") {
		t.Fatalf("oversized fallback observation: %+v: %v", observation.WorkingSeed, err)
	}
	t.Logf("oversized cache: %d bytes; topic: %d bytes; reason: %s", report.SizeBytes, 32<<20, observation.WorkingSeed.Reason)
	if err := m.Delete(ctx, "tpc_golden_small", 1); err != nil {
		t.Fatal(err)
	}
	key, err := project.BuilderKey()
	if err != nil {
		t.Fatal(err)
	}
	_, source, err := golds.Current(key)
	if err != nil || source == nil {
		t.Fatalf("missing golden disk: %v", err)
	}
	path := source.Name()
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	if err := n.CheckDockerCache(protocol.GoldenCheck{ProjectID: 7, Action: "remove"}); err != nil {
		t.Fatal(err)
	}
	if removed := await(); removed.GoldenID != "" {
		t.Fatalf("remove retained cache: %+v", removed)
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	} // joins every worker before checking for resurrection
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remove left disk %s: %v", path, err)
	}
	reopened, err := golden.Open(filepath.Join(root, "golden"))
	if err != nil {
		t.Fatal(err)
	}
	current, file, err := reopened.Current(key)
	if file != nil {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	}
	if err != nil || current != nil || file != nil {
		t.Fatalf("removed cache resurrected: %+v: %v", current, err)
	}
}

func assertGoldenCloneMode(t *testing.T, directory string) {
	t.Helper()
	src, err := os.CreateTemp(directory, "clone-source-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := src.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := src.Write(make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}
	dst, err := os.CreateTemp(directory, "clone-destination-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := dst.Close(); err != nil {
			t.Error(err)
		}
	}()
	err = goldenNativeClone(src, dst)
	mode := "reflink"
	if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EXDEV) {
		mode = "copy"
	} else if err != nil {
		t.Fatal(err)
	}
	if want := os.Getenv("DISTRIBUTED_GOLDEN_CLONE_MODE"); want != "" && want != mode {
		t.Fatalf("filesystem clone mode = %s, required %s", mode, want)
	}
	t.Logf("native working disk filesystem clone mode: %s (%s)", mode, directory)
}
