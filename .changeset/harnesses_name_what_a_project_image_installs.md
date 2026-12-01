---
default: upgrading
---

**Harnesses name what a project image installs**

`harnesses` in `sandbox.yaml` is valid only beside `image` or `build`, and optional there; absent or empty means no harness, and only a declared harness selects its logins.

- A stored topic whose recorded harness list is empty (absent in its applied configuration, `harnesses: []` in its stamp) used to mean the default image's Claude Code and OpenCode pair, with the Anthropic, OpenCode Anthropic, OpenAI and xAI logins. It now means no harness: Restart composes no login for it.
- A topic on the default image whose configuration narrowed `harnesses` is refused at Restart with `harnesses: a harness is installed by a project image`. Remove `harnesses` from the project's `sandbox.yaml` and the hub's project configuration, then Destroy & recreate the topic.
- A hub-held Dockerfile no longer requires `harnesses`.
