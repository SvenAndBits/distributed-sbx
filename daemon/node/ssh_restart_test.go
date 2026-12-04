package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/oplog"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

// Only the out-of-process VM replacement is scripted. The node runs its real
// fetch, config, retirement, beforeSetup and readiness paths. The real-VM SSH
// test covers the helper wire, signing and preservation of the guest's disk.
type sshRestartManager struct {
	SandboxManager
	reset func(context.Context, vm.BeforeSetup) error
	start func(context.Context, vm.SSHAgentConfig) (vm.SSHAgentBridge, error)
}

func (m *sshRestartManager) SoftReset(ctx context.Context, _ string, _ uint64, _ *sandbox.Config, _, _ string, before vm.BeforeSetup, _ []sandbox.OAuthGrant, _ *sandbox.StaticService, _ []*vm.StaticSecret, _ protocol.SandboxLogLevel, _ bool, _ vm.ProgressFunc) error {
	return m.reset(ctx, before)
}

func (*sshRestartManager) State(context.Context, string, uint64) (vm.State, error) {
	return vm.StateRunning, nil
}

func (*sshRestartManager) ProvisionSSH(context.Context, string, uint64, sshkeys.Snapshot) (vm.SSHUser, error) {
	return vm.SSHUser{UID: "1000"}, nil
}

func (m *sshRestartManager) StartSSHAgent(ctx context.Context, _ string, _ uint64, cfg vm.SSHAgentConfig) (vm.SSHAgentBridge, error) {
	return m.start(ctx, cfg)
}

type sshRestartAuthority struct {
	SSHAuthority
	application sshkeys.Application
}

func (a *sshRestartAuthority) SSHContext(context.Context, string, uint64) (sshkeys.TopicState, error) {
	return sshkeys.TopicState{Epoch: a.application.Binding.Epoch, Pending: &a.application}, nil
}

func (a *sshRestartAuthority) ApplySSH(_ context.Context, _ string, binding sshkeys.Binding) (sshkeys.Application, error) {
	application := a.application
	application.Binding = binding
	return application, nil
}

type sshRestartBridge struct {
	done chan struct{}
	once sync.Once
}

func (b *sshRestartBridge) Done() <-chan struct{} { return b.done }
func (b *sshRestartBridge) Wait() error           { <-b.done; return nil }
func (b *sshRestartBridge) Close() error {
	b.once.Do(func() { close(b.done) })
	return nil
}

func sshRestartCheckout(t *testing.T) string {
	t.Helper()
	upstream := t.TempDir()
	configDir := filepath.Join(upstream, ".distributed")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte("image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(t.TempDir(), "checkout")
	for _, args := range [][]string{
		{"init", "--initial-branch=main"},
		{"add", "."},
		{"-c", "user.name=suite", "-c", "user.email=suite@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "sandbox config"},
		{"clone", "-q", upstream, checkout},
	} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = upstream
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return checkout
}

func sshRestartNode(t *testing.T) (*Node, *sshRestartManager, *topicSSH) {
	t.Helper()
	oldPrep := &sandboxPrep{generation: 7, status: prepReady}
	started := make(chan struct{})
	close(started)
	old := &topicSSH{preparation: oldPrep, started: started, bridge: &unknownSSHCleanup{done: started}}
	manager := &sshRestartManager{}
	n := &Node{
		prep:         map[string]*sandboxPrep{"topic": oldPrep},
		sshBindings:  map[string]*topicSSH{protocol.TopicResourceIdentity("topic", 7): old},
		lifecycleCtx: t.Context(),
	}
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandbox(manager, catalog, func(context.Context, string) (CloneCredential, error) {
		// Fetch/config precede helper cleanup, but must already revoke signing.
		if !old.retired.Load() {
			t.Fatal("old SSH authority remained live while composing the restart")
		}
		return CloneCredential{Project: protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "owner/repo"}, Source: &protocol.RepositorySource{SSHCloneURL: "git@github.com:owner/repo.git", HTTPSCloneURL: "https://github.com/owner/repo.git"}, Present: true, Repo: "owner/repo", Token: "restart-token"}, nil
	}, nil)
	n.UseSandboxDiagnostics(func(context.Context) (protocol.SandboxDiagnostics, error) {
		return protocol.SandboxDiagnostics{LogLevel: protocol.SandboxLogInfo}, nil
	})
	n.UseOperationOutput(&oplog.Store{Dir: t.TempDir()})
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), nil, nil)
	n.UseSSH(&sshRestartAuthority{application: sshkeys.Application{
		Binding:  sshkeys.Binding{OperationID: "restart", Generation: 7, Epoch: 2, Revision: 1},
		Snapshot: sshkeys.Snapshot{Revision: 1, Keys: []sshkeys.Key{}, KnownHosts: sshkeys.BundledKnownHosts()},
	}})
	manager.start = func(ctx context.Context, cfg vm.SSHAgentConfig) (vm.SSHAgentBridge, error) {
		if err := cfg.Apply(ctx, "replacement-boot"); err != nil {
			return nil, err
		}
		return &sshRestartBridge{done: make(chan struct{})}, nil
	}
	t.Cleanup(func() {
		n.mu.Lock()
		current := n.sshBindings[protocol.TopicResourceIdentity("topic", 7)]
		n.mu.Unlock()
		if current != nil && current != old {
			if err := n.CloseSSH(context.Background()); err != nil {
				t.Error(err)
			}
		}
	})
	return n, manager, old
}

