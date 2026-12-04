package node

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/storage"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type cacheDriver struct {
	started             chan GoldenBuildRequest
	canceled            chan string
	outcomes            chan error
	cleaned             atomic.Int32
	cleanupErr          error
	completeAfterCancel bool
}

func (d *cacheDriver) BuildGolden(ctx context.Context, r GoldenBuildRequest) (GoldenBuildResult, error) {
	d.started <- r
	var outcome error
	select {
	case <-ctx.Done():
		d.canceled <- r.Build.ID
		if !d.completeAfterCancel {
			return GoldenBuildResult{}, ctx.Err()
		}
		// Model a runtime which finishes its offline output after cancellation.
		ctx = context.WithoutCancel(ctx)
		outcome = <-d.outcomes
	case outcome = <-d.outcomes:
	}
	if outcome != nil {
		return GoldenBuildResult{}, outcome
	}
	path := filepath.Join(r.Build.Directory, "working.ext4")
	err := (storage.E2FS{}).Create(ctx, path, 64<<20, nil)
	return GoldenBuildResult{DiskPath: path}, err
}

func (d *cacheDriver) CleanupGolden(context.Context, golden.Build) error {
	d.cleaned.Add(1)
	return d.cleanupErr
}

func cacheFixture(t *testing.T, drivers ...GoldenBuildDriver) (*Node, *golden.Store, *cacheDriver, protocol.GoldenCheck, chan protocol.DockerCacheReport) {
	t.Helper()
	root := t.TempDir()
	origin := filepath.Join(root, "origin")
	checkout := filepath.Join(root, "checkout")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q", origin)
	git("-C", origin, "-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "--allow-empty", "-qm", "initial")
	git("clone", "-q", origin, checkout)
	n, err := New(Config{ID: "cache-node", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	n.UseProjects(&projects.Checkout{Dir: root})
	store, err := golden.Open(filepath.Join(root, "golden"))
	if err != nil {
		t.Fatal(err)
	}
	d := &cacheDriver{started: make(chan GoldenBuildRequest, 20), outcomes: make(chan error, 20), canceled: make(chan string, 20)}
	reports := make(chan protocol.DockerCacheReport, 100)
	var driver GoldenBuildDriver = d
	if len(drivers) > 0 {
		driver = drivers[0]
	}
	n.UseDockerCache(store, driver, func(r protocol.DockerCacheReport) { reports <- r })
	upstream := int64(71)
	command := protocol.GoldenCheck{Project: protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "acme/api", UpstreamID: &upstream}, ProjectID: 7, Dir: checkout, HubLayerYAML: []byte("docker:\n  cache:\n    images: [postgres:16]\n"), WorkingBytes: 64 << 20, Image: protocol.GoldenImage{Digest: "sha256:cached"}, Action: "check"}
	return n, store, d, command, reports
}

func cacheReceive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(20 * time.Second):
		t.Fatal("Docker cache event did not arrive")
		var zero T
		return zero
	}
}

func cacheState(t *testing.T, reports <-chan protocol.DockerCacheReport, state string) protocol.DockerCacheReport {
	t.Helper()
	for {
		r := cacheReceive(t, reports)
		if r.State == state {
			return r
		}
		// Unexpected build failures must report their cause, not become event timeouts.
		if r.State == "failed" {
			t.Fatalf("Docker cache failed while waiting for %q: %s", state, r.Failure)
		}
	}
}

func TestCacheStateReportsUnexpectedFailure(t *testing.T) {
	const childEnv = "DISTRIBUTED_TEST_CACHE_STATE_FAILURE"
	const cause = "resize2fs golden disk: diagnostic fixture failure"
	if os.Getenv(childEnv) == "1" {
		reports := make(chan protocol.DockerCacheReport, 2)
		reports <- protocol.DockerCacheReport{State: "failed", Failure: cause}
		// A following current report must not hide the preceding failure.
		reports <- protocol.DockerCacheReport{State: "current"}
		cacheState(t, reports, "current")
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), executable, "-test.run=^TestCacheStateReportsUnexpectedFailure$", "-test.count=1")
	command.Env = append(os.Environ(), childEnv+"=1")
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("diagnostic fixture exit = %v; output:\n%s", err, output)
	}
	if !strings.Contains(string(output), `Docker cache failed while waiting for "current": `+cause) {
		t.Fatalf("unexpected failure cause missing from test output:\n%s", output)
	}
}

