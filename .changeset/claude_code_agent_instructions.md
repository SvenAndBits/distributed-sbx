---
default: minor
---

# Sandbox instructions for Claude Code

Claude Code in a sandbox topic is told at session start, and in every subagent, that it runs in a distributed-sbx sandbox and how to use `distributed-fleet list`, `distributed-vault` and the sandbox build guide. The node writes the two hooks into the guest's `~/.claude/settings.json` at every preparation and restart, with the hub MCP server enabled or not, and keeps the file's other hooks and settings. Sessions in a topic terminal and under Claude Desktop receive the text; OpenCode does not.
