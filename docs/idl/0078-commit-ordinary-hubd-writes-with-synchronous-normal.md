# Commit ordinary hubd writes with synchronous=NORMAL

Status: accepted 2026-11-10

## The Problem

hubd ran every read and write on one SQLite connection with the default `synchronous=FULL`, so on a
slow disk each commit waited for a WAL sync and every request queued behind it until session hooks
and hub reads timed out.

## Options Considered

- Keep `synchronous=FULL` and move the database to a faster disk.
- Move hubd to Postgres.
- **Open the writer with `synchronous=NORMAL`. Transactions authorizing destructive payload cleanup
  use FULL before removing files.**

## Rationale

Measured on the operator's hub on 2026-11-10: the root NVMe took about 290 ms per synced 4 KiB write
under load, a small WAL commit took 44 ms with `FULL` and 5 ms with `NORMAL`, and hubd logged
`context canceled` for `POST /reports` and `GET /session-families` for hours. In WAL mode `NORMAL`
syncs only at checkpoints: a power loss or OS crash can lose recent ordinary commits without
corrupting SQLite, and a hubd crash loses nothing. SQLite integrity does not guarantee consistency
with separately stored files: losing a deletion commit after removing its payload would restore rows
pointing to missing files. Cleanup-authorizing transactions therefore use FULL on the pinned writer
connection before beginning, commit successfully, restore the previous effective mode and release
the connection before file removal or follow-on Store calls. In production the previous mode is
NORMAL; scratch test hooks can set OFF. A failed restoration is surfaced and the connection
discarded. Moving the database does not fix hubd on other slow disks. Postgres is a separate, larger
change.

## Notes

- Writes stay serialized on one connection, so transactions remain serializable, as before.
- Archive, artifact and mount cleanup, including replacement and startup sweeps that perform new
  database writes, must preserve the database/files ordering above. Pure startup sweeps checking
  recovered rows require no new sync. The additional sync cost is retained for destructive cleanup,
  not ordinary report commits.
- Read-pool placement is decided in
  [IDL 0080](0080-serve-hubd-reads-from-separate-operational-and-archive-pools.md).
