#!/usr/bin/env bash
# Real systemd + Docker + loop-mounted ext4, isolated inside an owned container.
# This proves image services and recovery, not microVM shutdown or egress policy.
set -euo pipefail
candidate=${1:?usage: prove.sh <candidate-image>}
here=$(cd -- "$(dirname -- "$0")" && pwd)
name=docker-distributed-proof-$$
store=$name-disks
container=
snapshots=()
# The fixture attaches loop devices inside a privileged container, so they are
# allocated on the host kernel and outlive that container. Detach exactly the
# recorded devices, and only while each still carries the fixture's own backing
# file: a device the kernel has since handed to somebody else is never touched,
# and `losetup -D` is never used.
detach_loops() {
  docker run --rm --privileged --user root --mount "type=volume,source=$store,target=/proof" \
    "$candidate" bash -ec '
      test -e /proof/loops || exit 0
      while read -r device file; do
        test -b "$device" || continue
        backing=$(losetup --noheadings --output BACK-FILE "$device" 2>/dev/null) || continue
        backing=${backing% (deleted)}
        test "${backing##*/}" = "${file##*/}" || continue
        losetup -d "$device" || true
      done < /proof/loops
      : > /proof/loops
    ' >/dev/null
}
# Every command here tolerates failure: the script's own status is what the
# caller must see, and no owned container, disk, snapshot or loop device may
# outlive it.
cleanup() {
  status=$?
  if [[ -n $container ]]; then
    if [[ $status != 0 ]]; then
      # How the container ended, then what systemd said on its console, then
      # the journal if it is still alive to answer.
      docker inspect --format 'proof container: status={{.State.Status}} exit={{.State.ExitCode}} oom={{.State.OOMKilled}} error={{.State.Error}}' "$container" || true
      docker logs --tail 120 "$container" || true
      docker exec "$container" journalctl --no-pager -b -n 80 || true
    fi
    docker rm -f "$container" >/dev/null || true
  fi
  # Before the volume goes: removing it unlinks the ext4 files the loops pin.
  detach_loops || true
  docker volume rm "$store" >/dev/null || true
  for ((i=${#snapshots[@]}-1; i>=0; i--)); do docker image rm "${snapshots[i]}" >/dev/null || true; done
  exit "$status"
}
docker volume create "$store" >/dev/null
trap cleanup EXIT
boot() {
  bootmode=$1
  docker run --rm --user root --mount "type=volume,source=$store,target=/proof" "$candidate" \
    bash -ec 'rm -f /proof/ready; mkfifo /proof/ready'
  # systemd is PID 1 with no tty: its own log goes to the console at debug
  # level so a boot that dies before the journal exists still explains itself.
  # -t: without a tty the container has no /dev/console, and everything
  # systemd says before the journal exists is lost.
  docker run -d -t --name "$name" --privileged --cgroupns private --user root \
    --tmpfs /run --tmpfs /tmp --env container=docker \
    --env SYSTEMD_LOG_LEVEL=debug --env SYSTEMD_LOG_TARGET=console \
    --mount "type=volume,source=$store,target=/proof" \
    --mount "type=bind,source=$here/proof-boot.sh,target=/proof-boot.sh,readonly" \
    "$candidate" bash /proof-boot.sh "$1" >/dev/null
  # Only a launched container is owned, and so only then is it cleanup's to remove.
  container=$name
  case "$1" in
    on|off|missing) timeout 120 docker exec "$container" bash -ec 'read -r ready < /proof/ready; test "$ready" = ready' ;;
    invalid|duplicate|empty|absent) test "$(timeout 120 docker wait "$container")" = 1 ;;
  esac
}
stop() {
  # A stopped engine is required before the fixture can discard its working disk.
  docker exec "$container" systemctl stop docker.service docker.socket containerd.service
  test "$(docker exec "$container" systemctl show docker.service -p ActiveState --value)" = inactive
  if [[ $bootmode == on ]]; then
    # Quiesced application data, including the real Buildx cache and option files.
    # Docker's metadata.db is validated separately through exact volume inspect.
    volume_digest=$(volume_digest_now)
  fi
  docker exec "$container" systemctl poweroff
  code=$(timeout 120 docker wait "$container")
  echo "systemd container poweroff exit=$code"
  # Linux PID-namespace reboot(POWER_OFF) reports SIGINT to the parent (128+2).
  # A VM's poweroff/VMM-exit contract is proven separately by the runtime suite.
  test "$code" = 130
  snapshot=$name-root-${#snapshots[@]}
  docker commit "$container" "$snapshot" >/dev/null
  snapshots+=("$snapshot")
  candidate=$snapshot
  docker rm "$container" >/dev/null
  container=
  # The generation is over: its loops hold nothing the next boot reuses.
  detach_loops
}
ready() { docker exec "$container" /usr/local/libexec/distributed-docker-check "$1"; }
engine() { docker exec "$container" docker "$@"; }
volume_digest_now() {
  docker exec "$container" tar --sort=name --numeric-owner -C /var/lib/distributed-docker/docker/volumes \
    -cf - named "$anonymous" options "$cache" | sha256sum
}

boot on
ready on
# containerd reads our configuration only if it accepts the declared version, so
# assert the effective root is the working disk and not the container overlay.
# The dumped version is containerd's own internal one, not the file's.
docker exec "$container" bash -ec \
  'containerd config dump 2>/dev/null | grep -qxE "root = .(/var/lib/distributed-docker/containerd)."'
docker exec "$container" bash -ec \
  'containerd config dump 2>/dev/null | grep -qxE "state = .(/run/containerd)."'
docker exec "$container" test -d /var/lib/distributed-docker/containerd/io.containerd.content.v1.content
test "$(docker exec "$container" findmnt --first-only \
  --target /var/lib/distributed-docker/containerd --noheadings --output TARGET)" = /var/lib/distributed-docker
engine info --format 'engine={{.ServerVersion}} driver={{.Driver}} root={{.DockerRootDir}}'
engine pull alpine:3.24.4
engine volume create --label proof=named named
engine volume create --label proof=empty empty
anonymous=$(engine volume create --label proof=anonymous)
engine volume create --label proof=options --opt type=tmpfs --opt device=tmpfs --opt o=size=1m options
engine run --rm -v named:/data -v "$anonymous:/anonymous" alpine:3.24.4 sh -ec \
  'echo retained > /data/value; chown 123:456 /data/value; chmod 640 /data/value; echo anonymous > /anonymous/value'
engine buildx create --name proof --driver docker-container --use
engine buildx inspect --bootstrap
printf 'FROM alpine:3.24.4\nRUN echo built > /proof-build\n' | docker exec -i "$container" docker buildx build --load -t proof-build -
test "$(engine run --rm proof-build cat /proof-build)" = built
cache=$(engine volume ls --filter name=buildx_buildkit_proof --format '{{.Name}}')
test -n "$cache"
metadata=$(engine volume inspect named empty "$anonymous" options "$cache")
engine run -d --name survives --restart always alpine:3.24.4 sleep infinity
stop

# OFF uses the same root image and disks but attaches neither. Socket activation
# is impossible even when a client tries it; re-enabling keeps working state.
boot off
ready off
if engine info; then echo 'OFF still serves Docker' >&2; exit 1; fi
stop
boot on
ready on
test "$(engine inspect survives --format '{{.State.Running}}')" = true
stop

# Discard only the owned working disk after confirmed shutdown. Retain the full
# volume filesystem, including metadata.db, options.json, anonymous identities.
docker run --rm --user root --mount "type=volume,source=$store,target=/proof" "$candidate" rm /proof/working.ext4
boot on
ready on
test -z "$(engine ps -aq)"
test -z "$(engine image ls -q)"
test "$(engine volume inspect named empty "$anonymous" options "$cache")" = "$metadata"
test "$(volume_digest_now)" = "$volume_digest"
test "$(engine volume inspect named --format '{{index .Labels "proof"}}')" = named
test "$(engine volume inspect empty --format '{{index .Labels "proof"}}')" = empty
test "$(engine volume inspect "$anonymous" --format '{{index .Labels "proof"}}')" = anonymous
test "$(engine volume inspect options --format '{{index .Options "type"}} {{index .Options "device"}} {{index .Options "o"}}')" = 'tmpfs tmpfs size=1m'
engine volume inspect "$cache"
engine run --rm -v named:/data -v "$anonymous:/anonymous" alpine:3.24.4 sh -ec \
  'test "$(cat /data/value)" = retained; test "$(stat -c "%u:%g:%a" /data/value)" = 123:456:640; test "$(cat /anonymous/value)" = anonymous'
engine volume rm empty
if engine volume inspect empty; then echo 'explicit volume deletion failed' >&2; exit 1; fi
stop

boot missing
if ready on; then echo 'missing volume mount accepted' >&2; exit 1; fi
test "$(docker exec "$container" systemctl show docker.service -p ActiveState --value)" != active
stop
for mode in invalid duplicate empty absent; do
  boot "$mode"
  docker logs "$container" 2>&1 | grep 'expected exactly one init argument: on|off'
  docker rm "$container" >/dev/null
  container=
  detach_loops
done
printf 'PASS: managed image ON/OFF/ON, overlay2, retained-volume fresh-daemon recovery, missing mount refusal\n'
