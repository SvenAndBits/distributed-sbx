#!/usr/bin/env bash

set -euo pipefail

root=${1:-.}
# Release tags only. A pre-release tag on this history — v1.3.0-alpha.0 above
# v1.2.0 — is not a release the manifests could be behind, and `sort -V` would
# otherwise put it first.
newest=$(git -C "$root" tag --list 'v*' --merged HEAD \
  | sed -nE 's/^v((0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*))$/\1/p' \
  | sort -V | tail -1)
# Captured, then read. `| head -1` closes the pipe under sed, which dies of
# SIGPIPE, and `pipefail` above returns that as this assignment's status.
helds=$(sed -n 's/^  "version": "\([0-9][^"]*\)".*/\1/p' "$root/web/package.json")
read -r held <<<"$helds"

# Before the first release there is no tag, and the manifests hold the
# pre-release base from which knope computes 1.0.0 (knope.toml explains why).
first_base=1.0.0-alpha.0

if [ -z "$newest" ]; then
  if [ "$held" != "$first_base" ]; then
    echo "check-version-base: no reachable v* tag, so the manifests must hold the first-release base $first_base, not $held" >&2
    exit 1
  fi
  exit 0
fi

if [ "$newest" != "$held" ]; then
  echo "check-version-base: manifests say $held but the newest reachable tag is v$newest" >&2
  exit 1
fi
