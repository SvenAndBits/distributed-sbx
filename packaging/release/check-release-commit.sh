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
# - go.mod and Go files: only when VERSION's major is above the module path's
#   major at BASE (packaging/release/prepare-go-major.sh), and then each
#   changed line only with the old module path replaced by the new one; the
#   module line must change and no Go file may still name the old path.
#
# No changed file may contain a NUL byte: git would call it binary and show
# no lines, and bash drops NUL bytes from the lines it compares.
set -euo pipefail

base=${1:?usage: check-release-commit.sh BASE TAG VERSION}
tag=${2:?usage: check-release-commit.sh BASE TAG VERSION}
version=${3:?usage: check-release-commit.sh BASE TAG VERSION}

# knope.toml's versioned_files.
manifests=(web/package.json app/package.json plugins/distributed/.claude-plugin/plugin.json)

# The module path rewrite prepare-go-major.sh applies, from the same checkout.
rewrite="$(cd "$(dirname "$0")" && pwd)/rewrite-module-path.pl"

fail() {
  echo "check-release-commit: $*" >&2
  exit 1
}

# Version handling: X.Y.Z only, as packaging/release/prepare-go-major.sh,
# which runs in every release, accepts no pre-release version.
[[ $version =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] \
  || fail "'$version' is not a release version X.Y.Z"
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

# The hunks of one file: `@@` headers, `-old` and `+new` lines. --text so that
# git shows lines rather than "Binary files differ".
hunks() {
  local output
  output=$(git diff --no-ext-diff --no-color --text -U0 "$base" "$commit" -- "$1")
  ! grep -q '^Binary files' <<<"$output" || fail "$1 is shown as binary"
  sed -n '/^@@/,$p' <<<"$output"
}

changed_lines() {
  local lines
  lines=$(hunks "$1")
  grep -v '^@@' <<<"$lines" || true
}

check_manifest() {
  local path=$1 lines old new
  lines=$(hunks "$path")
  # One hunk header, one removed and one added line: a single line replaced in
  # place. A line moved elsewhere is a second hunk.
  [ "$(wc -l <<<"$lines")" -eq 3 ] && [[ $(sed -n '1p' <<<"$lines") == @@* ]] \
    || fail "$path changes more than its version line in place"
  old=$(sed -n '2p' <<<"$lines")
  new=$(sed -n '3p' <<<"$lines")
  [[ $old =~ ^-(.*\"version\":\ \")([^\"]+)(\".*)$ ]] || fail "$path changes a line other than its version"
  [ "$new" = "+${BASH_REMATCH[1]}$version${BASH_REMATCH[3]}" ] \
    || fail "$path does not change its version line to $version"
}

check_changelog() {
  local lines removed
  lines=$(changed_lines CHANGELOG.md)
  removed=$(grep -v '^+' <<<"$lines" || true)
  [ -z "$removed" ] || fail "CHANGELOG.md changes or removes existing lines"
}

module=$(git show "$base:go.mod" | sed -n 's/^module //p')
case "$module" in
  */v[2-9] | */v[1-9][0-9]*) module_major=${module##*/v} ;;
  *) module_major=1 ;;
esac
target=${module%/v"$module_major"}/v$major

# Each hunk removes as many lines as it adds, and each added line is the
# removed line as gomajor and rewrite-module-path.pl rewrite it: go.mod's
# module line, or the quoted module path in a Go file. An unchanged line that
# Git shows as removed and added again is the one other pair accepted.
check_go() {
  local path=$1 diff line i hunk_removed=0 hunk_added=0
  local -a removed=() added=() expected=()
  [ "$major" -gt "$module_major" ] || fail "$path changes, but the release keeps major $module_major"
  diff=$(hunks "$path")
  while IFS= read -r line; do
    case "$line" in
      -*)
        removed+=("${line#-}")
        hunk_removed=$((hunk_removed + 1))
        ;;
      +*)
        added+=("${line#+}")
        hunk_added=$((hunk_added + 1))
        ;;
      @@*)
        [ "$hunk_removed" -eq "$hunk_added" ] || fail "$path adds or removes lines"
        hunk_removed=0 hunk_added=0
        ;;
      *) fail "$path: unexpected diff line '$line'" ;;
    esac
  done <<<"$diff"$'\n@@ end'
  mapfile -t expected < <(printf '%s\n' "${removed[@]}" | perl "$rewrite" "$module" "$target")
  [ "${#expected[@]}" -eq "${#removed[@]}" ] || fail "$path: could not compute the rewritten lines"
  for i in "${!removed[@]}"; do
    [ "$path" != go.mod ] || [ "${removed[$i]}" != "module $module" ] || expected[i]="module $target"
    # Git can pair an unchanged line inside a rewritten block, such as the blank
    # line between two import groups, as removed and added again.
    if [ "${added[$i]}" = "${removed[$i]}" ] && [ "${expected[$i]}" = "${removed[$i]}" ]; then
      continue
    fi
    [ "${expected[$i]}" != "${removed[$i]}" ] && [ "${added[$i]}" = "${expected[$i]}" ] \
      || fail "$path changes a line other than the module path $module"
  done
}

# A new major renames the whole module: the module line and every quoted
# occurrence of the old path in Go files, as prepare-go-major.sh leaves it.
check_go_complete() {
  local named left
  named=$(git show "$commit:go.mod" | sed -n 's/^module //p')
  [ "$named" = "$target" ] || fail "go.mod names $named, expected $target for $version"
  named=$(git grep -nF -e "\"$module\"" -e "\"$module/" "$commit" -- '*.go' || true)
  left=$(perl "$rewrite" --find "$module" "$target" <<<"$named")
  [ -z "$left" ] || fail "Go files still name $module: $left"
}

no_nul() {
  local size
  size=$(git cat-file -s "$commit:$1")
  [ "$(git cat-file blob "$commit:$1" | tr -d '\000' | wc -c | tr -d ' ')" = "$size" ] \
    || fail "$1 contains a NUL byte"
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
  [ "$status" = D ] || no_nul "$path"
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

# After the per-file checks, which refuse NUL bytes that git grep would report
# as a binary match.
[ "$major" -le "$module_major" ] || check_go_complete
