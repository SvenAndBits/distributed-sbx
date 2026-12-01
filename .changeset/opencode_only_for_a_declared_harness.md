---
default: upgrading
---

**OpenCode and the Claude login only for a declared harness**

The node installs the OpenCode login plugin, initialises the guest OpenCode store, rewrites `OPENCODE_CONFIG_CONTENT` and routes OpenCode grants only for a topic whose `harnesses` names `opencode`. The Claude Code configuration files and instruction hooks are still written for every topic.

- A `secrets.services` entry with an OpenCode mapping (`opencode-anthropic`, `openai`, `xai`, `github-copilot`) is refused unless `harnesses` names `opencode`. Add `opencode` to `harnesses` on the project image that installs it, or remove the entry.
- A `secrets.services` entry `anthropic` is refused unless `harnesses` names `claude-code`. Add `claude-code` to `harnesses` on the project image that installs it, or remove the entry.
