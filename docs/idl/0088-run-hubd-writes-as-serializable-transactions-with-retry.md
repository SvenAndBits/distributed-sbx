# Run hubd writes as serializable transactions with retry

Status: accepted 2026-11-15

2026-11-24: In this edition the record applies to the SQLite writer as implemented. ADR 0048 (store
hubd records in PostgreSQL) is not part of this edition.

## The Problem

hubd's write transactions were written for one SQLite writer, where nothing else writes while a
transaction runs; in PostgreSQL (ADR 0048) several run at once and can conflict.

## Options Considered

- Keep one writer connection in PostgreSQL and add concurrency later.
- Use the default `READ COMMITTED` level and add explicit row locks to each path that reads and then
  writes.
- **Run every write at `SERIALIZABLE` through one store helper that re-runs it when PostgreSQL
  reports a serialization failure or deadlock (`40001`, `40P01`).**

## Rationale

`SERIALIZABLE` gives each transaction the guarantee it has today: the result equals some
one-at-a-time order. The store opens about 155 transactions by hand and issues about 95 single write
statements outside them; explicit locks would need each one analysed, and a missed one is a silent
race. With one helper the rule is enforced in one place. The operator chose concurrent writes in the
port over a single writer connection.

## Notes

- Every write goes through the helper, a single statement included: `Store` methods and the
  package's functions that the doctor calls on its own connection. No store code writes through the
  pool directly; a test enforces it.
- A transaction body can run more than once. An effect that must precede the commit, such as the
  fsync of files a row will name, stays in the body and is safe to repeat. A destructive effect
  (removing a file, writing a tombstone) happens after the commit. Go state the body fills (slices,
  counters, pending notifications) is reset at the start of each run. A test mode runs every body
  twice, rolling the first run back.
- Retries are bounded, wait a short random time, and the failure names the store operation. A commit
  whose outcome is unknown because the connection was lost is not retried.
- PostgreSQL rejects every statement after a failed one in the same transaction. A body that expects
  a constraint violation uses `ON CONFLICT` or a savepoint.
- `SERIALIZABLE` protects what transactions read and write, not an effect that leaves the
  transaction. A body that reads a row and then returns something that must not outlive a concurrent
  change to it (signing an SSH certificate against a key that may be revoked, issuing a one-time
  value) locks the row with `FOR UPDATE` or `FOR SHARE`. The store relied on the single writer for
  this; each such site has a concurrent test.
- Long-lived archive reads (downloads streamed to a slow client) are limited to a fixed number at a
  time, separately from other reads, so that they cannot take every connection. This carries IDL
  0080's separation forward.
- Payload cleanup commits with `synchronous_commit = on` set in its transaction, whatever the
  server's default.
- Single-statement reads use the pool at `READ COMMITTED`, the pool's default. The write helpers
  begin `SERIALIZABLE` explicitly. A read that needs one snapshot across statements runs in a
  `REPEATABLE READ, READ ONLY` transaction.
- The helper logs a warning naming the store operation when a write transaction takes longer than 1
  s, replacing the SQLite driver wrapper from IDL 0078.
- The helper lands on `main` while hubd still uses SQLite, where it never retries.
