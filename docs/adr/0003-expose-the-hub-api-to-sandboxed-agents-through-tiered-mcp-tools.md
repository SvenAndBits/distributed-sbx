# Expose the hub API to sandboxed agents through tiered MCP tools

## Status

accepted 2026-10-19

## Context

Agents reach Distributed only through the session credential's small API (with this feature, also
through a per-topic MCP credential,
[ADR 0010](0010-authenticate-mcp-calls-with-a-topic-credential.md)): name themselves, report, spawn
a child in their own topic, tell or stop a sibling. The operator wants agents to control the
instance — list and create topics, manage sessions, ideas, archives — the way the hub does.

The hub API (`/api/*`, about 210 routes in `hubd/api/api.go`) is the operator's full authority:
"anyone holding the session can do everything, including opening a shell on any node". It reveals
stored secrets, manages GitHub, GitLab, Google and Fleet credentials, mints enrollment tokens and
attach tickets, proxies to every node, and deletes topics and nodes. A sandbox guest is the
least-trusted party, and inside a VM any process can read a neighbour's `DISTRIBUTED_TOKEN`, so what
the agent may do is what a prompt-injected dependency may do. Handing the guest the operator session
(full passthrough) was rejected for that reason.

## Decision

Offer an opt-in "Distributed MCP server" integration for **sandboxed topics only**. hubd refuses it
for host topics.

The MCP surface is the hub API, grouped into tools. Each tool has one access level:

- **Allow** — runs at once. Default for read-only tools and non-critical modifying tools.
- **Needs approval** — the operator approves the call in the hub
  ([ADR 0007](0007-approve-sensitive-mcp-calls-in-the-hub.md)). Default for sensitive modifying
  tools.
- **Blocked** — not offered and refused. Default for critical tools such as secret reveal.

The operator can change any tool's level, critical ones included, on a top-level MCP page (hub
defaults) and per topic (the New topic page and the topic's MCP card). Routes without a tool cannot
be enabled by any setting ([ADR 0006](0006-mirror-every-hub-api-change-in-the-mcp-catalog.md)).

The integration can be enabled at topic creation and later from the topic's MCP card; it reaches
sessions created or resumed afterwards. MCP tools may duplicate existing features; MCP is additive
and can be turned off.

## Consequences

- `ARCHITECTURE.md` changes its stance: the non-goals "a node cannot call the operator API" and "an
  intent cannot choose another node, topic …" gain a scoped MCP exception, and the trust-boundary
  section describes the access levels.
- hubd needs a tool catalog, per-tool access storage and an approval flow.
- Host topics stay on the session API alone.
- What a tool may reach is decided in [ADR 0008](0008-let-mcp-tools-act-on-the-whole-instance.md);
  the path in [ADR 0004](0004-route-mcp-calls-through-the-node-to-a-hubd-tool-router.md); the server
  in [ADR 0005](0005-ship-one-distributed-mcp-binary-for-all-harnesses.md).
- Audit in v1 is a hubd log line per call; a hub-visible call history is roadmap work.
