//go:build sandboxvm

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// `distributed-node reset` reaching this machine's runtime, on the build that
// has one to reach.
//
// The footgun the first two close: newSandboxReaper used to answer nil for a
// runtime it could not find, and nil is the untagged build's answer — "there
// was never a sandbox to reap". On a sandbox-capable node that is a different sentence
// about a different thing. An operator who removed their runtime, or upgraded
// the package and left the node pointed at the old tree, ran `reset`, read "no
// sandbox runtime on this machine: nothing to reap", and kept every VM on the
// disk they thought they had just cleared.
//
// The third keeps reset from creating anything: under sudo it would leave
// root-owned directories in the daemon's data root.
//
// None boots anything and none needs a hypervisor: each lays out a directory
// of its own and is answered before the SDK is touched at all, which is what
// makes them cheap enough to sit beside the wrapper's tests.
//
// They run in `make test`, named in the Makefile's SANDBOX_NODE_UNIT_TESTS —
// the rest of this package's tests are written against the untagged build and
// cannot run under this tag. A tagged test added here will not run until that
// list names it too. The whole-machine sweep this wiring performs is proven
// separately, on a real VM, by the smoke's reset-sweep step
// (daemon/sandbox/smoke, `make sandbox-smoke`), which runs the built binary's
// `reset`.
//
// fakeRuntime and stripTheRuntimeEnvironment are the wrapper's, in
// runtimeenv_test.go: the same tree shape and the same cleared environment, for
// the same reason.

// reaperCredentials is a credential file for a reset to delete. Its removal is
// asserted in every test below, because it is the half that must survive a
// broken runtime.
func reaperCredentials(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
	return path
}

// TestTheReaperRefusesAMachineItCannotList is the footgun itself, asserted
// through `reset` rather than through newSandboxReaper alone: what was wrong
// was not the resolver's answer but what the reset did with it, and a test of
// the constructor on its own would pass with the refusal dropped on the floor.
func TestTheReaperRefusesAMachineItCannotList(t *testing.T) {
	stripTheRuntimeEnvironment(t)
	// A directory that is not a runtime tree, so the resolver refuses and the
	// SDK is never reached. This is a machine whose runtime was removed, which
	// is exactly the machine that may still be holding VMs.
	t.Setenv(setup.RuntimeDirEnv, filepath.Join(t.TempDir(), "no-runtime-here"))

	credentials := reaperCredentials(t)
	var stdout bytes.Buffer
	_, err := reset(t.Context(), credentials, setup.DataRoot(t.TempDir()), newSandboxReaper, &stdout)
	if err == nil {
		t.Fatal("reset reported success with a runtime it could not find; every VM here would have survived it")
	}
	// The sentence has to carry both halves: that nothing was reaped, and
	// which runtime could not be reached. Either alone leaves the operator
	// guessing.
	for _, want := range []string{
		"cannot tell what sandboxes are on this machine",
		"reaped none",
		// The resolver's own sentence, carried verbatim: which variable named
		// the tree, and what was not in it.
		setup.RuntimeDirEnv,
		"no runtime marker",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not mention %q: %v", want, err)
		}
	}
	// And it claimed nothing about a machine it never listed.
	if strings.Contains(stdout.String(), "nothing to reap") ||
		strings.Contains(stdout.String(), "no sandbox resources") {
		t.Errorf("output = %q, want no claim about the machine's contents", stdout.String())
	}
	// The identity still went: a node whose runtime is broken must still be
	// de-enrollable, and the operator is left with a machine to clean up
	// rather than a node they cannot detach.
	if _, err := os.Stat(credentials); !os.IsNotExist(err) {
		t.Errorf("%s survived the reset: %v", credentials, err)
	}
}

// TestTheReaperRefusesARuntimeAtTheWrongCommit is the other way a reap can be
// blind. The tree is there and complete, and the FFI this binary would dlopen
// out of it did not make the VMs on this disk — so sweeping through it is an
// ABI mismatch, and reporting a clean machine is a lie. Both commits are named
// because "wrong commit" without them does not say which two trees are in play.
func TestTheReaperRefusesARuntimeAtTheWrongCommit(t *testing.T) {
	stripTheRuntimeEnvironment(t)
	t.Setenv(setup.RuntimeDirEnv, fakeRuntime(t, "0000000000000000000000000000000000000000"))

	credentials := reaperCredentials(t)
	var stdout bytes.Buffer
	_, err := reset(t.Context(), credentials, setup.DataRoot(t.TempDir()), newSandboxReaper, &stdout)
	if err == nil {
		t.Fatal("reset swept through a runtime built from another commit")
	}
	for _, want := range []string{
		"not the pinned fork commit", setup.MicrosandboxForkRef, "0000000000",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not mention %q: %v", want, err)
		}
	}
	if strings.Contains(stdout.String(), "nothing to reap") ||
		strings.Contains(stdout.String(), "no sandbox resources") {
		t.Errorf("output = %q, want no claim about the machine's contents", stdout.String())
	}
	if _, err := os.Stat(credentials); !os.IsNotExist(err) {
		t.Errorf("%s survived the reset: %v", credentials, err)
	}
}

// TestTheReaperCreatesNothing: reset under sudo must not leave root-owned
// directories in the daemon's data root. A runtime home that is not there
// holds nothing, so the sweep reports that and makes no directory.
func TestTheReaperCreatesNothing(t *testing.T) {
	stripTheRuntimeEnvironment(t)
	t.Setenv(setup.RuntimeDirEnv, fakeRuntime(t, setup.MicrosandboxForkRef))
	root := setup.DataRoot(sandboxtest.ShortDir(t))

	credentials := reaperCredentials(t)
	var stdout bytes.Buffer
	if _, err := reset(t.Context(), credentials, root, newSandboxReaper, &stdout); err != nil {
		t.Fatalf("reset over a runtime home that is not there: %v", err)
	}
	if want := "no sandbox runtime home at " + root.Runtime() + ": nothing to reap"; !strings.Contains(stdout.String(), want) {
		t.Errorf("output = %q, want %q", stdout.String(), want)
	}
	if _, err := os.Stat(root.Runtime()); !os.IsNotExist(err) {
		t.Fatalf("reset created %s: %v", root.Runtime(), err)
	}
	if _, err := os.Stat(credentials); !os.IsNotExist(err) {
		t.Errorf("%s survived the reset: %v", credentials, err)
	}
}
