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
# to `go run` or Go source embedded in a test. Every quoted occurrence of the
# old path, or of a package below it, becomes the new path, so the release
# commit names one module. An unsuffixed path is a prefix of its /vN
# successor, so occurrences of the new path are left alone.
quoted_old_path() {
  git -C "$module_dir" grep -lF -e "\"$module\"" -e "\"$module/" -- '*.go' || true
}
while IFS= read -r file; do
  [ -n "$file" ] || continue
  # The new path is skipped where it extends the old one (base to base/vN).
  OLD="$module" NEW="$target" perl -pi -e '
    BEGIN {
      $old = quotemeta $ENV{OLD};
      $new = $ENV{NEW};
      $skip = index($new, "$ENV{OLD}/") == 0 ? quotemeta(substr($new, length $ENV{OLD})) : "(?!)";
    }
    s{"$old(?=["/])(?!$skip["/])}{"$new}g;
  ' \
    "$module_dir/$file"
done <<<"$(quoted_old_path)"

# An occurrence of the old path, or of a package below it, that is left.
stale=$(git -C "$module_dir" grep -nF -e "\"$module\"" -e "\"$module/" -- '*.go' \
  | grep -vF -e "\"$target\"" -e "\"$target/" || true)
if [ -n "$stale" ]; then
  printf '%s\n' "$stale" >&2
  echo "prepare-go-major: tracked Go files still name $module" >&2
  exit 1
fi
