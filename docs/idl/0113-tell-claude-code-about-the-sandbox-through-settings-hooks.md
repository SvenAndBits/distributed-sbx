# Tell Claude Code about the sandbox through settings hooks

Status: accepted 2026-11-30; supersedes in part
[ADR 0057](../adr/0057-replace-agent-sessions-with-topic-scoped-operator-terminals.md)

## The Problem

Agents in a topic are started by the operator: `claude` in a topic terminal, or Claude Desktop's
remote CLI over SSH. The node composes no harness launch, so it has no command line to append a
system prompt to, and
[ADR 0057](../adr/0057-replace-agent-sessions-with-topic-scoped-operator-terminals.md) accepted that
a hand-started agent learns nothing about Vault profiles or Fleet machines unless the operator tells
it. In use, agents did not know `distributed-fleet list` or `distributed-vault` and guessed. The
product owner asked for the instructions to reach every Claude Code session in a sandbox.

## Options Considered

- **At preparation and restart, write a `SessionStart` and a `SubagentStart` command hook into the
  guest's `~/.claude/settings.json`. Each prints one static text.**
- Wrap `claude` in the guest and append the text to the system prompt. Rejected: Claude Desktop
  starts its own remote CLI, not the image's `claude`, and a wrapper is a harness launch, which ADR
  0057 removed.
- Write the text into `~/.claude/CLAUDE.md`. Rejected: the file is the operator's own memory file
  and has no entry format the node could own and replace.
- Have the hook run a guest command that prints live Fleet and Vault listings. Rejected: under
  Claude Desktop the agent's login-shell environment lacks the image `PATH` and the `DISTRIBUTED_*`
  variables the guest tools need, and a listing printed at session start is out of date after the
  next grant change.

## Rationale

- A hook is the mechanism Claude Code itself provides for adding context without a command line
  (AGENTS.md, "Use a harness's own mechanisms"). The product owner tested it in a running sandbox
  under Claude Desktop: the plain standard output of a `SessionStart` hook is added to the session
  context. Terminal sessions and Claude Desktop sessions read the same user settings, so one hook
  reaches both.
- Subagents do not inherit the session-start context. A `SubagentStart` hook prints the same text as
  `additionalContext`.
- The text is static. It names the commands that list the current machines and profiles, so it is
  correct for every topic and stays correct when grants change. The command is `printf '%s\n'` with
  the shell-quoted text: a shell builtin that reads no file, `PATH` entry or environment variable of
  the guest.
- The guest home's `~/.claude/settings.json` is read by every Claude Code the image user starts, in
  any directory. The node already merges the hub MCP pre-allow into this document
  ([IDL 0102](0102-write-the-hub-mcp-server-and-its-permissions-into-guest-wide-harness-configuration.md)),
  and the project checkout stays unchanged.

## Notes

- This replaces, for Claude Code, ADR 0057's decision that hand-started agents get no injected Vault
  or Fleet instructions, and its consequence that such an agent does not learn about them unless the
  operator tells it. OpenCode still gets no instructions.
- The text is the four files in `daemon/sandbox/vm/instructions/`, joined by blank lines: one
  sentence naming the sandbox, then Fleet, Vault and builds. Tool paths are absolute paths on the
  guest layer.
- Every command the node writes starts with the shell no-op `: distributed-sbx-agent-instructions;`.
  The merge removes every hook whose command has this prefix from the two events and appends the
  current one, so a node with a changed text replaces the hook of an older node and a repeated write
  changes nothing. Matching the exact command would leave an older text in place beside the new one.
- Other hooks, other events and every other setting stay. A matcher group that held only the node's
  hook is removed with it.
- The node writes `~/.claude/settings.json` at every preparation and restart, with the hub MCP
  server enabled or not; before this decision it wrote the document with MCP disabled only when the
  document existed. No setting turns the hooks off.
- A session reads its hooks when it starts. A running session keeps its context across a restart
  that changes the text.
