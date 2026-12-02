#!/usr/bin/env bash
# Ask a guest filesystem image whether it is the one a sandboxed topic can boot.
#
# This is `packaging/node-verify.sh` pointed at the other artifact packaging now
# takes as a hand-in. The failure is the same shape and just as invisible: an
# image that is the right size and the right format, mounts fine, and holds a
# guest node for the wrong architecture — or no guest node at all — is a package
# that installs, reports healthy, boots a VM, and fails the first attention
# report with `exec format error`. Nothing about the file says so.
#
# So the image is opened and read rather than trusted. `debugfs` does that
# without root and without a loop device, which matters: this runs inside a
# container in CI, where mounting is not available at all.
#
# Usage: guest-image-verify.sh <image> <expected-GOARCH>
set -euo pipefail

image="${1:?usage: guest-image-verify.sh <image> <arch>}"
want_arch="${2:?usage: guest-image-verify.sh <image> <arch>}"

if [ ! -f "$image" ]; then
	echo "$image is not there" >&2
	exit 1
fi

for tool in debugfs go; do
	if ! command -v "$tool" >/dev/null; then
		echo "$tool is not on PATH, and it is what this reads the image with." >&2
		echo "debugfs comes from e2fsprogs, which devbox.json pins." >&2
		exit 1
	fi
done

echo "checking $image is the linux/$want_arch guest layer"

if ! super=$(dumpe2fs -h "$image" 2>/dev/null); then
	echo "$image is not an ext4 filesystem the tools can read." >&2
	echo "Build it with packaging/guest-image.sh." >&2
	exit 1
fi
echo "  $(printf '%s\n' "$super" | sed -n 's/^Filesystem volume name: *//p') filesystem, $(stat -c %s "$image") bytes"

# The two settings that make the image byte-identical from one build to the
# next, read back out rather than assumed from the flags that were passed. They
# are worth a check of their own because getting them wrong is silent: mke2fs
# takes only the last -E it is given and says nothing about the one it dropped,
# and the result is a correct image that churns every release.
# The UUID reads back as `<none>` rather than as zeros: an all-zero UUID is how
# ext4 spells "this filesystem has no UUID", and dumpe2fs prints the meaning.
# That is the intent — there is one of these images on a machine and nothing
# identifies it by UUID — so `<none>` is what a correct build says.
for setting in "Filesystem UUID:<none>" \
	"Directory Hash Seed:11111111-1111-1111-1111-111111111111"; do
	field="${setting%%:*}"
	want="${setting#*:}"
	got=$(printf '%s\n' "$super" | sed -n "s/^$field: *//p")
	if [ "$got" != "$want" ]; then
		echo "$image has $field $got, and a reproducible build pins it at $want." >&2
		echo "mke2fs takes only the last -E it is given: check that root_owner and" >&2
		echo "hash_seed share one in packaging/guest-image.sh." >&2
		exit 1
	fi
done

# The layout the node's own constants name — daemon/sandbox/vm/layer.go, where
# LayerBinary and the SSH agent are /opt/distributed/bin/… and the mount point is
# /opt/distributed. Read out of the image so the two cannot drift silently.
extracted=$(mktemp -d)
trap 'rm -rf "$extracted"' EXIT

# Defends the shipped disk: custom images and unprivileged guest users must read
# the exact self-contained guides named by both harness prompts, without a
# network.
modes="/:0755 /bin:0755 /share:0755 /share/distributed:0755 /share/distributed/opencode-login:0755"
for name in vault-configuration.md sandbox-builds.md; do
	guide="/share/$name"
	canonical="$(dirname "$0")/../docs/$name"
	if ! debugfs -R "dump $guide $extracted/$name" "$image" >/dev/null 2>&1 ||
		! cmp -s "$canonical" "$extracted/$name"; then
		echo "$image's $guide is missing or differs from docs/$name." >&2
		exit 1
	fi
	modes="$modes $guide:0644"
done
# Defends the shipped OpenCode login plugin, with exactly the bytes produced by
# this checkout.
plugins="${PLUGIN_DIR:-$(dirname "$0")/../bin/share/distributed}"
for name in opencode-login/index.js opencode-login/package.json opencode-login/THIRD_PARTY_NOTICES.txt; do
	file="/share/distributed/$name"
	if ! debugfs -R "dump $file $extracted/bundle" "$image" >/dev/null 2>&1 ||
		! cmp -s "$plugins/$name" "$extracted/bundle"; then
		echo "$image's $file is missing or differs from the built OpenCode bundle." >&2
		exit 1
	fi
	modes="$modes $file:0644"
done
for entry in $modes; do
	path="${entry%:*}"
	want="${entry##*:}"
	mode=$(debugfs -R "stat $path" "$image" 2>/dev/null | sed -n 's/.*Mode: *\([0-7]*\).*/\1/p')
	# Defends disk permissions: debugfs can read files a guest user cannot.
	if [ "$mode" != "$want" ]; then
		echo "$image's $path has mode $mode, expected $want for a readable guest guide." >&2
		exit 1
	fi
done
share_listing=$(debugfs -R "ls -p /share" "$image" 2>/dev/null |
	awk -F/ 'NF>3 && $6 != "" && $6 != "." && $6 != ".." { print $6 }' | sort)
# Defends the disk's support-only layout, as the /bin inventory does below.
expected_share=$(printf 'distributed\nsandbox-builds.md\nvault-configuration.md\n')
if [ "$share_listing" != "$expected_share" ]; then
	echo "$image's /share must contain only the two guides and distributed-sbx support." >&2
	exit 1
