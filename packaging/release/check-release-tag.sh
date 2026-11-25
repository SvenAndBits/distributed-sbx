#!/usr/bin/env bash

set -euo pipefail

tag=${1:?usage: check-release-tag.sh TAG [ROOT] [BASE_REF]}
root=${2:-.}
base_ref=${3:-origin/main}

if [[ ! $tag =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  echo "check-release-tag: '$tag' is not a stable semantic-version tag" >&2
  exit 1
fi

git -C "$root" rev-parse --verify --quiet "refs/tags/$tag^{commit}" >/dev/null || {
  echo "check-release-tag: $tag does not exist" >&2
  exit 1
}

git -C "$root" merge-base --is-ancestor "refs/tags/$tag^{commit}" "$base_ref" || {
  echo "check-release-tag: $tag is not reachable from $base_ref" >&2
  exit 1
}

newest=$(git -C "$root" tag --list 'v*' --merged "$base_ref" \
  | sed -nE '/^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/p' \
  | sort -V | tail -1)

if [ "$tag" != "$newest" ]; then
  echo "check-release-tag: $tag is not the newest release tag, $newest" >&2
  exit 1
fi
