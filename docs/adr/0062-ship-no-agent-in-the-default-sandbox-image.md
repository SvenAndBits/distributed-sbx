# Ship no agent in the default sandbox image

## Status

accepted 2026-12-01

## Context

The default sandbox image carries Claude Code and OpenCode. The code assumes that: hubd reports
`[claude-code, opencode]` as the inventory of every image version, an absent `harnesses` key means
that pair, an empty list is refused, and a project image must declare at least one of them. The
logins and the network destinations of a harness are selected by its name in that list.

Claude Code's licence grants no right to redistribute it, so nobody may pass the image on, under any
licence of this repository
([ADR 0063](0063-license-under-agpl-3-0-and-grant-other-licences-individually.md)). Claude Desktop
installs its own Claude Code into the guest over SSH
([ADR 0060](0060-reach-a-topics-guest-sshd-through-hubd-and-the-node-tunnel.md)) and does not use
the one in the image.

## Decision

- The default sandbox image carries no agent. Its build installs neither Claude Code nor OpenCode
  and writes no harness versions or labels. The image version becomes 3.0.0 and
  `protocol.SandboxImageFloor` is raised to it.
- A harness is something a project image installs. `harnesses` names what that image carries. It is
  valid only with `image` or `build`, and it is optional there: absent or empty means no harness.
- A declared harness is checked on `PATH` at preparation and restart, as today, and it selects that
  harness's logins. Nothing is brokered for a topic that declares none: the Claude login and the
  OpenCode logins are composed only for a declared harness.
- hubd reports no harness inventory for an image version. The `com.distributed.harness.*` labels,
  the baseline pair and the code paths that fall back to it are removed.
- The node keeps writing the Claude Code configuration files and installs the OpenCode login plugin
  only for a topic that declares `opencode`.

## Consequences

- The image can be redistributed. An agent in a topic terminal exists only where a project image
  installs one; a topic on the default image is used through Claude Desktop or as a plain shell.
- A default topic on a Mac node no longer needs the Claude Keychain item, and a node host with
  OpenCode installed no longer makes a default topic fail for want of a guest OpenCode.
- The network destinations Claude Desktop needs are no longer opened as a side effect of a harness
  ([IDL 0114](../idl/0114-open-claude-desktops-destinations-through-a-per-topic-switch.md)).
- A stored topic with no declared harnesses used to mean both; after this change it means none. Such
  a topic keeps the binaries on its disk but gets no brokered login until its project image declares
  a harness. Image versions below 3.0.0 can no longer be selected.
- This replaces the statement in
  [IDL 0103](../idl/0103-ship-a-login-only-opencode-plugin-in-the-guest.md) that the harness
  programs stay in the default guest image.
