//go:build sandboxvm

package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The guest wrapper is a child process, and children of the node are handed a
// harness-shaped environment: `harness.Allowed` decides what a harness may see,
// and the variables naming this machine's sandbox runtime are on none of its
// lists. The executor passes its selection as host-only wrapper options instead;
// these tests require that selection to win over the filtered child environment.
//
// The bug they close was worth the day it cost. A sandbox-capable node is built
// with the `microsandbox_ffi_path` tag, which makes MICROSANDBOX_FFI_PATH
// required rather than preferred, so the wrapper died on its first call into the
// SDK — on a PTY nothing had attached to yet, leaving a topic that had prepared
// perfectly and a terminal that had never drawn a character.
//
// None of these use t.Parallel: they read and write the process environment,
// which is the thing under test.
//
// They run in `make test`, named in the Makefile's SANDBOX_NODE_UNIT_TESTS, because
// the rest of this package's tests are written against the untagged build and
// cannot run under this tag. A tagged test added here will not run until that
// list names it too.

// fakeRuntime is a runtime tree with the right shape and nothing real in it.
// readRuntimeDir asks for a marker, an msb, an FFI and a libkrunfw, and checks
// that they exist rather than that they work — which is all this needs, because
// what is under test is whether the wrapper goes looking at all.
//
// The two library filenames are the Linux ones, spelled out because the resolver
// keeps its own naming unexported. Both build tags on this file are Linux-only
// suites, so there is no second platform to be wrong for.
func fakeRuntime(t *testing.T, commit string) string {
	t.Helper()

	dir := t.TempDir()
	files := map[string]string{
		setup.MarkerName:                                  commit + "\n",
		filepath.Join("bin", "msb"):                       "not really msb",
		filepath.Join("lib", "libmicrosandbox_go_ffi.so"): "not really the FFI",
		filepath.Join("lib", "libkrunfw.so.5.6.1"):        "not really libkrunfw",
	}
	for name, content := range files {
		at := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatalf("making %s: %v", filepath.Dir(at), err)
		}
		if err := os.WriteFile(at, []byte(content), 0o755); err != nil {
			t.Fatalf("writing %s: %v", at, err)
		}
	}

	return dir
}

// stripTheRuntimeEnvironment removes every variable that could tell this process
// where the runtime is before the wrapper applies its executor-owned options.
//
// t.Setenv first and then Unsetenv, because it is t.Setenv that registers the
// cleanup restoring the original value; Unsetenv on its own would leak the
// cleared state into the rest of the package.
func stripTheRuntimeEnvironment(t *testing.T) {
	t.Helper()

	for _, name := range []string{
		setup.RuntimeDirEnv, setup.FFIPathEnv, setup.MSBPathEnv, setup.LibkrunfwPathEnv, setup.RuntimeHomeEnv,
	} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("clearing %s: %v", name, err)
		}
	}
}

// TestTheWrapperCommandResolvesARuntimeBeforeTheSDK is the regression itself,
// asserted through the command rather than through the helper it calls.
//
// The distinction is the whole point. A test of the helper passes with the call
// site deleted — which is precisely the bug: the helper never existed, and what
// was missing was anybody calling one. So this runs the wrapper's own RunE, in
// the environment the node really gives it, and asks that it refuse for the
// runtime's reason. Take the call out of RunE and this fails, because the
// command goes on into the SDK instead.
func TestTheWrapperCommandResolvesARuntimeBeforeTheSDK(t *testing.T) {
	stripTheRuntimeEnvironment(t)
	// A directory with nothing in it, so resolution fails and the refusal is
	// reached without the SDK ever being touched. What is proven is the
	// ordering: the command asked about a runtime before it asked about a VM.
	dir := t.TempDir()
	selected := vm.WrapperRuntime{Dir: filepath.Join(dir, "no-runtime-here"), Home: dir, FFI: filepath.Join(dir, "ffi"), MSB: filepath.Join(dir, "msb"), Libkrunfw: filepath.Join(dir, "kernel")}

	cmd := newRunInSandboxCommand()
	argv := vm.WrapperArgv("distributed-node", "nosuchvm", "work", "http://guest.invalid", selected, nil, []string{"/bin/true"})
	cmd.SetArgs(argv[2:])
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true

	err := cmd.Execute()
	if err == nil {
		t.Fatal("the wrapper ran with no runtime resolved; it would have died inside the SDK")
	}
	if !strings.Contains(err.Error(), "no sandbox runtime") {
		t.Fatalf("the wrapper failed for some other reason than the runtime: %v", err)
	}
}

