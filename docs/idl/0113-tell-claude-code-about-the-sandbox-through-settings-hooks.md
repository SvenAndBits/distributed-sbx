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
- Have the hook run a guest command that prints live Fleet and Vault listings. Rejected: grants and
  shares change while a session runs, so a listing printed at session start becomes wrong. The
  static text tells the agent to list them when it needs them.

## Rationale

- A hook is the mechanism Claude Code itself provides for adding context without a command line
  (AGENTS.md, "Use a harness's own mechanisms"). The product owner tested it in a running sandbox
  under Claude Desktop: the plain standard output of a `SessionStart` hook is added to the session
  context. Terminal sessions and Claude Desktop sessions read the same user settings, so one hook
  reaches both.
- Subagents do not inherit the session-start context. A `SubagentStart` hook prints the same text as
  `additionalContext`.
- The text is static. It names the commands that list the current machines and profiles, so it is
  correct for every topic and stays correct when grants and shares change during a session.
- The command is `printf '%s\n'` with the shell-quoted text, a shell builtin, and the texts name the
  guest tools by absolute path. `PATH` cannot be relied on: a login shell, which Claude Desktop
  starts the agent in, loses the image's `PATH` entries because the image's `/etc/profile` resets
  `PATH`. The `DISTRIBUTED_*` variables are present in topic terminals and in SSH sessions
  ([IDL 0109](0109-start-the-images-sshd-lazily-on-a-reserved-loopback-port.md)).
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
  document existed.
- distributed-sbx has no setting that turns the hooks off. Claude Code's own `disableAllHooks` in
  the same file is kept like every other setting and turns them off.
- A session reads its hooks when it starts. A running session keeps its context across a restart
  that changes the text.
- No end-to-end test starts a real Claude Code and checks its context: that needs a model login and
  a paid API call per run, and the result depends on model output. Unit tests cover the merge, the
  write of `~/.claude/settings.json` with MCP on and off through the real write script, and the
  output of both commands run by `/bin/sh` with an empty environment. The sandbox smoke asserts that
  a prepared guest holds both hooks with MCP on and off. That Claude Code adds a `SessionStart`
  hook's standard output to the context was confirmed by hand under Claude Desktop with a plain
  `printf` hook; the command with the `: distributed-sbx-agent-instructions;` prefix was not run
  under Claude Desktop.
