# Replace agent sessions with topic-scoped operator terminals

## Status

accepted 2026-11-24, supersedes in part
[ADR 0005](0005-ship-one-distributed-mcp-binary-for-all-harnesses.md),
[ADR 0009](0009-pre-allow-distributed-mcp-tools-in-the-harness.md) and
[IDL 0093](../idl/0093-generate-vault-terraform-in-hubd-from-the-composed-config.md); superseded in
part by [IDL 0113](../idl/0113-tell-claude-code-about-the-sandbox-through-settings-hooks.md)
2026-11-30: for Claude Code, that hand-started agents get no injected Vault or Fleet instructions

## Context

In Distributed 8.17.0 work in a topic happens in agent sessions: the node launches Claude Code or
OpenCode, hubd keeps a session row, and each session process receives a session bearer
(`DISTRIBUTED_TOKEN`). The operator's scope for this edition excludes sessions. People work in a
sandbox through shell terminals in the app and start agents by hand in a shell.

Several kept features depend on a session today:

- Terminals open beside a session. hubd answers 409 without a live session row, and the node takes
  the directory, generation and guest environment from the session.
- `distributed-fleet list`, `distributed-vault generate-terraform` and `distributed-browser`
  authenticate with the session bearer. `distributed-mcp`, the Vault token routes and the SSH and
  Fleet agents already use topic credentials
  ([ADR 0010](0010-authenticate-mcp-calls-with-a-topic-credential.md)).
- The hub MCP server `distributed-hub` and its pre-allow are registered with Claude Code and
  OpenCode only inside a composed harness launch
  ([ADR 0005](0005-ship-one-distributed-mcp-binary-for-all-harnesses.md),
  [ADR 0009](0009-pre-allow-distributed-mcp-tools-in-the-harness.md)).
- `distributed-claude vault-context` and `fleet-context` inject Vault and Fleet instructions into a
  harness at launch.

[IDL 0093](../idl/0093-generate-vault-terraform-in-hubd-from-the-composed-config.md) rejected the
topic's Vault bearer for Terraform generation because host topics would hand cloud-token minting to
unconfined processes. Every topic in this edition runs in a sandbox
([ADR 0056](0056-run-every-topic-in-a-sandbox.md)), and every sandbox terminal carries the Vault
bearer (`DISTRIBUTED_VAULT_TOKEN`).

## Decision

- hubd keeps no session rows, and the node issues no session credential.
- Terminals belong to a topic. The operator opens, lists and closes them per topic; the node reads
  generation, checkout and guest environment from the topic's preparation. Stop, restart, destroy &
  recreate and forget end every terminal of the topic.
- Terminals, Fleet list, Vault Terraform generation and browser requests authenticate with the
  topic's Vault bearer. Browser requests are attributed to the topic.
- When a topic has MCP enabled, the node registers the `distributed-hub` server and its pre-allow in
  the guest-wide harness configuration at preparation and restart, not at harness launch
  ([IDL 0102](../idl/0102-write-the-hub-mcp-server-and-its-permissions-into-guest-wide-harness-configuration.md)).
- Hand-started agents get no injected Vault or Fleet instructions.

This supersedes the launch-time registration of `distributed-hub` in ADR 0005, the launch-time
pre-allow in ADR 0009, and IDL 0093's requirement of a session and `DISTRIBUTED_TOKEN` for
generation. hubd still composes and renders the Terraform as IDL 0093 decides.

## Consequences

- Sessions and everything attached to them go: harness launch and resume, attention, titles, labels,
  tags, phases, spawn, import, the session API and CLI verbs, `sdk/` and `distributed-claude`.
- The guest tools work in any terminal of a prepared topic, with no harness running.
- Any process in the guest that can read the terminal environment holds the topic's Vault bearer, as
  it already does for Vault tokens.
- A harness started by hand finds the hub MCP server already configured and pre-allowed. A login's
  own settings in the same files are kept.
- An agent started by hand does not learn about Vault profiles or Fleet machines unless the operator
  tells it.
