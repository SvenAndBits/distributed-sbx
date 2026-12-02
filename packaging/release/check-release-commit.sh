#!/usr/bin/env bash
# Refuse anything but a release commit before it is pushed to `main`.
#
#   check-release-commit.sh BASE TAG VERSION
#
# Run in a repository that holds BASE (the dispatched commit) and the annotated
# tag TAG with its commit. The release workflow's push job runs this file from
# its checkout of BASE, which is already on `main`, never from the commit
# under test. Accepted is exactly what knope.toml's prepare-release and the
# prepare job write:
#
# - one commit on BASE with the subject `chore: release TAG`, tagged TAG with
#   the message TAG;
# - the versioned manifests: only the "version" line, from the old version to
#   VERSION;
# - CHANGELOG.md: added lines only;
# - .changeset/*.md: deleted;
# - go.mod and Go files: only when VERSION's major differs from the module
#   path's major at BASE (packaging/release/prepare-go-major.sh), and then each
#   changed line only with the old module path replaced by the new one.
set -euo pipefail

base=${1:?usage: check-release-commit.sh BASE TAG VERSION}
tag=${2:?usage: check-release-commit.sh BASE TAG VERSION}
version=${3:?usage: check-release-commit.sh BASE TAG VERSION}

# knope.toml's versioned_files.
manifests=(web/package.json app/package.json plugins/distributed/.claude-plugin/plugin.json)

fail() {
  echo "check-release-commit: $*" >&2
  exit 1
}

# Version handling: the same shape the manifests' version line carries.
[[ $version =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.]+)?$ ]] \
  || fail "'$version' is not a version"
major=${BASH_REMATCH[1]}
[ "$tag" = "v$version" ] || fail "tag '$tag' is not v$version"

ref="refs/tags/$tag"
[ "$(git for-each-ref --format='%(objecttype) %(tag)' "$ref")" = "tag $tag" ] \
  || fail "$ref is not an annotated tag named $tag"
[ "$(git for-each-ref --format='%(contents)' "$ref")" = "$tag" ] \
  || fail "the message of $tag is not '$tag'"
commit=$(git rev-parse "$ref^{commit}")
[ "$(git rev-list --parents -n 1 "$commit")" = "$commit $base" ] \
  || fail "$tag is not a single commit on $base"
[ "$(git log -1 --format=%B "$commit")" = "chore: release $tag" ] \
  || fail "the commit message is not 'chore: release $tag'"

# The changed lines of one file, without the diff headers: `-old` and `+new`.
changed_lines() {
  git diff --no-ext-diff --no-color -U0 "$base" "$commit" -- "$1" \
    | sed -n '/^@@/,$p' | grep -v '^@@' || true
}

check_manifest() {
  local path=$1 lines old new
  lines=$(changed_lines "$path")
  [ "$(wc -l <<<"$lines")" -eq 2 ] || fail "$path changes more than its version line"
  old=$(sed -n '1p' <<<"$lines")
  new=$(sed -n '2p' <<<"$lines")
  [[ $old =~ ^-(.*\"version\":\ \")([^\"]+)(\".*)$ ]] || fail "$path changes a line other than its version"
  [ "$new" = "+${BASH_REMATCH[1]}$version${BASH_REMATCH[3]}" ] \
    || fail "$path does not change its version line to $version"
}

check_changelog() {
  local removed
  removed=$(changed_lines CHANGELOG.md | grep -v '^+' || true)
  [ -z "$removed" ] || fail "CHANGELOG.md changes or removes existing lines"
}

module=$(git show "$base:go.mod" | sed -n 's/^module //p')
case "$module" in
  */v[2-9] | */v[1-9][0-9]*) module_major=${module##*/v} ;;
  *) module_major=1 ;;
esac
target=${module%/v"$module_major"}/v$major

# Each hunk removes as many lines as it adds, and each added line is the
# removed line with the module path rewritten, as gomajor does.
check_go() {
  local path=$1 line i expected
  local -a removed=() added=()
  [ "$major" -gt "$module_major" ] || fail "$path changes, but the release keeps major $module_major"
  while IFS= read -r line; do
    case "$line" in
      -*) removed+=("${line#-}") ;;
      +*) added+=("${line#+}") ;;
      @@*)
        [ "${#removed[@]}" -eq "${#added[@]}" ] || fail "$path adds or removes lines"
        for i in "${!removed[@]}"; do
          expected=${removed[$i]//\"$module\"/\"$target\"}
          expected=${expected//\"$module\//\"$target\/}
          [ "${removed[$i]}" != "module $module" ] || expected="module $target"
          [ "$expected" != "${removed[$i]}" ] && [ "${added[$i]}" = "$expected" ] \
            || fail "$path changes a line other than the module path $module"
        done
        removed=() added=()
        ;;
      *) fail "$path: unexpected diff line '$line'" ;;
    esac
  done < <(git diff --no-ext-diff --no-color -U0 "$base" "$commit" -- "$path" | sed -n '/^@@/,$p'; echo '@@ end')
}

# --raw: ":old-mode new-mode old-blob new-blob status<TAB>path".
while IFS=$'\t' read -r meta path; do
  read -r old_mode new_mode _ _ status <<<"${meta#:}"
  case "$status" in
    M) [ "$old_mode" = 100644 ] && [ "$new_mode" = 100644 ] || fail "$path changes its mode" ;;
    A) [ "$new_mode" = 100644 ] || fail "$path is added with mode $new_mode" ;;
    D) ;;
    *) fail "$path: unexpected change $status" ;;
  esac
  case "$status $path" in
    "M CHANGELOG.md" | "A CHANGELOG.md") check_changelog ;;
    "D .changeset/"*) [[ $path =~ ^\.changeset/[^/]+\.md$ ]] || fail "deletes $path" ;;
    "M go.mod" | "M "*.go) check_go "$path" ;;
    M\ *)
      known=false
      for manifest in "${manifests[@]}"; do
        [ "$path" != "$manifest" ] || known=true
      done
      [ "$known" = true ] || fail "changes $path"
      check_manifest "$path"
      ;;
    *) fail "$status $path is not part of a release commit" ;;
  esac
done < <(git diff --no-ext-diff --raw --no-renames --no-abbrev "$base" "$commit")
