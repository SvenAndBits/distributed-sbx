#!/usr/bin/env bash
# The regression test for the package that ships a runtime it cannot boot.
#
# `packaging/runtime-verify.sh` is what stands between a staged runtime and a
# package, and every failure it exists for is invisible in the file listing: a
# tree missing libkrunfw, a tree built from a fork commit this node's binary
# does not agree with, an ELF for the wrong architecture. So the refusals are
# required here rather than assumed.
#
# The macOS half is exercised too, from here: a Mach-O tree is judged by reading
# the file, so a Linux machine can ask every question a packaging runner asks —
# which is the point, since that is exactly where the macOS runtime is packaged.
#
# The two broken-dependency refusals — a program interpreter under /nix/store,
# and an absolute entry in the library search path — are exercised here too,
# against real dynamically linked ELFs built and then rewritten by this file.
# They need a real one: the Go stand-ins below are static, with no PT_INTERP and
# no `.dynamic`, so neither fault can even be expressed in one.
#
# One refusal is NOT exercised, and this is the honest note about it: an msb
# signed without the hypervisor entitlement. Reading an entitlement out of a
# signature needs `codesign`, so that check lives in the fork's release, on the
# Mac that builds it, and not in the script under test here.

set -euo pipefail

root=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

cd "$root"
verify="$root/packaging/runtime-verify.sh"
pin=$(grep -oE 'MicrosandboxForkRef = "[0-9a-f]{40}"' setup/microsandbox.go | cut -d'"' -f2)

# A staged tree of the right shape, with stand-in ELFs. They are Go binaries
# rather than the real runtime: what this test is about is the tree, the marker
# and the ELF headers, and a real one is an 80 MB download.
# `packaging/runtime-fetch.sh` verifies that one.
stub() {
	local arch="$1"
	if [ ! -f "$tmp/stub_$arch" ]; then
		CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
			-o "$tmp/stub_$arch" "$root/packaging/testdata/binary"
	fi
	printf '%s\n' "$tmp/stub_$arch"
}

