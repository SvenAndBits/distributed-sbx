# Serve hubd reads from separate operational and archive pools

Status: accepted 2026-11-10

## The Problem

Ordinary hubd reads queue behind the single SQLite writer, while archive downloads can hold a read
snapshot for as long as a client takes to consume it.

## Options Considered

- Keep ordinary reads on the writer.
- Merge all reads into one bounded pool.
- **Use a short operational read pool and retain a separate archive pool for long-lived work.**

## Rationale

WAL permits reads beside the single writer. Moving plain reads removes writer contention, but
sharing a bounded pool with downloads merely moves the queue: slow archive clients can exhaust every
slot and block session-family and topic reads. Separate pools keep those clients from taking
operational read slots, without adding writers or changing the SQLite driver.

## Notes

- Operational reads use four connections; archive downloads, export, manifest streaming and
  archive-content searches retain the existing two-connection pool. Both are read-only WAL pools.
- Reads see committed data only. Reads inside or feeding the same write transaction stay on the
  writer; writes through SQL RETURNING are not plain reads.
- SSH authorization and signing also keep the writer's serialization boundary so key revocation
  cannot race an authorization or signature. These operations are not plain metadata reads.
- Both pools close with the Store. This costs additional connections and does not remove disk
  contention or checkpoint delays.
- Writer durability is decided in
  [IDL 0078](0078-commit-ordinary-hubd-writes-with-synchronous-normal.md).
- 2026-11-25: The archive pool is gone with archives. hubd opens the writer and the operational read
  pool only (`hubd/store/store.go`); the operational pool remains the decision in force.
