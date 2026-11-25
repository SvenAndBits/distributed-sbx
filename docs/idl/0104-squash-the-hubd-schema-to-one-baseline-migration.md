# Squash the hubd schema to one baseline migration

Status: accepted 2026-11-24

## The Problem

`hubd/store/migrations.go` carries every schema step of Distributed up to 8.17.0, with Go-half
migrations and an upgrade test from a released schema, and many of its tables and columns belong to
features this edition removes.

## Options Considered

- Keep the parent's steps and append steps that drop the removed tables and columns, as the
  append-only migration rule requires for an installed hub.
- **Replace the steps with one baseline that creates the final schema without the removed tables and
  columns.**

## Rationale

The edition supports clean installs only
([ADR 0054](../adr/0054-carve-the-sandbox-only-edition-out-of-distributed-8-17-0-as-an-independent-repository.md)),
so no installed database runs the parent's steps. A baseline states the schema once and drops the
migration code and fixtures that exist only to upgrade parent databases.

## Notes

- A fresh database reads `user_version` 1 after the baseline.
- The Go-half migrations, `migration_*.go`, `relay_host_migration.go`,
  `testdata/release-schema-32.db` and `release_upgrade_test.go` are deleted.
- The migration list mechanism stays. Later steps append to it, and the append-only rule applies
  from the baseline on.
- Removal work before the squash stops reading and writing removed tables and leaves `migrations.go`
  unchanged; the baseline drops them.
- The baseline names the topic filing column `stopped` and omits `park_note`
  ([IDL 0106](0106-replace-park-with-stop-and-restart-the-environment-on-start.md)).
