---
default: patch
---

### Topics on a node without OpenCode

Sandbox preparation failed for every topic on a node whose host has no `opencode` on the service's PATH. Such a node now prepares topics without brokered OpenCode logins and allows the providers' login hosts, so OpenCode in the sandbox signs in by itself: OpenAI and xAI tokens stay in the VM, and in a topic that also has Claude Code an Anthropic login can replace the node's Claude Code login. A topic keeps an existing OpenCode login until Destroy & recreate. The doctor's pass for a node without OpenCode says that OpenCode logins are not brokered into sandboxes.
