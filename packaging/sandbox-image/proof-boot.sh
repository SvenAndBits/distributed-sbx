#!/usr/bin/env bash
# Container-only disk bootstrap. Invoke the real init with the same argv contract
# the SDK supplies through Init.Cmd and InitOptions.Args.
set -euo pipefail
mode=${1:?expected on, off, missing, invalid, duplicate, empty or absent}
working=/var/lib/distributed-docker
volumes=$working/docker/volumes
mkdir -p /proof "$working"
# systemd needs an inotify instance per manager; the limit is the host's,
# counted per uid, and a shared CI runner spends most of root's budget on
# other jobs. Privileged, so this raises the host's own limit: only upwards,
# only when the budget is below what one more systemd needs.
instances=/proc/sys/fs/inotify/max_user_instances
if (( $(cat "$instances") < 1024 )); then
  echo 1024 > "$instances"
fi
mount_disk() {
  # Docker populates /dev at creation; a newly allocated loop may have no node,
  # so create the node first, then attach the file to that very device and
  # mount it — `mount -o loop` would otherwise allocate a second loop device.
  read -r device _ < <(losetup --find)
  if [[ ! -b $device ]]; then
    mknod "$device" b 7 "${device#/dev/loop}"
  fi
  losetup "$device" "$1"
  # Loop devices are the host kernel's, not the container's: record every one
  # attached here so the driver can detach exactly these and no others.
  printf '%s %s\n' "$device" "$1" >> /proof/loops
  mount "$device" "$2"
}
case "$mode" in
  on|missing)
    for disk in working volumes; do
      # Fixture owns these files exclusively; each new working generation is empty.
      if [[ ! -e /proof/$disk.ext4 ]]; then
        truncate -s 2G "/proof/$disk.ext4"
        mkfs.ext4 -q -F "/proof/$disk.ext4"
      fi
    done
    mount_disk /proof/working.ext4 "$working"
    mkdir -p "$volumes"
    if [[ $mode == on ]]; then
      mount_disk /proof/volumes.ext4 "$volumes"
    fi
    set -- on
    ;;
  off) set -- off ;;
  invalid) set -- invalid ;;
  duplicate) set -- on off ;;
  empty) set -- '' ;;
  absent) set -- ;;
  *) echo "unknown fixture mode: $mode" >&2; exit 1 ;;
esac
# A fixture-only systemd unit rendezvous with the driver through a FIFO. No
# polling/sleeps and no replacement of any production service or Docker binary.
cat > /etc/systemd/system/proof-ready.service <<'UNIT'
[Unit]
Description=Image proof driver rendezvous
After=basic.target
[Service]
Type=oneshot
ExecStart=/bin/sh -c 'echo ready > /proof/ready'
[Install]
WantedBy=multi-user.target
UNIT
systemctl --root=/ enable proof-ready.service
exec /usr/local/libexec/distributed-init "$@"
