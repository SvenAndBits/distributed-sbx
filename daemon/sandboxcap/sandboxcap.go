// Package sandboxcap answers whether this node could sandbox a topic, and if
// not, why — in one sentence an operator can act on.
//
// The answer combines seven facts: whether sandboxing is claimed for this
// platform at all (asked first, because on a platform it is not claimed for no
// build would help), whether this build carries the sandbox SDK (a build-tag
// fact the cmd wiring supplies), whether the host's
// virtualization is usable, whether the fork runtime the node's package carries
// is actually on the machine, whether the FFI cdylib this process would dlopen
// is where its own environment says, whether the guest filesystem image every
// topic mounts is there, and — last, because it is the only one that costs more
// than a stat — whether the runtime binary the node spawns can actually be
// executed on this machine.
//
// Nothing here boots a VM, pulls an image or asks for a hypervisor: the report
// is read on every health poll of every node, so it is five stats, one open and
// one short-lived `msb --version` — four and no open on a Mac, where the
// Hypervisor framework is the platform and there is nothing to try. A deeper probe that proves a VM can boot is
// deliberately not this package's job.
package sandboxcap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// defaultExecTimeout bounds the runtime's version print, and defaultWaitDelay
// bounds anything still holding its output after it is killed. Their sum is
// what the caller can wait for once the kernel has started the runtime; the
// spawn itself is not interruptible and is outside both.
//
// The sum is what matters, and it is sized against hubd rather than against the
// runtime: `liveFacts` (`hubd/api/api.go`) asks a node for `/inventory` and
// `/health` on one context bounded by `nodeTimeout`, five seconds
// (`hubd/api/overview.go`). A probe allowed to spend that whole budget would
// make the hub give up on `/health` altogether — and the node whose runtime
// hangs, the one case this check exists to name, is exactly the node whose
// sentence would then never reach the operator. So the ceiling is 1.5s, and
// what it is measured against is the real packaged msb: `msb --version` is
// clap answering out of the argument parser, under 10ms warm on the fork's own
// linux/amd64 build. This is a hundredfold margin, not a budget.
const (
	defaultExecTimeout = time.Second
	defaultWaitDelay   = 500 * time.Millisecond
)

// UnsupportedBuildReason is the untagged build's whole answer: the default,
// static node ships without the microsandbox SDK, and says so rather than
// inventing health it cannot have.
const UnsupportedBuildReason = "this build has no sandbox support"

