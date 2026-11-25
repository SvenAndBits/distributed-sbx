#!/usr/bin/env bash
# Worktrunk runs one hook so a failed prerequisite stops the remaining setup.
set -euo pipefail

primary=${1:?primary worktree path is required}
worktree=${2:?new worktree path is required}
source="$primary/.env.secrets"
target="$worktree/.env.secrets"

# Preserve operator-owned files, including a symlink at the destination.
if [ "$primary" != "$worktree" ] && [ ! -e "$target" ] && [ ! -L "$target" ]; then
	if [ -f "$source" ]; then
		umask 077
		temporary=$(mktemp "$worktree/.env.secrets.XXXXXX")
		trap 'rm -f "$temporary"' EXIT
		cat "$source" >"$temporary"
		# Publish complete contents without replacing a concurrently created file.
		ln "$temporary" "$target"
		rm "$temporary"
		trap - EXIT
	else
		printf 'No .env.secrets in the primary worktree; continuing without copied secrets.\n' >&2
	fi
fi

cd "$worktree"
devbox install
direnv allow .
devbox run -- make setup
