#!/usr/bin/env bash
# An owned loopback filesystem, never a host block device. Run the native proof
# outside devbox; MKFS_BTRFS may name the pinned devbox executable explicitly.
set -euo pipefail

# Platform validation: this fixture requires Linux loopback mounts.
if [ "$(uname -s)" != Linux ]; then
	echo 'The golden reflink proof requires Linux and a btrfs-capable kernel.' >&2
	exit 1
fi
mkfs="${MKFS_BTRFS:-mkfs.btrfs}"
# Prerequisite validation: never replace native reflink coverage with another filesystem.
if ! command -v "$mkfs" >/dev/null; then
	echo "Missing mkfs.btrfs: set MKFS_BTRFS to the pinned devbox executable ($mkfs)." >&2
	exit 1
fi
privilege=()
if [ "$(id -u)" != 0 ]; then
	sudo -n true
	privilege=(sudo -n)
fi
fixture=$(mktemp -d "${DISTRIBUTED_REFLINK_FIXTURE_PARENT:-/tmp}/distributed-golden-reflink.XXXXXX")
image="$fixture/filesystem.btrfs"
mountpoint="$fixture/mount"
cleanup() {
	status=$?
	trap - EXIT
	if mountpoint -q "$mountpoint"; then
		# Do not force or lazily unmount: a live worker means cleanup is unsafe.
		if ! "${privilege[@]}" umount "$mountpoint"; then
			echo "Could not unmount owned golden proof fixture: $mountpoint" >&2
			exit 1
		fi
	fi
	rm -f "$image"
	rmdir "$mountpoint" "$fixture"
	exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir "$mountpoint"
# Admission includes the builder's 8 GiB root bound as well as its Docker disks.
# Sparse backing keeps the fixture's physical use bounded by the proof's data.
truncate -s 24G "$image"
"$mkfs" --quiet "$image"
"${privilege[@]}" mount -o loop "$image" "$mountpoint"
"${privilege[@]}" chown "$(id -u):$(id -g)" "$mountpoint"
TMPDIR="$mountpoint" DISTRIBUTED_GOLDEN_CLONE_MODE=reflink "$@"
