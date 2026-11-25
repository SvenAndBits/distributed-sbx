# Initialize guest OpenCode stores through the global info command

Status: accepted 2026-11-06

## The Problem

Sandbox preparation uses the pinned OpenCode CLI to create or migrate its native database before
seeding credentials. OpenCode 2.2.5's `auth list --standalone` first requests `/api/model/default`.
That request boots location services and waits for plugin activation, even with isolated empty
configuration. Its five-second activation deadline can fail after database bootstrap has completed.
Empty configuration excludes configured packages, not OpenCode's built-in plugin generation.

## Options Considered

- Keep `auth list`, coupling database initialization to location plugin activation.
- **Run `opencode api get /api/info --standalone`, a supported global server command.**
- Create the database or add activation polling in Distributed, duplicating harness mechanisms.

## Rationale

The standalone CLI reports its endpoint only after the server has built its application services,
including the database. The global info endpoint does not create a Location or await its plugins.
This uses OpenCode's existing startup lifecycle and CLI without a custom handshake or schema copy,
following [ADR 0026](../adr/0026-delegate-opencode-plugin-and-store-management-to-opencode.md).

## Notes

Store initialization retains its isolated configuration, database override and bounded, redacted
command diagnostics. OpenCode remains responsible for migrations and preserves existing rows. Only
sandbox guests use this initializer; host stores remain operator-initialized. Native tests require
completed database bootstrap without location startup and check existing-row preservation.
