# Ship one distributed-mcp binary for all harnesses

## Status

accepted 2026-10-19; superseded in part by
[ADR 0057](0057-replace-agent-sessions-with-topic-scoped-operator-terminals.md) 2026-11-24: the
launch-time registration of `distributed-hub`

## Context

`distributed-claude mcp` already serves `rename_session` and `artifact` to Claude Code under the
server name `distributed`; OpenCode gets the same functions as plugin tools. Both are harness glue:
they connect one harness to Distributed. The hub tools are a different use case — controlling the
instance — and are the same for every harness. MCP is a standard that both Claude Code and OpenCode
load as a local stdio server.

## Decision

Add a new binary, `distributed-mcp` (`daemon/cmd/distributed-mcp`), shipped on the guest layer as
`/opt/distributed/bin/distributed-mcp` (`vm.LayerMCP`). It is a stdio MCP server that forwards
`tools/list` and `tools/call` to the node's MCP routes and knows no tools itself. The node registers
it as the MCP server **`distributed-hub`** for every harness of an enabled sandboxed session:

- Claude Code: a second server in the composed `--mcp-config`.
- OpenCode: an `mcp.servers.distributed-hub` entry (`type: local`, `timeout.execution`) in an
  `OPENCODE_CONFIG_CONTENT` the node composes per launch, merged with the operator's own value. If
  OpenCode's shared service does not read it from the launch that starts it, the entry goes into the
  guest's global `opencode.json`, which the node already writes for the plugin declaration. The
  entry holds no secret; the credential comes from the guest environment.

`distributed-claude` keeps its own server unchanged. A new verb on `distributed-claude` was
rejected: that binary is Claude Code glue, and the hub tools are the same for every harness.

## Consequences

- One implementation serves every harness; a new harness needs only registration.
- Tool names appear as `mcp__distributed-hub__<tool>` in Claude Code and `distributed-hub_<tool>` in
  OpenCode, and must stay within both harnesses' name limits.
- The stdio JSON-RPC loop gets a second caller and moves into a shared package
  ([IDL 0012](../idl/0012-share-the-stdio-mcp-loop-between-glue-and-distributed-mcp.md)).
- OpenCode's per-launch configuration becomes node-composed, not only rewritten.
- OpenCode V2 starts the server once in its shared service; the topic credential
  ([ADR 0010](0010-authenticate-mcp-calls-with-a-topic-credential.md)) makes that work. A topic
  enabled after the service started gets the server when the service restarts.
- The binary needs a new layer path and changes to the guest image build, its verification and the
  tests that enumerate layer binaries, for every sandbox architecture.
- Pre-allowing the tools is decided in
  [ADR 0009](0009-pre-allow-distributed-mcp-tools-in-the-harness.md).
