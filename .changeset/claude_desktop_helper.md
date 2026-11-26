---
default: minor
---

### Claude Desktop helper

`distributed-claude-desktop` lists every hub topic as an SSH host in Claude Desktop and connects to it through the hub. `login --hub <url>` uses the hub password and lasts 30 days; `sync` updates `~/.claude/settings.json` and an `Include` block in `~/.ssh/config`; `logout` removes both. See `docs/claude-desktop.md`. Install it with `brew install distributed-claude-desktop` and run it with `brew services start distributed-claude-desktop`; `logout` is safe while the service runs. `distributed-doctor check` reports the helper's version skew, its login and its end within 5 days, the `Include` block and the service, and `distributed-doctor update` upgrades it with the other formulae.
