---
default: minor
---

# Sandbox instructions for Claude Code

At every preparation and restart the node writes `SessionStart` and `SubagentStart` hooks into the guest's `~/.claude/settings.json`. They add a fixed text on `distributed-fleet`, `distributed-vault` and sandbox builds to each Claude Code session and subagent, in topic terminals and under Claude Desktop. Other hooks and settings stay. OpenCode gets no text.
