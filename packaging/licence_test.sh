#!/usr/bin/env bash
# The repository's own code is licensed under AGPL-3.0-only (ADR 0063). Every
# package metadata file and container image label that states the licence
# states exactly that, and LICENSE is the unmodified text from
# https://www.gnu.org/licenses/agpl-3.0.txt.

set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
expected=AGPL-3.0-only
licence_sha256=0d96a4ff68ad6d4b6f1f30f713b18d5184912ba8dd389f86aa7710db079abcb0

# The licence values a file states, one per line, by the file's format.
licences() {
	case "$1" in
	*.json) sed -nE 's/^[[:space:]]*"license":[[:space:]]*"([^"]*)",?$/\1/p' "$1" ;;
	*.yaml) sed -nE 's/^license:[[:space:]]*(.*)$/\1/p' "$1" ;;
	*.rb.in) sed -nE 's/^[[:space:]]*license[[:space:]]+(.*)$/\1/p' "$1" ;;
	*Dockerfile) sed -nE 's/.*org\.opencontainers\.image\.licenses="([^"]*)".*/\1/p' "$1" ;;
	*)
		echo "$1: unknown metadata format" >&2
		return 1
		;;
	esac
}

# Fails unless the file states one licence, $expected.
check() {
	local found
	found=$(licences "$1")
	if [ "$found" != "$expected" ] && [ "$found" != "\"$expected\"" ]; then
		echo "$1: licence must be $expected, found: ${found:-none}" >&2
		return 1
	fi
}

# Every tracked metadata file of these kinds is checked unless it is excluded
# below, so a new package, formula or image has to state the licence or be
# excluded here on purpose.
patterns=(
	'package.json'
	'*/package.json'
	'*.claude-plugin/plugin.json'
	'*.claude-plugin/marketplace.json'
	'packaging/nfpm/*.yaml'
	'packaging/homebrew/*.rb.in'
	'Dockerfile'
	'*Dockerfile'
)
excluded=(
	# The cask of the desktop app: Homebrew casks have no licence field.
	packaging/homebrew/distributed.rb.in
	# This repository's own sandbox image for development topics, not shipped.
	.distributed/Dockerfile
	# The image the sandbox smoke test builds, not shipped.
	packaging/smoke-image/Dockerfile
	# Test fixtures. Files under any testdata/ directory are skipped as well.
	daemon/sandbox/projectimage/testdata/composition/Dockerfile
)
files=()
while IFS= read -r file; do
	case "$file" in */node_modules/* | */testdata/*) continue ;; esac
	skip=0
	for x in "${excluded[@]}"; do [ "$file" = "$x" ] && skip=1; done
	[ "$skip" = 1 ] || files+=("$file")
done < <(git -C "$root" ls-files -- "${patterns[@]}")
# An exclusion that no longer matches a tracked file is stale.
for x in "${excluded[@]}"; do
	git -C "$root" ls-files --error-unmatch -- "$x" >/dev/null 2>&1 || {
		echo "licence_test.sh: excluded file $x is not tracked; remove the exclusion" >&2
		exit 1
	}
done
# Precondition: the listing found the files the release ships.
for required in app/package.json packaging/nfpm/node.yaml packaging/docker/hubd.Dockerfile; do
	case " ${files[*]} " in *" $required "*) ;; *)
		echo "licence_test.sh: $required is missing from the checked files" >&2
		exit 1
		;;
	esac
done

failed=0
for file in "${files[@]}"; do
	check "$root/$file" || failed=1
done

actual_sha256=$(shasum -a 256 "$root/LICENSE" | cut -d' ' -f1)
if [ "$actual_sha256" != "$licence_sha256" ]; then
	echo "LICENSE is not the unmodified AGPL-3.0 text (sha256 $actual_sha256)" >&2
	failed=1
fi

# The check itself refuses a different licence string and a missing one.
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
printf '{\n  "license": "MIT"\n}\n' >"$tmp/package.json"
printf 'name: x\n' >"$tmp/missing.yaml"
for wrong in "$tmp/package.json" "$tmp/missing.yaml"; do
	if check "$wrong" 2>/dev/null; then
		echo "the check accepted $wrong" >&2
		failed=1
	fi
done

exit "$failed"
