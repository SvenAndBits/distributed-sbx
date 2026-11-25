#!/usr/bin/env bash
# Render the desktop app's Homebrew cask, and check the release's SHA256SUMS
# covers everything on it.
#
# This is separate from `render.sh`, and runs later, because of when the things
# it describes come into being. The two formulae describe tarballs built by the
# job that renders them; the cask describes a .dmg built afterwards, on a Mac,
# by a job of its own. A cask rendered alongside the formulae could only claim a
# checksum for a file that did not exist yet.
#
# So this runs at the end, against the release's own assets: it rebuilds
# SHA256SUMS over all of them — the packaged app and the .debs included, which
# the tarball script never saw — and takes the cask's hash from that same file,
# so the cask and the checksum list cannot disagree.
#
# Takes the directory the release's assets were downloaded into. Writes the
# cask into dist/homebrew, beside the formulae, and the regenerated SHA256SUMS
# back into the directory it was given.
set -euo pipefail

version="${VERSION:?VERSION is set by the workflow}"
assets="${1:?the directory the release assets were downloaded into}"
out="dist/homebrew"
here="$(dirname "$0")"

if [ ! -d "$out" ]; then
	echo "$out is missing; the formulae are rendered by render.sh first" >&2
	exit 1
fi

# Regenerated over everything rather than appended to, so the file says what is
# on the release now rather than what was on it when the first job finished. Its
# own old copy goes first: a checksum of the checksums is not a useful thing to
# publish, and leaving it in would make the file disagree with itself on the
# next release.
(
	cd "$assets"
	rm -f SHA256SUMS
	# `./*` so the names match what render.sh's lookup expects, and sorted so
	# that two releases of the same files produce the same file.
	sha256sum ./* | sort -k2 >SHA256SUMS
)

dmg="distributed-app_${version}_darwin_arm64.dmg"
sum="$(awk -v want="./$dmg" '$2 == want { print $1 }' "$assets/SHA256SUMS")"

if [ -z "$sum" ]; then
	echo "the release has no $dmg, so there is no cask to render" >&2
	exit 1
fi

mkdir -p "$out/Casks"
sed -e "s|@VERSION@|$version|g" -e "s|@SHA_DMG_ARM64@|$sum|g" \
	"$here/distributed.rb.in" >"$out/Casks/distributed.rb"

# Syntax only, as with the formulae: Homebrew's DSL is not here to be loaded,
# but an unbalanced `do` would otherwise be found out on somebody's Mac.
ruby -c "$out/Casks/distributed.rb" >/dev/null

echo "$assets/SHA256SUMS covers $(($(wc -l <"$assets/SHA256SUMS"))) files"
find "$out/Casks" -type f | sort
