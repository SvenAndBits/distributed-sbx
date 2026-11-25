#!/usr/bin/env bash
# Records which sandbox image versions are published. `sandbox-image/vX.Y.Z`
# is pushed only after the multi-architecture index `X.Y.Z` and `latest` are in
# place on the registry, so the tag means the image is published.
#
#   decide X.Y.Z  prints `publish` or `published`; fails when X.Y.Z is below
#                 the newest published version.
#   check X.Y.Z   fails unless this workflow run may push X.Y.Z: not published
#                 by another run and not older than a published version. A
#                 version this run already recorded passes, so a re-run of
#                 failed jobs completes the publication.
#   record X.Y.Z  pushes the tag for this run; a tag this run already pushed
#                 is accepted.
#
# Runs directly on both architecture runners, which supply bash and git.
set -euo pipefail

mode="${1:?Expected decide, check or record}"
version="${2:?Expected image version}"
# Caller validation: canonical versions keep refs and numeric comparisons unambiguous.
if [[ ! "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || [[ "$mode" != decide && "$mode" != check && "$mode" != record ]]; then
	echo "Usage: publication.sh decide|check|record X.Y.Z" >&2
	exit 1
fi
if [ "$mode" != decide ]; then
	run="${GITHUB_RUN_ID:?Expected GitHub workflow run ID}"
fi

ref="sandbox-image/v$version"
published=false
newer=""
IFS=. read -r major minor patch <<<"$version"
# Assigned first, so a failed lookup stops the script instead of reading as "no tags".
tags="$(git ls-remote --tags --refs origin 'refs/tags/sandbox-image/v*')"
while read -r _ remote; do
	# An empty remote list means no version has been published yet.
	if [ -z "$remote" ]; then continue; fi
	other="${remote#refs/tags/sandbox-image/v}"
	# Version handling: only canonical X.Y.Z tags are publications.
	if [[ ! "$other" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then continue; fi
	if [ "$other" = "$version" ]; then
		published=true
		continue
	fi
	IFS=. read -r other_major other_minor other_patch <<<"$other"
	if ((other_major > major || (other_major == major && other_minor > minor) || (other_major == major && other_minor == minor && other_patch > patch))); then
		newer="$other"
	fi
done <<<"$tags"

# Version handling: publishing an older version would move latest backward.
if [ -n "$newer" ]; then
	echo "Sandbox image $version is below the published $newer; raise packaging/sandbox-image/VERSION." >&2
	exit 1
fi

if [ "$mode" = decide ]; then
	if [ "$published" = true ]; then echo published; else echo publish; fi
	exit 0
fi

message="Published by GitHub run $run"
if [ "$published" = true ]; then
	git fetch --quiet --no-tags origin "refs/tags/$ref"
	object="$(git cat-file -p FETCH_HEAD)"
	# Publication integrity: another run's published image is never overwritten.
	if [ "${object#*$'\n\n'}" != "$message" ]; then
		echo "Sandbox image $version was published by another workflow run." >&2
		exit 1
	fi
	exit 0
fi

if [ "$mode" = record ]; then
	git -c 'user.name=github-actions[bot]' \
		-c 'user.email=41898282+github-actions[bot]@users.noreply.github.com' \
		tag -a "$ref" -m "$message"
	git push origin "refs/tags/$ref"
fi