fi
# Defends the support-only layout: no extra auto-discovered plugin or package member.
for path in /share/distributed /share/distributed/opencode-login; do
	listing=$(debugfs -R "ls -p $path" "$image" 2>/dev/null |
		awk -F/ 'NF>3 && $6 != "" && $6 != "." && $6 != ".." { print $6 }' | LC_ALL=C sort)
	case "$path" in
	/share/distributed) expected=$(printf 'opencode-login\n') ;;
	*) expected=$(printf 'THIRD_PARTY_NOTICES.txt\nindex.js\npackage.json\n') ;;
	esac
	if [ "$listing" != "$expected" ]; then
		echo "$image's $path holds something other than the OpenCode bundles." >&2
		exit 1
	fi
done

for file in distributed-node distributed-mcp distributed-browser distributed-vault distributed-ssh-agent distributed-fleet distributed-fleet-agent docker-credential-distributed; do
	mode=$(debugfs -R "stat /bin/$file" "$image" 2>/dev/null | sed -n 's/.*Mode: *\([0-7]*\).*/\1/p')
	# Defend the shipped disk: every image user must be able to execute support.
	if [ "$mode" != 0755 ]; then
		echo "$image's /bin/$file has mode $mode, expected 0755." >&2
		exit 1
	fi
	if ! debugfs -R "dump /bin/$file $extracted/$file" "$image" >/dev/null 2>&1 ||
		[ ! -s "$extracted/$file" ]; then
		echo "$image has no /bin/$file, so it is not the guest layer." >&2
		echo "A VM would mount it at /opt/distributed and find nothing to run." >&2
		exit 1
	fi
done

# The top level: only the layer's own directories sit at the root.
root_listing=$(debugfs -R "ls -p /" "$image" 2>/dev/null |
	awk -F/ 'NF>3 && $6 != "" && $6 != "." && $6 != ".." { print $6 }' | sort)
expected_root=$(printf 'bin\nlost+found\nshare\n')
if [ "$root_listing" != "$expected_root" ]; then
	echo "$image's root holds something other than the layer's own directories:" >&2
	printf '%s\n' "$root_listing" >&2
	exit 1
fi

# Nothing else. The layer's whole contract is that it carries distributed-sbx-owned
# support and nothing more (SBX-06), and an image that quietly grew another file
# is a contract nobody is checking any more.
listing=$(debugfs -R "ls -p /bin" "$image" 2>/dev/null |
	awk -F/ 'NF>3 && $6 != "" && $6 != "." && $6 != ".." { print $6 }' | sort)
expected=$(printf 'distributed-browser\ndistributed-fleet\ndistributed-fleet-agent\ndistributed-mcp\ndistributed-node\ndistributed-ssh-agent\ndistributed-vault\ndocker-credential-distributed\n')
if [ "$listing" != "$expected" ]; then
	echo "$image's /bin holds unexpected files:" >&2
	printf '%s\n' "$listing" >&2
	echo "The layer carries distributed-sbx-owned guest support and nothing else — no" >&2
	echo "harness, no userland. See SBX-06." >&2
	exit 1
fi

# Each guest binary, asked how it was built. A guest for the wrong architecture
# is the failure this file exists for: it is a perfectly good ELF, it packages,
# it installs, and the first thing that execs it in the VM gets `exec format
# error`. All are asked, because a glue binary that cannot exec fails inside
# the guest and says nothing about why.
setting() {
	printf '%s\n' "$2" | awk -v key="$1" '$1 == "build" && $2 ~ "^" key "=" { sub(key "=", "", $2); print $2 }'
}

for binary in distributed-node distributed-mcp distributed-browser distributed-vault distributed-ssh-agent distributed-fleet distributed-fleet-agent docker-credential-distributed; do
	path="/bin/$binary"
	if ! settings=$(go version -m "$extracted/$binary" 2>&1); then
		echo "$image's $path is not a Go binary the toolchain can read:" >&2
		printf '%s\n' "$settings" >&2
		exit 1
	fi

	got_os=$(setting GOOS "$settings")
	got_arch=$(setting GOARCH "$settings")
	got_cgo=$(setting CGO_ENABLED "$settings")

	echo "  guest $binary GOOS=$got_os GOARCH=$got_arch CGO_ENABLED=$got_cgo"

	if [ "$got_os" != linux ]; then
		echo "$binary in $image was built for $got_os. The guest is always" >&2
		echo "Linux — the microVM runs a Linux kernel whatever the host is." >&2
		exit 1
	fi

	if [ "$got_arch" != "$want_arch" ]; then
		echo "$binary in $image is $got_arch, not the $want_arch it was asked" >&2
		echo "for. microsandbox virtualises the native architecture rather than" >&2
		echo "emulating one, so a guest of another arch would never run." >&2
		exit 1
	fi

	# Static, and that is a requirement rather than a preference: the base image
	# is the operator's choice and may be musl, may be glibc, may be neither. A
	# guest binary that needs a dynamic loader is one that runs on some images
	# and not others, and which is which is discovered at the first attention
	# report.
	if [ "$got_cgo" != 0 ]; then
		echo "$binary in $image was built with CGO_ENABLED=$got_cgo, so it is" >&2
		echo "dynamically linked against whatever the builder had. The base image is" >&2
		echo "the operator's choice; the guest binaries have to run on any of them." >&2
		exit 1
	fi
done

echo "  ok"
