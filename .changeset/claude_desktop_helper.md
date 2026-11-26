---
default: minor
---

### Claude Desktop helper

- `distributed-claude-desktop` lists every hub topic, stopped and archived ones included, as an SSH host in Claude Desktop and connects to it through the hub. `login --hub <url>` uses the hub password, lasts 30 days and adds an `Include` block to `~/.ssh/config`; `sync` keeps `~/.claude/settings.json` current; `logout` removes both. The hub URL must use https unless the hub is on the same machine. See `docs/claude-desktop.md`.
- Homebrew formula for macOS 26 or later: `brew install distributed-claude-desktop`, and `brew services start distributed-claude-desktop` runs `sync` as a service.
- `distributed-doctor check` reports the helper's version skew, its login and an end within 5 days, the `Include` block and the service; `distributed-doctor update` upgrades it with the other formulae.
- The doctor's `app.hub.scheme` check accepts `http://` for every `127.0.0.0/8` address and `*.localhost` name, not only `127.0.0.1` and `localhost`.
