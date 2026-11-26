# Own `sshConfigs` entries by id prefix

Status: accepted 2026-11-26

## The Problem

`distributed-claude-desktop` writes the hub's topics into the `sshConfigs` key of
`~/.claude/settings.json`
([ADR 0061](../adr/0061-sync-topics-into-claude-desktop-from-a-separate-helper.md)). The file
belongs to Claude Code and Claude Desktop and holds the operator's own settings and SSH hosts. The
helper has to tell its entries apart from everyone else's, update and remove them as topics change,
and leave the rest of the file as it is.

## Options Considered

- **The helper owns exactly the entries whose `id` starts with its prefix, which derives from the
  hub and the topic id.**
- Keep a separate state file that lists the entries the helper wrote. Rejected: the prefix already
  identifies them, and a state file can disagree with the settings file.

## Rationale

The `id` is in the entry itself, so ownership survives a lost or copied state directory and needs no
second file to keep in step.

## Notes

- The `Host` alias derives from the topic id. Only the entry's `name` is the topic name; a rename
  changes the `name` and nothing else.
- Entries without the prefix and keys the helper does not know stay byte-identical.
- The helper writes atomically, and only when its entries differ from what the file holds.
- A file that is not valid JSON is never overwritten.
- The helper does not create `~/.claude`.
- `logout` removes every entry with the prefix.
