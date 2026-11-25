#!/usr/bin/env bash
# Build the sandbox-capable Linux node, natively, with the machine's own
# toolchain.
#
# This is the node that can actually boot a microVM. Two things make it
# different from every other artifact this repository ships, and both of them
# mean it cannot be built the way the others are:
#
#   * cgo. The microsandbox SDK reaches its Rust runtime through a cgo FFI
#     (`#cgo linux LDFLAGS: -ldl`), so the `sandboxvm` tag does not compile with
#     CGO_ENABLED=0 and the result is a dynamically linked ELF. There is no
#     cross-compile of it without a C cross-toolchain, so each architecture is
#     built on itself.
#
#   * the machine's own glibc. Built inside devbox it comes out with nix's glibc
#     in its RUNPATH and runs on the builder and nowhere else — the trap
#     `packaging/app.sh` already guards the desktop app against, and the reason
#     `packaging/darwin-hubd.sh` pins CC to the platform's clang. So this script
#     is deliberately run WITHOUT `devbox run --` in front of it, with a Go from
#     `actions/setup-go` pinned to the version devbox pins.
#
# It builds for Linux and for Apple Silicon macOS. The macOS leg exists because
# the macOS runtime does: a Mac carrying msb, libkrunfw and the FFI and an
# untagged node would report "this build has no sandbox support" forever, which
# is the exact mismatch this script's verification is for. On a Mac the platform
# clang and a deployment target are pinned the way `packaging/darwin-hubd.sh`
# pins them, and for the same reason — left alone, the linker binds the artifact
# to the SDK and the libraries of whatever machine built it.
#
# It builds the host node and nothing else. The guest side of the sandbox is a
# separate artifact now — the raw /opt/distributed filesystem image that
# `packaging/guest-image.sh` builds — and it is deliberately not built here: it
# is data rather than an ELF, so devbox is safe for it and is where the mkfs
# tooling is pinned.
#
# `packaging/node-verify.sh` is run on the result and this script exits on its
# refusal. A binary that leaves here is one that has been asked how it was built
# and answered correctly.
#
# Usage: sandbox-node.sh [arch]        (default: this machine's)
#        VERSION=… is required, as everywhere else in packaging.
set -euo pipefail

version="${VERSION:?VERSION is set by the Makefile}"
arch="${1:-$(go env GOHOSTARCH)}"
out="${SANDBOX_NODE_DIR:-dist/sandbox-node}"

host_os=$(go env GOHOSTOS)
host_arch=$(go env GOHOSTARCH)
os="${SANDBOX_NODE_OS:-$host_os}"

if [ "$host_os" != "$os" ] || [ "$host_arch" != "$arch" ]; then
	echo "the sandbox-capable node for $os/$arch cannot be built on $host_os/$host_arch." >&2
	echo "It is a cgo binary linked against the target's own system libraries, so it" >&2
	echo "is built natively — one runner per platform — the same way the macOS hub is." >&2
	exit 1
fi

case "$os" in
linux)
	# The platform's own toolchain, for the reason the darwin branch pins clang:
	# a machine that carries a nix toolchain (the toolchain image does, through
	# its devbox profile) would otherwise link the node against nix's
	# glibc, or have nix's ld wrapper write /nix/store runpaths into it — a node
	# that runs on the builder and nowhere else, which packaging/node-verify.sh
	# refuses. So the system tools come first on PATH, Go stays whichever this
	# job set up, and nix's compiler and linker variables are cleared.
	go_dir=$(dirname "$(command -v go)")
	export PATH="/usr/bin:/bin:$go_dir"
	unset NIX_LDFLAGS NIX_LDFLAGS_BEFORE NIX_CFLAGS_COMPILE NIX_CFLAGS_LINK NIX_CC NIX_BINTOOLS \
		LD_LIBRARY_PATH LIBRARY_PATH CPATH C_INCLUDE_PATH PKG_CONFIG_PATH
	export CC=/usr/bin/gcc
	;;
darwin)
	if [ "$arch" != arm64 ]; then
		echo "the sandbox-capable macOS node is Apple Silicon only." >&2
		echo "Intel macOS is not a claimed sandbox platform — the runtime's own" >&2
		echo "contract excludes it, and daemon/sandboxcap says so rather than" >&2
		echo "shipping a build that cannot deliver." >&2
		exit 1
	fi
	# The platform's own clang and the oldest macOS this claims to run on,
	# both for the reason packaging/darwin-hubd.sh gives: inside devbox the
	# first clang on PATH is nix's, and left to itself clang targets the SDK
	# on the build machine, silently raising the floor under every operator.
	export CC=/usr/bin/clang
	export MACOSX_DEPLOYMENT_TARGET=26.0
	;;
*)
	echo "there is no sandbox-capable node for $os." >&2
	exit 1
	;;
esac

mkdir -p "$out"
binary="$out/distributed-node_${os}_$arch"

# No -trimpath argument is needed beyond the flag: the paths that would tie this
# to a builder are the linker's, and node-verify.sh reads those out of the
# binary.
CGO_ENABLED=1 GOOS="$os" GOARCH="$arch" \
	go build -trimpath -tags 'sandboxvm microsandbox_ffi_path' \
	-ldflags "-s -w -X main.version=$version" \
	-o "$binary" ./daemon/cmd/distributed-node

packaging/node-verify.sh "$binary" "$arch"

ls -l "$binary"
