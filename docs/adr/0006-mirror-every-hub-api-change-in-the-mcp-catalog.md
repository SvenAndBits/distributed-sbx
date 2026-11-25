# Mirror every hub API change in the MCP catalog

## Status

accepted 2026-10-19

## Context

The MCP tools are bindings and adapters over operator routes
([ADR 0004](0004-route-mcp-calls-through-the-node-to-a-hubd-tool-router.md)). Routes are added,
renamed and removed regularly; a catalog that drifts either breaks tools or silently leaves new
capabilities out. Some routes must never become tools, because no access level makes them safe for
an agent:

- routes that change MCP settings, and every approval or decision route — MCP approvals, Fleet
  requests (`/api/fleet/requests/{id}/decision`), browser requests
  (`/api/browser-requests/{id}/handled`) — or an agent could approve itself;
- shell and process access: attach tickets and WebSockets, `POST /api/sessions/{id}/terminals`,
  `/api/nodes/{id}/harness-setup-runs`;
- the generic node proxy `/api/nodes/{id}/{path...}`, which reaches every node's hub-authenticated
  API;
- chunked uploads and `/api/auth`;
- binary or streaming responses with no bounded text form (bundles, exports, raw content);
- UI plumbing with no agent use (node icons, canvas camera, device-flow polling), when the operator
  agrees.

## Decision

- Every operator route is either bound by a catalog tool (directly or through an adapter) or listed
  in a `notExposed` table in hubd with its reason. A test enumerates the operator routes and fails
  on any route in neither.
- Any change to the REST API updates the MCP catalog in the same change.
- A new tool, a removed tool, and every tool's default access level are agreed with the operator
  before merging.
- `AGENTS.md` carries the rule.

## Consequences

- Route changes cost one more edit and, for new capabilities, an operator decision.
- The operator routes must be enumerable
  ([IDL 0013](../idl/0013-register-operator-routes-in-a-route-table.md)).
- `notExposed` routes cannot be enabled by any access setting.
