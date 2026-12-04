package node_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relayca"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

// As in the SSH restart wiring tests, only the out-of-process VM driver is
// scripted. Lifecycle acceptance, TLS validation, bootstrap callbacks, terminal
// reports and durable custody are production code. The smoke runs the same
// installer with real distro commands in real VMs.
type relayBootstrapDriver struct {
	*recordingSandbox
	called     chan string
	release    chan struct{}
	calls      atomic.Int32
	proxyCalls atomic.Int32
}

func (r *relayBootstrapDriver) RunAsRoot(ctx context.Context, script, _ string, env map[string]string) (string, string, int, error) {
	if strings.HasSuffix(script, " relay-proxy start") {
		var config vm.RelayProxyConfig
		if err := json.Unmarshal([]byte(env[vm.RelayProxyConfigEnv]), &config); err != nil {
			return "", "", 0, err
		}
		if config.TLS == nil || config.TLS.PrivateKey == "" || strings.Contains(script, config.TLS.PrivateKey) {
			return "", "", 0, fmt.Errorf("proxy key must travel only through exec environment")
		}
		r.proxyCalls.Add(1)
		return `{"up":true,"port":31000}`, "", 0, nil
	}
	r.calls.Add(1)
	r.called <- script
	select {
	case <-r.release:
		return "", "", 0, nil
	case <-ctx.Done():
		return "", "", 0, ctx.Err()
	}
}

func (r *relayBootstrapDriver) GuestRootShell(string, uint64) (node.RootShell, bool) { return r, true }

func (*relayBootstrapDriver) Home(context.Context) (string, error) { return "/home/test", nil }

func (*relayBootstrapDriver) ProvisionSSH(context.Context, string, uint64, sshkeys.Snapshot) (vm.SSHUser, error) {
	return vm.SSHUser{UID: "1000"}, nil
}

type relayTestBridge struct {
	done chan struct{}
	once sync.Once
}

func (b *relayTestBridge) Done() <-chan struct{} { return b.done }
func (b *relayTestBridge) Wait() error           { <-b.done; return nil }
func (b *relayTestBridge) Close() error          { b.once.Do(func() { close(b.done) }); return nil }
func (r *relayBootstrapDriver) StartSSHAgent(ctx context.Context, _ string, _ uint64, cfg vm.SSHAgentConfig) (vm.SSHAgentBridge, error) {
	if err := cfg.Apply(ctx, fmt.Sprintf("boot-%d", r.calls.Load())); err != nil {
		return nil, err
	}
	return &relayTestBridge{done: make(chan struct{})}, nil
}

func (r *relayBootstrapDriver) Prepare(ctx context.Context, topic string, generation uint64, cfg *sandbox.Config, checkout, token string, before vm.BeforeSetup, registry *vm.RegistryAuth, oauth []sandbox.OAuthGrant, service *sandbox.StaticService, static []*vm.StaticSecret, level protocol.SandboxLogLevel, hubMCP bool, report vm.ProgressFunc) error {
	if err := r.recordingSandbox.Prepare(ctx, topic, generation, cfg, checkout, token, before, registry, oauth, service, static, level, hubMCP, report); err != nil {
		return err
	}
	return before(ctx)
}

func (r *relayBootstrapDriver) SoftReset(ctx context.Context, topic string, generation uint64, cfg *sandbox.Config, checkout, token string, before vm.BeforeSetup, oauth []sandbox.OAuthGrant, service *sandbox.StaticService, static []*vm.StaticSecret, level protocol.SandboxLogLevel, hubMCP bool, report vm.ProgressFunc) error {
	if err := r.recordingSandbox.SoftReset(ctx, topic, generation, cfg, checkout, token, before, oauth, service, static, level, hubMCP, report); err != nil {
		return err
	}
	return before(ctx)
}

type relayTestSSH struct {
	node.SSHAuthority
	ledger *node.AcceptanceStore
}

func (a *relayTestSSH) SSHContext(_ context.Context, topic string, generation uint64) (sshkeys.TopicState, error) {
	record, _, err := a.ledger.Read(topic)
	if err != nil {
		return sshkeys.TopicState{}, err
	}
	if record.Current == nil {
		return sshkeys.TopicState{}, fmt.Errorf("no current test custody")
	}
	return sshkeys.TopicState{Epoch: record.Current.Revision, Pending: &sshkeys.Application{
		Binding:  sshkeys.Binding{OperationID: record.Current.OperationID, Generation: generation, Epoch: record.Current.Revision, Revision: 1},
		Snapshot: sshkeys.Snapshot{Revision: 1, Keys: []sshkeys.Key{}, KnownHosts: sshkeys.BundledKnownHosts()},
	}}, nil
}

func (*relayTestSSH) ApplySSH(_ context.Context, _ string, binding sshkeys.Binding) (sshkeys.Application, error) {
	return sshkeys.Application{Binding: binding, Snapshot: sshkeys.Snapshot{Revision: 1, Keys: []sshkeys.Key{}, KnownHosts: sshkeys.BundledKnownHosts()}}, nil
}

