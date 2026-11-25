# Migrations and preserved state

## hubd's database

- Holds the linked account, the enrolled fleet and archived topics.
- `hubd/store/migrations.go`, counted by `PRAGMA user_version`. Migration 1 is the baseline: it
  creates the whole schema and marks the file with `PRAGMA application_id`
  ([IDL 0104](../docs/idl/0104-squash-the-hubd-schema-to-one-baseline-migration.md)). Later steps
  append to the list and are never edited; a wrong migration is fixed by the next one.
- hubd refuses a database from a newer hubd, and a database an earlier build wrote (a version
  without the `DSBX` application id, or tables at version 0): there is no upgrade path from those
  schemas, and the hub needs a fresh database.
- A migration that deletes operator data is documented in an `upgrading` change file and agreed with
  the operator before merge.
- Every table and column of the schema has a reader or writer in `hubd/store`;
  `TestEveryBaselineTableAndColumnIsNamedByTheCode` checks the names.

## The node

- No `state.json`; topic state lives in hubd.
- `credentials.json` stores the node identity. Reject only newer credential formats;
  `distributed-node reset` deletes the file. A credential-version bump requires every node to
  re-enrol. Discuss that consequence with the operator and document it in the change file.

## Managed Docker volumes

- Volume disks and node-held ownership manifests are preserved operator data. A manifest records
  identity and custody, never desired state; hubd stays the only database.
- A manifest-format change needs an explicit forward migration and real old-format fixtures.
- Retain the whole store: data, metadata database, driver options, labels, named and anonymous
  identities, ownership and permissions, Buildx cache volumes; retention follows the volume.
  External, plugin or bind-backed metadata is retained; the external data is not backed up.
- Working disks are reclaimable only after confirmed VM shutdown and attachment release. Restart and
  Docker off/on retain them. Stop and Archive retain the root disk and volumes. Destroy & recreate
  retains volumes across environment generations. Only explicit Docker-data deletion or topic
  deletion deletes the store. A stale generation or operation cannot remove an artifact adopted by
  newer custody.
- Never replace an unsupported, corrupt or missing artifact with an empty one. Unexplained absence
  is data loss and fails.
- To grow preserved storage, verify the replacement and keep the old artifact recoverable until
  atomic publication. Do not shrink it or resize the only copy in place. Persist the purge
  acknowledgment before provisioning empty storage.

## What the doctor migrates

- Hubd applies schema migrations. The doctor backs up the database before every hub update and does
  not modify its schema.
- For installed-machine changes outside the schema (renamed environment keys, relocated service
  units, changed default paths, re-enrolment), decide with the operator whether the doctor applies
  the migration or the operator performs manual steps. For doctor migrations, use the change type
  that describes the observable behavior. Document manual steps in an `upgrading` change file.
- A doctor migration has a stable ID, precondition, printed preview, apply step and verification.
  Implement it as a `check` finding with a `Repair` (`doctor/doctor.go`). Add a dedicated verb only
  when execution must be sequential or precede daemon startup. Filesystem and configuration
  migrations must converge when rerun. Announce any required node re-enrolment before changing its
  identity.
- No guest conversion: only the latest base image and derivatives are supported. The operator
  exports and recreates; the doctor never converts or destroys a guest.
