# Sync topics into Claude Desktop from a separate helper

## Status

accepted 2026-11-26

## Context

Claude Desktop lists SSH hosts from the documented `sshConfigs` key in `~/.claude/settings.json`. A
proof of concept with Claude Desktop 3.6556.2 showed that entries added to or removed from that key
appear and disappear without a restart of Claude Desktop.

A topic is reachable over SSH through hubd and the node tunnel
([ADR 0060](0060-reach-a-topics-guest-sshd-through-hubd-and-the-node-tunnel.md)). Something on the
operator's machine has to keep the host list in step with the hub's topics and act as the SSH
`ProxyCommand` that opens the stream.

The hub app (`app/`) is an Electron window whose operator session lives in its cookie jar; no other
process can use it. hubd issues one kind of operator credential: a login session with a fixed
lifetime of 30 days (`hubd/auth/session.go`). hubd has no event channel for topic changes; the hub
polls `GET /api/overview`.

## Decision

- A separate binary, `distributed-claude-desktop`, with its own Homebrew formula and service. It is
  not part of the hub app or of either daemon.
- It syncs every topic, in any state and archived ones included, into `sshConfigs`. There is no
  per-topic opt-out.
- It has its own hub login, made with the hub password. The login expires with the hub's fixed
  30-day session; the doctor warns before it does. No new token type is added to hubd.
- `login` adds one marked `Include` line at the top of `~/.ssh/config`, pointing at the helper's own
  SSH configuration. `logout` removes that line and everything else the helper wrote.
- It polls `GET /api/overview` for the topic list.

Alternatives considered:

- Build the sync into the Electron app. Rejected: Claude Desktop needs the host list and the
  `ProxyCommand` while the hub app is closed, and the app's session cannot leave its cookie jar.
- Build it into hubd. Rejected: hubd does not run on the operator's machine in general and cannot
  write the operator's `~/.claude/settings.json` or `~/.ssh/config`.
- Claude Desktop's `sshHostCommands` setting. Not chosen: the documented `sshConfigs` key was shown
  to work in the proof of concept.

## Consequences

- One more component to install, update and check. The doctor treats it as optional and checks the
  service, the login and its expiry, the version against the hub's, and the `Include` line.
- The operator logs the helper in again every 30 days.
- The helper writes into two files the operator owns, `~/.claude/settings.json` and `~/.ssh/config`.
  How it limits itself to its own entries is in
  [IDL 0110](../idl/0110-own-sshconfigs-entries-by-id-prefix.md).
- Stopped and archived topics appear in Claude Desktop; connecting to them fails until they are
  started (ADR 0060).
- New and deleted topics show up in Claude Desktop only as fast as the helper polls.
