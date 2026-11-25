# Let MCP tools act on the whole instance

## Status

superseded by [ADR 0053](0053-let-mcp-tools-act-on-the-whole-instance-including-topic-creation.md)
2026-11-23

## Context

The session API scopes every route to the caller's topic. The operator wants the MCP integration to
expose the whole Distributed instance: any topic, session, node or project. The MCP server runs only
in a sandbox, isolated from the host and from other topics, and the operator controls every tool
through its access level. `POST /api/topics` carries placement, Fleet and Vault grants and (with
this feature) MCP settings.

## Decision

- A tool may act on any topic, session, node or project, host topics included. There is no per-topic
  scope check and no placement check on targets; the access level is the control. A tool that names
  no topic acts on the caller's own topic. Scoping every tool to the caller's topic, like the
  session API, was rejected: the operator wants agents to control the instance.
- One operator ruling narrows a single tool: `create_topic` creates a **sandboxed** topic, with no
  Fleet or Vault grants and with the MCP server **off**. Its adapter drops those fields. Every other
  tool binds its operator route as it is.
- Default levels are set in the catalog review the operator approved; any level can be changed.

## Consequences

- An agent with Allow tools can affect any topic, host topics included; the operator sets levels
  with that in mind.
- Agent-created topics start without hub control, Fleet or Vault; other tools can grant those when
  their level allows.
- The `create_topic` adapter is code beside the catalog and must be kept in step with its route
  ([ADR 0006](0006-mirror-every-hub-api-change-in-the-mcp-catalog.md)).
- Builds on [ADR 0003](0003-expose-the-hub-api-to-sandboxed-agents-through-tiered-mcp-tools.md).
