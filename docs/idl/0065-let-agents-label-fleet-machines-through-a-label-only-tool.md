# Let agents label Fleet machines through a label-only tool

Status: accepted 2026-11-04; `get_fleet` ruling superseded by
[ADR 0053](../adr/0053-let-mcp-tools-act-on-the-whole-instance-including-topic-creation.md)
2026-11-23

## The Problem

Agents learn a machine's other names while working and should record them, but every Fleet machine
tool in the MCP catalog is blocked because the routes also change SSH endpoints and credentials.

## Options Considered

- Keep Fleet machines operator-only; agents read aliases and never write them.
- Unblock `update_fleet_machine`, which replaces the whole record including endpoint, account,
  credential and host key.
- **Add a label-only route, `PATCH /api/fleet/machines/{machineId}`, that changes aliases and
  description and nothing else, and bind it as an MCP tool at level `allow`.**
- The same tool at level `approval`.

## Rationale

The operator wants agents to record names they learn, the way `rename_node` lets them rename a node
at level `allow`. A label-only route keeps endpoint, account, credential and host key operator-only,
so the blast radius of an allowed tool is a name list and a sentence. Approval would add a hub
round-trip to every recorded name for no security gain over a field that cannot grant access. Under
[ADR 0008](../adr/0008-let-mcp-tools-act-on-the-whole-instance.md) the tool acts on any machine,
shared with the caller's topic or not; the access level is the control.

## Notes

The route keeps the machine's permits and pending requests and answers the new revision only, not
the inventory. The operator's full save keeps them too when only aliases or description change. The
SSH configuration is republished only when a field that reaches SSH changes. The route applies the
uniqueness rule of [IDL 0064](0064-give-fleet-machines-unique-aliases-and-a-description.md) and the
Fleet revision check of [IDL 0007](0007-reload-fleet-inventory-after-unconfirmed-writes.md).
`get_fleet` stays blocked: an agent finds machine ids in `distributed-fleet list --json` and the
current Fleet revision in the answer of `get_topic_fleet`, which already returns it. The catalog
change follows [ADR 0006](../adr/0006-mirror-every-hub-api-change-in-the-mcp-catalog.md).
