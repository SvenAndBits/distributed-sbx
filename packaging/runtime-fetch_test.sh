#!/usr/bin/env bash
# The regression test for `packaging/runtime-fetch.sh`: what it refuses, and
# that a refusal leaves the tree already on disk as it was.
#
# The release is stood in for by tarballs this file builds and serves as file://
# URLs through RUNTIME_RELEASE_URL; the checksum file and the setup pin are a
# scratch copy, so the fetch runs in a scratch root and never touches this
# checkout's dist/. The tree inside is the one `runtime-verify_test.sh` stages:
# Go stand-ins for the ELFs, since what is under test is the download, the
# checksum and the swap, and the real runtime is an 80 MB download. Verification
# reads ELF headers and dependency entries, not program behavior.

set -euo pipefail

root=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

pin=$(grep -oE 'MicrosandboxForkRef = "[0-9a-f]{40}"' "$root/setup/microsandbox.go" | cut -d'"' -f2)
tag=$(grep -oE 'MicrosandboxRuntimeTag = "[^"]+"' "$root/setup/microsandbox.go" | cut -d'"' -f2)
asset=microsandbox-runtime-linux-amd64.tar.gz

# The scratch root the fetch runs in.
work="$tmp/root"
mkdir -p "$work/setup" "$work/packaging" "$tmp/release/$tag"
cp "$root/setup/microsandbox.go" "$work/setup/"
ln -s "$root/packaging/runtime-verify.sh" "$work/packaging/runtime-verify.sh"
ln -s "$root/packaging/runtime-notices" "$work/packaging/runtime-notices"
dest="$work/dist/runtime/linux_amd64"

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$tmp/stub" "$root/packaging/testdata/binary"

# publish writes a release tarball whose tree carries the marker $1, and the
# checksum file that pins it.
publish() {
	local ref="$1" tree="$tmp/tree"
	rm -rf "$tree"
	mkdir -p "$tree/bin" "$tree/lib"
	printf '%s\n' "$ref" >"$tree/distributed-runtime.commit"
	install -m 0755 "$tmp/stub" "$tree/bin/msb"
	install -m 0644 "$tmp/stub" "$tree/lib/libmicrosandbox_go_ffi.so"
	install -m 0644 "$tmp/stub" "$tree/lib/libkrunfw.so.5.6.1"
	ln -sf libkrunfw.so.5.6.1 "$tree/lib/libkrunfw.so.5"
	ln -sf libkrunfw.so.5 "$tree/lib/libkrunfw.so"
	tar -czf "$tmp/release/$tag/$asset" -C "$tree" .
	(cd "$tmp/release/$tag" && sha256sum "$asset") >"$work/packaging/runtime.sha256"
}

fetch() {
	(cd "$work" && RUNTIME_RELEASE_URL="file://$tmp/release" "$root/packaging/runtime-fetch.sh" linux "${1:-amd64}" 2>&1)
}

refuses() {
	local what="$1" wanted="$2" arch="${3:-amd64}" said
	if said=$(fetch "$arch"); then
		echo "runtime-fetch accepted $what:" >&2
		printf '%s\n' "$said" >&2
		exit 1
	fi
	if ! printf '%s' "$said" | grep -q "$wanted"; then
		echo "runtime-fetch refused $what without naming the reason. It said:" >&2
		printf '%s\n' "$said" >&2
		exit 1
	fi
}

# The released tree lands in place.
publish "$pin"
fetch >/dev/null
if [ "$(cat "$dest/distributed-runtime.commit")" != "$pin" ] || [ ! -x "$dest/bin/msb" ]; then
	echo "runtime-fetch did not put the released tree in $dest" >&2
	exit 1
fi
# With the licence texts and notices the release archive lacks.
for notice in "$root"/packaging/runtime-notices/*; do
	if ! cmp -s "$notice" "$dest/$(basename "$notice")"; then
		echo "runtime-fetch did not add $(basename "$notice") to the tree in $dest" >&2
		exit 1
	fi
done
before=$(cd "$dest" && find . -type f -exec sha256sum {} + | sort)

# Bytes that are not the pinned ones — a tampered or truncated download — are
# refused even though a tree at the pin is already there: the tree on disk is
# never trusted on its marker.
printf 'x' >>"$tmp/release/$tag/$asset"
refuses "a tarball whose checksum does not match" 'FAILED'

# A platform the release has no checksum for.
refuses "a platform with no pinned checksum" 'no checksum' arm64

# A tarball that matches its checksum but is not the tree this node is built
# against.
publish 0000000000000000000000000000000000000000
refuses "a tree from another fork commit" 'launch schema'

# Each refusal left the tree that was already there, byte for byte, and nothing
# half-fetched beside it.
after=$(cd "$dest" && find . -type f -exec sha256sum {} + | sort)
if [ "$before" != "$after" ]; then
	echo "a refused fetch changed the runtime already in $dest" >&2
	exit 1
fi
if ls -A "$work/dist/runtime" | grep -q '^\.fetch-'; then
	echo "a refused fetch left its scratch directory in dist/runtime" >&2
	exit 1
fi

echo "runtime-fetch: ok"
