# Approve sensitive MCP calls in the hub

## Status

superseded by [ADR 0016](0016-redact-credential-fields-in-pending-mcp-approvals.md) 2026-10-22

## Context

A Needs-approval tool must wait for the operator. In Distributed that decision belongs to the hub,
not the harness: the operator decides what an agent may do to the instance, across sessions and
harnesses, and hubd enforces it
([ADR 0003](0003-expose-the-hub-api-to-sandboxed-agents-through-tiered-mcp-tools.md)). Fleet SSH
already has an approval flow with a hub UI. Leaving the decision to the harness's own permission
prompt was rejected: it is per harness, cannot see the hub's levels, and is answered in the agent's
terminal rather than by the operator in the hub. The MCP integration is global by design, so a
choice named "Topic" would suggest a scope it does not have.

## Decision

- A Needs-approval call is held open in hubd until the operator decides or it expires after 5
  minutes.
- The operator chooses:
  - **Once** — run this call.
  - **Always** — run this call and set the tool to Allow for the calling topic. It is the same
    setting as the tool's toggle on the topic's MCP card, applies to every target, and can be
    changed back there.
  - **Deny** — refuse this call.
- Expiry and Deny return a tool error the model can read.
- The review shows the tool, the calling topic (and session when known), the raw arguments, and the
  resolved target with its placement.
- The UI reuses the Fleet SSH approval UI and UX. Pending approvals are served by their own polled
  route, as Fleet requests are, and appear on the MCP page and the topic's MCP card.
- Pending approvals per topic are capped, so an agent cannot flood the operator.
- A pending approval ends with its held request: when the harness cancels the call or the tunnel
  drops, the entry is removed and a later decision runs nothing.

## Consequences

- An agent waits up to 5 minutes on a Needs-approval call; every hop must allow that
  ([IDL 0014](../idl/0014-bound-every-hop-of-an-mcp-call-above-the-approval-window.md)).
- A hubd restart drops pending approvals; the waiting call fails
  ([IDL 0010](../idl/0010-keep-pending-mcp-approvals-in-memory.md)).
- "Always" is visible and revocable as an ordinary topic override.
