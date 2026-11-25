#!/usr/bin/env bash
set -euo pipefail

check="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/clean-worktree.sh"
temp="$(mktemp -d)"
trap 'rm -rf "$temp"' EXIT
export HOME="$temp/home" GIT_CONFIG_NOSYSTEM=1
mkdir -p "$HOME" "$temp/repo"
cd "$temp/repo"
git init --quiet
git config user.name Fixture
git config user.email fixture@example.invalid
printf 'original\n' > tracked
printf '/ignored/\n' > .gitignore
git add tracked .gitignore
git commit --quiet -m fixture

bash "$check"
mkdir ignored
printf 'build output\n' > ignored/output
bash "$check"

reject() {
  if bash "$check" >"$temp/stdout" 2>"$temp/stderr"; then
    echo "clean-worktree_test: accepted $1" >&2
    exit 1
  fi
  grep -F 'Build checkout contains changes:' "$temp/stderr"
  grep -F "$2" "$temp/stderr"
  if grep -F 'private fixture contents' "$temp/stderr"; then
    echo "clean-worktree_test: printed file contents" >&2
    exit 1
  fi
}

printf 'private fixture contents\n' > tracked
reject 'tracked modification' ' M tracked'
git add tracked
reject 'staged modification' 'M  tracked'
git restore --source=HEAD --staged --worktree tracked
mkdir untracked
printf 'private fixture contents\n' > untracked/input
reject 'untracked input' '?? untracked/input'
rm untracked/input
rmdir untracked
rm tracked
reject 'tracked deletion' ' D tracked'
git restore tracked
bash "$check"
echo 'clean-worktree_test: PASS'
