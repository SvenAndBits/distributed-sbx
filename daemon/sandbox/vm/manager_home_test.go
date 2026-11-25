//go:build sandboxvm

package vm

import (
	"os"
	"testing"
)

// TestNewManagerTouchesNoHomeDirectory pins why a node whose packaged runtime
// is complete needs nothing from the network to sandbox. NewManager used to
// call the SDK's EnsureInstalled, which downloads the stock upstream msb into
// ~/.microsandbox when none is there and fails the node's whole start when it
// cannot — so a node without GitHub egress would not serve at all, although
// every file it would have booted through was already on disk and the copy it
// fetched was never the one MSB_PATH points the runtime at.
//
// The assertion is the small honest one: with HOME an empty directory,
// NewManager leaves it empty and still hands back a manager that answers for
// its topics. That the manager then boots a VM through the located runtime is
// not asserted here — that needs a hypervisor, and the real-VM suites
// (`make sandbox-smoke`, `make sandbox-docker`) are what prove it.
func TestNewManagerTouchesNoHomeDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	m := NewManager()
	if _, err := m.Sandbox("tpc_never_created", 1); err == nil {
		t.Error("a fresh manager claimed a VM for a topic it never created")
	}

	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatalf("reading the home directory back: %v", err)
	}
	for _, entry := range entries {
		t.Errorf("NewManager wrote %s into the home directory; it must not"+
			" reach ~/.microsandbox at all", entry.Name())
	}
}
