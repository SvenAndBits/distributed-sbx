# OpenCode V2 credentials

This package is the SQLite foundation for host brokerage and guest sentinel seeding. Consumers
supply the local database path owned by the connected OpenCode server. The package does not resolve
service accounts, configure clients, start servers or schedule refreshes. There is no `auth.json`
access.

## Pinned contract

Baseline: OpenCode **2.2.6**, source/build `dc2ffcf8bf26f9e669b6aa22b95f50e12be15e06` in
[anomalyco/opencode](https://github.com/anomalyco/opencode/tree/dc2ffcf8bf26f9e669b6aa22b95f50e12be15e06).

Source files inspected at that commit:

- `packages/core/src/credential/sql.ts`: table columns and nullable legacy fields.
- `packages/core/src/credential.ts`: create, activation, label defaults and ordering.
- `packages/core/src/database/schema.sql.ts`: Unix millisecond creation/update timestamps, updated
  by the writer rather than a database trigger.
- `packages/core/src/database/migration/20260611192811_lush_chimera.ts`: the table DDL reproduced in
  `testdata/credential.sql`. This fixture is upstream SQL, not an adapter-generated schema.
- `packages/schema/src/credential.ts` and `form.ts`: OAuth, key and external tagged value shapes,
  account metadata and key configuration answers.
- `packages/schema/src/identifier.ts`: ascending native ID encoding. `ReserveID` emits the same
  `cred_` + 12 hexadecimal time/counter characters + 14 random base62 characters. IDs are randomized
  across processes; this adapter does not reproduce OpenCode's process-local counter.

The adapter requires the pinned table definition, including its column types, nullability, primary
key, implicit binary collations and default conflict policies. SQL whitespace, keyword case and
identifier quoting may differ; added collations, conflict policies, constraints and table options
are refused. It validates existing rows and refuses unknown credential triggers. It does not require
unrelated OpenCode tables or interpret its migration journal. It neither initializes nor migrates
native storage. An unsupported table or malformed value fails before the transaction writes. Reads
recheck the table definition, and every mutation revalidates it inside the write transaction.
Identity/value predicates explicitly use `COLLATE BINARY`; inserts explicitly use `OR ABORT`.

`active DESC, time_created DESC, id DESC` matches native selection: true precedes false, false
precedes null, then newer creation and descending ID break ties. Legacy null flags are preserved on
reads and host token updates. Rows without an integration can exist but are not selected by an
integration-bound read.

## API

- `Open(ctx, path, ReadOnly|ReadWrite)` opens an **existing local file**, with no create mode. Both
  host and guest use this entrypoint. The installed guest runtime must initialize its own database
  before `Open`; guest bootstrap must not copy this test fixture into production.
- `Active(ctx, integration)` selects the native active row. Preparation records its ID.
- `Bound(ctx, id, integration)` reads that specific account. It returns `ErrNotFound` rather than
  redirecting a topic after selection changes or account deletion.
- `ParseValue(raw)`, `Value.Raw()`, `Value.OAuth()` expose validated raw JSON and the native OAuth
  method, access/refresh tokens, expiry and metadata. OAuth expiry is a nonnegative Unix millisecond
  integer. Key and external credentials are accepted without inventing OAuth fields.
- `Value.WithTokens(access, refresh, expires)` retains method, metadata and unknown value fields.
- `CompareAndSwapValue(ctx, snapshot, nextValue)` compares ID, integration, exact raw value,
  creation time and update time in a short writer transaction. Only `value` and `time_updated`
  change. The timestamp advances even for a same-millisecond update. A raw replacement is explicit;
  use `WithTokens` for refreshes that must retain all account metadata. Concurrent native label or
  selection changes are preserved; native timestamp changes cause a conflict.
- `ReserveID()` reserves an ID for persisted first-login bindings. `Create` accepts that ID or
  generates one, defaults the label to `default`, and leaves connector/method columns null. Its
  `Activate: false` keeps a current account selected, pinning an implicit legacy selection before
  insertion. The first credential is selected regardless. `Activate: true` uses native selection
  semantics within the integration. Duplicate reservations return `ErrConflict` and roll back
  selection changes.
- `SeedGuest(ctx, input)` requires a stable ID and **caller-supplied sentinels**. It inserts or
  updates that guest row and selects it transactionally, clearing competing flags only in its
  integration. Reseeding retains its label, creation time and unrelated columns. Other guest rows
  retain their values; changed active flags receive native update timestamps. An ID already owned by
  another integration returns `ErrConflict`. This method is for guest placement only.

`ErrShape`, `ErrSchema`, `ErrNotFound`, `ErrConflict` and `ErrBusy` support `errors.Is`. SQLite
contention is bounded by `BusyTimeout` (two seconds). Write transactions reserve the writer before
reading; there is no retry loop. Broker lease serialization is still required, and SQLite CAS does
not serialize native HTTP refresh calls. A conflict/busy result after token exchange must not
trigger blind replay of a potentially consumed refresh token.

The credential/value/OAuth/create structs redact `fmt` string and Go-syntax representations. Errors
report operations and SQLite numeric codes, never driver text, raw JSON or tokens. Explicit `Raw()`,
token fields and metadata remain secrets and must not be logged by consumers.

## Verification boundary

`go test -race ./daemon/opencodecredentials` uses temporary real SQLite files and the upstream SQL
fixture. It verifies native null ordering, binding, first login, reservation rollback, metadata
retention, mutation masks, timestamps, concurrent CAS, deletion/recreation, guest reselection,
read-only access, bounded contention, missing/corrupt stores and unsupported schema refusal. Policy
regressions use tables with identical `table_info` output but altered collations or conflict rules,
and assert that every row field and the schema remain unchanged after refusal.

Native runtime acceptance belongs to the parent V2 integration suite, which supplies the pinned
installed binary and isolated HOME/XDG paths. It must prove that the connected server's resolver and
provider plugin see externally created and updated rows, and establish any targeted notification
requirement. These SQLite tests do not claim native cache visibility or runtime initialization
coverage. The storage helper never starts or manages a native server.
