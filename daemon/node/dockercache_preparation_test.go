package node_test

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type cachePreparationGate struct {
	*recordingSandbox
	entered  chan string
	releases map[string]chan struct{}
}

func (g *cachePreparationGate) Prepare(ctx context.Context, topic string, generation uint64, cfg *sandbox.Config, checkout, token string, before vm.BeforeSetup, registry *vm.RegistryAuth, oauth []sandbox.OAuthGrant, service *sandbox.StaticService, secrets []*vm.StaticSecret, level protocol.SandboxLogLevel, hubMCP bool, progress vm.ProgressFunc) error {
	g.entered <- topic
	select {
	case <-g.releases[topic]:
	case <-ctx.Done():
		return ctx.Err()
	}
	return g.recordingSandbox.Prepare(ctx, topic, generation, cfg, checkout, token, before, registry, oauth, service, secrets, level, hubMCP, progress)
}

func TestDockerCacheWaitsForBothConcurrentPreparationSourceCopies(t *testing.T) {
	fake := &cachePreparationGate{recordingSandbox: newRecordingSandbox(), entered: make(chan string, 2), releases: map[string]chan struct{}{"one": make(chan struct{}), "two": make(chan struct{})}}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(fake, catalog(t), tokenFor("clone-token"), registryFor("registry-token"))
	checkout := sandboxedCheckoutWithConfig(t, "docker:\n  cache:\n    images: [redis:7]\n")
	origin := filepath.Join(t.TempDir(), "origin")
	for _, args := range [][]string{{"init", "--bare", "-q", origin}, {"-C", checkout, "init", "-q"}, {"-C", checkout, "remote", "add", "origin", origin}} {
		if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	n.UseProjects(&projects.Checkout{Dir: filepath.Dir(checkout)})
	store, err := golden.Open(filepath.Join(t.TempDir(), "golden"))
	if err != nil {
		t.Fatal(err)
	}
	reports := make(chan protocol.DockerCacheReport, 10)
	n.UseDockerCache(store, nil, func(r protocol.DockerCacheReport) { reports <- r })
	n.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}, nil)
	stamp := testSandboxStamp(t, checkout)
	project := testProject("acme/widgets")
	for _, topic := range []string{"one", "two"} {
		if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{TopicID: topic, OperationID: "prepare-" + topic, Kind: protocol.OperationPrepare, Generation: 1, ImageTag: testImageTag, Project: project, Repo: project.Namespace, Dir: checkout, EffectiveSandboxConfig: stamp}); err != nil {
			t.Fatal(err)
		}
	}
	first := awaitCall(t, fake.entered)
	second := awaitCall(t, fake.entered)
	if first == second {
		t.Fatal("one preparation entered twice")
	}
	if err := n.CheckDockerCache(protocol.GoldenCheck{Project: project, ProjectID: 7, Dir: checkout, Image: protocol.GoldenImage{Digest: "sha256:cached"}, Action: "check"}); err != nil {
		t.Fatal(err)
	}
	select {
	case report := <-reports:
		t.Fatalf("check raced both source copies: %+v", report)
	default:
	}
	close(fake.releases[first])
	awaitPrep(t, n, first, "ready")
	select {
	case report := <-reports:
		t.Fatalf("check raced the second source copy: %+v", report)
	default:
	}
	close(fake.releases[second])
	awaitPrep(t, n, second, "ready")
	deadline := time.NewTimer(callBudget)
	defer deadline.Stop()
	for {
		select {
		case report := <-reports:
			if report.State == "deferred" {
				return
			}
		case <-deadline.C:
			t.Fatal("check did not run after both preparations finished")
		}
	}
}
