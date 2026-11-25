# Authenticate MCP calls with a topic credential

## Status

accepted 2026-10-19

## Context

Agent calls to the node authenticate with the calling session's `DISTRIBUTED_TOKEN`, which the node
revokes when the session ends. OpenCode V2 starts MCP servers once in its shared service, not per
session, so a `distributed-mcp` started there would hold the token of whichever session started it:
every MCP call would fail once that session ended, and approvals and logs would name the wrong
session. MCP access is topic-wide anyway: the integration is enabled per sandboxed topic, levels
resolve per topic, and inside a VM the trust boundary is the topic.

## Decision

The node mints one MCP credential per sandboxed topic when it prepares the topic's VM, and clears it
when the VM stops or is replaced — the pattern of the per-topic Vault bearer (`sandboxPrep`,
`daemon/node/vault.go`). It reaches the guest through the guest environment (`vm.GuestEnv`,
`DISTRIBUTED_MCP_TOKEN`), never through argv or the MCP server configuration, and `distributed-mcp`
inherits it from the harness. The node's MCP routes on the guest listener accept only this
credential, compared in constant time, resolve it to the topic, and forward the call naming the
topic. Every sandboxed VM gets one, so enabling the integration needs no restart for the credential
(OpenCode registers the server when its shared service restarts); hubd checks at every call that the
topic is sandboxed and enabled. Where the harness starts the server per session (Claude Code), the
node also passes the session id, which is not secret; it comes from the guest and hubd shows it as
information only.

Keeping the per-session token was rejected: it breaks with OpenCode's shared service and would need
a per-harness workaround.

## Consequences

- One mechanism serves every harness; no OpenCode proof gate is needed before wiring.
- Approvals, the per-caller cap and the log are keyed by topic; the session is shown when known.
- The node's MCP routes are a third credential kind beside the hub's and the session's, documented
  in `api.node.yaml`.
- The generated SDK exposes the MCP routes; the session-focused public wrapper does not, because its
  session credential cannot authorize them. MCP clients use the topic bearer instead.
- Any process in the VM can read the credential, as it can a session token; the access levels are
  the control.
- Replaces the session-credential design in
  [ADR 0004](0004-route-mcp-calls-through-the-node-to-a-hubd-tool-router.md) and
  [ADR 0005](0005-ship-one-distributed-mcp-binary-for-all-harnesses.md), both edited before merge.
