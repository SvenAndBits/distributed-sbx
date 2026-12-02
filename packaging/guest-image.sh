#!/usr/bin/env bash
# Build the raw read-only guest filesystem image that is mounted at
# /opt/distributed inside every sandboxed topic's VM.
#
# SBX-06 asks for a raw filesystem image per Linux guest architecture, produced
# at build time and bundled with the node package. This is that build step. What
# goes in is exactly distributed-sbx-owned guest support and nothing else:
#
#   /bin/distributed-node     the guest Linux build of the node itself
#   /bin/distributed-mcp      the hub-control MCP server shared by all harnesses
#   /bin/distributed-vault    live cloud profiles and per-command credentials
#   /bin/distributed-ssh-agent the keyless guest SSH agent bridge
#   /share/vault-configuration.md  the self-contained GCP configuration guide
#   /share/sandbox-builds.md       the self-contained guide to builds and TLS
#
# No harness, no language runtime, no git, no gh, no userland. Those are the
# base image's obligation under the strict image contract, and this layer never
# installs them.
#
# It replaces a directory the node used to stage at every start out of an embed
# inside its own binary. The image is data rather than a tree of host files, so
# the guest sees one block device the kernel mounted read-only — there is no
# host-side path for a running node to have written into by accident, and the
# artifact is a single file a package can carry and a checksum can name.
#
# UNLIKE the sandbox-capable node and the desktop app, this is safe to build
# inside devbox. Those two are dynamically linked ELFs and come out of devbox
# bound to /nix/store; an ext4 image is data, with no program interpreter and no
# RUNPATH, so nothing about the builder can be written into it. devbox is in
# fact where it SHOULD be built: e2fsprogs is pinned there, and the pinned
# version is new enough to make the output byte-identical run to run.
#
# Usage: guest-image.sh [arch]        (default: this machine's GOARCH)
#        guest-image.sh <arch> <stage-dir> stages production files only, for tests.
#        VERSION=… is required, as everywhere else in packaging.
#        GUEST_IMAGE_DIR=… overrides where the image lands.
set -euo pipefail

version="${VERSION:?VERSION is set by the Makefile}"
arch="${1:-$(go env GOHOSTARCH)}"
out="${GUEST_IMAGE_DIR:-dist/guest-image}"
image="$out/distributed-guest_linux_$arch.img"

if ! command -v mkfs.ext4 >/dev/null; then
	echo "mkfs.ext4 is not on PATH, and the guest image is an ext4 filesystem." >&2
	echo "It is pinned in devbox.json as e2fsprogs; run this through devbox," >&2
	echo "or install e2fsprogs 1.47.1 or newer on the machine that packages." >&2
	exit 1
fi

# 1.47.1 is where mke2fs started honouring SOURCE_DATE_EPOCH. Older ones build a
# correct image, but stamp it with the wall clock, so two builds of identical
# content differ and every release churns a file nothing changed. Refused rather
# than warned about: a build tool that quietly does less is the thing this
# repository does not ship.
#
# Read whole, then picked apart: `mkfs.ext4 -V | head -1` under `pipefail` kills
# the script with SIGPIPE, which is a build that fails saying nothing at all.
mkfs_banner=$(mkfs.ext4 -V 2>&1)
mkfs_version=$(printf '%s\n' "$mkfs_banner" | awk 'NR == 1 { print $2 }')
if [ "$(printf '%s\n1.47.1\n' "$mkfs_version" | sort -V | sed -n 1p)" != 1.47.1 ]; then
	echo "mkfs.ext4 is $mkfs_version, and the guest image needs 1.47.1 or newer." >&2
	echo "Below that it does not honour SOURCE_DATE_EPOCH, so it stamps the wall" >&2
	echo "clock into the superblock and two builds of the same content differ." >&2
	echo "devbox.json pins one; run this through devbox." >&2
	exit 1
fi

staging=$(mktemp -d)
trap 'rm -rf "$staging"' EXIT
mkdir -p "$staging/bin" "$staging/share" "$out"

# Available offline on the shared read-only layer, including custom base images.
# Explicit directory modes keep the guide reachable under a restrictive build umask.
chmod 0755 "$staging" "$staging/bin" "$staging/share"
install -m 0644 docs/vault-configuration.md "$staging/share/vault-configuration.md"
install -m 0644 docs/sandbox-builds.md "$staging/share/sandbox-builds.md"

# The guest node. Always Linux — the microVM runs a Linux kernel whatever the
# host is — and always CGO_ENABLED=0, so it is a static binary that runs on any
# base image, musl or glibc, and cross-compiles from a Mac without a C
# toolchain. It carries none of the microsandbox SDK: the guest runs no VMs of
# its own, so it is built without the sandbox tags on purpose.
#
# Trimmed, so the path it happened to be built in is not baked into an artifact
# that is supposed to be identical run to run.
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
	go build -trimpath -ldflags "-s -w -X main.version=$version" \
	-o "$staging/bin/distributed-node" ./daemon/cmd/distributed-node

CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
	go build -trimpath -ldflags "-s -w -X main.version=$version" \
	-o "$staging/bin/distributed-mcp" ./daemon/cmd/distributed-mcp

CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
	go build -trimpath -ldflags "-s -w" \
	-o "$staging/bin/distributed-browser" ./daemon/cmd/distributed-browser

