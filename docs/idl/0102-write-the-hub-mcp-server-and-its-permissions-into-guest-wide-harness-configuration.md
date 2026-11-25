# Write the hub MCP server and its permissions into guest-wide harness configuration

Status: accepted 2026-11-24

## The Problem

The `distributed-hub` server and its pre-allow were registered only in a composed harness launch
([ADR 0005](../adr/0005-ship-one-distributed-mcp-binary-for-all-harnesses.md),
[ADR 0009](../adr/0009-pre-allow-distributed-mcp-tools-in-the-harness.md)), and this edition has no
harness launch: agents are started by hand in a terminal
([ADR 0057](../adr/0057-replace-agent-sessions-with-topic-scoped-operator-terminals.md)).

## Options Considered

- Keep a per-launch registration, which needs a launch the node composes.
- **At preparation and restart, when the topic has MCP enabled, write the server and its pre-allow
  into the guest-wide configuration of each shipped harness, merged into the existing documents
  through the helpers in `daemon/sandbox/vm/claudeconfig.go` and `opencode_config.go`.**

## Rationale

The guest-wide documents are read by any Claude Code or OpenCode started in the guest, whoever
starts it. The node already writes them at preparation: `~/.claude.json` for Claude Code's first-run
answers, and the global `opencode.json` or `opencode.jsonc` for OpenCode's transport and plugin
order. Merging keeps keys the image or a login wrote.

## Notes

- Claude Code: the `distributed-hub` server entry and the server-level `mcp__distributed-hub` allow
  rule.
- OpenCode: the server entry with its permission entries and `codemode: false`, as ADR 0009 defines
  them.
- The entries hold no secret; the credential comes from the terminal environment
  ([ADR 0010](../adr/0010-authenticate-mcp-calls-with-a-topic-credential.md)).
- Restart with MCP disabled removes both entries. A change takes effect for harnesses started after
  the restart.
