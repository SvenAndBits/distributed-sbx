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

files=(
	app/package.json
	web/package.json
	daemon/sandbox/opencodelogin/package.json
	plugins/distributed/.claude-plugin/plugin.json
	.claude-plugin/marketplace.json
	packaging/nfpm/node.yaml
	packaging/nfpm/hubd.yaml
	packaging/nfpm/doctor.yaml
	packaging/homebrew/distributed-node.rb.in
	packaging/homebrew/distributed-hubd.rb.in
	packaging/homebrew/distributed-doctor.rb.in
	packaging/homebrew/distributed-claude-desktop.rb.in
	packaging/docker/hubd.Dockerfile
	packaging/sandbox-image/Dockerfile
)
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
