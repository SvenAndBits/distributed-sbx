# Let MCP tools act on the whole instance, topic creation included

## Status

accepted 2026-11-23, supersedes [ADR 0008](0008-let-mcp-tools-act-on-the-whole-instance.md)

## Context

[ADR 0008](0008-let-mcp-tools-act-on-the-whole-instance.md) let MCP tools act on the whole instance,
with the access level as the only control, and made one exception: `create_topic` always created a
sandboxed topic. Its adapter dropped the Vault, Fleet, MCP and MCP override fields of `POST
/api/topics`. An agent could not create a topic with the GCP integration, shared machines or hub
tools that the operator's New topic dialog can set. Setting those afterwards needed
`set_topic_vault` and `set_topic_fleet`, which are Blocked by default, and could not turn on MCP at
all, because MCP settings are not tools.

The dialog builds the Vault selection from a node sandbox probe, which reports the profiles,
registries and secrets a project offers. That probe ran through the generic node proxy, which is not
a tool, so an agent could not see what it could request.

hubd stored a Vault selection as sent and checked only its shape; only the operator's dialog sent
selections.

## Decision

- A tool may act on any topic, session, node or project, host topics included. There is no per-topic
  scope check and no placement check on targets; the access level is the control. A tool that names
  no topic acts on the caller's own topic. This part of ADR 0008 stands unchanged.
- `create_topic` binds `POST /api/topics` as it is, like every other tool. The adapter is removed.
  An agent can set placement (host or sandboxed), Vault, Fleet, MCP and MCP overrides, and every
  other field the New topic dialog sends. The handler's own validation applies to agents and the
  dialog alike.
- No extra gate applies to calls that request grants. `create_topic` stays at Needs approval by
  default; the approval shows the full request.
- Vault selections are checked against the project's composed configuration for every caller, as
  recorded in [IDL 0101](../idl/0101-check-vault-selections-against-the-composed-configuration.md),
  so agents can request only what that configuration declares.
- `probe_sandbox` exposes the sandbox probe as a tool, default Allow, so an agent can build the same
  Vault selection the dialog builds.
- Default levels change: `set_topic_vault` and `set_topic_fleet` to Needs approval, `get_fleet` to
  Allow. This reverses the "`get_fleet` stays blocked" ruling in
  [IDL 0065](../idl/0065-let-agents-label-fleet-machines-through-a-label-only-tool.md); the rest of
  that record stands. Other defaults stay as approved in the catalog review; any level can be
  changed.

Alternatives considered:

- Scope every tool to the caller's topic, like the session API. Rejected in ADR 0008 and still
  rejected: the operator wants agents to control the instance.
- Keep forcing sandbox placement and allow only grants. Rejected: the operator wants agents to set
  every topic option.
- Always require approval for a creation that requests grants, even when the operator sets the tool
  to Allow. Rejected: it would be a restriction outside the access level.
- Let agents name profiles and have hubd resolve them into a selection. Rejected: it adds a second
  request shape; the probe already answers the question the dialog asks.

## Consequences

- With `create_topic` at Allow, an agent can create host topics and topics with GCP credentials,
  Fleet machines and hub tools without asking. The operator sets the level with that in mind.
- An agent can give a new topic MCP overrides that raise tool levels in that topic. The approval of
  `create_topic` is where the operator sees them.
- With `probe_sandbox` at Allow, an agent can make a node clone any hub project without asking.
- With `get_fleet` at Allow, agents can read the whole Fleet inventory (labels and hosts, no private
  keys).
- No adapter remains beside the catalog; every tool binds its operator route as it is
  ([ADR 0006](0006-mirror-every-hub-api-change-in-the-mcp-catalog.md)).
- The sandbox probe moves from a special case in the generic node proxy to its own hubd route.
- Builds on [ADR 0003](0003-expose-the-hub-api-to-sandboxed-agents-through-tiered-mcp-tools.md).