// Probe is what a capability report is computed from. The zero value is the
// untagged build on the real machine; the cmd wiring sets Compiled from its
// build tag, and tests point the paths at temporary stand-ins.
type Probe struct {
	// Compiled is whether this binary carries the sandbox SDK — the
	// sandboxvm build tag, reported by the cmd wiring because
	// only it knows which half was compiled in.
	Compiled bool

	// GOOS and GOARCH default to the running platform. Settable so a test can
	// ask what an Intel Mac would say without being one.
	GOOS, GOARCH string

	// KVMPath is the virtualization device checked on Linux. Empty is
	// /dev/kvm; a test points it at a temp file.
	KVMPath string

	// Runtime is the fork runtime tree this node would boot topics with, as the
	// cmd wiring resolved it (setup.LocateRuntime) — passed in rather than
	// looked up here, for the same reason FFIPath and GuestImage are: a package
	// that reaches for the machine itself is a package a test cannot ask a
	// question of.
	//
	// A node's package carries the runtime from the pinned fork release, so
	// the ordinary answer here is "the package's, at the pin" and
	// nothing was run on the machine to get it there.
	Runtime setup.Located

	// RuntimeTrouble is why no runtime could be resolved, naming every path
	// that was tried. Empty when Runtime is set. The resolver's own sentence
	// rather than one rebuilt here — this package does not know the search
	// order, and a second copy of it would be a second thing to keep in step.
	RuntimeTrouble string

	// FFIPath is MICROSANDBOX_FFI_PATH as this process actually has it, read
	// from the environment by the cmd wiring and passed in rather than read
	// here — a package that reaches for an environment variable itself is a
	// package a test cannot ask a question of.
	//
	// It is what the report has to be about. A shipped node is built with the
	// SDK's `microsandbox_ffi_path` tag, which makes the SDK dlopen the cdylib
	// this variable names, lazily, at the first VM it is asked for. So a node
	// whose environment does not name one is a node that reports healthy, is
	// picked for a sandboxed topic, and fails at create — which is the failure
	// this field exists to turn into a sentence. Empty means unset.
	FFIPath string

	// GuestImage is the raw /opt/distributed filesystem image this node would
	// mount into every sandboxed topic, as the cmd wiring resolved it
	// (vm.LocateGuestImage) — passed in for the same reason FFIPath is, so a
	// test can ask this package a question without a machine to ask it about.
	//
	// It is the other packaged artifact a node needs and does not build: the
	// image is produced at build time and carried by the package. A package
	// that shipped without it, or an operator who deleted it, gives a node that
	// reports healthy, is picked for a sandboxed topic, boots a VM with no
	// /opt/distributed, and fails its first attention report. Named here so
	// that failure lands before topic creation instead.
	GuestImage string

	// GuestImageTrouble is why no image could be resolved, naming every path
	// that was tried. Empty when GuestImage is set. It is the resolver's own
	// sentence rather than one rebuilt here: this package does not know the
	// search order, and a second copy of it would be a second thing to keep in
	// step with the first.
	GuestImageTrouble string

	// ExecTimeout is how long the runtime's version print is given before it is
	// killed. Zero is defaultExecTimeout. A test that wants to watch the bound
	// work sets a short one, because a probe that hangs is a health poll that
	// hangs, and waiting the real bound out to prove it does not is not a test
	// worth running.
	ExecTimeout time.Duration
}

// Report computes the capability, fresh: nothing is cached, because the runtime
// can be provisioned (or deleted) while the daemon runs, and the report is
// supposed to be true when it is read rather than when the daemon started.
//
// The cost is five stats, one open and one `msb --version` — measured at 2ms on
// the fork's own linux/amd64 build, and bounded at 1.5s for one that hangs. It
// is no longer free, which is why it is bounded against hubd's own budget for
// asking; see defaultExecTimeout. The one direction nothing has measured is a
// cold first exec of a 37MB PIE off a slow or network-backed disk: that would
// cost one poll reporting unhealthy, which the next poll clears.
//
// Supported is about the build and the platform — facts no operator action on
// this machine changes. Healthy is about this machine right now: usable
// virtualization and a provisioned runtime. Reason is empty exactly when
// Healthy is true.
func (p Probe) Report() protocol.SandboxCapability {
	goos, goarch := p.GOOS, p.GOARCH
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}

	// The support table: Linux amd64 and arm64, and Apple Silicon macOS.
	// Intel macOS is unsupported by the runtime's own contract, and anything
	// else was never claimed.
	//
	// Asked before the build tag, and that order is the whole answer an Intel
	// Mac gets. The only macOS node that ships is Apple Silicon's; one built
	// from source on Intel is untagged, so asking the build first told it "this
	// build has no sandbox support" — true, and it reads as a build somebody
	// could swap. There is no build for that machine and there will not be one,
	// so the platform is what it hears.
	switch {
	case goos == "linux" && (goarch == "amd64" || goarch == "arm64"):
	case goos == "darwin" && goarch == "arm64":
	case goos == "darwin":
		return protocol.SandboxCapability{Reason: "Intel macOS is unsupported; sandboxing needs Apple Silicon"}
	default:
		return protocol.SandboxCapability{Reason: fmt.Sprintf("%s/%s is not a supported sandbox platform", goos, goarch)}
	}

	if !p.Compiled {
		return protocol.SandboxCapability{Reason: UnsupportedBuildReason}
	}

	if reason := p.virtualization(goos); reason != "" {
		return protocol.SandboxCapability{Supported: true, Reason: reason}
	}
	if reason := p.runtime(); reason != "" {
		return protocol.SandboxCapability{Supported: true, Reason: reason}
	}
	if reason := p.guestImage(); reason != "" {
		return protocol.SandboxCapability{Supported: true, Reason: reason}
	}
	if reason := p.executes(); reason != "" {
		return protocol.SandboxCapability{Supported: true, Reason: reason}
	}

	return protocol.SandboxCapability{Supported: true, Healthy: true}
}