func TestCacheStatePreservesExpectedReports(t *testing.T) {
	for _, state := range []string{"current", "failed", "deferred"} {
		t.Run(state, func(t *testing.T) {
			reports := make(chan protocol.DockerCacheReport, 3)
			reports <- protocol.DockerCacheReport{State: "stale"}
			reports <- protocol.DockerCacheReport{State: "building"}
			expected := protocol.DockerCacheReport{State: state, Failure: "fixture cause"}
			reports <- expected
			if got := cacheState(t, reports, state); got.State != expected.State || got.Failure != expected.Failure {
				t.Fatalf("report = %+v; want %+v", got, expected)
			}
		})
	}
}

// The fake replaces only the inaccessible VM. Git fetch, configuration
// composition, durable ownership, ext4 post-processing and installation are real.
// T10 separately proves that the VM produces a usable Docker image store.
func TestDockerCacheDoesNotFetchWithoutADeclaration(t *testing.T) {
	n, _, driver, command, reports := cacheFixture(t)
	command.HubLayerYAML = nil
	fetched := filepath.Join(command.Dir, ".git", "FETCH_HEAD")
	if _, err := os.Stat(fetched); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture already fetched: %v", err)
	}
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	cacheState(t, reports, "current")
	if _, err := os.Stat(fetched); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("undeclared cache advanced the checkout: %v", err)
	}
	command.Action = "force"
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	cacheState(t, reports, "current")
	if _, err := os.Stat(fetched); err != nil {
		t.Fatalf("explicit rebuild did not fetch: %v", err)
	}
	select {
	case <-driver.started:
		t.Fatal("undeclared cache started a builder")
	default:
	}
}

