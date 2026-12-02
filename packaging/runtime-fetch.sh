#!/usr/bin/env bash
# Fetch the fork microsandbox runtime for one platform into dist/runtime.
#
# The fork publishes the runtime as a release, one tarball per platform, whose
# root is the tree a node boots through: bin/msb, libkrunfw and the Go FFI under
# lib/, and distributed-runtime.commit naming the fork commit it was built from.
# The licence texts and notices of packaging/runtime-notices/ are added to it.
# This downloads the tarball for the release `setup/microsandbox.go` pins,
# checks it against `packaging/runtime.sha256`, unpacks it and asks
# `packaging/runtime-verify.sh` whether it is the tree this node is built
# against. Nothing is compiled.
#
# Every run downloads and checks the tarball: a tree already on disk is never
# trusted on its marker alone, since a marker says which commit a tree claims to
# be, not that its bytes are the release's. The new tree is unpacked and
# verified beside the old one and moved into place only once it passes, so a
# failed fetch leaves the old tree as it was.
#
# RUNTIME_RELEASE_URL replaces the release host, for
# `packaging/runtime-fetch_test.sh`, which serves its own tarballs.
#
# Usage: runtime-fetch.sh <os> <arch>    e.g. linux amd64, darwin arm64
# Run from the repository root, or through `make runtime`.
set -euo pipefail

os="${1:?usage: runtime-fetch.sh <os> <arch>}"
arch="${2:?usage: runtime-fetch.sh <os> <arch>}"

release_url="${RUNTIME_RELEASE_URL:-https://github.com/gitii-labs/microsandbox/releases/download}"
tag=$(grep -oE 'MicrosandboxRuntimeTag = "[^"]+"' setup/microsandbox.go | cut -d'"' -f2)
ref=$(grep -oE 'MicrosandboxForkRef = "[0-9a-f]{40}"' setup/microsandbox.go | cut -d'"' -f2)
if [ -z "$tag" ] || [ -z "$ref" ]; then
	echo "setup/microsandbox.go names no MicrosandboxRuntimeTag or MicrosandboxForkRef." >&2
	exit 1
fi

dest="dist/runtime/${os}_${arch}"

asset="microsandbox-runtime-${os}-${arch}.tar.gz"
want=$(grep -E "^[0-9a-f]{64}  $asset\$" packaging/runtime.sha256 || true)
if [ -z "$want" ]; then
	echo "packaging/runtime.sha256 has no checksum for $asset, so there is no" >&2
	echo "$os/$arch runtime in $tag to fetch." >&2
	exit 1
fi

mkdir -p dist/runtime
work=$(mktemp -d "dist/runtime/.fetch-${os}_${arch}.XXXXXX")
trap 'rm -rf "$work"' EXIT

echo "fetching $asset from $tag"
curl -fsSL --retry 5 --retry-all-errors -o "$work/$asset" "$release_url/$tag/$asset"

printf '%s\n' "$want" >"$work/runtime.sha256"
if command -v sha256sum >/dev/null; then
	(cd "$work" && sha256sum -c runtime.sha256)
else
	(cd "$work" && shasum -a 256 -c runtime.sha256)
fi

# --no-same-owner: the release's entries carry the build machine's uid and gid,
# which mean nothing here and which tar run as root would otherwise apply.
mkdir "$work/tree"
tar -xzf "$work/$asset" --no-same-owner -C "$work/tree"
# The release archive carries no licence files. The licence texts, the crate
# notices and the source notice of the kernel this release bundles are written
# by packaging/runtime-notices.py for the pinned release and added here, so
# every package that copies the tree carries them (IDL 0115).
install -m 0644 packaging/runtime-notices/* "$work/tree/"
packaging/runtime-verify.sh "$work/tree" "$arch"

rm -rf "$dest"
mv "$work/tree" "$dest"
echo "fetched the $tag runtime into $dest"
