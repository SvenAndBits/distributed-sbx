#!/usr/bin/env bash

set -euo pipefail

root=${1:-.}
pending=$(git -C "$root" ls-files '.changeset/*.md')

if [ -n "$pending" ]; then
  echo 'check-release-ready: the release still has change files:' >&2
  printf '%s\n' "$pending" >&2
  echo 'check-release-ready: knope prepare-release did not consume them; nothing was tagged or pushed. Fix their front matter on main and run the release again.' >&2
  exit 1
fi
