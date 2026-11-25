#!/usr/bin/env bash
# The version-base check reads the newest *release* tag, and a pre-release tag
# reachable from HEAD must not be it: `sort -V` puts v1.3.0-alpha.0 above
# v1.2.0, and a manifest honestly saying 1.2.0 would be refused for lagging a
# release that never happened.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
script="$here/check-version-base.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

repo="$tmp/repo"
mkdir -p "$repo/web"
cd "$repo"
git init -q
git config user.name test
git config user.email test@example
printf '{\n  "name": "web",\n  "version": "1.2.0"\n}\n' >web/package.json
git add -A && git commit -qm "release 1.2.0" && git tag v1.2.0
git commit -q --allow-empty -m "later" && git tag v1.3.0-alpha.0

"$script" "$repo" || {
	echo "a manifest at the newest release was refused because a pre-release tag sits above it" >&2
	exit 1
}

printf '{\n  "name": "web",\n  "version": "1.3.0-alpha.0"\n}\n' >web/package.json
if "$script" "$repo" 2>/dev/null; then
	echo "a manifest carrying a pre-release version was accepted as the base" >&2
	exit 1
fi

# Before the first release: no tag at all, and the manifests at the base from
# which knope computes 1.0.0. Any other version is refused.
first="$tmp/first"
mkdir -p "$first/web"
git -C "$first" init -q
git -C "$first" config user.name test
git -C "$first" config user.email test@example
printf '{\n  "name": "web",\n  "version": "1.0.0-alpha.0"\n}\n' >"$first/web/package.json"
git -C "$first" add -A && git -C "$first" commit -qm "baseline"

"$script" "$first" || {
	echo "the first-release base was refused in a checkout without tags" >&2
	exit 1
}

printf '{\n  "name": "web",\n  "version": "0.1.0"\n}\n' >"$first/web/package.json"
if "$script" "$first" 2>/dev/null; then
	echo "a checkout without tags accepted a manifest other than the first-release base" >&2
	exit 1
fi

echo "check-version-base_test.sh ok"