func sshRestartPreparation(n *Node, ctx context.Context, manager SandboxManager) *sandboxPrep {
	p := &sandboxPrep{project: protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "owner/repo"}, generation: 7, status: prepPreparing, vaultOperationID: "restart", effective: &protocol.EffectiveSandboxConfig{YAML: []byte("image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\n")}}
	p.fail = func(failure string) { n.failReset(ctx, "topic", p, manager, failure) }
	n.prep["topic"] = p
	return p
}

func sshRestartOutput(t *testing.T, n *Node) string {
	t.Helper()
	view, err := n.OperationOutput().Read(protocol.TopicResourceIdentity("topic", 7), "")
	if err != nil {
		t.Fatal(err)
	}
	if !view.Finished {
		t.Fatal("restart output was not finished")
	}
	var lines []string
	for _, event := range view.Events {
		lines = append(lines, event.Line)
	}
	return strings.Join(lines, "\n")
}

func TestSSHRestartUnknownCleanupReplacedAndRetry(t *testing.T) {
	for _, failFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed_first_reset=%t", failFirst), func(t *testing.T) {
			n, manager, old := sshRestartNode(t)
			checkout := sshRestartCheckout(t)
			identity := protocol.TopicResourceIdentity("topic", 7)
			if err := n.validateSSHBinding("topic", identity, old); err != nil {
				t.Fatalf("old binding must initially be live: %v", err)
			}
			calls := 0
			manager.reset = func(ctx context.Context, before vm.BeforeSetup) error {
				calls++
				if n.sshBindings[identity] != old || !old.retired.Load() {
					t.Fatal("unknown helper lost custody before VM replacement")
				}
				if err := n.validateSSHBinding("topic", identity, old); err == nil {
					t.Fatal("old binding can authorize a request or signature reply during reset")
				}
				if failFirst && calls == 1 {
					return errors.New("snapshot failed before replacement")
				}
				if err := before(ctx); err != nil {
					return err
				}
				if held := n.sshBindings[identity]; held == nil || held == old || held.retired.Load() {
					t.Fatal("confirmed replacement did not install a new live binding")
				}
				return nil
			}
			p := sshRestartPreparation(n, t.Context(), manager)
			n.softResetSandbox(t.Context(), "topic", checkout, p)
			if failFirst {
				if calls != 1 || p.status != prepReady || p.failure != "snapshot failed before replacement" || p.phase != protocol.PhaseRestartingVM {
					t.Fatalf("failed reset lost its retained VM or failure: calls=%d prep=%+v", calls, p)
				}
				if n.sshBindings[identity] != old || !old.retired.Load() {
					t.Fatal("failed reset released unconfirmed helper custody")
				}
				if err := n.validateSSHBinding("topic", identity, old); err == nil {
					t.Fatal("retained VM readiness revived old signing authority")
				}
				if output := sshRestartOutput(t, n); !strings.Contains(output, p.failure) {
					t.Fatalf("reset failure missing from output: %s", output)
				}
				p = sshRestartPreparation(n, t.Context(), manager)
				n.softResetSandbox(t.Context(), "topic", checkout, p)
			}
			wantCalls := 1
			if failFirst {
				wantCalls++
			}
			if calls != wantCalls || p.status != prepReady || p.failure != "" {
				t.Fatalf("replacement did not settle: calls=%d prep=%+v", calls, p)
			}
			current := n.sshBindings[identity]
			if current == nil || current == old || current.application.Binding.BootID != "replacement-boot" {
				t.Fatal("reset did not replace old SSH custody")
			}
			if err := n.validateSSHBinding("topic", identity, current); err != nil {
				t.Fatalf("replacement binding is unusable: %v", err)
			}
			output := sshRestartOutput(t, n)
			if !strings.Contains(output, "SSH helper cleanup unconfirmed; continuing VM replacement") || strings.Contains(output, "snapshot failed before replacement") {
				t.Fatalf("restart did not produce its own cleanup diagnostics: %s", output)
			}
		})
	}
}

