package setup

// Finding the fork microsandbox runtime a sandbox-capable node boots topics
// with.
//
// The runtime is three files — the `msb` binary the SDK spawns, the libkrunfw
// the runtime loads to make a microVM's kernel, and the Go-FFI cdylib this
// process dlopens. CI builds them at the pinned fork commit and the node's
// package carries them, so an installed package can sandbox a topic with no
// provisioning step at all. This file is what finds the packaged tree, and it
// is deliberately the same shape as `vm.LocateGuestImage`: the other artifact
// the node's package carries, which the node also only has to find.
//
// Nothing here builds, downloads or writes anything.

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	// RuntimeDirEnv names a runtime tree outright, overriding the packaged
	// path. It is what the Makefile's sandbox suites set so a
	// run uses the runtime it was handed. A node run out of a checkout does not
	// need it: `make runtime` links its tree beside the binary, the third place
	// below, which the guest wrapper the node spawns can also see — a variable
	// on the node never reaches that child.
	RuntimeDirEnv = "DISTRIBUTED_SANDBOX_RUNTIME"

	// PackagedRuntimeDir is where the node's package puts the runtime: under
	// the same /usr/lib/distributed the guest filesystem image is under,
	// because it is data and support the node reads rather than a program the
	// host execs on its own.
	PackagedRuntimeDir = "/usr/lib/distributed/runtime"

	// RuntimeDirName is the runtime tree's directory name where it travels
	// beside the node binary — a release tarball, which is untarred onto a PATH
	// by hand and has no absolute path of its own.
	RuntimeDirName = "runtime"

	// MarkerName is the file recording which fork commit a runtime tree was
	// built from, written by the fork's release beside the three artifacts.
	MarkerName = "distributed-runtime.commit"

	// FFIPathEnv is the variable the microsandbox Go SDK reads to find the FFI
	// cdylib it loads, on a node built with the `microsandbox_ffi_path` tag.
	// Named here rather than spelled out at each caller, because this package
	// is what decides the value.
	FFIPathEnv = "MICROSANDBOX_FFI_PATH"

	// MSBPathEnv is tier one of the fork runtime's own msb resolver
	// (sdk/rust/lib/config/mod.rs, resolve_msb_path): MSB_PATH first, then
	// bin/msb under the runtime home, then a PATH lookup. It is how a packaged
	// runtime is reached at all — the runtime's own tier can only ever name the
	// home directory.
	MSBPathEnv = "MSB_PATH"

	// LibkrunfwPathEnv is the same resolver's libkrunfw tier one. Without it
	// the runtime looks beside the resolved msb and under ../lib, which the
	// packaged tree satisfies anyway; it is set all the same so that the file
	// that is loaded is the file this package checked.
	LibkrunfwPathEnv = "MSB_LIBKRUNFW_PATH"
)

// ffiName is the FFI cdylib's filename on this platform, spelled the way the
// microsandbox SDK spells it (internal/bundle) — the SDK writes the bytes this
// names into its own cache before it dlopens them, so a name it does not
// recognise is a load that fails.
//
// macOS names its own file. The Apple Silicon package carries the fork
// release's runtime, and the SDK writes the bytes this names
// into its own cache before it dlopens them — a name it does not recognise is a
// load that fails.
func ffiName() string {
	if runtime.GOOS == "darwin" {
		return "libmicrosandbox_go_ffi.dylib"
	}
	return "libmicrosandbox_go_ffi.so"
}

// libkrunfwGlob matches the kernel bundle on this platform: `libkrunfw.so.5` and
// `libkrunfw.so.5.6.1` on Linux, `libkrunfw.5.dylib` on macOS.
func libkrunfwGlob() string {
	if runtime.GOOS == "darwin" {
		return "libkrunfw*.dylib"
	}
	return "libkrunfw.so*"
}

// Located is a complete fork runtime tree on this machine: every file a node
// needs to boot a topic, and the fork commit they were built from.
//
// "Complete" is the whole point. A half-deleted tree, or one carrying an msb
// and no FFI, is not located — it is passed over, and if nothing else is found
// the error names every place that was looked at. A node that reported healthy
// on the strength of one file out of three would fail at the first VM create.
type Located struct {
	// Dir is the tree itself, for an operator reading a message about it.
	Dir string

	// MSB is the runtime binary the SDK spawns.
	MSB string

	// Libkrunfw is the kernel-bundle shared object the runtime loads.
	Libkrunfw string

	// FFI is the cdylib this process dlopens through the SDK.
	FFI string

	// Commit is the fork commit the marker records. Compared with
	// MicrosandboxForkRef by whoever asks — a tree at the wrong commit is
	// located and reported, not silently skipped, because "the runtime is at
	// the wrong commit" is a sentence an operator can act on and "no runtime
	// found" is not.
	Commit string
}

// LocateRuntime finds the fork runtime tree this node would boot topics with,
// and says where every place it looked was when there is none.
//
// Three places, in order, and the order is the contract:
//
//  1. RuntimeDirEnv, when it is set. An explicit tree always wins, and one that
//     is not complete is an error rather than a reason to look elsewhere —
//     somebody who names a directory means that directory.
//  2. PackagedRuntimeDir, where the .deb puts it. This is what makes an
//     installed package sandbox-capable with no operator action.
//  3. A `runtime` directory beside this executable, where the release tarball
//     puts it: a tarball is untarred onto a PATH by hand, so the runtime
//     travels with the binary and is found relative to it.
//
// Not the runtime home, and not ~/.microsandbox. The runtime keeps its state in
// its home, and a stock install keeps the runtime it downloaded in
// ~/.microsandbox; neither is the fork's, and a node that found one there would
// boot through an ABI this binary was not built against.
func LocateRuntime() (Located, error) {
	return RuntimeSearch{
		Named:    os.Getenv(RuntimeDirEnv),
		Packaged: PackagedRuntimeDir,
		Beside:   executableDir(),
	}.Locate()
}

