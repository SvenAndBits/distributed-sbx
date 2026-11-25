# Pre-allow distributed-mcp tools in the harness

## Status

accepted 2026-10-19; superseded in part by
[ADR 0057](0057-replace-agent-sessions-with-topic-scoped-operator-terminals.md) 2026-11-24: the
pre-allow in the composed harness launch

## Context

Harnesses ask their user before running an MCP tool. hubd already decides every `distributed-hub`
call by access level and approval ([ADR 0007](0007-approve-sensitive-mcp-calls-in-the-hub.md)). Two
prompts for one call — harness, then hub — would be noise, and a harness prompt cannot see the hub's
level.

## Decision

The node pre-allows the whole `distributed-hub` server in the composed harness launch, as it does
the glue's rename and artifact tools: a server-level `mcp__distributed-hub` permission for Claude
Code, and a permission entry for the server's tools in OpenCode's composed configuration. The tool
set changes per topic, so the rule names the server, not individual tools. hubd's access level is
the only gate. Leaving the harness prompts on was rejected: every call would be confirmed twice,
once in the terminal without the hub's level.

OpenCode exposes this server's tools directly (`codemode: false`), so an unrelated `execute`
permission cannot add a second gate before the server's tool permissions.

## Consequences

- Harness-level permission settings of the operator do not apply to `distributed-hub` tools.
- Builds on [ADR 0005](0005-ship-one-distributed-mcp-binary-for-all-harnesses.md).