// cancelingFleetBridge cancels the restart's context when it is closed.
type cancelingFleetBridge struct{ cancel context.CancelFunc }

func (cancelingFleetBridge) Done() <-chan struct{} { return nil }
func (cancelingFleetBridge) Wait() error           { return nil }
func (b cancelingFleetBridge) Close() error {
	b.cancel()
	return nil
}

func (cancelingFleetBridge) Configure(context.Context, []fleet.Target) (string, error) {
	return "", nil
}

func TestSSHRestartStartupCleanupFailureUsesRestartOutput(t *testing.T) {
	n, manager, old := sshRestartNode(t)
	checkout := sshRestartCheckout(t)
	old.started = make(chan struct{}) // The old helper's startup has not returned.
	old.bridge = nil
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// The Fleet binding the old SSH helper owns is retired first, inside the
	// SSH retirement and after every earlier cancellation check: its close
	// deterministically interrupts the pending startup cleanup.
	fleetStarted := make(chan struct{})
	close(fleetStarted)
	n.fleetBindings = map[string]*topicFleet{protocol.TopicResourceIdentity("topic", 7): {
		sshOwner: old, started: fleetStarted, bridge: cancelingFleetBridge{cancel: cancel},
	}}
	manager.reset = func(context.Context, vm.BeforeSetup) error {
		t.Fatal("ordinary startup cleanup failure reached VM replacement")
		return nil
	}
	prior, err := n.OperationOutput().Start(protocol.TopicResourceIdentity("topic", 7), "prior")
	if err != nil {
		t.Fatal(err)
	}
	prior.Write([]byte("previous operation's output\n"))
	if err := prior.Finish(); err != nil {
		t.Fatal(err)
	}
	p := sshRestartPreparation(n, ctx, manager)
	n.softResetSandbox(ctx, "topic", checkout, p)
	if p.phase != protocol.PhaseRestartingVM || !strings.Contains(p.failure, "SSH startup cleanup: context canceled") {
		t.Fatalf("cleanup failure was not reported in restart phase: %+v", p)
	}
	output := sshRestartOutput(t, n)
	if strings.Contains(output, "previous operation") || !strings.Contains(output, protocol.PhaseRestartingVM) || !strings.Contains(output, p.failure) {
		t.Fatalf("cleanup failure did not replace stale output: %s", output)
	}
	if !old.retired.Load() || !n.sshHeld(protocol.TopicResourceIdentity("topic", 7)) {
		t.Fatal("interrupted startup cleanup lost retired helper custody")
	}
}

func TestSSHRestartVMReplacementCannotClearNewBinding(t *testing.T) {
	identity := protocol.TopicResourceIdentity("topic", 7)
	old := &topicSSH{}
	n := &Node{sshBindings: map[string]*topicSSH{identity: old}}
	n.sshVMReplaced(identity, old)
	if !old.retired.Load() || n.sshHeld(identity) {
		t.Fatal("confirmed VM replacement did not settle exact old binding")
	}
	current := &topicSSH{}
	n.sshBindings[identity] = current
	for _, captured := range []*topicSSH{old, nil} {
		n.sshVMReplaced(identity, captured)
		if err := n.retireSSHBinding(t.Context(), identity, captured); err != nil {
			t.Fatal(err)
		}
		if current.retired.Load() || n.sshBindings[identity] != current {
			t.Fatal("delayed old cleanup retired the replacement's binding")
		}
	}
}
