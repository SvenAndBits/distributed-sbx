# Changelog

## 1.1.0 (2026-11-26)

### Features

#### Claude Desktop helper

- `distributed-claude-desktop` lists every hub topic, stopped and archived ones included, as an SSH host in Claude Desktop and connects to it through the hub. `login --hub <url>` uses the hub password, lasts 30 days and adds an `Include` block to `~/.ssh/config`; `sync` keeps `~/.claude/settings.json` current; `logout` removes both. The hub URL must use https unless the hub is on the same machine. See `docs/claude-desktop.md`.
- Homebrew formula for macOS 26 or later: `brew install distributed-claude-desktop`, and `brew services start distributed-claude-desktop` runs `sync` as a service.
- `distributed-doctor check` reports the helper's version skew, its login and an end within 5 days, the `Include` block and the service; `distributed-doctor update` upgrades it with the other formulae.
- The doctor's `app.hub.scheme` check accepts `http://` for every `127.0.0.0/8` address and `*.localhost` name, not only `127.0.0.1` and `localhost`.

#### SSH access to a topic through the hub

hubd serves an operator-authenticated byte stream to an OpenSSH server in a topic's sandbox (`GET /api/topics/{topicId}/sshd` and `/sshd/stream`, session token only, no browser origin). The node starts the image's `sshd` on a guest-loopback port on the first connection; sessions get the environment of a hub terminal. Sandbox image 2.3.0 ships `openssh-server` and `bubblewrap`. A project image without `sshd` keeps working; a connection to it fails and the topic shows a notice.

### Fixes

#### Texts without agents and conversations

- The Restart, Delete Docker data and Force stop texts no longer mention agents or conversations. Destroy & recreate states that the conversation history of Claude Code and OpenCode on the guest disk is destroyed.
- The node's step before a Docker storage operation reads "stopping sandbox terminals", and hubd's 400 response to Delete Docker data without both confirmations reads "confirm volume loss and ending all terminals".

#### Doctor Docker access

When Docker refuses the doctor, the finding names the account the doctor ran Docker as, which is the invoking user also under `sudo`, and shows the command that adds that account to the `docker` group.

#### Dropped tunnel streams close

A tunnel stream dropped because its receiver stopped taking data now closes at once. Before, it kept trying to deliver up to 8 MiB of queued data to the stalled receiver and stayed open, so the connection carried by it, such as an SSH session to a topic, hung instead of ending.

#### Fleet grant on a running topic

The Fleet card and the Fleet access dialog show "Network changes pending · restart to apply" while a topic's network changes, including a new Fleet grant, wait for a restart.

#### Hub setup and recorded settings

`distributed-hubd setup` states for a new database that the public URL, relay host and scheme, and origins are recorded on the first start and cannot be changed later. The install guide now covers node prerequisites, a TLS reverse proxy, a Linux hub without a TPM2 and the macOS Local Network permission.

#### Topic state after a node reconnects

Hubd no longer discards a node's reconnect report because it carries the cleanup proof of a completed Destroy & recreate, Stop or Delete Docker data, or a storage observation older than the latest periodic one. Such reports were dropped whole, so a topic stayed ready after its VM had stopped with the node. Hubd now logs reconnect and idle-stop reports it ignores as stale.

#### Restart with a large or damaged guest configuration

- Preparation and Restart no longer fail with "Argument list too long" once `~/.claude.json` or another seeded guest document grows past 128 KiB. The node sends the document on standard input and replaces the file atomically, at mode 0600; a symbolic link keeps pointing at the file it names. The replacement is a new file owned by the sandbox user, so hard links to the old file are not updated. A seed whose target is a directory fails: a document the node reads first, such as `~/.claude.json`, with "reading ~/.claude.json: … Is a directory", and one it only writes with "is a directory". Temporary files an interrupted write left behind are removed.
- An empty `~/.claude/settings.json`, `~/.claude.json`, `~/.docker/config.json` or OAuth credential file, as an unclean VM stop can leave, is seeded again. A non-empty file that is not valid JSON is moved to a `.malformed-<UTC time>` file beside it, a new one is written, and the topic shows a notice naming the moved file. Both used to stop Restart until Destroy & recreate.
- File view modification times are read for directories with many long file names.

#### Node CPU protection after a restart

A node restarted while systemd kept its cgroup no longer runs without CPU protection, logging "node cgroup protection is unavailable … operation not supported". The node turns the cgroup systemd left as a threaded root back into a domain before it moves into its `daemon` group. If a group is still not a domain, or the CPU weights cannot be set, the node logs "node cgroup protection is unavailable; the node runs without CPU protection" once, naming the group and its mode or the file it could not write, and runs in its own cgroup without CPU protection.

#### Node reset and enroll on the system service

`distributed-node reset --service system` looked for the credential in the invoking user's home and failed while listing sandbox resources as root; it now uses the system service's credential and runs as the node's account. `distributed-node enroll` without `--hub`, `--enroll-token` or a usable credential asks the hub on the same machine for a token when `node.env` names no hub or names that hub; when `node.env` names a different hub, it stops and names both, and `--hub` with the local hub's loopback enroll URL or `--enroll-token` chooses. Before restarting the daemon, `enroll` prints "restarting the daemon — this ends the terminals running here" without the remark that conversations are resumable.

#### Quiet end of a Claude Desktop connection

`distributed-claude-desktop connect` printed "SSH stream interrupted: context canceled" into the session when `ssh` ended it normally. A connection that `ssh` closes now ends without a message.

#### Refused storage reservation

A topic refused for lack of host space now names the amounts the reservation adds up (Docker storage reserve, runtime VM reservations, the requested Docker disk, Docker disks of running topics) in GiB beside the available space, leaving out amounts that are zero.