// RuntimeSearch is the three places a runtime is looked for, as values.
//
// LocateRuntime fills it in from the machine. It exists as a type so a test can
// fill it in from a temporary directory instead: the resolution order is the
// thing worth testing, and it cannot be tested through the real machine — on a
// machine with the node's package installed, the packaged rung wins every time,
// and a test that assumed it absent failed on exactly the machines this product
// is installed on.
type RuntimeSearch struct {
	// Named is a tree named outright — RuntimeDirEnv on the real machine.
	// Empty is "nothing named".
	Named string

	// Packaged is where the .deb puts the runtime.
	Packaged string

	// Beside is the directory the node binary lives in; the tarball's runtime
	// travels in a RuntimeDirName directory under it. Empty is "unknown".
	Beside string
}

// Locate is LocateRuntime over the places given, in the order given.
func (s RuntimeSearch) Locate() (Located, error) {
	if s.Named != "" {
		found, err := readRuntimeDir(s.Named)
		if err != nil {
			return Located{}, fmt.Errorf("%s names %s: %w", RuntimeDirEnv, s.Named, err)
		}
		return found, nil
	}

	tried := []string{s.Packaged}
	if s.Beside != "" {
		tried = append(tried, filepath.Join(s.Beside, RuntimeDirName))
	}

	for _, dir := range tried {
		if found, err := readRuntimeDir(dir); err == nil {
			return found, nil
		}
	}

	return Located{}, fmt.Errorf(
		"the sandbox runtime is not on this machine: looked at %s."+
			" It is carried by the node's package, so reinstall it;"+
			" a checkout fetches one with `make runtime`, which puts it beside the binary,"+
			" and a test run names one in %s",
		strings.Join(tried, ", "), RuntimeDirEnv,
	)
}

// executableDir is the directory this binary actually lives in, or empty when
// it cannot be determined.
//
// Symlinks are resolved, and that is the whole reason this is not one line at
// the caller. Homebrew installs the node into its Cellar and puts a symlink in
// `/opt/homebrew/bin`, and an operator who untars a release onto their PATH
// often does the same by hand — in both cases os.Executable answers with the
// symlink, whose directory holds no runtime and never will. Resolved, it
// answers with the directory the tarball was actually unpacked into, which is
// where the runtime travels.
func executableDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Dir(exe)
}

// readRuntimeDir is one candidate, opened. It is a runtime tree when it holds
// the marker and all three artifacts, and the error names the first thing that
// was not there — which is what an operator who pointed RuntimeDirEnv at the
// wrong directory needs to read.
func readRuntimeDir(dir string) (Located, error) {
	marker := filepath.Join(dir, MarkerName)
	data, err := os.ReadFile(marker)
	if err != nil {
		return Located{}, fmt.Errorf("no runtime marker %s: %w", marker, err)
	}

	found := Located{
		Dir:    dir,
		MSB:    filepath.Join(dir, "bin", "msb"),
		FFI:    filepath.Join(dir, "lib", ffiName()),
		Commit: strings.TrimSpace(string(data)),
	}

	for _, path := range []string{found.MSB, found.FFI} {
		if _, err := os.Stat(path); err != nil {
			return Located{}, fmt.Errorf("incomplete runtime: %w", err)
		}
	}

	found.Libkrunfw, err = locateLibkrunfw(dir)
	if err != nil {
		return Located{}, err
	}

	return found, nil
}

// locateLibkrunfw is the kernel bundle inside a runtime tree.
//
// Matched by glob rather than named, because the version in the filename
// belongs to the fork and moves with it. The tree has the shape the fork's own
// install produces and its release tarball carries — a versioned
// file with `libkrunfw.so.5` and `libkrunfw.so` symlinked at it — so a loader
// that asks for the SONAME finds it.
// The links are links: `packaging/runtime-verify.sh` refuses a tree where they
// have become copies, which is what an artifact hop that lost them looks like.
func locateLibkrunfw(dir string) (string, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "lib", libkrunfwGlob()))
	if err != nil {
		return "", fmt.Errorf("looking for libkrunfw under %s: %w", dir, err)
	}
	for _, match := range matches {
		// Resolved rather than taken as found: the tree's `libkrunfw.so` is a
		// symlink, and a broken one would otherwise be handed to the runtime as
		// a file that exists.
		if info, err := os.Stat(match); err == nil && info.Mode().IsRegular() {
			return match, nil
		}
	}
	return "", fmt.Errorf("incomplete runtime: no libkrunfw under %s", filepath.Join(dir, "lib"))
}

// Use points this process's environment at the runtime, for the three variables
// the SDK and the fork runtime read. Already-set variables are left alone: an
// operator or a unit that named a path meant it, and this is the fallback for a
// process nobody told.
//
// It has to happen before the first VM is created rather than at first use: the
// SDK reads FFIPathEnv when it dlopens, and the runtime reads the other two
// when it resolves what to spawn.
func (l Located) Use() error {
	for name, value := range map[string]string{
		FFIPathEnv:       l.FFI,
		MSBPathEnv:       l.MSB,
		LibkrunfwPathEnv: l.Libkrunfw,
	} {
		if os.Getenv(name) != "" {
			continue
		}
		if err := os.Setenv(name, value); err != nil {
			return fmt.Errorf("setup: point %s at %s: %w", name, value, err)
		}
	}
	return nil
}