// executes is why the runtime binary cannot be run on this machine, or empty
// when it can.
//
// It defends against the one failure every check above is blind to by
// construction: an msb that is present, at the pin, the right size on disk, and
// that the kernel and the dynamic loader will not start.
//
// Which failures those are is worth being exact about, because the artifact is
// not what it looks like. The fork's msb links libc, libm, libgcc_s and
// libcap-ng and nothing else — not libkrunfw, which is dlopened later, only
// when a VM is created. So this catches an msb built for another architecture,
// one whose program interpreter is not on this machine (the /nix/store build
// `packaging/runtime-verify.sh` refuses at packaging time, on the machine that
// made the tree rather than the one that installed it), one asking for a glibc
// newer than the host's, and one whose NEEDED libraries are not there — which a
// .deb's dependencies prevent and a release tarball, untarred onto any machine
// at all, does not. It does not catch a missing libkrunfw or a flattened SONAME
// chain: those are the FFI's business and the first VM's, and `runtime()` above
// stats them.
//
// So the binary is spawned — the real one, at the path the node would spawn,
// with this process's own environment, because the loader's answer depends on
// both. `--version` is what it is asked, because the fork's CLI answers it out
// of clap before it opens a database, reads a config, touches a network or
// looks for a hypervisor; the fork's own SDK identifies an installed runtime
// the same way (`sdk/rust/lib/setup/download.rs`, installed_msb_version).
// Nothing here boots a VM, and an unusable hypervisor is not this check's to
// report: virtualization above already had that say.
func (p Probe) executes() string {
	timeout := p.ExecTimeout
	if timeout == 0 {
		timeout = defaultExecTimeout
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cmd := exec.CommandContext(ctx, p.Runtime.MSB, "--version")

	// The deadline kills the runtime; this is what stops its children holding
	// the poll open anyway. A killed process's grandchildren keep the pipe this
	// output is read through, and reading it to EOF would wait for them —
	// making the timeout above a bound on the process and none at all on the
	// call. After the delay the pipes are closed under whatever is still
	// holding them and Wait returns.
	cmd.WaitDelay = defaultWaitDelay

	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output

	// The deadline bounds a runtime that started. An exec the kernel refuses
	// has its answer when Start returns, and that answer is reported whatever
	// time the spawn took: on a loaded machine a deadline counted from before
	// the spawn reported a missing interpreter as a runtime that never answered.
	err := cmd.Start()
	if err == nil {
		deadline := time.AfterFunc(timeout, cancel)
		err = cmd.Wait()
		if expired := !deadline.Stop(); expired && err != nil {
			return fmt.Sprintf("sandbox runtime check timed out: %s --version"+
				" did not complete within %s; output collection waits at most %s after termination",
				p.Runtime.MSB, timeout, defaultWaitDelay)
		}
	}
	if err == nil {
		return ""
	}

	// "no such file or directory" from an exec of a file runtime() has just
	// stat'ed does not mean what it says, and left alone it sends an operator
	// looking for a binary that is sitting right there. The kernel is reporting
	// the thing the ELF asks for and cannot have: its program interpreter,
	// which is how a runtime linked inside devbox fails on every machine but
	// the builder. Checked against the fork's real msb with its interpreter
	// repointed — Go returns exactly this, with no output to explain it.
	//
	// Stat'ed again before saying so, and the stat defends the sentence rather
	// than the exec: runtime() looked a few microseconds ago, and an upgrade
	// replacing the package in that window would make this branch insist a
	// missing file "is there". Then it really has gone, and that is the
	// simpler thing to say.
	if errors.Is(err, fs.ErrNotExist) {
		if _, statErr := os.Stat(p.Runtime.MSB); statErr != nil {
			return fmt.Sprintf("sandbox runtime executable became unavailable during the check:"+
				" %s: %s. If it persists, reinstall the node's package", p.Runtime.MSB, statErr)
		}
		return fmt.Sprintf("sandbox runtime %s exists but cannot start: its program interpreter is missing."+
			" Reinstall the node package built for this machine", p.Runtime.MSB)
	}

	// Otherwise the loader's own sentence, which is the whole value of having
	// run it: "Exec format error", "version `GLIBC_2.38' not found",
	// "libcap-ng.so.0: cannot open shared object file" are each an operator
	// instruction and none is guessable from the exit status.
	return fmt.Sprintf("the sandbox runtime does not run on this machine: %s --version failed: %s%s;"+
		" the runtime is carried by the node's package, so reinstall one built for this machine",
		p.Runtime.MSB, err, execDetail(output.Bytes()))
}

// execDetail is what the failed runtime printed, trimmed to one line and
// bounded: this sentence travels into a hub's node list and an operator's
// terminal, and a runtime that decided to print a page of help is not going to
// print it there.
func execDetail(output []byte) string {
	line := strings.TrimSpace(string(output))
	if line == "" {
		return ""
	}
	if cut := strings.IndexByte(line, '\n'); cut >= 0 {
		line = line[:cut]
	}
	// Cut on runes, not bytes: this string is JSON-encoded into a hub's node
	// list, and half a rune is not a character. Loader messages are ASCII
	// today; a runtime that localises one would not be, and the cost of being
	// right about it is a conversion.
	const most = 200
	if runes := []rune(line); len(runes) > most {
		line = string(runes[:most]) + "…"
	}
	return " — " + line
}

// guestImage is why the packaged guest filesystem image is not usable, or empty
// when it is. Same shape as the FFI check above and for the same reason: it is
// an artifact the node's package carries, the node cannot make one, and its
// absence is invisible until a VM boots without /opt/distributed and the first
// attention report finds nothing to exec.
//
// Stat'ed here rather than trusted from resolution, because the two happen at
// different moments on a long-running daemon and a package can be removed
// between them.
func (p Probe) guestImage() string {
	if p.GuestImageTrouble != "" {
		return p.GuestImageTrouble
	}
	if p.GuestImage == "" {
		// Not a machine fault: the wiring did not ask. A compiled build that
		// reaches here with neither an image nor a reason would otherwise
		// report healthy on the strength of a question nobody put.
		return "guest filesystem image path is unresolved; image availability is unknown"
	}
	if _, err := os.Stat(p.GuestImage); err != nil {
		return fmt.Sprintf("the guest filesystem image is missing: %s is not there;"+
			" it is carried by the node's package, so reinstall it", p.GuestImage)
	}
	return ""
}

// KVMGroupHint ends the reason for a /dev/kvm the daemon may not open. The
// doctor matches it to propose the repair; nothing else parses the sentence.
const KVMGroupHint = "the user this daemon runs as is probably not in the kvm group"

// virtualization is why the host cannot run a microVM, or empty when it can.
// On Linux that is /dev/kvm, tried rather than inferred: existing is not
// enough when the daemon's user is not in the kvm group, so the device is
// opened the way the runtime would open it. On Apple Silicon macOS the
// Hypervisor framework is part of the platform and there is nothing cheap to
// try, so a supported Mac passes here and the runtime check decides.
func (p Probe) virtualization(goos string) string {
	if goos != "linux" {
		return ""
	}

	kvm := p.KVMPath
	if kvm == "" {
		kvm = "/dev/kvm"
	}

	if _, err := os.Stat(kvm); err != nil {
		return fmt.Sprintf("virtualization is unavailable: %s is missing", kvm)
	}
	f, err := os.OpenFile(kvm, os.O_RDWR, 0)
	if err != nil {
		// The group is named because it is the answer nine times out of ten
		// and it is not guessable from the error, which says only "permission
		// denied". The .deb puts the system unit's own user in it
		// (`packaging/scripts/node-postinstall.sh`); for a node running as a
		// person the doctor reads this sentence and proposes the repair.
		return fmt.Sprintf("virtualization is unavailable: %s cannot be opened: %s — %s", kvm, err, KVMGroupHint)
	}
	//nolint:errcheck // opened only to prove it could be
	f.Close()

	return ""
}

// runtime is why the fork runtime is not usable, or empty when it is.
//
// An installed package is expected to pass this with nothing having been run on
// the machine: the runtime travelled inside the .deb or the tarball, at the
// same fork commit the node was built against, and the resolver found it. The
// marker is the authority on which commit that is; the msb binary and the FFI
// cdylib are the artifacts the node actually spawns and loads, stat'ed here
// rather than trusted from resolution because the two happen at different
// moments on a long-running daemon and a package can be removed between them.
func (p Probe) runtime() string {
	if p.RuntimeTrouble != "" {
		return p.RuntimeTrouble
	}
	if p.Runtime.Dir == "" {
		// Not a machine fault: the wiring did not ask. A compiled build that
		// reaches here with neither a runtime nor a reason would otherwise
		// report healthy on the strength of a question nobody put.
		return "the sandbox runtime was never resolved, so this node cannot say whether it has one"
	}
	if p.Runtime.Commit != setup.MicrosandboxForkRef {
		return fmt.Sprintf("the sandbox runtime at %s was built from %.12s, not the pinned %.12s;"+
			" reinstall the node's package, which carries a matching one",
			p.Runtime.Dir, p.Runtime.Commit, setup.MicrosandboxForkRef)
	}

	for _, artifact := range []string{p.Runtime.MSB, p.Runtime.Libkrunfw} {
		if _, err := os.Stat(artifact); err != nil {
			return fmt.Sprintf("the sandbox runtime is incomplete: %s is missing;"+
				" it is carried by the node's package, so reinstall it", artifact)
		}
	}

	// The FFI cdylib, checked where this process will look for it rather than
	// where the package put it. Those are the same path on a node that resolved
	// its own runtime or whose unit names the packaged one; they are not the
	// same path on a node somebody pointed elsewhere, and it is the process's
	// own answer that decides whether the first VM boots.
	//
	// Every supported platform, macOS included. It used to be asked on Linux
	// alone, on the grounds that the FFI was a `.so` provisioning installed;
	// the resolver names the platform's own file now (`libmicrosandbox_go_ffi.dylib`
	// on a Mac), and a Mac whose environment names no FFI fails at the first VM
	// exactly as a Linux node does. The Apple Silicon tarball carries one (the
	// fork release's runtime, `packaging/runtime-fetch.sh`), so this is a question
	// with a real answer there rather than a check that was skipped for being macOS.
	if p.FFIPath == "" {
		return "the sandbox FFI is not named: " + setup.FFIPathEnv + " is unset, so the SDK has" +
			" nothing to load and the first VM would fail; set it to " + p.Runtime.FFI +
			" in the node's unit or its node.env"
	}
	if _, err := os.Stat(p.FFIPath); err != nil {
		return fmt.Sprintf("the sandbox FFI is missing: %s names %s, which is not there;"+
			" the node's package carries one at %s", setup.FFIPathEnv, p.FFIPath, p.Runtime.FFI)
	}

	return ""
}