stage() {
	local dir="$1" ref="$2" arch="$3"
	local elf
	elf=$(stub "$arch")
	rm -rf "$dir"
	mkdir -p "$dir/bin" "$dir/lib"
	printf '%s\n' "$ref" >"$dir/distributed-runtime.commit"
	install -m 0755 "$elf" "$dir/bin/msb"
	install -m 0644 "$elf" "$dir/lib/libmicrosandbox_go_ffi.so"
	install -m 0644 "$elf" "$dir/lib/libkrunfw.so.5.6.1"
	# The SONAME chain the runtime's own install creates, and which a correct
	# tree carries: links, never copies.
	ln -sf libkrunfw.so.5.6.1 "$dir/lib/libkrunfw.so.5"
	ln -sf libkrunfw.so.5 "$dir/lib/libkrunfw.so"
	cp "$root"/packaging/runtime-notices/* "$dir/"
}

refuses() {
	local what="$1" dir="$2" arch="$3" wanted="$4"
	local said
	if said=$("$verify" "$dir" "$arch" 2>&1); then
		echo "runtime-verify accepted $what:" >&2
		printf '%s\n' "$said" >&2
		exit 1
	fi
	if ! printf '%s' "$said" | grep -q "$wanted"; then
		echo "runtime-verify refused $what without naming the reason. It said:" >&2
		printf '%s\n' "$said" >&2
		exit 1
	fi
}

# A directory that is not there at all. The packaging path reaches this when an
# artifact failed to download, and it must not be mistaken for a clean run.
refuses "a runtime that does not exist" "$tmp/absent" amd64 'Missing runtime version marker'

# The marker is what `setup.LocateRuntime` reads and what the node's own pin is
# compared against, so a tree from another commit is the failure that boots a VM
# against a launch schema its runtime does not speak.
stage "$tmp/stale" 0000000000000000000000000000000000000000 amd64
refuses "a runtime from another fork commit" "$tmp/stale" amd64 'launch schema'

# No kernel bundle: the runtime resolves, spawns msb, and msb has nothing to
# build a VM's kernel out of.
stage "$tmp/nokrunfw" "$pin" amd64
rm "$tmp/nokrunfw/lib/libkrunfw.so.5.6.1"
refuses "a runtime with no libkrunfw" "$tmp/nokrunfw" amd64 'no kernel'

# No FFI: the node dlopens nothing and fails at the first VM create, minutes
# after a green health poll.
stage "$tmp/noffi" "$pin" amd64
rm "$tmp/noffi/lib/libmicrosandbox_go_ffi.so"
refuses "a runtime with no FFI" "$tmp/noffi" amd64 'not a complete runtime'

# The wrong architecture. It packages perfectly and fails at exec —
# microsandbox virtualises the native architecture rather than emulating one.
stage "$tmp/arm" "$pin" arm64
refuses "an arm64 runtime handed in as amd64" "$tmp/arm" amd64 'not the amd64'

# --- broken dynamic dependencies -------------------------------------------
#
# The two refusals about what an ELF asks the loader for, and the one shape it
# is allowed to ask in. All three need a dynamically linked ELF: the Go
# stand-ins above are static — no PT_INTERP, no `.dynamic` — so a runtime built
# inside devbox and a runtime carrying the builder's own directories cannot be
# forged out of one at all.
#
# A C file compiled here is that artifact: a real ELF, a real interpreter, a
# real NEEDED libc. `patchelf` then writes the exact interpreter and runpath
# each case is about, so the fixture says the same thing on a nix builder and on
# a distribution one. That rewriting is the point — a plain `cc` inside devbox
# already emits a /nix/store interpreter, which is the very bug, and a test that
# leaned on it would pass only where the fault was already true.

for tool in cc patchelf; do
	if ! command -v "$tool" >/dev/null; then
		echo "$tool is not on PATH, and the broken-dependency fixtures are a real ELF," >&2
		echo "compiled and then rewritten. devbox.json pins patchelf, and cc comes from" >&2
		echo "the same devbox toolchain readelf above does. Run this under make." >&2
		exit 1
	fi
done

# The fixtures are the host's architecture, because `cc` builds for the machine
# it runs on and the ELF machine check comes first — a cross-architecture
# fixture would be refused for the wrong reason. GOHOSTARCH rather than GOARCH:
# GOARCH follows the environment, and a `GOARCH=arm64 make test` on an amd64
# machine would hand these fixtures an interpreter path of the wrong
# architecture and get its refusal from the machine check instead.
host_arch=$(go env GOHOSTARCH)
case "$host_arch" in
amd64) host_interp=/lib64/ld-linux-x86-64.so.2 ;;
arm64) host_interp=/lib/ld-linux-aarch64.so.1 ;;
*)
	echo "runtime-verify_test.sh does not know where a $host_arch distribution keeps its" >&2
	echo "dynamic linker, and these fixtures need an interpreter path that is a real" >&2
	echo "machine's rather than a builder's." >&2
	exit 1
	;;
esac

printf 'int main(void) { return 0; }\n' >"$tmp/msb.c"
cc -o "$tmp/msb-dynamic" "$tmp/msb.c"

# A staged tree whose msb is that ELF, with the interpreter and runpath the case
# is about. Everything else about the tree is correct, so what the script
# refuses — or accepts — is the dependency and nothing else.
dyn_msb() {
	local dir="$1" interp="$2" runpath="$3"
	stage "$dir" "$pin" "$host_arch"
	install -m 0755 "$tmp/msb-dynamic" "$dir/bin/msb"
	patchelf --set-interpreter "$interp" "$dir/bin/msb"
	patchelf --set-rpath "$runpath" "$dir/bin/msb"
}

# Built inside devbox. Every file is present, the commit is right, the
# architecture is right, and the program interpreter exists on the builder and
# on no other machine. It is what the fork's own `just` recipes produce, and how
# the runtime was first built here.
dyn_msb "$tmp/nixinterp" \
	"/nix/store/00000000000000000000000000000000-glibc-2.42-67/lib/$(basename "$host_interp")" \
	'$ORIGIN/../lib'
refuses "a runtime whose interpreter is under /nix/store" "$tmp/nixinterp" "$host_arch" \
	'exists on no machine'

# The builder's own filesystem written into the library search path. A packaged
# runtime is a tree that gets moved — into the .deb's path, into a tarball
# install — and an absolute entry is the one thing that stops being true the
# moment it is.
dyn_msb "$tmp/absrunpath" "$host_interp" '/build/distributed/runtime/lib:$ORIGIN/../lib'
refuses "a runtime with an absolute runpath entry" "$tmp/absrunpath" "$host_arch" \
	'runpath names the absolute path /build/distributed/runtime/lib'

# And the $ORIGIN-relative runpath the fork really links msb with, which has to
# pass: a check that refused this would refuse every runtime there is, and the
# refusal above would be a refusal of runpaths rather than of builder-bound
# ones. msb is the artifact carrying it here — the tree's .so is a static
# stand-in with no `.dynamic` — and the verifier walks all three through one
# loop, so what msb is judged by is what the FFI is judged by.
dyn_msb "$tmp/originrunpath" "$host_interp" '$ORIGIN/../lib'
if ! "$verify" "$tmp/originrunpath" "$host_arch" >/dev/null; then
	echo 'runtime-verify refused the $ORIGIN-relative runpath the fork links msb with' >&2
	"$verify" "$tmp/originrunpath" "$host_arch" >&2 || true
	exit 1
fi

# A tree without the kernel's licence text, and one whose source notice names
# another release: either would ship a GPL kernel without the right notice.
stage "$tmp/nogpl" "$pin" amd64
rm "$tmp/nogpl/LICENSE-GPL-2.0-only"
refuses "a runtime without the kernel's licence text" "$tmp/nogpl" amd64 'LICENSE-GPL-2.0-only is missing'

stage "$tmp/othernotice" "$pin" amd64
sed -i.bak 's/^Runtime release: .*/Runtime release: v0.0.0-gitii.0 (gitii-labs\/microsandbox commit 0000000000000000000000000000000000000000)/' \
	"$tmp/othernotice/SOURCE"
refuses "a runtime whose source notice names another release" "$tmp/othernotice" amd64 'SOURCE does not name the pinned runtime'

# And the accepting half, so this is a check of something rather than a script
# that refuses everything.
stage "$tmp/good" "$pin" amd64
if ! "$verify" "$tmp/good" amd64 >/dev/null; then
	echo 'runtime-verify refused a complete runtime tree at the pinned commit' >&2
	"$verify" "$tmp/good" amd64 >&2 || true
	exit 1
fi

# The glibc floor packaging reads out of it. A static Go stand-in asks for no
# versioned glibc symbol, and saying "no floor" would let a package declare
# `libc6` and install on a machine that cannot exec the real runtime — so the
# refusal is what is required here, not a number.
if "$verify" --print-glibc "$tmp/good" >/dev/null 2>&1; then
	echo 'runtime-verify invented a glibc floor for artifacts that ask for none' >&2
	exit 1
fi

# --- macOS trees -----------------------------------------------------------

# The same shape with Mach-O binaries and .dylib names, which is how the script
# tells the platforms apart. Go's darwin/arm64 linker ad-hoc signs what it
# produces, so a stand-in carries the LC_CODE_SIGNATURE the real msb needs.
stage_darwin() {
	local dir="$1" ref="$2" arch="$3"
	local elf
	if [ ! -f "$tmp/macho_$arch" ]; then
		CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build -trimpath \
			-o "$tmp/macho_$arch" "$root/packaging/testdata/binary"
	fi
	elf="$tmp/macho_$arch"
	rm -rf "$dir"
	mkdir -p "$dir/bin" "$dir/lib"
	printf '%s\n' "$ref" >"$dir/distributed-runtime.commit"
	install -m 0755 "$elf" "$dir/bin/msb"
	install -m 0644 "$elf" "$dir/lib/libmicrosandbox_go_ffi.dylib"
	install -m 0644 "$elf" "$dir/lib/libkrunfw.5.dylib"
	ln -sf libkrunfw.5.dylib "$dir/lib/libkrunfw.dylib"
	cp "$root"/packaging/runtime-notices/* "$dir/"
}

# An Intel runtime in the Apple Silicon tarball: it packages perfectly and dies
# at exec, and nothing but the header says so.
stage_darwin "$tmp/darwin-intel" "$pin" amd64
refuses "an x86_64 macOS runtime handed in as arm64" "$tmp/darwin-intel" arm64 'not the arm64'

# A Linux tree wearing macOS filenames. The platform is read off the tree, so
# this is what a mixed-up hand-in looks like from the packaging runner.
stage "$tmp/mixed" "$pin" amd64
mv "$tmp/mixed/lib/libmicrosandbox_go_ffi.so" "$tmp/mixed/lib/libmicrosandbox_go_ffi.dylib"
mv "$tmp/mixed/lib/libkrunfw.so.5.6.1" "$tmp/mixed/lib/libkrunfw.5.dylib"
refuses "an ELF tree handed in as the macOS one" "$tmp/mixed" arm64 'not a 64-bit Mach-O'

# And the accepting half, which is also the proof that a Linux host can clear a
# macOS tree — no otool, no codesign, no Mac.
stage_darwin "$tmp/darwin-good" "$pin" arm64
if ! "$verify" "$tmp/darwin-good" arm64 >/dev/null; then
	echo 'runtime-verify refused a complete macOS runtime tree at the pinned commit' >&2
	"$verify" "$tmp/darwin-good" arm64 >&2 || true
	exit 1
fi

# A macOS tree has no glibc floor, and inventing one would put a dependency on
# a package that declares none.
if "$verify" --print-glibc "$tmp/darwin-good" >/dev/null 2>&1; then
	echo 'runtime-verify printed a glibc floor for a macOS runtime' >&2
	exit 1
fi

echo 'runtime-verify_test.sh ok'