#### Restart after a Fleet bridge could not be closed

Restart of a topic no longer keeps failing after its Fleet bridge could not be closed because the sandbox side was already gone; the node retires the bridge, logs a warning naming the topic, and continues. A settled SSH agent bridge close is reported once. The node's stop log states how many sandbox VMs were stopped and how many were left.

#### Topics after a node restart, upgrade or reboot

- Stopping or restarting the node, including a package upgrade, `distributed-doctor update` and a reboot, stops every running topic first: terminals and SSH connections end, the guest shuts down and writes its disk, and the topic shows Stopped with Start. Previously the VMs were killed, and writes the guest had not flushed were lost. On Linux the node allows 60 seconds for all VMs, and the system and user units 120 seconds (`KillMode=mixed`, `TimeoutStopSec=120`); on macOS the node allows 8 seconds, and the Homebrew service 30 seconds (`stop_timeout 30`). A second Ctrl-C or SIGTERM ends the orderly stop; VMs still running are then killed and shown Stopped at the next start.
- A topic whose VM is found stopped when the node starts, after a crash, a kill, a power loss or a VM that did not stop in time, shows Stopped and boots its disk on Start. Previously it stayed ready in the hub and refused terminals. A VM left by an unfinished deletion or Destroy & recreate is still not offered back.

#### Topic after a failed Restart and a node reconnect

A topic whose Restart failed after its new VM booted stays usable after the node reconnects: it keeps showing Ready, or Stopped after a node stop, with Start and Restart. Previously the reconnect failed it with "running sandbox has no saved boot project identity" and offered only Destroy & recreate, although its disk was intact.

#### Topics on a node without OpenCode

Sandbox preparation failed for every topic on a node whose host has no `opencode` on the service's PATH. Such a node now prepares topics without brokered OpenCode logins and allows the providers' login hosts, so OpenCode in the sandbox signs in by itself: OpenAI and xAI tokens stay in the VM, and in a topic that also has Claude Code an Anthropic login can replace the node's Claude Code login. A topic keeps an existing OpenCode login until Destroy & recreate. The doctor's pass for a node without OpenCode says that OpenCode logins are not brokered into sandboxes.

### Upgrading

#### Existing topics and the sandbox SSH server

A topic created from sandbox image 2.2.0 or older has no `sshd`. Use **Destroy & recreate** on the topic, or create a new one, to get image 2.3.0. A project that builds its own image either builds `FROM ghcr.io/svenandbits/distributed-sandbox:2.3.0`, or installs `openssh-server` and unlocks the image's login user with `usermod -p '*' <user>` in its Dockerfile: `useradd` locks a new user by default, and the topic's sshd refuses SSH login for a locked user. Until then a connection fails with HTTP 424 and the topic shows a notice naming the cause.

#### Recover a topic failed after a Restart and a node reconnect

A topic that an earlier release already marked failed after a failed Restart and a node reconnect stays failed. Recover it without Destroy & recreate by stopping and starting it through the hub API: `PUT /api/topic-views/{nodeId}/{topicId}` with `{"stopped": true}`, then with `{"stopped": false}`.

#### Stop topics before upgrading the node from 1.0

The node that stops its topics before it exits is the new one. Upgrading a node from 1.0.x stops the old node, which does not stop its VMs, and systemd then kills them: writes their guests had not flushed are lost. Stop every running topic on the node in the hub before the upgrade, and Start them afterwards. Later upgrades stop running topics by themselves.

### Housekeeping

- Free disk space on the release workflow's prepare runner before the cached Nix store is restored; the second release run failed there with "No space left on device".

#### Keep tests away from the operator's Claude Keychain

Go tests on macOS no longer read the operator's Claude Code login from the default Keychain: the OAuth grant store takes its Keychain from the node's wiring, the Keychain reader refuses the default search list inside a test binary, and OAuth grant and broker values redact their tokens when formatted or logged.

## 1.0.0 (2026-11-25)

### Breaking Changes

#### First release of distributed-sbx

distributed-sbx runs isolated Linux microVM sandboxes, called topics, on the operator's machines and manages them from one desktop app.

- **Topics:** created on a node, with a project (a repository the sandbox clones) or without one. Each topic is its own microVM, configured by `.distributed/sandbox.yaml` in the checkout, by project configuration saved in the hub, or both. Topics support Stop, Start, Restart, Destroy & recreate, Archive and Delete.
- **Images:** the default sandbox image includes Claude Code and OpenCode; a project can select another image or have the node build one from its Dockerfile.
- **Terminals:** shell terminals on a topic. Claude Code and OpenCode sign-ins are brokered into the guest without the token values entering it.
- **Managed Docker:** a Docker engine inside the sandbox with retained volumes.
- **Vault:** short-lived Google Cloud credentials for the profiles the project declares.
- **Fleet:** SSH from the sandbox to shared machines, with keys held by hubd and per-machine approval.
- **Hub MCP server:** agents in the sandbox call hub API tools, each set to allow, approval or off.
- **Files and network:** a file browser with previews, a relay that serves web apps inside the sandbox on separate origins, browser launch requests from the guest, and a network policy that denies egress unless the project allows the host, with denials shown in the app.
- **Doctor:** `distributed-doctor` installs, checks, repairs and updates the hub, node and app.
- **Platforms:** hubd on Linux and macOS; the node on Linux with KVM (amd64, arm64) and Apple Silicon Macs; the desktop app as a macOS `.dmg` (Apple Silicon) and a Linux amd64 `.deb`. Mac components require macOS 26 or later.
- **Distribution:** private GitHub releases with `.deb` packages, tarballs and `SHA256SUMS`, the hubd and sandbox images on `ghcr.io`, and a private Homebrew tap.

## 0.0.0 (2026-11-24)
