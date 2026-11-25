# The managed sandbox image contract, run as guest root by the node and by
# packaging/sandbox-image/check.sh against a candidate image. One source.
set -eu
fail() { echo "unsupported sandbox image: $*; rebuild from the latest distributed-sbx base (contract 2)" >&2; exit 1; }
# Defend the image contract: older roots cannot supply managed storage safely.
# The base version beside it is informational; a patch of the base keeps the
# contract, and the node must not refuse it.
[ "$(cat /etc/distributed-sandbox/contract)" = '2' ] || fail 'managed contract must be 2'
base="$(cat /etc/distributed-sandbox/base-version 2>/dev/null || true)"
[ -n "$base" ] || fail 'base version missing'
for path in /usr/local/libexec/distributed-init /usr/local/libexec/distributed-docker-storage /usr/local/libexec/distributed-docker-root /usr/local/libexec/distributed-docker-check /sbin/init; do
  [ -x "$path" ] || fail "missing executable $path"
done
for tool in systemctl journalctl dockerd docker containerd findmnt timeout; do
  command -v "$tool" >/dev/null || fail "missing $tool"
done
docker compose version >/dev/null || fail 'Compose unavailable'
docker buildx version >/dev/null || fail 'Buildx unavailable'
dockerd --validate --config-file=/etc/docker/daemon.json || fail 'invalid Docker configuration'
# The one line this script prints: the guest's own word about which base it is,
# which the node carries to the hub beside the version it asked for. Marked so
# the caller reads it out of a script whose other commands may print anything.
echo "distributed-base-version=$base"
