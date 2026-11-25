#!/usr/bin/env bash
# Build provenance: reject tracked changes and untracked inputs rather than
# packaging binaries stamped vcs.modified=true. Print paths, never file contents.
set -euo pipefail

status="$(git status --porcelain=v1 --untracked-files=all)"
if [ -n "$status" ]; then
  echo "Build checkout contains changes:" >&2
  printf '%s\n' "$status" >&2
  exit 1
fi
