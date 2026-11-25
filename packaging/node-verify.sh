#!/usr/bin/env bash
# Ask a Linux node binary whether it is the sandbox-capable one, and whether it
# will run anywhere but the machine that built it.
#
# This is `packaging/darwin-hubd-verify.sh` pointed at the other artifact that
# stopped being a static Go binary. The bug is the same shape and just as
# invisible: a node built without the `sandboxvm` tag is a perfectly good ELF
# that installs, prints its version, serves, and tells every operator forever
# that "this build has no sandbox support". Nothing about the file says so.
#
# There is a second failure this catches, and it is the one the desktop app
# shipped twice: a cgo binary built inside devbox comes out with nix's glibc in
# its RUNPATH. It runs on the builder and on no other machine. `ldd` is no use
# for asking — run inside devbox it resolves through nix's environment and
# reports nix paths for an honest binary, run outside it reports the machine's
# own. So this reads what is baked into the ELF instead: the program
# interpreter, the RUNPATH/RPATH, and the NEEDED entries. Measured on both, not
# assumed.
#
# What is NOT looked at is the rest of the file. A Go binary carries the paths
# of everything it was built from in its own data, so `strings | grep
# /nix/store` refuses honest binaries and proves nothing about the ones it
# passes. The ELF's own headers are the question worth asking.
#
# The macOS node is verified here too, and by reading the file rather than by
# running Apple's tools: it is built on a Mac and packaged on a Linux runner,
# the same split the macOS runtime travels through.
#
# Usage: node-verify.sh <binary> <expected-GOARCH>
#        node-verify.sh --print-glibc <binary>   # the glibc floor, for packaging
set -euo pipefail

if [ "${1:-}" = --print-glibc ]; then
	print_glibc=1
	binary="${2:?usage: node-verify.sh --print-glibc <binary>}"
	want_arch=""
else
	print_glibc=0
	binary="${1:?usage: node-verify.sh <binary> <arch>}"
	want_arch="${2:?usage: node-verify.sh <binary> <arch>}"
fi

if [ ! -f "$binary" ]; then
	echo "$binary is not there" >&2
	exit 1
fi

# The highest GLIBC_ symbol version the binary asks for. That is the floor a
# machine has to meet to run it, and it is a fact about the artifact rather than
# a guess about the builder — which is why `packaging/debs.sh` reads it from
# here instead of writing a number into a config nobody re-measures.
glibc_floor() {
	local floor
	floor=$(readelf --dyn-syms -W "$binary" 2>/dev/null |
		grep -o 'GLIBC_[0-9][0-9.]*' | sed 's/^GLIBC_//' | sort -uV | tail -1)
	printf '%s\n' "$floor"
}

if [ "$print_glibc" = 1 ]; then
	if ! command -v readelf >/dev/null; then
		echo "readelf is not on PATH, and the glibc floor is read out of the ELF." >&2
		exit 1
	fi
	if ! readelf -h -W "$binary" >/dev/null 2>&1; then
		echo "$binary is not an ELF, so it has no glibc floor to print. Only the" >&2
		echo ".deb asks this, and there is no .deb for macOS." >&2
		exit 1
	fi
	floor=$(glibc_floor)
	if [ -z "$floor" ]; then
		echo "$binary asks for no versioned glibc symbol at all." >&2
		echo "That is a static binary, and a sandbox-capable node cannot be one:" >&2
		echo "the SDK dlopens its FFI, and a static binary has no dynamic loader." >&2
		exit 1
	fi
	printf '%s\n' "$floor"
	exit 0
fi

echo "checking $binary is the sandbox-capable node and runs off the builder"

# One read of the build record; the first half of the questions is asked of it.
if ! command -v go >/dev/null; then
	echo "go is not on PATH, and the build record is what this reads." >&2
	exit 1
fi

if ! settings=$(go version -m "$binary" 2>&1); then
	echo "$binary is not a Go binary the toolchain can read:" >&2
	printf '%s\n' "$settings" >&2
	exit 1
fi

setting() {
	printf '%s\n' "$settings" | awk -v key="$1" '$1 == "build" && $2 ~ "^" key "=" { sub(key "=", "", $2); print $2 }'
}

got_os=$(setting GOOS)
got_arch=$(setting GOARCH)
got_cgo=$(setting CGO_ENABLED)
got_tags=$(setting -tags)

echo "  built GOOS=$got_os GOARCH=$got_arch CGO_ENABLED=$got_cgo tags=${got_tags:-none}"

case "$got_os" in
linux | darwin) ;;
*)
	echo "$binary was built for $got_os, which ships no sandbox-capable node." >&2
	exit 1
	;;
esac