func TestGuestRelayBootstrapPrecedesReadyAndRecoversConsumedExpiry(t *testing.T) {
	const topic = "tpc_0123456789abcdef"
	checkout, _ := gitSandboxCheckout(t, "image: ghcr.io/acme/dev:1\nharnesses: [claude-code]\nrelay:\n  leases:\n    - {key: app, port: 3000}\n")
	driver := &relayBootstrapDriver{recordingSandbox: newRecordingSandbox(), called: make(chan string, 8), release: make(chan struct{}, 8)}
	n := nodeWith(t, node.Config{})
	n.UseSandbox(driver, catalog(t), tokenFor("clone-token"), registryFor("registry-token"))
	marks := preparedMarks(t, n)
	sandboxStores(t, n)
	ledger := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "custody")}
	sink := &lifecycleSink{}
	n.UseLifecycleCustody(ledger, sink.announce)
	n.UseSSH(&relayTestSSH{ledger: ledger})
	ca, err := relayca.New("relay.example", "guest", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	material := func(offset time.Duration) *protocol.RelayGuestTLS {
		leaf, err := ca.Issue("t0123456789abcdef", time.Now().Add(offset))
		if err != nil {
			t.Fatal(err)
		}
		key, err := x509.MarshalPKCS8PrivateKey(leaf.PrivateKey)
		if err != nil {
			t.Fatal(err)
		}
		return &protocol.RelayGuestTLS{CA: string(ca.CertificatePEM), Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Certificate[0]})), PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})), ExpiresAt: leaf.Leaf.NotAfter.Format(time.RFC3339Nano)}
	}
	command := prepareCommand(t, topic, checkout)
	command.Revision = 1
	command.Relay = &protocol.RelayAuthority{Authority: "relay.example:31000", Scheme: "https"}
	command.RelayLeases = []protocol.RelayLeaseBoot{{Key: "app", Subdomain: "app", Port: 3000}}
	var consumed string
	for index, kind := range []protocol.OperationKind{protocol.OperationPrepare, protocol.OperationRestart, protocol.OperationRecreate, protocol.OperationRearmRelay} {
		command.Kind, command.OperationID, command.Revision = kind, fmt.Sprintf("op_relay_%d", index), uint64(index+1)
		if kind == protocol.OperationRecreate {
			command.Generation = 2
			command.Cleanup = hardResetCommand(t, topic, checkout).Cleanup
		}
		if kind == protocol.OperationRearmRelay {
			command.Cleanup = protocol.TopicResources{}
		}
		command.RelayTLS = material(0)
		consumed = command.RelayTLS.ExpiresAt
		if err := n.AcceptLifecycleCommand(command); err != nil {
			t.Fatal(err)
		}
		script := awaitCall(t, driver.called)
		if !strings.Contains(script, command.RelayTLS.CA) || strings.Contains(script, command.RelayTLS.PrivateKey) {
			t.Fatal("bootstrap did not install only the public guest CA")
		}
		wantState := "preparing"
		if kind == protocol.OperationRearmRelay {
			wantState = "ready"
		}
		if state, ok := n.TopicPreparation(topic); !ok || state.Status != wantState {
			t.Fatalf("ready before trust installation: %+v", state)
		}
		redelivery := command
		redelivery.RelayTLS = material(time.Minute)
		if err := n.AcceptLifecycleCommand(redelivery); err != nil {
			t.Fatal(err)
		}
		driver.release <- struct{}{}
		report := awaitTerminalLifecycleReport(t, sink)
		if report.Status != protocol.OperationSucceeded || report.RelayLeafExpiresAt != consumed || report.RelayProxy == nil || !report.RelayProxy.Up {
			t.Fatalf("terminal trust evidence: %+v", report)
		}
		if driver.calls.Load() != int32(index+1) || driver.proxyCalls.Load() != int32(index+1) {
			t.Fatal("redelivery repeated guest bootstrap")
		}
		stored, _, err := ledger.Read(topic)
		if err != nil || stored.LastApplied == nil || stored.LastApplied.RelayLeafExpiresAt != consumed {
			t.Fatalf("persisted expiry: %+v %v", stored.LastApplied, err)
		}
		data, err := os.ReadFile(filepath.Join(ledger.Dir, topic+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "privateKey") || strings.Contains(string(data), command.RelayTLS.PrivateKey) {
			t.Fatal("custody persisted the leaf key")
		}
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := nodeWith(t, node.Config{})
	restarted.UseSandbox(driver, catalog(t), tokenFor("clone-token"), registryFor("registry-token"))
	restarted.UseSandboxPreparations(&sandbox.PreparedStore{Dir: marks.Dir})
	restarted.UseLifecycleCustody(&node.AcceptanceStore{Dir: ledger.Dir}, nil)
	if err := restarted.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatal(err)
	}
	inventory := restarted.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{{TopicID: topic, Generation: 2, Repo: command.Repo, Dir: checkout, EffectiveSandboxConfig: command.EffectiveSandboxConfig}}})
	if len(inventory.Reports) != 1 || inventory.Reports[0].RelayLeafExpiresAt != consumed || inventory.Reports[0].Outcome != protocol.OperationSucceeded {
		t.Fatalf("recovered trust evidence: %+v", inventory.Reports)
	}
}
