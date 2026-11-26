#!/usr/bin/env bash
# Render the Homebrew formulae for a release.
#
# The checksums come from the release's own SHA256SUMS rather than being
# recomputed here, so a formula can only ever claim what the tarballs actually
# hash to — the two cannot drift, because there is only one of them.
#
# Run after `make tarball`, or through `make brew`. What it writes is pushed to
# the tap.
set -euo pipefail

version="${VERSION:?VERSION is set by the Makefile}"
sums="dist/tarballs/SHA256SUMS"
out="dist/homebrew"
here="$(dirname "$0")"

if [ ! -f "$sums" ]; then
	echo "$sums is missing; run 'make tarball' first" >&2
	exit 1
fi

# The hash of one archive, by the name it has on the release page. Fails loudly
# rather than rendering a formula with an empty sha256 in it, which Homebrew
# would only complain about on somebody else's machine.
sum() {
	local name="$1"
	local found
	found="$(awk -v want="./$name" '$2 == want { print $1 }' "$sums")"

	if [ -z "$found" ]; then
		echo "$sums has no entry for $name" >&2
		exit 1
	fi

	echo "$found"
}

rm -rf "$out"
mkdir -p "$out/Formula" "$out/lib"

cp "$here/github_cli_download_strategy.rb" "$out/lib/"

# The node is Apple Silicon only; the hub, the doctor and the Claude Desktop
# helper also ship for Intel.
for name in distributed-node distributed-hubd distributed-doctor distributed-claude-desktop; do
	arm64="$(sum "${name}_${version}_darwin_arm64.tar.gz")"
	amd64=""
	if [ "$name" != distributed-node ]; then
		amd64="$(sum "${name}_${version}_darwin_amd64.tar.gz")"
	fi
	sed \
		-e "s|@VERSION@|$version|g" \
		-e "s|@SHA_DARWIN_ARM64@|$arm64|g" \
		-e "s|@SHA_DARWIN_AMD64@|$amd64|g" \
		"$here/$name.rb.in" >"$out/Formula/$name.rb"
done

# Syntax only — Homebrew's own DSL is not here to be loaded — but a formula with
# an unbalanced `do` in it would otherwise not be found out until somebody's Mac
# tried to install it.
for formula in "$out"/Formula/*.rb "$out"/lib/*.rb; do
	ruby -c "$formula" >/dev/null
done

# Nothing renders the README, but the tap is overwritten from here on every
# release and a tap with no README is a repository nobody can use.
cp "$here/tap-readme.md" "$out/README.md"

find "$out" -type f | sort