if [ "$got_arch" != "$want_arch" ]; then
	echo "$binary is $got_arch, not the $want_arch it was asked for." >&2
	exit 1
fi

if [ "$got_cgo" != 1 ]; then
	echo "$binary was built with CGO_ENABLED=$got_cgo, so it cannot be the" >&2
	echo "sandbox-capable node: the microsandbox SDK reaches its runtime through" >&2
	echo "cgo, and a CGO_ENABLED=0 build cannot compile the sandboxvm tag at all." >&2
	echo "Build it with packaging/sandbox-node.sh, natively and outside devbox." >&2
	exit 1
fi

for tag in sandboxvm microsandbox_ffi_path; do
	case ",$got_tags," in
	*",$tag,"*) ;;
	*)
		echo "$binary was built without the $tag tag, so it is the untagged node." >&2
		echo "It installs, serves, and answers every capability poll with 'this" >&2
		echo "build has no sandbox support' — which is what every shipped node did" >&2
		echo "before this, and is invisible until an operator asks for a sandbox." >&2
		echo "Build it with packaging/sandbox-node.sh." >&2
		exit 1
		;;
	esac
done

# The macOS node's second half, read out of the Mach-O rather than the ELF. Same
# two questions — the right architecture, and no absolute library path tying it
# to its builder — asked by `packaging/macho-check.py` so that a Linux packaging
# runner can ask them at all. No signature is required of the node: it is our
# own Go binary and needs no entitlement; msb is the one that opens the
# Hypervisor framework, and `packaging/runtime-verify.sh` requires the signature
# there.
if [ "$got_os" = darwin ]; then
	if ! command -v python3 >/dev/null; then
		echo "python3 is not on PATH, and it is what reads a Mach-O header on a" >&2
		echo "machine with no Apple tools. devbox.json pins one." >&2
		exit 1
	fi
	python3 packaging/macho-check.py "$binary" "$want_arch" --require-macos26
	echo "  ok"
	exit 0
fi

# The second half: what the ELF itself carries. readelf rather than ldd, for the
# reason at the top of this file — ldd answers about the environment it is run
# in, and the release packages both under devbox and outside it.
if ! command -v readelf >/dev/null; then
	echo "readelf is not on PATH, and what the ELF carries is the other half of" >&2
	echo "this check. Install binutils on the machine that packages." >&2
	exit 1
fi

# Captured, then read, rather than `| head -1`: head leaves as soon as it has
# its line and closes the pipe under readelf, which dies of SIGPIPE, and
# `pipefail` makes that the assignment's status — ending the script on a read
# that worked. Same reason packaging/runtime-verify.sh does it this way.
interps=$(readelf -l -W "$binary" 2>/dev/null |
	sed -n 's/.*Requesting program interpreter: \(.*\)\]/\1/p')
read -r interp <<<"$interps"
if [ -z "$interp" ]; then
	echo "$binary has no program interpreter, so it is statically linked." >&2
	echo "The SDK dlopens its FFI at first use, and a static binary has no" >&2
	echo "dynamic loader to do it with: sandboxing would fail at the first VM." >&2
	exit 1
fi
echo "  interpreter $interp"
case "$interp" in
/nix/store/*)
	echo "$binary's program interpreter is $interp, which exists on no machine" >&2
	echo "but the one that built it. It was linked inside devbox; build it with" >&2
	echo "packaging/sandbox-node.sh on a machine using its own toolchain." >&2
	exit 1
	;;
esac

# No runpath at all, rather than a runpath that looks acceptable. An honestly
# built node has none — it finds libc where every other program on the machine
# does — so any entry here is the builder's environment written into the
# artifact, whether it names /nix/store or a workspace directory.
runpath=$(readelf -d "$binary" 2>/dev/null | awk '/R(UN)?PATH/ { print }')
if [ -n "$runpath" ]; then
	echo "$binary carries a library runpath, which ties it to the machine that" >&2
	echo "built it:" >&2
	printf '%s\n' "$runpath" >&2
	echo "Build it outside devbox — packaging/sandbox-node.sh — so the linker" >&2
	echo "writes none." >&2
	exit 1
fi

# NEEDED entries are sonames, never paths. A path here is the same disease as a
# runpath and would be resolved against the builder's filesystem.
needed=$(readelf -d "$binary" 2>/dev/null | sed -n 's/.*NEEDED.*\[\(.*\)\].*/\1/p')
echo "  needs ${needed//$'\n'/ }"
if printf '%s\n' "$needed" | grep -q '/'; then
	echo "$binary names a shared library by path rather than by soname:" >&2
	printf '%s\n' "$needed" | grep '/' >&2
	exit 1
fi

echo "  glibc $(glibc_floor) or newer"
echo "  ok"
