// Package sandboxtest is what the real-VM suites need before their first SDK
// call and nothing else: the fork runtime, found and exported, and the guest
// filesystem image, named and checked.
//
// It exists because two packages boot VMs — daemon/sandbox/vm and daemon/node's
// guest stats source — and a refusal copied between them drifts in one place
// and not the other. Untagged, so an ordinary build of this tree still has a
// package here, and its own tests run in `make ci`: it reaches only setup,
// untagged, and so pulls in none of the microsandbox SDK — and not
// daemon/sandbox/vm either, whose own tests import it.
package sandboxtest

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// ready is UseRuntime then UseGuestImage, run once per process: the runtime
// is exported into the process environment, so the first booting test pays for
// it and every later one reads the same answer.
var ready = sync.OnceValue(func() error {
	if err := UseRuntime(); err != nil {
		return err
	}
	_, err := UseGuestImage()
	return err
})

// Require points this process at the runtime and names the guest image before
// the calling test's first SDK call, or fails the test. Every test that boots a
// VM, or otherwise reaches the runtime, calls it first; a test that does not is
// left alone, so the same binary runs the hypervisor-free tests in `make test`.
//
// A failure and never a skip: a suite that cannot find its runtime has nothing
// to prove, and one that mounts an installed package's guest image proves that
// release rather than this tree.
func Require(t testing.TB) {
	t.Helper()
	if err := ready(); err != nil {
		t.Fatal(err)
	}
}

// UseRuntime points this process at the fork runtime the suites boot through,
// and at the runtime home under the data root, or says why it cannot.
//
// Resolved with the node's own resolver rather than by reading a variable, so a
// suite that passes did so against a tree the node would have accepted:
// complete, at the pin, and exported the way `serve` exports it. The commit
// check is not a formality — the FFI a suite dlopens and the VM it boots come
// out of the same build or out of two, and the second is a crash in the
// runtime with nothing in it about a version.
//
// An error and not a t.Fatal: Require runs it once per process and reports it to
// every test that asks, and e2e/ssh's node fixture reports it as its own.
func UseRuntime() error {
	rt, err := setup.LocateRuntime()
	if err != nil {
		return fmt.Errorf("no sandbox runtime to boot through: %w", err)
	}
	if rt.Commit != setup.MicrosandboxForkRef {
		return fmt.Errorf(
			"the sandbox runtime at %s is %s, not the pinned fork commit %s: "+
				"the FFI this suite would load and the VM it would boot come from different builds",
			rt.Dir, rt.Commit, setup.MicrosandboxForkRef,
		)
	}

	if err := rt.Use(); err != nil {
		return fmt.Errorf("pointing this process at the sandbox runtime: %w", err)
	}
	// The runtime home under the data root the suite names in
	// DISTRIBUTED_DATA_DIR, set the way `serve` sets it. The suite owns that
	// directory, so it makes it; a node requires an operator's to exist.
	if configured := os.Getenv(setup.DataDirEnv); filepath.IsAbs(configured) {
		if err := os.MkdirAll(configured, 0o700); err != nil {
			return fmt.Errorf("the suite's data root: %w", err)
		}
	}
	root, err := setup.DataRootFromEnv()
	if err != nil {
		return fmt.Errorf("the suite's data root: %w", err)
	}
	if err := root.Use(); err != nil {
		return fmt.Errorf("pointing this process at the sandbox runtime home: %w", err)
	}

	return nil
}

// LogRoot is the log directory of the data root UseRuntime points this process
// at: what a suite gives each manager that creates a VM (vm.Manager.UseLogRoot),
// as the node gives its own the node's.
func LogRoot(t testing.TB) string {
	t.Helper()
	root, err := setup.DataRootFromEnv()
	if err != nil {
		t.Fatalf("the suite's data root: %v", err)
	}
	return root.Logs()
}
