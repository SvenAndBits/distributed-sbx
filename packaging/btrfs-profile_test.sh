#!/usr/bin/env bash
# Prove the pinned btrfs tools in the Devbox profile, not whatever the shell PATH finds.
set -euo pipefail

profile="${DEVBOX_PACKAGES_DIR:?Set DEVBOX_PACKAGES_DIR to the declared Devbox profile}"
mkfs="$profile/bin/mkfs.btrfs"
btrfs="$profile/bin/btrfs"
for tool in "$mkfs" "$btrfs"; do
	# Caller configuration: propagated shell inputs cannot replace profile exports.
	if [ ! -x "$tool" ]; then
		echo "Missing pinned btrfs profile executable: $tool" >&2
		exit 1
	fi
done

# Above btrfs' minimum device size; sparse backing needs no mount or privilege.
readonly fixture_size_mib=128
fixture=$(mktemp -d "${TMPDIR:-/tmp}/distributed-btrfs-profile.XXXXXX")
image="$fixture/filesystem.btrfs"
cleanup() {
	rm -f "$image"
	rmdir "$fixture"
}
trap cleanup EXIT

"$mkfs" --version
"$btrfs" --version
truncate -s "${fixture_size_mib}M" "$image"
"$mkfs" --quiet "$image"
"$btrfs" check --readonly "$image"
# Disk integrity: require a matching btrfs superblock, not merely a zero exit.
"$btrfs" inspect-internal dump-super "$image" | grep -E 'magic[[:space:]]+_BHRfS_M[[:space:]]+\[match\]'
echo 'btrfs profile provisioning: format, readonly check and superblock passed'
