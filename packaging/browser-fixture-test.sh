#!/usr/bin/env bash
# Keep renderer cores and other process-cwd output outside the source checkout.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
temporary_root="$(cd "${TMPDIR:-/var/tmp}" && pwd -P)"
# Caller validation: a configured temporary directory must not put cores in source.
case "$temporary_root/" in
  "$root/"*) echo "Browser fixture TMPDIR must be outside the checkout" >&2; exit 1 ;;
esac
umask 077
working_directory="$(mktemp -d "$temporary_root/distributed-browser-fixture.XXXXXXXX")"
# Retain the directory, including unexpected cores, for inspection after the run.
printf '%s\n' "$working_directory"
cd "$working_directory"
# Vite fixture caches go here too: Vite's close does not wait for an optimizer
# write already in progress, so a cache is never deleted during the run.
export TMPDIR="$working_directory"
exec "$root/web/node_modules/.bin/vitest" "$@" --root "$root/web"
