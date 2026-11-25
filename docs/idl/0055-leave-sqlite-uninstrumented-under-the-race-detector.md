# Leave SQLite uninstrumented under the race detector

Status: superseded by
[IDL 0074](0074-instrument-the-sqlite-driver-to-preserve-shared-atomic-race-hooks.md) 2026-11-07

## The Problem

Under `-race`, the database-heavy Go packages spend most of their time in race-detector bookkeeping
inside `modernc.org/sqlite`, SQLite translated from C to Go. A profile of one migration test put
about 60% of its CPU in `__tsan_*` calls from that code. `hubd/store` took 366 s in CI and finished
last.

## Options Considered

- Keep instrumenting everything and accept the time.
- Run the database packages without `-race`. This also stops checking our own code there.
- **Compile `modernc.org/...` with `-race=false` while the rest of the build keeps `-race`, next to
  the `-d=checkptr=0` those packages already get.**

## Rationale

Measured locally with `GOMAXPROCS=4 -p 4 -parallel 4`, on 2026-10-26: `hubd/store` went from 1495 s
to 253 s, `hubd/api` from 758 s to 230 s, `hubd/cmd/distributed-hubd` from 412 s to 155 s, and `e2e`
from 693 s to 251 s. Races in our own code and in `database/sql` are still reported. Only races
inside SQLite's translated C internals go unchecked. That is upstream code, the same reasoning that
already turned off `checkptr` there.

## Notes

- The flag works because `go` passes its own `-race` to the compiler before user `-gcflags`, so the
  later `-race=false` wins. That ordering is not formally documented, so a test checks that a
  deliberate race is still reported under the Makefile's flags.
