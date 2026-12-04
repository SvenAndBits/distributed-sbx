package node

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/guestshell"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// sandboxedCheckout is a topic checkout a sandboxed topic could have been made
// from. Its config is used only to build the test's hub stamp.
func sandboxedCheckout(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".distributed"), 0o755); err != nil {
		t.Fatalf("the topic's config directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".distributed", "sandbox.yaml"),
		[]byte("env:\n  vars:\n    PROJECT_REGISTRY: https://registry.internal\n"), 0o600); err != nil {
		t.Fatalf("write sandbox.yaml: %v", err)
	}

	return dir
}

// sandboxedNode is a node running one topic in a VM.
func sandboxedNode(t *testing.T, id, checkout string, guest *scriptedGuest) *Node {
	t.Helper()

	n, err := New(Config{ID: id, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatalf("DefaultCatalog: %v", err)
	}
	n.UseSandbox(guest, catalog, nil, nil)

	n.prepMu.Lock()
	n.prep["tpc_guest"] = &sandboxPrep{
		status: prepReady, generation: 1, checkout: checkout,
		effective: &protocol.EffectiveSandboxConfig{YAML: []byte("env:\n  vars:\n    PROJECT_REGISTRY: https://registry.internal\n")},
		// Close cancels every preparation it finds; this one has no goroutine
		// to cancel.
		cancel: func() {},
	}
	n.prepMu.Unlock()

	return n
}

// scriptedGuest is a sandbox manager whose only live seams are the guest shell,
// which answers every script with a fixed output and records what it was asked,
// and, when wrapsArgv is on, the guest argv. Every other method is on the
// interface because a manager has to be.
type scriptedGuest struct {
	// answer is what a script run in the guest prints after "export".
	answer string
	// stopped is the VM going away under a live preparation entry: the seam
	// stops answering, exactly as the real manager's does.
	stopped bool
	// wrapsArgv makes the guest argv seam answer, the way a running VM's does.
	wrapsArgv bool

	// cwd is the guest directory the last script ran in.
	cwd string
	// env is what the last script carried into the guest.
	env map[string]string
}

func (g *scriptedGuest) Run(
	_ context.Context, _, cwd string, env map[string]string,
) (string, string, int, error) {
	g.cwd, g.env = cwd, env

	return "export\n" + g.answer + "\n", "", 0, nil
}

func (*scriptedGuest) GuestRootShell(string, uint64) (RootShell, bool) { return nil, false }

func (g *scriptedGuest) GuestShell(string, uint64) (guestshell.Shell, bool) {
	if g.stopped {
		return nil, false
	}

	return g, true
}

func (g *scriptedGuest) Sandboxed(string, uint64) bool { return !g.stopped }

func (*scriptedGuest) GuestRelay(string, uint64) (vm.RelayTarget, bool) { return nil, false }

func (*scriptedGuest) Reconcile(context.Context) ([]vm.Reconciled, error) { return nil, nil }

func (*scriptedGuest) Inventory(context.Context) ([]vm.TopicResources, error) { return nil, nil }

func (*scriptedGuest) ImageDigest(context.Context, string) (string, error) { return "", nil }
func (*scriptedGuest) GuestBaseVersion(string, uint64) string              { return "" }

func (*scriptedGuest) RemoveImage(context.Context, string, bool) error { return nil }
func (*scriptedGuest) Prepare(context.Context, string, uint64, *sandbox.Config, string, string, vm.BeforeSetup, *vm.RegistryAuth, []sandbox.OAuthGrant, *sandbox.StaticService, []*vm.StaticSecret, protocol.SandboxLogLevel, bool, vm.ProgressFunc) error {
	return nil
}

func (*scriptedGuest) SoftReset(context.Context, string, uint64, *sandbox.Config, string, string, vm.BeforeSetup, []sandbox.OAuthGrant, *sandbox.StaticService, []*vm.StaticSecret, protocol.SandboxLogLevel, bool, vm.ProgressFunc) error {
	return nil
}

func (*scriptedGuest) State(context.Context, string, uint64) (vm.State, error) {
	return vm.StateRunning, nil
}

func (*scriptedGuest) Archive(context.Context, string, uint64) error { return nil }

func (*scriptedGuest) Delete(context.Context, string, uint64) error { return nil }

func (g *scriptedGuest) GuestArgv(
	_ string, _ uint64, adapterArgv []string, _, _ string, _ map[string]string,
) ([]string, bool) {
	if !g.wrapsArgv {
		return nil, false
	}

	return adapterArgv, true
}

func (*scriptedGuest) GuestFiles(string, uint64) (GuestFiles, bool) { return nil, false }

func (*scriptedGuest) Detach(context.Context) error { return nil }

// internalNode is a plain node for the internal tests, built here because the
// helpers the other node tests share live in the external test package.
func internalNode(t *testing.T) *Node {
	t.Helper()

	n, err := New(Config{
		ID: "nod_test", Endpoint: "http://127.0.0.1:7777",
		Env: []string{"PATH=" + os.Getenv("PATH")}, Cols: 80, Rows: 24,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })

	return n
}
