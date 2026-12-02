#!/usr/bin/env bash

set -euo pipefail

root=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

go build -o "$tmp/gomajor" github.com/icholy/gomajor

version_fixture="$tmp/version"
mkdir -p "$version_fixture/web"
git -C "$version_fixture" init -q
git -C "$version_fixture" config user.name test
git -C "$version_fixture" config user.email test@example.invalid
printf '{\n  "version": "5.0.0"\n}\n' >"$version_fixture/web/package.json"
git -C "$version_fixture" add .
git -C "$version_fixture" commit -qm fixture
git -C "$version_fixture" tag v5.0.0
"$root/packaging/release/check-version-base.sh" "$version_fixture"
printf '{\n  "version": "6.0.0"\n}\n' >"$version_fixture/web/package.json"
if "$root/packaging/release/check-version-base.sh" "$version_fixture" >/dev/null 2>&1; then
  echo 'check-version-base accepted a manifest ahead of the tag' >&2
  exit 1
fi
git -C "$version_fixture" add .
git -C "$version_fixture" commit -qm v6
git -C "$version_fixture" tag v6.0.0
"$root/packaging/release/check-release-tag.sh" v6.0.0 "$version_fixture" HEAD
if "$root/packaging/release/check-release-tag.sh" v5.0.0 "$version_fixture" HEAD >/dev/null 2>&1; then
  echo 'check-release-tag accepted an older release tag' >&2
  exit 1
fi

"$root/packaging/release/check-release-ready.sh" "$version_fixture"
mkdir -p "$version_fixture/.changeset"
printf '%s\n' 'not yet released' >"$version_fixture/.changeset/pending.md"
git -C "$version_fixture" add .changeset/pending.md
if "$root/packaging/release/check-release-ready.sh" "$version_fixture" >/dev/null 2>&1; then
  echo 'check-release-ready accepted an unconsumed change file' >&2
  exit 1
fi

fixture="$tmp/module"
mkdir -p "$fixture/cmd" "$fixture/internal/platform"
git -C "$fixture" init -q
git -C "$fixture" config user.name test
git -C "$fixture" config user.email test@example.invalid

printf 'module example.com/tool/v5\n\ngo 1.26.0\n' >"$fixture/go.mod"
printf 'package main\n\nimport _ "example.com/tool/v5/internal/platform"\n' >"$fixture/cmd/main.go"
printf '//go:build darwin\n\npackage platform\n\nimport _ "example.com/tool/v5/cmd"\n' >"$fixture/internal/platform/darwin.go"
# Paths in string literals, which gomajor leaves alone: a package for `go run`.
printf 'package main\n\nvar run = []string{"go", "run", "example.com/tool/v5/cmd", "example.com/tool/v5"}\n' >"$fixture/cmd/run.go"
git -C "$fixture" add .
git -C "$fixture" commit -qm fixture

GOMAJOR="$tmp/gomajor" "$root/packaging/release/prepare-go-major.sh" 6.0.0 "$fixture"

grep -qx 'module example.com/tool/v6' "$fixture/go.mod"
grep -qF '"example.com/tool/v6/internal/platform"' "$fixture/cmd/main.go"
grep -qF '"example.com/tool/v6/cmd"' "$fixture/internal/platform/darwin.go"
grep -qF '"go", "run", "example.com/tool/v6/cmd", "example.com/tool/v6"}' "$fixture/cmd/run.go"

before=$(git -C "$fixture" diff)
GOMAJOR="$tmp/gomajor" "$root/packaging/release/prepare-go-major.sh" 6.1.0 "$fixture"
test "$before" = "$(git -C "$fixture" diff)"

if GOMAJOR=/bin/true "$root/packaging/release/prepare-go-major.sh" 7.0.0 "$fixture" >/dev/null 2>&1; then
  echo 'prepare-go-major accepted a helper that changed nothing' >&2
  exit 1
fi

if GOMAJOR="$tmp/gomajor" "$root/packaging/release/prepare-go-major.sh" 6.invalid "$fixture" >/dev/null 2>&1; then
  echo 'prepare-go-major accepted an invalid semantic version' >&2
  exit 1
fi

# A module path without a major suffix is version 1: the first release leaves
# it alone, and the first major past it gains the /v2 suffix.
plain="$tmp/plain"
mkdir -p "$plain/cmd" "$plain/internal/platform"
git -C "$plain" init -q
git -C "$plain" config user.name test
git -C "$plain" config user.email test@example.invalid
printf 'module example.com/plain\n\ngo 1.26.0\n' >"$plain/go.mod"
printf 'package main\n\nimport _ "example.com/plain/internal/platform"\n' >"$plain/cmd/main.go"
printf 'package platform\n' >"$plain/internal/platform/platform.go"
printf 'package main\n\nconst src = `import "example.com/plain/internal/platform"`\n' >"$plain/cmd/src.go"
printf 'package main\n\nconst mod = "example.com/plain"\n\nvar both = []string{"example.com/plain/cmd", "example.com/plain/v2/cmd"}\n' >"$plain/cmd/paths.go"
git -C "$plain" add .
git -C "$plain" commit -qm fixture

GOMAJOR="$tmp/gomajor" "$root/packaging/release/prepare-go-major.sh" 1.0.0 "$plain"
test -z "$(git -C "$plain" status --porcelain)"

GOMAJOR="$tmp/gomajor" "$root/packaging/release/prepare-go-major.sh" 2.0.0 "$plain"
grep -qx 'module example.com/plain/v2' "$plain/go.mod"
grep -qF '"example.com/plain/v2/internal/platform"' "$plain/cmd/main.go"
grep -qF '`import "example.com/plain/v2/internal/platform"`' "$plain/cmd/src.go"
grep -qxF 'const mod = "example.com/plain/v2"' "$plain/cmd/paths.go"
grep -qxF 'var both = []string{"example.com/plain/v2/cmd", "example.com/plain/v2/cmd"}' "$plain/cmd/paths.go"
if git -C "$plain" grep -q 'v2/v2' -- '*.go'; then
  echo 'prepare-go-major rewrote a path that already had the new major' >&2
  exit 1
fi
