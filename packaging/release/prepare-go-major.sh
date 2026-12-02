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

# gomajor rewrites imports, not string literals such as a package path handed
# to `go run` or Go source embedded in a test. rewrite-module-path.pl, which
# check-release-commit.sh expects, rewrites every quoted occurrence of the old
# path that is left, so the release commit names one module.
rewrite="$(cd "$(dirname "$0")" && pwd)/rewrite-module-path.pl"
quoted_old_path() {
  git -C "$module_dir" grep -lF -e "\"$module\"" -e "\"$module/" -- '*.go' || true
}
while IFS= read -r file; do
  [ -n "$file" ] || continue
  perl "$rewrite" "$module" "$target" "$module_dir/$file"
done <<<"$(quoted_old_path)"

# An occurrence of the old path, or of a package below it, that is left: a
# line the rewrite would still change.
named=$(git -C "$module_dir" grep -nF -e "\"$module\"" -e "\"$module/" -- '*.go' || true)
stale=$(perl "$rewrite" --find "$module" "$target" <<<"$named")
if [ -n "$stale" ]; then
  printf '%s\n' "$stale" >&2
  echo "prepare-go-major: tracked Go files still name $module" >&2
  exit 1
fi
