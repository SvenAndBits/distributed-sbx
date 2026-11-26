---
default: minor
---

### Claude Desktop helper

`distributed-claude-desktop` lists every hub topic as an SSH host in Claude Desktop and connects to it through the hub. `login --hub <url>` uses the hub password and lasts 30 days; `sync` updates `~/.claude/settings.json` and an `Include` block in `~/.ssh/config`; `logout` removes both. See `docs/claude-desktop.md`.
