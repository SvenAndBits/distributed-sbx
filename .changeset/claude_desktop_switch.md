---
default: minor
---

### Claude Desktop switch

A **Claude Desktop** switch in **New topic** and on the topic's new **Claude Desktop** card, on by default, opens `api.anthropic.com`, `downloads.claude.ai` and `platform.claude.com` as egress without a credential from the next boot. MCP's `create_topic` takes `claudeDesktop`; new tools `get_topic_claude_desktop` (Allow) and `set_topic_claude_desktop` (Needs approval) read and change it.