// TestTheWrapperFindsItsRuntimeWithNothingInItsEnvironment: given a runtime it
// can find, the wrapper exports all three variables the SDK and the fork runtime
// read.
func TestTheWrapperFindsItsRuntimeWithNothingInItsEnvironment(t *testing.T) {
	stripTheRuntimeEnvironment(t)
	dir := fakeRuntime(t, setup.MicrosandboxForkRef)
	t.Setenv(setup.RuntimeDirEnv, dir)

	if err := useRuntime(); err != nil {
		t.Fatalf("the wrapper could not find a runtime that is on the machine: %v", err)
	}

	// Every one of the three, because the SDK reads the first when it dlopens
	// and the fork runtime reads the other two when it resolves what to spawn.
	// A fix that set only the one whose error message we saw would have left
	// the other two to be found the same way, later, by somebody else.
	for name, want := range map[string]string{
		setup.FFIPathEnv:       filepath.Join(dir, "lib", "libmicrosandbox_go_ffi.so"),
		setup.MSBPathEnv:       filepath.Join(dir, "bin", "msb"),
		setup.LibkrunfwPathEnv: filepath.Join(dir, "lib", "libkrunfw.so.5.6.1"),
	} {
		if got := os.Getenv(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// TestTheWrapperRefusesARuntimeAtTheWrongCommit: the selected tree may have
// changed since the node validated it, so each new wrapper checks it again.
//
// If those two are different commits then the FFI this process would load did
// not make the VM it is about to attach to, and that is the ABI mismatch the
// manager and the reaper both refuse. Refused here too, rather than dlopened and
// discovered as a wrong-shaped launch on a terminal nobody is watching.
func TestTheWrapperRefusesARuntimeAtTheWrongCommit(t *testing.T) {
	stripTheRuntimeEnvironment(t)
	t.Setenv(setup.RuntimeDirEnv, fakeRuntime(t, "0000000000000000000000000000000000000000"))

	err := useRuntime()
	if err == nil {
		t.Fatal("the wrapper accepted a runtime built from another commit")
	}
	// Both commits named, because "wrong commit" without them leaves the
	// operator to work out which two trees are in play.
	for _, want := range []string{"not the pinned fork commit", setup.MicrosandboxForkRef, "0000000000"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not mention %q: %v", want, err)
		}
	}
	// And nothing was exported on the way to refusing.
	if got := os.Getenv(setup.FFIPathEnv); got != "" {
		t.Errorf("a refused runtime still exported %s = %q", setup.FFIPathEnv, got)
	}
}

// The runtime home is the node's data root's, whatever MSB_HOME the node
// inherited: unset, empty, or naming another runtime's home.
func TestTheWrapperKeepsTheExecutorsRuntimeAndHome(t *testing.T) {
	for _, inherited := range []string{"unset", "other", "empty"} {
		t.Run(inherited, func(t *testing.T) {
			stripTheRuntimeEnvironment(t)
			home := t.TempDir()
			t.Setenv("HOME", home)
			switch inherited {
			case "other":
				t.Setenv(setup.RuntimeHomeEnv, filepath.Join(home, ".microsandbox"))
			case "empty":
				t.Setenv(setup.RuntimeHomeEnv, "")
			}
			root := setup.DataRoot(filepath.Join(sandboxtest.ShortDir(t), "data"))
			wantHome := root.Runtime()
			dir := fakeRuntime(t, setup.MicrosandboxForkRef)
			t.Setenv(setup.RuntimeDirEnv, dir)
			rt, err := setup.LocateRuntime()
			if err != nil {
				t.Fatal(err)
			}
			if err := rt.Use(); err != nil {
				t.Fatal(err)
			}
			if err := root.Use(); err != nil {
				t.Fatal(err)
			}
			selected, err := captureWrapperRuntime(rt, root)
			if err != nil || selected.Dir != dir || selected.Home != wantHome {
				t.Fatalf("capture executor selection: %+v, %v; want runtime %s home %s", selected, err, dir, wantHome)
			}
			if got := os.Getenv(setup.RuntimeHomeEnv); got != wantHome {
				t.Fatalf("the node's own %s = %q, want %q", setup.RuntimeHomeEnv, got, wantHome)
			}
			want := map[string]string{
				setup.RuntimeDirEnv: dir, setup.RuntimeHomeEnv: wantHome,
				setup.FFIPathEnv: rt.FFI, setup.MSBPathEnv: rt.MSB, setup.LibkrunfwPathEnv: rt.Libkrunfw,
			}
			// A terminal may supply environment overrides. None may redirect its
			// HOST wrapper to another runtime/DB, even after a cwd/HOME change.
			for name := range want {
				t.Setenv(name, filepath.Join(home, "terminal-controlled", name))
			}
			t.Setenv("HOME", filepath.Join(home, "terminal-home"))
			// Invalidate the captured tree after selection. Executing the real
			// wrapper command must name THIS changed tree and fail before SDK IO.
			if err := os.WriteFile(filepath.Join(dir, setup.MarkerName), []byte("changed-after-node-start\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			argv := vm.WrapperArgv("distributed-node", "fixture-vm", "work", "http://guest.invalid", selected, map[string]string{"PROJECT_VALUE": "kept"}, []string{"claude"})
			cmd := newRunInSandboxCommand()
			cmd.SetArgs(argv[2:])
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			err = cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "not the pinned fork commit") {
				t.Fatalf("wrapper did not revalidate its executor's runtime: %v", err)
			}
			guest := guestEnv("http://guest.invalid", []string{"PROJECT_VALUE=kept"})
			for name, value := range want {
				if got := os.Getenv(name); got != value {
					t.Errorf("host wrapper %s = %q, want %q", name, got, value)
				}
				if _, exists := guest[name]; exists {
					t.Errorf("host-only runtime setting %s leaked into GuestEnv", name)
				}
			}
			if guest["PROJECT_VALUE"] != "kept" {
				t.Fatal("host runtime options displaced the guest's project environment")
			}
		})
	}
}

func TestTheWrapperRefusesMissingExecutorPaths(t *testing.T) {
	stripTheRuntimeEnvironment(t)
	cmd := newRunInSandboxCommand()
	cmd.SetArgs([]string{"--sandbox", "fixture-vm", "--", "/bin/true"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "requires an absolute executor-selected") {
		t.Fatalf("wrapper rediscovered a runtime without its executor's selection: %v", err)
	}
	if _, err := captureWrapperRuntime(setup.Located{}, setup.DataRoot(t.TempDir())); err == nil {
		t.Fatal("captured unresolved runtime paths before rt.Use")
	}
}
