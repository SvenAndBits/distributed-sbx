#!/usr/bin/env bash
# The regression test for `make ci`'s core cap and package time budget.
#
# What it defends: the rule that `make ci` runs the tests the way CI does — Go
# at half the machine's processor count and never above eight, vitest on half —
# because a runner's processors and memory are shared (the comment above `MODE`
# in the Makefile has the arithmetic). A developer machine has no `CI` in its
# environment, so before this cap `make ci` ran `-p`/`-parallel` at the core
# count — which times `daemon/pty` out and gets a `vault/exec` test killed on a
# 12-core box, on a tree CI calls green. A red check nobody believes is not a check.
#
# The environment is SCRUBBED rather than inherited, and that is the whole design
# of this test. `MAKEFLAGS` is the one that bites: a sub-make inherits the parent's
# command-line variables through it, so this test run from `make GO_CORES=4 test`
# would see a four-core line and fail for a reason that has nothing to do with the
# tree.
#
# `make -n` prints the recipe and runs none of it, so this costs milliseconds.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

# Everything that can reach $(GO_CORES) from outside. CI's test-only flags are
# unrelated to core selection; scrub them to keep the exact recipe assertion
# independent of whether the calling job enables the shared compilation cache.
scrubbed=(env -u CI -u MAKEFLAGS -u MAKELEVEL -u MFLAGS -u GO_CORES -u CORES -u MODE -u GO_TEST_FLAGS -u RACE -u TMPDIR -u SANDBOX_VM_TEST_TMPDIR)

# The whole-tree go test line, however it came out — an uncapped one carries no
# GOMAXPROCS, and this test exists to say so rather than to die on a grep.
recipe() {
  "${scrubbed[@]}" make -n "$@" | grep -E 'go test -race .*\./\.\.\.$' | head -1 || true
}

recipe_any() {
  "${scrubbed[@]}" make -n "$@" | grep -E 'go test .*-parallel [0-9]+ \./\.\.\.$' | head -1 || true
}

online="$(getconf _NPROCESSORS_ONLN)"
cores=$((online / 2))
cores=$((cores < 1 ? 1 : cores > 8 ? 8 : cores))
race="go test -race -gcflags='modernc.org/...=-d=checkptr=0 -race=false' -gcflags='modernc.org/sqlite=-d=checkptr=0' -timeout=20m"
# Built harness assets are required by package tests as well as native proofs.
assets="DISTRIBUTED_SHARE_DIR=\"$root/bin/share/distributed\""

capped="$(recipe ci)"
if [ "$capped" != "$assets GOMAXPROCS=$cores $race -p $cores -parallel $cores ./..." ]; then
  echo "ci-cores_test: \`make ci\` must run the Go tests at $cores of $online processors, got:" >&2
  echo "  ${capped:-<no whole-tree go test line at all>}" >&2
  exit 1
fi

uncached="$(recipe ci GO_TEST_FLAGS=-count=1)"
uncached_race="go test -race -gcflags='modernc.org/...=-d=checkptr=0 -race=false' -gcflags='modernc.org/sqlite=-d=checkptr=0' -count=1 -timeout=20m"
if [ "$uncached" != "$assets GOMAXPROCS=$cores $uncached_race -p $cores -parallel $cores ./..." ]; then
  echo "ci-cores_test: GO_TEST_FLAGS=-count=1 must force test execution without changing the $cores-core cap, got:" >&2
  echo "  ${uncached:-<no whole-tree go test line at all>}" >&2
  exit 1
fi

no_race="$(recipe_any ci RACE=0)"
if [ "$no_race" != "$assets GOMAXPROCS=$cores go test -timeout=20m -p $cores -parallel $cores ./..." ]; then
  echo "ci-cores_test: RACE=0 must drop the race detector and nothing else, got:" >&2
  echo "  ${no_race:-<no whole-tree go test line at all>}" >&2
  exit 1
fi

browser_fixtures="src/ui/native-page.test.ts src/ui/tooltip.browser.test.ts src/ui/pdf-preview.browser.test.ts"
for spec in $browser_fixtures; do
  if [ ! -f "web/$spec" ]; then
    echo "ci-cores_test: browser fixture does not exist: web/$spec" >&2
    exit 1
  fi
done
ci_recipe="$("${scrubbed[@]}" make -n ci)"
vitest="$(grep -E '^cd web && pnpm exec vitest run' <<< "$ci_recipe")"
if [ "$vitest" != "cd web && pnpm exec vitest run --maxWorkers=50% --exclude=src/ui/native-page.test.ts --exclude=src/ui/tooltip.browser.test.ts --exclude=src/ui/pdf-preview.browser.test.ts" ]; then
  echo "ci-cores_test: \`make ci\` must run vitest on half the processors, got:" >&2
  echo "  ${vitest:-<no vitest line at all>}" >&2
  exit 1
fi

browser_vitest="$(grep -E '^packaging/browser-fixture-test.sh ' <<< "$ci_recipe")"
if [ "$browser_vitest" != "packaging/browser-fixture-test.sh run --maxWorkers=50% $browser_fixtures " ]; then
  echo "ci-cores_test: browser fixtures must run once with the same half-worker cap and excluded file list, got: $browser_vitest" >&2
  exit 1
fi

override="$(recipe ci GO_CORES=4)"
if [ "$override" != "$assets GOMAXPROCS=4 $race -p 4 -parallel 4 ./..." ]; then
  echo "ci-cores_test: GO_CORES=4 on the command line must beat the ci pin, got:" >&2
  echo "  ${override:-<no whole-tree go test line at all>}" >&2
  exit 1
fi

# Only the tagged VM fixtures may redirect their storage-admission scratch space.
vm_recipe() {
  "${scrubbed[@]}" make -n ci "$@" | grep -E '^TMPDIR=.*CGO_ENABLED=1 .*go test .*sandboxvm microsandbox_ffi_path' || true
}

ordinary_tmp_dir="$(mktemp -d)"
storage_tmp_dir="$(mktemp -d)"
trap 'rmdir "$ordinary_tmp_dir" "$storage_tmp_dir"' EXIT

inherited_tmp="$(vm_recipe TMPDIR="$ordinary_tmp_dir")"
if [[ "$inherited_tmp" != "TMPDIR=\"$ordinary_tmp_dir\" $assets CGO_ENABLED=1 "* ]]; then
  echo "ci-cores_test: tagged VM fixtures must inherit TMPDIR by default: $inherited_tmp" >&2
  exit 1
fi

storage_tmp="$(vm_recipe TMPDIR="$ordinary_tmp_dir" SANDBOX_VM_TEST_TMPDIR="$storage_tmp_dir")"
if [[ "$storage_tmp" != "TMPDIR=\"$storage_tmp_dir\" $assets CGO_ENABLED=1 "* ]]; then
  echo "ci-cores_test: tagged VM fixtures must use SANDBOX_VM_TEST_TMPDIR when set: $storage_tmp" >&2
  exit 1
fi

ordinary_tmp="$(recipe ci TMPDIR="$ordinary_tmp_dir" SANDBOX_VM_TEST_TMPDIR="$storage_tmp_dir")"
if [ "$ordinary_tmp" != "$capped" ]; then
  echo "ci-cores_test: VM scratch configuration changed the ordinary Go recipe: $ordinary_tmp" >&2
  exit 1
fi