func TestDockerCacheFetchesUpstreamCorrectionForMalformedLocalConfig(t *testing.T) {
	for _, action := range []string{"force", "check"} {
		t.Run(action, func(t *testing.T) {
			n, _, driver, command, reports := cacheFixture(t)
			origin := filepath.Join(filepath.Dir(command.Dir), "origin")
			config := filepath.Join(".distributed", "sandbox.yaml")
			if err := os.MkdirAll(filepath.Dir(filepath.Join(origin, config)), 0o700); err != nil {
				t.Fatal(err)
			}
			git := func(args ...string) {
				t.Helper()
				if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			invalid := "docker: [\n"
			if err := os.WriteFile(filepath.Join(origin, config), []byte(invalid), 0o600); err != nil {
				t.Fatal(err)
			}
			git("-C", origin, "add", config)
			git("-C", origin, "-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "-qm", "invalid configuration")
			git("-C", command.Dir, "pull", "--ff-only", "--quiet")
			fixed := "docker:\n  cache:\n    images: [redis:7]\n"
			if err := os.WriteFile(filepath.Join(origin, config), []byte(fixed), 0o600); err != nil {
				t.Fatal(err)
			}
			git("-C", origin, "add", config)
			git("-C", origin, "-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "-qm", "correct cache declaration")
			before, err := os.ReadFile(filepath.Join(command.Dir, config))
			if err != nil || string(before) != invalid {
				t.Fatalf("checkout did not retain invalid configuration: %q %v", before, err)
			}
			command.Action = action
			command.HubLayerYAML = nil
			if err := n.CheckDockerCache(command); err != nil {
				t.Fatal(err)
			}
			request := cacheReceive(t, driver.started)
			if !slices.Equal(request.Refs, []string{"redis:7"}) {
				t.Fatalf("resolved corrected refs = %v", request.Refs)
			}
			after, err := os.ReadFile(filepath.Join(command.Dir, config))
			if err != nil || string(after) != fixed {
				t.Fatalf("cache hook did not fast-forward the corrected configuration: %q %v", after, err)
			}
			driver.outcomes <- nil
			cacheState(t, reports, "current")
		})
	}
}

func TestDockerCacheChangesFailuresForceAndRemoval(t *testing.T) {
	n, store, driver, command, reports := cacheFixture(t)
	check := func() {
		t.Helper()
		if err := n.CheckDockerCache(command); err != nil {
			t.Fatal(err)
		}
	}
	check()
	first := cacheReceive(t, driver.started)
	if !slices.Equal(first.Refs, []string{"postgres:16"}) {
		t.Fatalf("hub-only refs = %v", first.Refs)
	}
	if first.VaultBearer == "" {
		t.Fatal("builder has no project registry bearer")
	}
	driver.outcomes <- nil
	installed := cacheState(t, reports, "current")
	if installed.GoldenID == "" || installed.SizeBytes == 0 {
		t.Fatalf("no installed disk: %+v", installed)
	}
	n.prepMu.Lock()
	bearers := len(n.goldenVaultBearers)
	n.prepMu.Unlock()
	if bearers != 0 {
		t.Fatal("finished builder retained its vault bearer")
	}
	check()
	cacheState(t, reports, "current")
	select {
	case <-driver.started:
		t.Fatal("unchanged set rebuilt")
	default:
	}
	command.HubLayerYAML = []byte("docker:\n  cache:\n    images: [postgres:17]\n")
	check()
	cacheReceive(t, driver.started)
	driver.outcomes <- errors.New("pull failed")
	cacheState(t, reports, "failed")
	check()
	cacheState(t, reports, "failed")
	select {
	case <-driver.started:
		t.Fatal("failed set retried")
	default:
	}
	command.Action = "force"
	check()
	cacheReceive(t, driver.started)
	driver.outcomes <- nil
	cacheState(t, reports, "current")
	command.Action = "check"
	command.HubLayerYAML = []byte("docker:\n  cache:\n    images: []\n")
	check()
	if removed := cacheState(t, reports, "current"); removed.GoldenID != "" {
		t.Fatalf("empty list retained disk: %+v", removed)
	}
	key, err := command.Project.BuilderKey()
	if err != nil {
		t.Fatal(err)
	}
	if g, src, err := store.Current(key); g != nil || src != nil || err != nil {
		t.Fatalf("removed cache = %+v %v %v", g, src, err)
	}
	command.HubLayerYAML = []byte("docker:\n  cache:\n    images: [postgres:18]\n")
	check()
	cacheReceive(t, driver.started)
	command.Action = "remove"
	check()
	if r := cacheState(t, reports, "current"); r.GoldenID != "" {
		t.Fatalf("remove retained disk: %+v", r)
	}
	n.BeginShutdown()
	n.preps.Wait()
	if builds, err := store.Recover(); err != nil || len(builds) != 0 {
		t.Fatalf("canceled build not cleaned: %v %v", builds, err)
	}
	if driver.cleaned.Load() != 4 {
		t.Fatalf("cleanup calls = %d", driver.cleaned.Load())
	}
}

func TestDockerCacheLatestListWinsDuringBuild(t *testing.T) {
	n, _, driver, command, reports := cacheFixture(t)
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	cacheReceive(t, driver.started)
	cacheState(t, reports, "building")
	command.HubLayerYAML = []byte("docker:\n  cache:\n    images: [postgres:17]\n")
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	cacheState(t, reports, "stale")
	select {
	case <-driver.started:
		t.Fatal("two cache builders ran concurrently")
	default:
	}
	driver.outcomes <- nil
	next := cacheReceive(t, driver.started)
	if !slices.Equal(next.Refs, []string{"postgres:17"}) {
		t.Fatalf("next refs = %v", next.Refs)
	}
	driver.outcomes <- nil
	if r := cacheState(t, reports, "current"); !slices.Equal(r.Refs, []string{"postgres:17"}) {
		t.Fatalf("old completion replaced desired state: %+v", r)
	}
}

func TestDockerCacheChangedListRetriesAfterFailure(t *testing.T) {
	n, _, driver, command, reports := cacheFixture(t)
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	cacheReceive(t, driver.started)
	driver.outcomes <- errors.New("pull failed")
	cacheState(t, reports, "failed")
	command.HubLayerYAML = []byte("docker:\n  cache:\n    images: [postgres:17]\n")
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	if next := cacheReceive(t, driver.started); !slices.Equal(next.Refs, []string{"postgres:17"}) {
		t.Fatalf("changed refs = %v", next.Refs)
	}
	command.Action = "remove"
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	cacheState(t, reports, "current")
}

func TestDockerCacheRemoveDeletesRenamedKeysAndCancelsOldBuilder(t *testing.T) {
	n, store, driver, command, reports := cacheFixture(t)
	driver.completeAfterCancel = true
	t.Cleanup(func() { driver.outcomes <- nil })
	oldKey, err := command.Project.BuilderKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	cacheReceive(t, driver.started)
	driver.outcomes <- nil
	cacheState(t, reports, "current")
	command.Project.Namespace = "acme/renamed"
	newKey, err := command.Project.BuilderKey()
	if err != nil || newKey == oldKey {
		t.Fatalf("rename did not change cache key: %s %v", newKey, err)
	}
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	cacheReceive(t, driver.started)
	driver.outcomes <- nil
	cacheState(t, reports, "current")
	for _, key := range []string{oldKey, newKey} {
		g, fd, err := store.Current(key)
		if err != nil || g == nil || fd == nil {
			t.Fatalf("missing pre-delete disk %s: %+v %v", key, g, err)
		}
		if err := fd.Close(); err != nil {
			t.Fatal(err)
		}
	}
	command.Action = "force"
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	cacheReceive(t, driver.started)
	// Repository metadata is deliberately unavailable at deletion time.
	remove := protocol.GoldenCheck{ProjectID: command.ProjectID, Action: "remove"}
	if err := n.CheckDockerCache(remove); err != nil {
		t.Fatal(err)
	}
	cacheReceive(t, driver.canceled)
	driver.outcomes <- nil
	if r := cacheState(t, reports, "current"); r.GoldenID != "" {
		t.Fatalf("deletion retained current disk: %+v", r)
	}
	// This deferred probe is consumed by the serialized worker only after the
	// canceled builder has returned, including its deliberately late disk output.
	probe := command
	probe.ProjectID++
	probe.Project.Namespace = "acme/probe"
	probe.Action = "check"
	probe.Image = protocol.GoldenImage{}
	if err := n.CheckDockerCache(probe); err != nil {
		t.Fatal(err)
	}
	cacheState(t, reports, "deferred")
	for _, key := range []string{oldKey, newKey} {
		g, fd, err := store.Current(key)
		if err != nil || g != nil || fd != nil {
			t.Fatalf("builder resurrected %s: %+v %v %v", key, g, fd, err)
		}
	}
	if builds, err := store.Recover(); err != nil || len(builds) != 0 {
		t.Fatalf("canceled builder custody remains: %+v %v", builds, err)
	}
	if err := n.CheckDockerCache(protocol.GoldenCheck{Action: "remove"}); err == nil {
		t.Fatal("accepted removal without a project ID")
	}
}

func TestDockerCacheRemovedKeyAndExplicitRemoveDeleteInstalledDisk(t *testing.T) {
	for _, action := range []string{"check", "remove"} {
		t.Run(action, func(t *testing.T) {
			n, _, driver, command, reports := cacheFixture(t)
			if err := n.CheckDockerCache(command); err != nil {
				t.Fatal(err)
			}
			cacheReceive(t, driver.started)
			driver.outcomes <- nil
			if r := cacheState(t, reports, "current"); r.GoldenID == "" {
				t.Fatal("fixture installed no disk")
			}
			command.Action = action
			command.HubLayerYAML = nil
			if err := n.CheckDockerCache(command); err != nil {
				t.Fatal(err)
			}
			if r := cacheState(t, reports, "current"); r.GoldenID != "" {
				t.Fatalf("removed declaration retained disk: %+v", r)
			}
		})
	}
}

func TestCheckoutReadersSpanHubConfigAndConcurrentPreparations(t *testing.T) {
	n, _, driver, command, _ := cacheFixture(t)
	if err := n.BeginCheckoutRead("prepare-1", command.Dir); err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	go func() { second <- n.BeginCheckoutRead("prepare-2", command.Dir) }()
	if err := cacheReceive(t, second); err != nil {
		t.Fatal(err)
	}
	if n.checkoutLock(command.Dir).TryLock() {
		t.Fatal("fetch acquired checkout during preparations")
	}
	release, err := n.takeCheckoutRead("prepare-1")
	if err != nil || release == nil {
		t.Fatalf("lost configuration lease: %v", err)
	}
	n.EndCheckoutRead("prepare-2")
	if n.checkoutLock(command.Dir).TryLock() {
		t.Fatal("fetch acquired checkout before first source copy finished")
	}
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	select {
	case <-driver.started:
		t.Fatal("check passed a preparation read interval")
	default:
	}
	release()
	cacheReceive(t, driver.started)
	command.Action = "remove"
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
}

func TestDockerCacheReadsCheckoutAndReportsWithoutDriver(t *testing.T) {
	n, _, _, command, reports := cacheFixture(t, nil)
	if err := os.MkdirAll(filepath.Join(command.Dir, ".distributed"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(command.Dir, ".distributed", "sandbox.yaml"), []byte("docker:\n  cache:\n    images: [redis:7]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command.HubLayerYAML = nil
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	deferred := cacheState(t, reports, "deferred")
	if deferred.GoldenID != "" {
		t.Fatal("driver-less worker reported success")
	}
	n.ReplayDockerCacheReports()
	if r := cacheReceive(t, reports); r.State != "deferred" {
		t.Fatalf("reconnect snapshot = %+v", r)
	}
}

func TestDockerCacheRetainsOwnershipWhenRuntimeCleanupFails(t *testing.T) {
	n, store, driver, command, reports := cacheFixture(t)
	driver.cleanupErr = errors.New("runtime deletion failed")
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	first := cacheReceive(t, driver.started)
	driver.outcomes <- nil
	if r := cacheState(t, reports, "failed"); r.GoldenID != "" {
		t.Fatalf("installed attached disk: %+v", r)
	}
	builds, err := store.Recover()
	if err != nil || len(builds) != 1 || builds[0].ID != first.Build.ID {
		t.Fatalf("lost runtime custody: %+v %v", builds, err)
	}
	command.Action = "force"
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	cacheState(t, reports, "failed")
	select {
	case <-driver.started:
		t.Fatal("started another builder while runtime cleanup was unconfirmed")
	default:
	}
}

func TestDockerCacheMissingImageDefersWithoutStartingDriver(t *testing.T) {
	n, _, driver, command, reports := cacheFixture(t)
	command.Image = protocol.GoldenImage{}
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	if r := cacheState(t, reports, "deferred"); r.Failure != "Docker cache VM image has no cached digest" || r.GoldenID != "" {
		t.Fatalf("missing image report = %+v", r)
	}
	select {
	case <-driver.started:
		t.Fatal("builder started without a cached image")
	default:
	}
}

func TestDockerCacheRejectsRedirectedCheckoutBeforeFetching(t *testing.T) {
	n, _, driver, command, reports := cacheFixture(t)
	command.RepositorySource = &protocol.RepositorySource{HTTPSCloneURL: "https://github.com/acme/api.git", SSHCloneURL: "ssh://git@github.com:22/acme/api.git"}
	if err := n.CheckDockerCache(command); err != nil {
		t.Fatal(err)
	}
	if r := cacheState(t, reports, "failed"); r.Failure == "" {
		t.Fatal("redirected checkout had no failure reason")
	}
	select {
	case <-driver.started:
		t.Fatal("redirected checkout started a builder")
	default:
	}
}

func TestCheckoutReadBeginsBeforeHubConfigurationRead(t *testing.T) {
	n, _, _, command, _ := cacheFixture(t)
	if out, err := exec.CommandContext(t.Context(), "git", "-C", command.Dir, "remote", "set-url", "origin", "https://github.com/acme/api.git").CombinedOutput(); err != nil {
		t.Fatalf("set checkout origin: %v %s", err, out)
	}
	if _, err := n.SandboxFileForOperation(t.Context(), "prepare-op", "topic", command.Dir, command.Project, &protocol.RepositorySource{HTTPSCloneURL: "https://github.com/acme/api.git", SSHCloneURL: "ssh://git@github.com:22/acme/api.git"}); err != nil {
		t.Fatal(err)
	}
	if n.checkoutLock(command.Dir).TryLock() {
		t.Fatal("hub config response released the checkout before the VM source copy")
	}
	n.EndCheckoutRead("prepare-op")
	if !n.checkoutLock(command.Dir).TryLock() {
		t.Fatal("abandoned config lease retained the checkout")
	}
	n.checkoutLock(command.Dir).Unlock()
}

func TestDeletedTopicCheckoutReadsKeepActiveReadersAndReleasePendingLeases(t *testing.T) {
	n, _, _, command, _ := cacheFixture(t)
	if err := n.beginCheckoutRead("pending", command.Dir, "deleted", false); err != nil {
		t.Fatal(err)
	}
	n.endTopicCheckoutReads("deleted")
	if !n.checkoutLock(command.Dir).TryLock() {
		t.Fatal("deleted topic retained a pending configuration lease")
	}
	n.checkoutLock(command.Dir).Unlock()
	if err := n.beginCheckoutRead("reading", command.Dir, "deleted", true); err != nil {
		t.Fatal(err)
	}
	n.endTopicCheckoutReads("deleted")
	if n.checkoutLock(command.Dir).TryLock() {
		t.Fatal("cleanup unlocked a configuration request which was still reading")
	}
	if !n.finishCheckoutFile("reading", false) {
		t.Fatal("deleted configuration request was not canceled")
	}
	if !n.checkoutLock(command.Dir).TryLock() {
		t.Fatal("completed canceled reader retained its lease")
	}
	n.checkoutLock(command.Dir).Unlock()
	if err := n.beginCheckoutRead("transfer", command.Dir, "active", true); err != nil {
		t.Fatal(err)
	}
	release, err := n.takeCheckoutRead("transfer")
	if err != nil || release == nil {
		t.Fatalf("transfer checkout read: %v", err)
	}
	n.EndCheckoutRead("transfer")
	n.finishCheckoutFile("transfer", false)
	if n.checkoutLock(command.Dir).TryLock() {
		t.Fatal("redelivery unlocked a preparation which was still copying source")
	}
	release()
	if !n.checkoutLock(command.Dir).TryLock() {
		t.Fatal("preparation retained its transferred lease")
	}
	n.checkoutLock(command.Dir).Unlock()
}
