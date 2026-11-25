# Register operator routes in a route table

Status: accepted 2026-10-19

## The Problem

MCP dispatch and the coverage test
([ADR 0006](../adr/0006-mirror-every-hub-api-change-in-the-mcp-catalog.md)) need the operator routes
as data, but they are registered one by one on a local `http.ServeMux` in `Handler()`
(`hubd/api/api.go`), which cannot list its routes.

## Options Considered

- **Register the operator routes from a table (pattern, handler), as the node registers
  `sessionRoutes` in `daemon/httpapi`; the inner mux is built from it and exposed to MCP dispatch.**
- Parse `api.go` in the test.
- Keep a second, hand-written list of routes for the test.

## Rationale

A table is the single source the mux, the dispatcher and the test all read, so nothing can drift. It
follows an existing pattern in the repository. Parsing source or keeping a second list would each
drift silently.

## Notes

Loop-registered routes (storage actions) and the node proxy are table entries too. MCP dispatch uses
the inner handler, past `Sessions.Gate`, and calls `WakeFleetRequests` after non-GET calls as the
outer handler does.
