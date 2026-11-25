# Bound every hop of an MCP call above the approval window

Status: accepted 2026-10-19

## The Problem

A Needs-approval call is held up to 5 minutes, but the node's hub client (`hublink.Control`) times
out after 15 s and harness MCP tool timeouts are not configured.

## Options Considered

- **Give each hop an explicit, named timeout above the approval window: the `distributed-mcp`
  client, the node MCP handler, the node→hubd call on `hublink.Control`'s `transfer` client with a
  named context timeout (as `SuspendCapture` does), and the harness configuration (Claude Code
  `MCP_TOOL_TIMEOUT`; for OpenCode the setting that bounds a tool call, confirmed against OpenCode's
  source in PR B).**
- Return "pending" at once and let the agent poll.

## Rationale

A held call keeps the MCP tool a single request the model understands, and the repository already
has longer clients for long operations (the glue's 5-minute artifact publish). Polling would need a
second tool and teach the model a protocol.

## Notes

Ordinary calls keep short timeouts; only the MCP call path is long. An end-to-end test covers a held
call.

OpenCode 2.0.26 bounds `client.callTool` with the configured server's `timeout.execution` in
milliseconds
([source](https://github.com/anomalyco/opencode/blob/v2.0.26/packages/core/src/mcp/client.ts)). The
node composes this under `mcp.servers.distributed-hub.timeout.execution`.
