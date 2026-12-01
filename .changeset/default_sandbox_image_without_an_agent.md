---
default: upgrading
---

**The default sandbox image carries no agent**

The default sandbox image is 3.0.0 and installs neither Claude Code nor OpenCode. Image versions below 3.0.0 are no longer offered and are refused on create and on Destroy & recreate.

Existing topics lose:

- Brokered logins. A topic gets the Claude Code or OpenCode login, the OpenCode login plugin and its hosts only when `harnesses` in its project's `sandbox.yaml` names that harness. A stored topic that recorded no harnesses used to mean both and now means none.
- A topic on the default image whose configuration lists `harnesses` is refused at Restart with `harnesses: a harness is installed by a project image`. Remove `harnesses` from the project's `sandbox.yaml` and the hub's project configuration, then Destroy & recreate the topic.
- A `secrets.services` entry `anthropic` is refused unless `harnesses` names `claude-code`; `opencode-anthropic`, `openai`, `xai` and `github-copilot` are refused unless it names `opencode`. Remove the entry or declare the harness.

To run an agent in a topic terminal, install it in a project `image` or `build`, as root into `/usr/local/bin`, and list it under `harnesses`. `harnesses` is valid only beside `image` or `build`; a declared harness whose program is not on `PATH` fails preparation. A hub-held Dockerfile no longer requires `harnesses`. See `docs/sandbox-ci-toolchains.md` for an example.

Existing default-image topics show a configuration change until they are restarted, because their last boot brokered the Claude Code and OpenCode logins that the new configuration leaves out.

Claude Desktop keeps working on a default-image topic: it installs its own Claude Code in the guest and reaches `api.anthropic.com`, `downloads.claude.ai` and `platform.claude.com` through the topic's new **Claude Desktop** switch. The hub's database migration turns the switch on for an existing topic only when its last boot brokered the Claude Code login (`anthropic`): a default-image topic whose `harnesses` did not leave out `claude-code`, or a project image that declared `claude-code`. Every other booted topic gets the switch off, so no topic gains destinations it did not reach before. A topic that never booted gets it on. To change the switch, use the topic's **Claude Desktop** card and restart the topic.