# The OpenCode login plugin the guest installs, for guest node installation
# and custom images.
plugins="${PLUGIN_DIR:-bin/share/distributed}"
mkdir -p "$staging/share/distributed/opencode-login"
chmod 0755 "$staging/share/distributed" "$staging/share/distributed/opencode-login"
for file in opencode-login/index.js opencode-login/package.json opencode-login/THIRD_PARTY_NOTICES.txt; do
	if [ ! -f "$plugins/$file" ]; then
		echo "Missing OpenCode bundle $plugins/$file; run make plugins." >&2
		exit 1
	fi
	install -m 0644 "$plugins/$file" "$staging/share/distributed/$file"
done

# Same static Linux binary for default and custom project images; the shared
# layer owns it, so a project never has to bake distributed-sbx into its image.
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
	go build -trimpath -ldflags "-s -w -X main.version=$version" \
	-o "$staging/bin/distributed-vault" ./vault/cmd/distributed-vault

# No private keys live in this bridge. Like the other guest tools it is static
# Linux for either architecture, independent of the project's libc.
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
	go build -trimpath -ldflags "-s -w" \
	-o "$staging/bin/distributed-ssh-agent" ./daemon/cmd/distributed-ssh-agent

CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
	go build -trimpath -ldflags "-s -w -X main.version=$version" \
	-o "$staging/bin/distributed-fleet" ./fleet/cmd/distributed-fleet
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
	go build -trimpath -ldflags "-s -w" \
	-o "$staging/bin/distributed-fleet-agent" ./daemon/cmd/distributed-fleet-agent

# Docker's credential helper for guest pulls from approved registry mappings.
# Its name is Docker's to choose — a `credHelpers` entry saying `distributed`
# execs exactly this filename off the guest's PATH — so it is a binary of its
# own rather than a distributed-vault verb. Built like the rest of the layer.
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
	go build -trimpath -ldflags "-s -w -X main.version=$version" \
	-o "$staging/bin/docker-credential-distributed" ./vault/cmd/docker-credential-distributed

chmod 0755 "$staging/bin/distributed-node" \
	"$staging/bin/distributed-mcp" \
	"$staging/bin/distributed-browser" \
	"$staging/bin/distributed-vault" "$staging/bin/distributed-ssh-agent" \
	"$staging/bin/distributed-fleet" "$staging/bin/distributed-fleet-agent" \
	"$staging/bin/docker-credential-distributed"

# The test-only layer starts from exactly this production staging tree. Defend
# the caller's disk: never overlay an existing directory with stale contents.
if [ "$#" -eq 2 ]; then
	if [ -e "$2" ]; then
		echo "staging destination already exists: $2" >&2
		exit 1
	fi
	cp -a "$staging" "$2"
	exit 0
fi

# Sized from the content, not from a number somebody wrote down: the guest node
# grows with the node, and a fixed size is a release that fails the day it
# stops fitting. Content plus a quarter, plus 4 MiB, covers ext4's own metadata
# — inode tables, block bitmaps, the reserved group descriptors — with room
# left. The filesystem is mounted read-only, so nothing ever grows into the
# slack; it is there to make the mkfs succeed, not to be used.
content_kib=$(du -sk "$staging" | cut -f1)
size_kib=$((content_kib * 5 / 4 + 4096))

# Reproducible, by construction rather than by hope:
#
#   * SOURCE_DATE_EPOCH pins every timestamp mke2fs writes. The content's own
#     mtimes are pinned to it too, below, since a Go build stamps `now`.
#   * -U pins the filesystem UUID, which is otherwise random per run.
#   * hash_seed pins the directory hash seed, which is otherwise random per run.
#     It shares one -E with root_owner and that is not a style choice: a second
#     -E REPLACES the first rather than adding to it, silently, so two of them
#     leave one setting unapplied and images that differ in sixteen bytes with
#     nothing on stderr to say why. `guest-image-verify.sh` reads both back out
#     of the finished image rather than trusting the flags went in.
#   * root_owner=0:0 because the staging directory belongs to whoever built it
#     and the guest mounts this as root.
#   * ^has_journal because a read-only filesystem has nothing to journal, and
#     the journal is both dead weight and another thing with a timestamp in it.
#   * -L is `distributed` and not something more descriptive because ext4 volume
#     labels are sixteen bytes and mke2fs truncates a longer one with a warning.
#
# The two constants are deliberate, and they are deliberately different shapes.
# The all-zero UUID is how ext4 spells "no UUID at all", which is the truth:
# there is one of these images on a machine and nothing identifies it by UUID.
# The hash seed cannot be zero — mke2fs reads an all-zero seed as "none given"
# and generates a random one, which is exactly the churn this is here to stop —
# so it is an arbitrary fixed value instead.
export SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-0}"
find "$staging" -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +

rm -f "$image"
mkfs.ext4 -q -F -d "$staging" -b 4096 -m 0 -O ^has_journal \
	-U 00000000-0000-0000-0000-000000000000 \
	-E root_owner=0:0,hash_seed=11111111-1111-1111-1111-111111111111 \
	-L distributed \
	"$image" "${size_kib}k"

packaging/guest-image-verify.sh "$image" "$arch"

ls -l "$image"
