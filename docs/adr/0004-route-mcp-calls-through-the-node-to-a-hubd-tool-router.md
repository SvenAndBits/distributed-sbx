# Route MCP calls through the node to a hubd tool router

## Status

accepted 2026-10-19

## Context

A guest reaches only the node's session-only listener; the node reaches hubd over its tunnel. The
operator API sits behind `Sessions.Gate` and the operator's cookie or bearer, which must not reach a
node or a guest. MCP access needs its own control — per-tool levels, approvals, an audit log — that
the operator gate does not have, and hubd must stay the single authority for it. Reimplementing the
operator handlers for MCP would duplicate about 210 routes.

## Decision

Add a dedicated MCP route that ships the call:

```
harness ─stdio─▶ distributed-mcp (guest) ─▶ node: GET /mcp/tools, POST /mcp/calls
        ─tunnel─▶ hubd node-facing /mcp/… ─▶ catalog + access check ─▶ the original /api handler
```

- The node forwards only. It authenticates the topic's MCP credential
  ([ADR 0010](0010-authenticate-mcp-calls-with-a-topic-credential.md)), attaches the calling topic
  and sends the request over its tunnel. It interprets no tool.
- hubd is the request router. It checks that the topic belongs to the reporting node, is sandboxed
  and has the integration enabled, checks the tool's access level, runs the approval flow when
  needed, and dispatches.
- Most tools are a binding to one operator route (method, path template, how arguments fill path,
  query and body). hubd builds an internal `http.Request` and serves it with the inner operator
  handler — the one `Sessions.Gate` wraps, which needs no principal. After a non-GET call it wakes
  Fleet rechecks, as the outer handler does. Tools that need more go through adapters
  ([ADR 0008](0008-let-mcp-tools-act-on-the-whole-instance.md)).
- The tool list (`tools/list`) is served by hubd too, so the catalog lives in one place.
- Every hop of a call is bounded above the approval window
  ([IDL 0014](../idl/0014-bound-every-hop-of-an-mcp-call-above-the-approval-window.md)).

## Consequences

- MCP access control is separate from the operator login and fully owned by hubd.
- The operator routes move into a route table
  ([IDL 0013](../idl/0013-register-operator-routes-in-a-route-table.md)), so dispatch and the
  coverage test can reach them.
- Operator handlers serve two callers. Behaviour changes to a handler reach MCP automatically; route
  and shape changes must be mirrored
  ([ADR 0006](0006-mirror-every-hub-api-change-in-the-mcp-catalog.md)).
- The node gains two MCP routes on its guest listener (`api.node.yaml`, SDK regenerated); hubd gains
  two node-facing routes in its `Reports()` handler.
- hubd logs every MCP call with topic, session when known, tool, access level and result.
