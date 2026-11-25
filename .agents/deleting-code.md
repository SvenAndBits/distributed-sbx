# Code deletion and guards

- Migrations can rely on the schema established by previous migrations. Do not use `IF NOT EXISTS`
  for a table that cannot already exist or handle states excluded by that schema. Migration 1, the
  baseline, runs only on an empty database.
- Guards must document the data or caller they protect, for example a persisted row written before a
  later migration added a column.
- Remove the old reader in the same PR as a completed data migration. Incremental migration still
  requires the reader: `daemon/hublink/credentials.go` rejects only `c.Version > CredentialsVersion`
  and rewrites files only when the credential or node ID changes. Files without `Version` can still
  exist; changing the condition to `!=` would reject them.
- Add a comment at each retained compatibility path describing the cases it handles, why the
  replacement does not handle them, and the condition for removing it.

## Cross-component references

Search the whole repository before deciding code is unused. These examples have callers outside
their immediate package:

- `logger == nil` in `tunnel/` — `hubd/nodes/enroll.go`, `hubd/nodes/reaper.go` and
  `daemon/hublink/link.go` pass the raw field.
- `l.cancel` in the tunnel — enrollment paths close a listener that never served.
- `run == nil` in `setup/` — a test seam whose production value is nil.
- The guest OpenCode login plugin in `daemon/sandbox/opencodelogin` — distributed in node packages
  and installed by `vm.RefreshGuestHarness`.
- `hubd/auth/origins.go`'s desktop origin — the Electron shell.
- The daemons' startup lines — parsed by `web/e2e/hubd.ts` and grepped by CI.
- `hubd/api` fields — mirrored manually in `web/src/api/types.ts`. When deleting a field, identify
  its counterpart and line in `web/src/api/types.ts`. `protocol/` has a golden test; `hubd/api` does
  not.
