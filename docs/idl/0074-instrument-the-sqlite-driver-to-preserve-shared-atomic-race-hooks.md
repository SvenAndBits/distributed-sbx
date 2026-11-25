# Instrument the SQLite driver to preserve shared atomic race hooks

Status: accepted 2026-11-07, supersedes
[IDL 0055](0055-leave-sqlite-uninstrumented-under-the-race-detector.md)

## The Problem

With Go 1.27, excluding every `modernc.org` package from race instrumentation can remove atomic race
hooks from shared generic synchronization code used outside SQLite, producing race reports in
otherwise synchronized JSON and reflection caches.

## Options Considered

- Keep the broad exclusion unchanged, leaving concurrent cache initialization with broken race
  synchronization.
- Instrument all of SQLite and libc, restoring their translated-code race-detector overhead.
- **Instrument only the top-level `modernc.org/sqlite` driver while keeping the translated packages
  uninstrumented.**

## Rationale

The driver instantiates Go's generic `internal/sync.HashTrieMap` through
[`sync.Map`](https://github.com/golang/go/blob/go1.27.3/src/sync/map.go#L38-L48). Its instantiated
methods contain inlined atomic operations. Compiling the driver with `-race=false` removes the
atomic race hooks from those methods. Go
[marks generic methods `DUPOK`](https://github.com/golang/go/blob/go1.27.3/src/cmd/compile/internal/noder/reader.go#L1149-L1154),
allowing the linker to select that copy for callers throughout the binary, including the standard
library's JSON and reflection caches. Excluding the driver therefore affects synchronization beyond
upstream SQLite.

The shared flags first exclude `modernc.org/...`, then supply an exact `modernc.org/sqlite` compiler
flag pattern without `-race=false`. Go
[uses the last matching flag pattern](https://github.com/golang/go/blob/go1.27.3/src/cmd/go/internal/load/flag.go#L88-L99),
so the driver keeps the instrumentation enabled by the test command's `-race`. The heavy
`modernc.org/sqlite/lib` and libc packages remain uninstrumented. Checkptr remains disabled for all
`modernc.org` packages.

This limits the added instrumentation to the Go driver that emits the affected shared generic code,
rather than restoring the translated-code cost that motivated IDL 0055. Distributed and
`database/sql` remain instrumented.

## Notes

`packaging/race-flags_test.sh` uses the actual Makefile command for both a deliberate-race probe and
a race-free concurrent JSON/reflect probe linked with the real SQLite driver through the root
module's dependency graph. The second probe detects the shared-symbol failure that the first cannot.
Both host and sandbox test targets use these shared flags; this changes no production build flags.
