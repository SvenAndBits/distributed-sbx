# Share the stdio MCP loop between the glue and distributed-mcp

Status: accepted 2026-10-19

## The Problem

`distributed-mcp` needs the same stdio JSON-RPC handling (handshake, `tools/list`, `tools/call`,
error codes) that `daemon/cmd/distributed-claude/mcp.go` implements.

## Options Considered

- **Move the loop into a small shared Go package; each binary supplies its tool list and call
  function.**
- Copy the loop into the new binary.
- Use a third-party MCP SDK.

## Rationale

There is now a second caller, which is when AGENTS.md allows an abstraction. The loop is under 200
lines, so a dependency is not justified.

## Notes

See [ADR 0005](../adr/0005-ship-one-distributed-mcp-binary-for-all-harnesses.md).
