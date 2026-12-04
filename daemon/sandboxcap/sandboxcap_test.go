package sandboxcap_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandboxcap"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// runtimeTree lays a directory out the way the node's package carries the fork
// runtime: a marker naming the fork commit, the msb binary, libkrunfw, and the
// Go FFI cdylib.
//
// msb is a real program rather than a file of the right name, because the
// capability report runs it. Its body is the caller's, so a test can hand the
// probe an msb that answers, one that dies the way a runtime with a missing
// shared library dies, or one that never answers at all — all of them exec'd
// for real, by the same code that will exec the packaged binary.
func runtimeTree(t *testing.T, ref string, msb string) string {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{"bin", "lib"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, setup.MarkerName), []byte(ref+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "msb"), []byte(msb), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, artifact := range []string{
		filepath.Join(dir, "lib", "libkrunfw.so.5.6.1"),
		filepath.Join(dir, "lib", "libmicrosandbox_go_ffi.so"),
	} {
		if err := os.WriteFile(artifact, []byte("stub"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// msbAnswers is an msb that prints a version and exits, which is what a runtime
// this machine can run does. The fork's own binary answers `--version` out of
// its argument parser before it opens anything, so this is the same shape.
const msbAnswers = "#!/bin/sh\necho 'msb 0.6.8'\n"

// msbCannotLoad is the failure the exec probe exists for: an ELF the kernel
// starts and the dynamic loader refuses. The library named is one msb really
// links — its NEEDED list is libc, libm, libgcc_s and libcap-ng, and no more —
// which is what a release tarball untarred onto a machine without it does. Not
// libkrunfw: that is dlopened when a VM is created, so its absence is invisible
// here, and `runtime()` above is what stats it.
const msbCannotLoad = "#!/bin/sh\n" +
	"echo 'msb: error while loading shared libraries: libcap-ng.so.0:" +
	" cannot open shared object file: No such file or directory' >&2\nexit 127\n"

// wedgedMSB is a runtime that starts and never answers. The sleep is a
// grandchild of the probe, and it is what makes this fixture worth having:
// killing the shell at the deadline does not kill the sleep, the sleep still
// holds the pipe the probe reads, and only WaitDelay closes it. Thirty seconds
// so that a probe which waits for the pipe is unmistakably slower than its
// bound rather than marginally so — nothing waits for it, and it is reaped
// long before a suite runs again.
const wedgedMSB = "#!/bin/sh\nsleep 30\n"

// located is a runtime tree as the cmd wiring hands it to the probe — through
// the real resolver rather than through a hand-built struct, so the fixture
// cannot describe a shape setup.LocateRuntime never produces.
func located(t *testing.T, dir string) setup.Located {
	t.Helper()
	t.Setenv(setup.RuntimeDirEnv, dir)
	found, err := setup.LocateRuntime()
	if err != nil {
		t.Fatalf("locating the runtime tree at %s: %v", dir, err)
	}
	return found
}

// trouble is what the resolver says about a directory that is not a runtime —
// the sentence the probe reports verbatim when there is nothing to use.
func trouble(t *testing.T, dir string) string {
	t.Helper()
	t.Setenv(setup.RuntimeDirEnv, dir)
	if _, err := setup.LocateRuntime(); err != nil {
		return err.Error()
	}
	t.Fatalf("%s resolved as a runtime, and it is not one", dir)
	return ""
}

// kvm is a stand-in for /dev/kvm the test's own user can open read-write.
func kvm(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kvm")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// guestImage is a stand-in for the raw /opt/distributed filesystem image the
// node's package carries. Its contents are nobody's business here: the
// capability probe stats it and no more — what is inside is
// `packaging/guest-image-verify.sh`'s question, asked before it is packaged.
func guestImage(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "distributed-guest_linux_amd64.img")
	if err := os.WriteFile(path, []byte("ext4"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReport(t *testing.T) {
	// The ordinary case an installed package is in: a runtime tree at the
	// pinned commit, carried by the package, nothing run by hand.
	healthy := located(t, runtimeTree(t, setup.MicrosandboxForkRef, msbAnswers))
	stale := located(t, runtimeTree(t, "0000000000000000000000000000000000000000", msbAnswers))
	usableKVM := kvm(t)

	// A tree nothing on disk can fault: the marker is at the pin, every
	// artifact is there, and the binary the node spawns cannot be loaded. This
	// is the tree an operator gets from a release tarball untarred onto a
	// machine missing a library msb links, or one built against a newer libc.
	dead := located(t, runtimeTree(t, setup.MicrosandboxForkRef, msbCannotLoad))

	// And one that starts and never answers, for the reason it gives. That the
	// probe also RETURNS while it is still hanging is
	// TestWedgedRuntimeReleasesTheCaller below — this case is about the
	// sentence, that one is about the bound.
	wedged := located(t, runtimeTree(t, setup.MicrosandboxForkRef, wedgedMSB))

	// An msb the kernel will not start at all. `exec` of a file whose program
	// interpreter is missing answers ENOENT about the interpreter, not about
	// the binary — and the binary is right there, stat'ed a moment earlier by
	// runtime(). A shebang naming a missing interpreter is the same syscall
	// answering the same way, which is what makes it the honest fixture for it.
	unstartable := located(t, runtimeTree(t, setup.MicrosandboxForkRef, "#!/nonexistent/loader\n"))

	unreadableKVM := kvm(t)
	if err := os.Chmod(unreadableKVM, 0o000); err != nil {
		t.Fatal(err)
	}

	// A tree whose marker is at the pin and whose msb has gone. The resolver
	// refuses it outright rather than handing back three quarters of a runtime,
	// so what the probe sees is the resolver's sentence.
	half := runtimeTree(t, setup.MicrosandboxForkRef, msbAnswers)
	if err := os.Remove(filepath.Join(half, "bin", "msb")); err != nil {
		t.Fatal(err)
	}
	halfTrouble := trouble(t, half)

	// And a machine with no runtime at all — the untagged node's machine, and
	// a development machine that never built one. Nothing names a tree, so
	// this is the resolver's three-place sentence rather than its answer about
	// one directory somebody pointed at.
	// Asked of a search whose places are empty directories, not of the real
	// machine: on a machine with the node's package installed the real search
	// finds the packaged runtime, and this test — about a machine with none —
	// failed on exactly the machines the product is installed on.
	noRuntime := ""
	if _, err := (setup.RuntimeSearch{Packaged: t.TempDir(), Beside: t.TempDir()}).Locate(); err != nil {
		noRuntime = err.Error()
	} else {
		t.Fatal("a search over empty directories resolved a runtime")
	}

	// A runtime that resolved once and has gone since: an upgrade removed the
	// package, or an operator did. The tree is described, the files are not
	// there any more.
	removed := located(t, runtimeTree(t, setup.MicrosandboxForkRef, msbAnswers))
	if err := os.RemoveAll(removed.Dir); err != nil {
		t.Fatal(err)
	}

	// The packaged guest image, present, in every case that is not about it.
	// Asserting the precondition rather than assuming it: without this every
	// "healthy" row below would go red for a reason that has nothing to do
	// with what it is named for.
	image := guestImage(t)

	cases := []struct {
		name      string
		probe     sandboxcap.Probe
		supported bool
		healthy   bool
		reason    string // substring; empty asserts an empty reason
	}{
		{
			name:   "untagged build says so, honestly",
			probe:  sandboxcap.Probe{GOOS: "linux", GOARCH: "amd64", Runtime: healthy, KVMPath: usableKVM, FFIPath: healthy.FFI, GuestImage: image},
			reason: "this build has no sandbox support",
		},
		{
			name:      "healthy linux",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", Runtime: healthy, KVMPath: usableKVM, FFIPath: healthy.FFI, GuestImage: image},
			supported: true,
			healthy:   true,
		},
		{
			name:      "healthy linux arm64",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "arm64", Runtime: healthy, KVMPath: usableKVM, FFIPath: healthy.FFI, GuestImage: image},
			supported: true,
			healthy:   true,
		},
		{
			name:   "intel macs are unsupported, not unhealthy",
			probe:  sandboxcap.Probe{Compiled: true, GOOS: "darwin", GOARCH: "amd64", Runtime: healthy, FFIPath: healthy.FFI, GuestImage: image},
			reason: "Intel macOS",
		},
		{
			// The Intel Mac that actually exists. There is no sandbox build for
			// it, so the node it runs is the untagged one — and asking the build
			// tag first told it "this build has no sandbox support", which reads
			// as a build somebody could go and get. Nobody can: the platform is
			// the answer, and this is the shipped case rather than the one above.
			name:   "a real intel mac hears the platform, not the build",
			probe:  sandboxcap.Probe{GOOS: "darwin", GOARCH: "amd64", Runtime: healthy, FFIPath: healthy.FFI, GuestImage: image},
			reason: "Intel macOS",
		},
		{
			// No /dev/kvm to open — the Hypervisor framework is part of the
			// platform — but the same runtime and the same FFI as anywhere
			// else. The FFI used to be asked for on Linux alone, which made a
			// Mac with no runtime at all report healthy.
			name:      "apple silicon needs no kvm device, and the same runtime as everywhere",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "darwin", GOARCH: "arm64", Runtime: healthy, FFIPath: healthy.FFI, GuestImage: image},
			supported: true,
			healthy:   true,
		},
		{
			// And the Mac whose package did not carry one, or whose runtime
			// was removed. Unhealthy, saying so — not healthy on the strength
			// of a check that was skipped for being macOS, which is what this
			// package used to do.
			name:      "a mac with no runtime is unhealthy, not exempt",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "darwin", GOARCH: "arm64", RuntimeTrouble: noRuntime, GuestImage: image},
			supported: true,
			reason:    "the sandbox runtime is not on this machine",
		},
		{
			name:   "unclaimed platform",
			probe:  sandboxcap.Probe{Compiled: true, GOOS: "windows", GOARCH: "amd64", Runtime: healthy, GuestImage: image},
			reason: "windows/amd64 is not a supported sandbox platform",
		},
		{
			name:      "missing kvm",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", Runtime: healthy, KVMPath: filepath.Join(t.TempDir(), "absent"), FFIPath: healthy.FFI, GuestImage: image},
			supported: true,
			reason:    "is missing",
		},
		{
			name:      "unopenable kvm",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", Runtime: healthy, KVMPath: unreadableKVM, FFIPath: healthy.FFI, GuestImage: image},
			supported: true,
			// The hint the doctor matches on, held to the sentence here.
			reason: "cannot be opened: open " + unreadableKVM + ": permission denied — " + sandboxcap.KVMGroupHint,
		},
		{
			name:      "no runtime on the machine at all",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", RuntimeTrouble: noRuntime, KVMPath: usableKVM, GuestImage: image},
			supported: true,
			reason:    "the sandbox runtime is not on this machine",
		},
		{
			name:      "runtime from another commit",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", Runtime: stale, KVMPath: usableKVM, FFIPath: stale.FFI, GuestImage: image},
			supported: true,
			reason:    "not the pinned",
		},
		{
			name:      "a marker without the artifacts is not a runtime",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", RuntimeTrouble: halfTrouble, KVMPath: usableKVM, GuestImage: image},
			supported: true,
			reason:    "incomplete runtime",
		},
		{
			// The blocker this package exists to make visible. The runtime is
			// there and the machine can virtualise, but the daemon's own
			// environment names no FFI — so the SDK has nothing to dlopen and
			// the first VM create fails, minutes after a green health poll.
			name:      "runtime present, but the process names no ffi",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", Runtime: healthy, KVMPath: usableKVM, GuestImage: image},
			supported: true,
			reason:    "MICROSANDBOX_FFI_PATH is unset",
		},
		{
			// And the other half: it names one, and it is not there. A unit
			// or a node.env pointing somewhere stale does this.
			name:      "the ffi named is not the ffi that is there",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", Runtime: healthy, KVMPath: usableKVM, FFIPath: filepath.Join(t.TempDir(), "libmicrosandbox_go_ffi.so"), GuestImage: image},
			supported: true,
			reason:    "which is not there",
		},
		{
			// The package that carried the runtime is gone from under a
			// running daemon. Resolution and the stat happen at different
			// moments, which is the whole reason the artifacts are stat'ed
			// here rather than trusted from resolution.
			name:      "the runtime resolved at start is gone now",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", Runtime: removed, KVMPath: usableKVM, FFIPath: removed.FFI, GuestImage: image},
			supported: true,
			reason:    "the sandbox runtime is incomplete",
		},
		{
			// The other packaged artifact, and the same failure shape as the
			// FFI above: the runtime is there, and the node's package
			// never carried — or no longer carries — the guest filesystem
			// image. Without this the node reports healthy, is picked for a
			// sandboxed topic, boots a VM with no /opt/distributed, and fails
			// the first attention report.
			name:      "the guest image is not on the machine",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", Runtime: healthy, KVMPath: usableKVM, FFIPath: healthy.FFI, GuestImageTrouble: "the guest filesystem image distributed-guest_linux_amd64.img is not on this machine: looked at /usr/lib/distributed/distributed-guest_linux_amd64.img"},
			supported: true,
			reason:    "is not on this machine",
		},
		{
			// And the guest image's half of the same: resolved once, gone since — an
			// upgrade removed it, or an operator did. The path is named,
			// because the sentence is the whole point of the check.
			name:      "the guest image resolved at start is gone now",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", Runtime: healthy, KVMPath: usableKVM, FFIPath: healthy.FFI, GuestImage: filepath.Join(t.TempDir(), "distributed-guest_linux_amd64.img")},
			supported: true,
			reason:    "the guest filesystem image is missing",
		},
		{
			// The class no stat can see. Everything on disk is right and the
			// binary the node spawns will not load — the failure
			// `packaging/runtime-verify.sh` can only look for at packaging time,
			// on the machine that built the tree rather than the one that
			// installed it.
			name:      "the runtime is all there and will not run",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", Runtime: dead, KVMPath: usableKVM, FFIPath: dead.FFI, GuestImage: image},
			supported: true,
			reason:    "libcap-ng.so.0: cannot open shared object file",
		},
		{
			// And the bound on it. A runtime that starts and says nothing must
			// not hold a health poll open: the probe gives up, and gives up
			// saying so rather than reporting a health it never got an answer
			// about.
			name:      "a runtime that never answers is not healthy",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", Runtime: wedged, KVMPath: usableKVM, FFIPath: wedged.FFI, GuestImage: image, ExecTimeout: 200 * time.Millisecond},
			supported: true,
			reason:    "did not complete within",
		},
		{
			// The runtime built for another machine — the /nix/store
			// interpreter runtime-verify.sh refuses at packaging time. exec
			// says "no such file or directory" about a file the check above
			// just stat'ed, so the reason must not repeat that: an operator
			// sent to look for a binary that is sitting there learns nothing.
			name:      "a runtime the kernel will not start says what is missing",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", Runtime: unstartable, KVMPath: usableKVM, FFIPath: unstartable.FFI, GuestImage: image},
			supported: true,
			reason:    "exists but cannot start: its program interpreter is missing",
		},
		{
			// The kernel refuses that exec before any runtime runs, so its
			// answer does not depend on the bound: a bound that has already
			// passed must not turn it into a runtime that did not answer.
			name:      "a runtime the kernel will not start is not reported as timed out",
			probe:     sandboxcap.Probe{Compiled: true, GOOS: "linux", GOARCH: "amd64", Runtime: unstartable, KVMPath: usableKVM, FFIPath: unstartable.FFI, GuestImage: image, ExecTimeout: time.Nanosecond},
			supported: true,
			reason:    "exists but cannot start: its program interpreter is missing",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.probe.Report()
			want := protocol.SandboxCapability{Supported: tc.supported, Healthy: tc.healthy}
			if got.Supported != want.Supported || got.Healthy != want.Healthy {
				t.Fatalf("Report() = %+v, want supported=%v healthy=%v", got, tc.supported, tc.healthy)
			}
			if tc.reason == "" {
				if got.Reason != "" {
					t.Fatalf("Reason = %q, want empty", got.Reason)
				}
				return
			}
			if !strings.Contains(got.Reason, tc.reason) {
				t.Fatalf("Reason = %q, want it to name %q", got.Reason, tc.reason)
			}
		})
	}
}

// TestWedgedRuntimeReleasesTheCaller is the bound itself, asserted rather than
// described. TestReport's wedged case proves the deadline fires and says the
// right thing; it would go on passing with WaitDelay deleted, because the
// reason would still be right — it would just arrive thirty seconds late, and
// hubd would have given up on this node's health long before.
//
// What is timed is the whole call, against a runtime whose grandchild holds the
// output pipe open for thirty seconds. The call's own bound is 700ms — the
// 200ms deadline below plus the package's 500ms WaitDelay, which a test cannot
// scale — and the ceiling is four times that, because the two outcomes are
// 0.7s and 30s and nothing sensible sits between them. The slack is for
// `make test`'s two-core night cap with -race, not for a close call.
func TestWedgedRuntimeReleasesTheCaller(t *testing.T) {
	wedged := located(t, runtimeTree(t, setup.MicrosandboxForkRef, wedgedMSB))
	probe := sandboxcap.Probe{
		Compiled: true, GOOS: "linux", GOARCH: "amd64",
		Runtime: wedged, KVMPath: kvm(t), FFIPath: wedged.FFI,
		GuestImage: guestImage(t), ExecTimeout: 200 * time.Millisecond,
	}

	start := time.Now()
	got := probe.Report()
	took := time.Since(start)

	if got.Healthy {
		t.Fatalf("Report() = %+v, want a runtime that never answers to be unhealthy", got)
	}
	if !strings.Contains(got.Reason, "did not complete within") {
		t.Fatalf("Reason = %q, want it to say the runtime did not answer", got.Reason)
	}
	if took > 3*time.Second {
		t.Fatalf("Report() took %s against a runtime whose child holds the pipe for 30s;"+
			" the deadline kills the process and WaitDelay is what closes the pipe under"+
			" whatever still holds it", took)
	}
}
