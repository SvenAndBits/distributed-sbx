#!/usr/bin/env bash

set -euo pipefail

version=${1:?usage: prepare-go-major.sh VERSION [MODULE_DIR]}
module_dir=${2:-.}

if [[ ! $version =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  echo "prepare-go-major: '$version' is not a semantic version" >&2
  exit 1
fi
major=${BASH_REMATCH[1]}

module=$(sed -n 's/^module //p' "$module_dir/go.mod")
case "$module" in
  */v[2-9]|*/v[1-9][0-9]*)
    current_major=${module##*/v}
    base=${module%/v$current_major}
    ;;
  *)
    current_major=1
    base=$module
    ;;
esac

if [ "$major" = "$current_major" ]; then
  exit 0
fi

if [ "$major" -lt 2 ]; then
  echo "prepare-go-major: cannot move $module to major $major" >&2
  exit 1
fi

target="$base/v$major"

if [ -n "${GOMAJOR:-}" ]; then
  (cd "$module_dir" && "$GOMAJOR" path -version "v$major")
else
  (cd "$module_dir" && go tool gomajor path -version "v$major")
fi

actual=$(sed -n 's/^module //p' "$module_dir/go.mod")
if [ "$actual" != "$target" ]; then
  echo "prepare-go-major: gomajor left the module at $actual, expected $target" >&2
  exit 1
fi

# An import of the old path, or of a package below it. An unsuffixed path is a
# prefix of its /vN successor, so imports of the new path are not counted.
stale=$(git -C "$module_dir" grep -nF -e "\"$module\"" -e "\"$module/" -- '*.go' \
  | grep -vF -e "\"$target\"" -e "\"$target/" || true)
if [ -n "$stale" ]; then
  printf '%s\n' "$stale" >&2
  echo "prepare-go-major: tracked Go files still import $module" >&2
  exit 1
fi
