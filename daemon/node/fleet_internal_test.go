package node

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

// Only public input is supplied by this compositor fixture. It cannot sign or
// authorize a Fleet request; full authorization belongs to the hub tests.
type fleetPublicFixture struct {
	FleetAuthority
	targets []fleet.Target
}

// Fleet retirement is node-local. Real Bash PTYs and directories exercise its
// boundaries without another daemon E2E.
func fleetRetirementNode(t *testing.T) *Node {
	t.Helper()
	n, err := New(Config{ID: "node", Env: []string{"PATH=" + os.Getenv("PATH")}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	n.UseFleet(fleetPublicFixture{})
	return n
}

// closingFleetBridge stands in for the guest Fleet helper, which needs a booted
// VM: it records whether retirement closed it.
type closingFleetBridge struct {
	unknownSSHCleanup
	closed atomic.Bool
}

func (b *closingFleetBridge) Close() error { b.closed.Store(true); return nil }

func (*closingFleetBridge) Configure(context.Context, []fleet.Target) (string, error) {
	return "", nil
}

func TestFleetPreparationRejectsForgetAndShutdown(t *testing.T) {
	n := fleetRetirementNode(t)
	n.mu.Lock()
	n.forgetting = map[string]bool{"topic": true}
	n.mu.Unlock()
	if _, _, err := n.newTopicFleet("topic", 1, nil, sshkeys.Binding{}); err == nil {
		t.Fatal("preparation published behind forget snapshot")
	}
	n.mu.Lock()
	delete(n.forgetting, "topic")
	n.mu.Unlock()
	n.BeginShutdown()
	if _, _, err := n.newTopicFleet("topic", 1, nil, sshkeys.Binding{}); err == nil {
		t.Fatal("preparation published behind shutdown snapshot")
	}
	if len(n.fleetBindings) != 0 {
		t.Fatal("rejected preparation retained custody")
	}
}

func TestFleetForgetRetiresPreparationCapturedBeforeAllocation(t *testing.T) {
	n := fleetRetirementNode(t)
	held, created, err := n.newTopicFleet("topic", 1, nil, sshkeys.Binding{})
	if err != nil || !created {
		t.Fatalf("reserve pending preparation: %v", err)
	}
	// Retirement must join startup rather than retire a half-started binding.
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := n.retireFleetBinding(cancelled, protocol.TopicResourceIdentity("topic", 1), held); !errors.Is(err, context.Canceled) {
		t.Fatalf("pending preparation was not joined: %v", err)
	}
	live, err := pty.Start(pty.Spec{
		Argv: []string{"bash", "--noprofile", "--norc", "-c", "IFS= read -r line"},
		Env:  n.cfg.Env, Cols: 80, Rows: 24,
	})
	if err != nil {
		close(held.started)
		t.Fatal(err)
	}
	n.mu.Lock()
	n.terminals["terminal"] = &terminal{Terminal: protocol.Terminal{ID: "terminal", TopicID: "topic"}, live: live}
	n.mu.Unlock()
	// Hold the terminal's End inside its first process-table read.
	ending, releaseEnd := gatePS(t).hold(t)
	done := make(chan error, 1)
	go func() { done <- n.forgetTopic("topic") }()
	select {
	case <-ending:
	case <-time.After(5 * time.Second):
		close(held.started)
		t.Fatal("forget did not reach process termination")
	}
	// The forget snapshot now owns this pending preparation. Finish its
	// startup after the snapshot, as an in-flight guest helper start could do.
	bridge := &closingFleetBridge{unknownSSHCleanup: unknownSSHCleanup{done: make(chan struct{})}}
	held.bridge = bridge
	close(held.started)
	if _, _, err := n.newTopicFleet("topic", 2, nil, sshkeys.Binding{}); err == nil {
		releaseEnd()
		t.Fatal("new preparation escaped the forget snapshot")
	}
	if bridge.closed.Load() {
		releaseEnd()
		t.Fatal("the Fleet binding was retired before process termination")
	}
	releaseEnd()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("forget did not join captured preparation")
	}
	if !bridge.closed.Load() {
		t.Fatal("forget did not retire the captured binding")
	}
	if len(n.fleetBindings) != 0 {
		t.Fatal("forgotten preparation retained custody")
	}
}

func (f fleetPublicFixture) FleetConfig(context.Context, string, uint64) ([]fleet.Target, error) {
	return slices.Clone(f.targets), nil
}

func TestFleetExactEgressKeepsProjectAndVaultValidationSeparate(t *testing.T) {
	n := &Node{fleetAuthority: fleetPublicFixture{targets: []fleet.Target{{Host: "2001:db8::2", Port: 2222}, {Host: "10.20.30.40", Port: 22}, {Host: "db.example.com", Port: 22}, {Host: "10.20.30.40", Port: 22}}}}
	cfg := &sandbox.Config{}
	cfg.Network.Allow = []string{".example.org:443"}
	p := &sandboxPrep{generation: 7}
	if !n.composeFleetNetwork(t.Context(), "topic", cfg, p) {
		t.Fatal("exact Fleet destinations were refused")
	}
	want := []string{"10.20.30.40:22", "[2001:db8::2]:2222", "db.example.com:22"}
	if !slices.Equal(p.fleetAllow, want) {
		t.Fatalf("Fleet boot set: %v", p.fleetAllow)
	}
	if !slices.Equal(cfg.Network.Allow, append([]string{".example.org:443"}, want...)) {
		t.Fatalf("existing rules changed: %v", cfg.Network.Allow)
	}
}

func TestFleetCapturedCleanupCannotRetireReplacement(t *testing.T) {
	identity := protocol.TopicResourceIdentity("topic", 7)
	oldSSH, newSSH := &topicSSH{}, &topicSSH{}
	old := &topicFleet{sshOwner: oldSSH}
	n := &Node{sshBindings: map[string]*topicSSH{identity: oldSSH}, fleetBindings: map[string]*topicFleet{identity: old}}
	n.sshVMReplaced(identity, oldSSH)
	if !old.retired.Load() || n.fleetBindings[identity] != nil {
		t.Fatal("confirmed VM replacement retained old Fleet custody")
	}
	replacement := &topicFleet{sshOwner: newSSH}
	n.sshBindings[identity] = newSSH
	n.fleetBindings[identity] = replacement
	n.sshVMReplaced(identity, oldSSH)
	if err := n.retireFleetBinding(t.Context(), identity, old); err != nil {
		t.Fatal(err)
	}
	if replacement.retired.Load() || n.fleetBindings[identity] != replacement {
		t.Fatal("late Fleet cleanup retired the replacement")
	}
}

// Unknown remote FFI cleanup is inaccessible at this unit boundary. Production
// helper EOF/cancellation is exercised by the real guest broker socket tests.
type unknownFleetCleanup struct{ unknownSSHCleanup }

func (*unknownFleetCleanup) Configure(context.Context, []fleet.Target) (string, error) {
	return "", errors.New("lost runtime")
}

func TestFleetUnknownGuestCleanupRetainsCombinedSigningCustody(t *testing.T) {
	identity := protocol.TopicResourceIdentity("topic", 7)
	started := make(chan struct{})
	close(started)
	sshHeld := &topicSSH{started: started}
	fleetHeld := &topicFleet{started: started, sshOwner: sshHeld, bridge: &unknownFleetCleanup{unknownSSHCleanup{done: started}}}
	n := &Node{sshBindings: map[string]*topicSSH{identity: sshHeld}, fleetBindings: map[string]*topicFleet{identity: fleetHeld}}
	if err := n.retireSSH(t.Context(), identity); err == nil {
		t.Fatal("unknown Fleet cleanup reported success")
	}
	if n.sshBindings[identity] != sshHeld || n.fleetBindings[identity] != fleetHeld {
		t.Fatal("unknown Fleet cleanup lost manifest custody")
	}
	if !n.sshVMsRemoved(protocol.TopicResources{Signing: []string{identity}, VMs: []string{protocol.SandboxResourceIdentity("topic", 7)}}) {
		t.Fatal("confirmed VM deletion did not settle helper cleanup")
	}
	if n.sshHeld(identity) {
		t.Fatal("confirmed VM deletion retained Fleet custody")
	}
}

// publishingFleetBridge stands in for the guest Fleet helper, which needs a
// booted VM: it records the targets it was asked to publish.
type publishingFleetBridge struct {
	unknownFleetCleanup
	published []fleet.Target
}

func (b *publishingFleetBridge) Configure(_ context.Context, targets []fleet.Target) (string, error) {
	b.published = slices.Clone(targets)
	return "/run/distributed/fleet/ssh_config", nil
}

func TestTopicFleetListServesTheVaultBearersTopicGeneration(t *testing.T) {
	ready := make(chan struct{})
	close(ready)
	targets := []fleet.Target{{ID: "machine-1", Name: "Database", Aliases: []string{"db"}, Account: "diagnostics"}}
	bridge := &publishingFleetBridge{}
	held := &topicFleet{started: ready, bridge: bridge, validate: func(context.Context) error { return nil }}
	n := &Node{
		prep:           map[string]*sandboxPrep{},
		fleetAuthority: fleetPublicFixture{targets: targets},
		fleetBindings:  map[string]*topicFleet{protocol.TopicResourceIdentity("mine", 3): held},
	}
	p := &sandboxPrep{status: prepReady, generation: 3}
	n.prep["mine"] = p
	bearer := vaultTestCredential(t, n, p, 0)
	n.prep["other"] = &sandboxPrep{status: prepReady, generation: 3}
	otherBearer := vaultTestCredential(t, n, n.prep["other"], 0)

	for _, bad := range []string{"", "hub-token", "sst_retired", "vlt_unissued"} {
		if _, err := n.TopicFleetList(t.Context(), bad); !errors.Is(err, ErrVaultUnauthorized) {
			t.Fatalf("bearer %q: %v", bad, err)
		}
	}
	listing, err := n.TopicFleetList(t.Context(), bearer)
	if err != nil {
		t.Fatal(err)
	}
	if listing.ConfigPath != "/run/distributed/fleet/ssh_config" || len(listing.Machines) != 1 ||
		listing.Machines[0].ID != "machine-1" || listing.Machines[0].Target != fleet.Alias("machine-1") ||
		!slices.EqualFunc(bridge.published, targets, func(a, b fleet.Target) bool { return a.ID == b.ID }) {
		t.Fatalf("listing = %+v, published %+v", listing, bridge.published)
	}
	// The other topic's bearer names its own topic, which has no Fleet binding.
	if _, err := n.TopicFleetList(t.Context(), otherBearer); err == nil || errors.Is(err, ErrVaultUnauthorized) {
		t.Fatalf("other topic reached this topic's Fleet: %v", err)
	}
	// A reset retires the preparation and with it the bearer.
	n.prep["mine"] = &sandboxPrep{status: prepReady, generation: 4}
	if _, err := n.TopicFleetList(t.Context(), bearer); !errors.Is(err, ErrVaultUnauthorized) {
		t.Fatalf("retired bearer: %v", err)
	}
}

// stickyFleetClose stands in for the guest Fleet helper, which needs a booted
// VM: every Close returns the same error, as a bridge that keeps its first
// close's outcome does.
type stickyFleetClose struct {
	closingFleetBridge
	err    error
	closes atomic.Int32
}

func (b *stickyFleetClose) Close() error { b.closes.Add(1); return b.err }

// fleetCloseNode holds one topic's Git and Fleet bindings, as a ready topic
// with Fleet access does, and records the node's log.
func fleetCloseNode(bridge vm.FleetAgentBridge) (*Node, *strings.Builder, string) {
	identity := protocol.TopicResourceIdentity("topic", 7)
	started := make(chan struct{})
	close(started)
	sshHeld := &topicSSH{started: started, bridge: &closingFleetBridge{unknownSSHCleanup: unknownSSHCleanup{done: started}}}
	fleetHeld := &topicFleet{started: started, sshOwner: sshHeld, bridge: bridge}
	logged := &strings.Builder{}
	n := &Node{
		cfg:           Config{Logger: slog.New(slog.NewTextHandler(logged, nil))},
		sshBindings:   map[string]*topicSSH{identity: sshHeld},
		fleetBindings: map[string]*topicFleet{identity: fleetHeld},
	}
	return n, logged, identity
}

// guestGoneRead is the error the observed Restart failure carried: the Fleet
// peer's read hit end of stream after its connection's SDK handle was released.
func guestGoneRead() error {
	return fmt.Errorf("fleet agent: %w", &vm.GuestGone{Cause: errors.New("microsandbox: guest TCP read status: unknown sandbox handle: 12")})
}

func TestFleetRestartRetiresABridgeWhoseGuestSideIsGone(t *testing.T) {
	bridge := &stickyFleetClose{err: guestGoneRead()}
	n, logged, identity := fleetCloseNode(bridge)
	if err := n.retireSSH(t.Context(), identity); err != nil {
		t.Fatalf("first Restart failed on a bridge whose guest side is gone: %v", err)
	}
	if n.sshHeld(identity) {
		t.Fatal("the Restart kept the bindings of a bridge whose guest side is gone")
	}
	// The next Restart finds nothing left to close and is not failed again.
	if err := n.retireSSH(t.Context(), identity); err != nil {
		t.Fatalf("second Restart: %v", err)
	}
	if bridge.closes.Load() != 1 {
		t.Fatalf("bridge closed %d times, want 1", bridge.closes.Load())
	}
	if warnings := strings.Count(logged.String(), "level=WARN"); warnings != 1 || !strings.Contains(logged.String(), "topic=topic") || !strings.Contains(logged.String(), "unknown sandbox handle") {
		t.Fatalf("want one WARN naming the topic and the residual error, logged:\n%s", logged)
	}
}

func TestFleetRestartKeepsABridgeWhoseHostSideFailedToClose(t *testing.T) {
	hostSide := errors.New("close Fleet SSH session: connection still open")
	bridge := &stickyFleetClose{err: errors.Join(guestGoneRead(), hostSide)}
	n, _, identity := fleetCloseNode(bridge)
	for range 2 {
		if err := n.retireSSH(t.Context(), identity); !errors.Is(err, hostSide) {
			t.Fatalf("host-side close failure was not reported: %v", err)
		}
		if !n.sshHeld(identity) {
			t.Fatal("host-side close failure lost the binding's custody")
		}
	}
}
