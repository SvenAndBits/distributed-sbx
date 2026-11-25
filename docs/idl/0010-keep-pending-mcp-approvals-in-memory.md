# Keep pending MCP approvals in memory

Status: accepted 2026-10-19

## The Problem

Where hubd keeps an MCP call that waits for the operator's approval, and how the hub learns of it.

## Options Considered

- **In memory, next to the held-open request, served by its own polled route (`GET
  /api/mcp/approvals`), as the hub polls Fleet requests.**
- A database table of pending approvals.
- In memory, delivered inside `GET /api/overview`.

## Rationale

A pending approval is only meaningful while its request is open, and a hubd restart closes that
request anyway, so a table would add rows and cleanup for state that cannot outlive the process. The
overview is read from one SQLite snapshot; mixing in-memory state into it would break that. A
dedicated route follows the Fleet request screens the approval UI reuses. Lasting decisions
("Always") are stored as topic overrides
([IDL 0009](0009-resolve-mcp-tool-access-from-topic-hub-and-catalog-defaults.md)).

## Notes

See [ADR 0007](../adr/0007-approve-sensitive-mcp-calls-in-the-hub.md). The per-topic cap is a named
constant. An entry is removed when its held request's context ends (harness cancel, tunnel drop), so
a late decision runs nothing.
