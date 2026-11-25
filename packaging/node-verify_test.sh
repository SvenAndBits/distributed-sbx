#!/usr/bin/env bash
# The regression test for the node that ships without the capability it claims.
#
# Every node this repository has ever shipped is the untagged static build, so
# every one of them answers every capability poll with "this build has no
# sandbox support" — for as long as it runs, invisibly, until an operator asks
# for a sandboxed topic. Nothing about the file says which build it is.
#
# What makes that catchable is the same thing that made the macOS hub catchable:
# Go records how a binary was built. So this builds a minimal binary with the
# untagged static node's settings — linux, CGO_ENABLED=0, no tags — and requires
# the verification to refuse it. The verifier reads build settings and binary
# headers, not node behavior.
#
# The accepting half is not exercised here. A genuine sandbox-capable node needs
# cgo, the guest embed and several minutes; `make sandbox-node` builds one on
# the machine that can, and `packaging/sandbox-node.sh` runs this same
# verification on it every time.

set -euo pipefail

root=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

verify="$root/packaging/node-verify.sh"

# A file that is not there at all. The packaging path reaches this when an
# artifact failed to download, and it must not be mistaken for a clean run.
if "$verify" "$tmp/not-there" amd64 >/dev/null 2>&1; then
	echo 'node-verify accepted a binary that does not exist' >&2
	exit 1
fi

# The untagged, static node's build settings.
static="$tmp/distributed-node_static"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
	go build -trimpath -o "$static" "$root/packaging/testdata/binary"

if "$verify" "$static" amd64 >/dev/null 2>&1; then
	echo 'node-verify accepted the untagged static node — the build that tells' >&2
	echo 'every operator forever that it has no sandbox support.' >&2
	exit 1
fi

# And it says why, rather than just failing: the message is what a release
# engineer reads when the check fires. Only stderr is looked at, and the string
# is one only the refusal says — the script prints "built ... CGO_ENABLED=0" to
# stdout as a matter of course, so grepping stdout would pass with the whole
# explanation deleted. Captured rather than piped, because `pipefail` would
# report the refusal itself as the pipeline's failure.
said=$("$verify" "$static" amd64 2>&1 >/dev/null || true)
if ! printf '%s' "$said" | grep -q 'sandbox-capable'; then
	echo 'node-verify refused the static node without naming the reason. It said:' >&2
	printf '%s\n' "$said" >&2
	exit 1
fi

# The architecture it was asked for is the architecture it has to be. Two
# artifacts cross a machine boundary in a release and they are told apart by
# nothing but their filenames until here.
if "$verify" "$static" arm64 >/dev/null 2>&1; then
	echo 'node-verify accepted an amd64 binary asked for as arm64' >&2
	exit 1
fi

# A binary for another operating system.
darwin="$tmp/distributed-node_darwin"
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 \
	go build -trimpath -o "$darwin" "$root/packaging/testdata/binary"

if "$verify" "$darwin" arm64 >/dev/null 2>&1; then
	echo 'node-verify accepted a binary that was not built for linux' >&2
	exit 1
fi

# The glibc floor is read out of the ELF, and a static binary has none. The
# packaging asks for it to fill in the .deb's libc dependency, so answering
# something for a binary that needs no libc would put a number in a package that
# means nothing.
if "$verify" --print-glibc "$static" >/dev/null 2>&1; then
	echo 'node-verify printed a glibc floor for a statically linked binary' >&2
	exit 1
fi

echo 'node-verify refuses a node that cannot sandbox anything'
