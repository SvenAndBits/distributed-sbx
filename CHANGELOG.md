# Changelog

## 2.0.0 (2026-12-04)

### Breaking Changes

#### Default sandbox image without an agent

The default sandbox image is 3.0.0, installs neither Claude Code nor OpenCode, and versions below 3.0.0 can no longer be selected. `harnesses` names what a project `image` or `build` installs, is valid only beside one of them and optional there; only a declared harness gets its brokered login.

### Features

#### AGPL-3.0-only licence

distributed-sbx is licensed under the GNU Affero General Public License, version 3 only. `LICENSE`, the `.deb` packages, the Homebrew formulae, the desktop app, the Claude Code plugin and the `org.opencontainers.image.licenses` label of the hubd and sandbox images state `AGPL-3.0-only`. The licence text ships in the `.deb` packages, in the desktop app as `LICENSE` among its resources, in the hubd image as `/usr/share/doc/distributed-hubd/LICENSE` and in the sandbox image as `/etc/distributed-sandbox/LICENSE`. Other licences are granted individually by the copyright holder.

#### Sandbox instructions for Claude Code

At every preparation and restart the node writes `SessionStart` and `SubagentStart` hooks into the guest's `~/.claude/settings.json`. They add a fixed text on `distributed-fleet`, `distributed-vault` and sandbox builds to each Claude Code session and subagent, in topic terminals and under Claude Desktop. Other hooks and settings stay. OpenCode gets no text.

#### Claude Desktop switch

A **Claude Desktop** switch in **New topic** and on the topic's new **Claude Desktop** card, on by default, opens `api.anthropic.com`, `downloads.claude.ai` and `platform.claude.com` as egress without a credential from the next boot. MCP's `create_topic` takes `claudeDesktop`; new tools `get_topic_claude_desktop` (Allow) and `set_topic_claude_desktop` (Needs approval) read and change it.

#### **Install without the GitHub CLI**

Installing and updating need no GitHub account and no `gh`: the repository, the Homebrew tap and both container images are public.

- `distributed-doctor install` and `update` ask the GitHub REST API for the release and download the packages and `SHA256SUMS` over HTTPS, checking every package against `SHA256SUMS` before installing as before. GitHub answers 60 unauthenticated API requests an hour from one address.
- The Homebrew formulae and the cask download their release assets with Homebrew's own downloader.
- The default sandbox image is listed and pulled without a credential. A `ghcr.io` credential stored under **Settings → Registry credentials** is still used when present.

### Fixes

- The hub bundle and the desktop app carry `THIRD_PARTY_NOTICES.txt` with the licence of every bundled npm package and of the embedded fonts, the Nerd Fonts glyph sets, Lucide and the Material file icons, and of the pdf.js character maps, standard fonts, image decoders and colour profile shipped under `pdfjs/`. The desktop app also carries `THIRD_PARTY_NOTICES.txt` for the npm packages its main process loads. The guest OpenCode login plugin bundle carries its own. A bundled package with a licence outside the permissive allowlist fails the build.
- Trust the Homebrew tap: current Homebrew refuses to load formulae from a third-party tap until `brew trust` has run. `distributed-doctor install` and `update` now run it, and the install instructions carry the line.
- `distributed-claude-desktop --version` prints the bare version, as the daemons do. `distributed-doctor check` read the longer line as a different version and reported the components as mismatched.
- The notice and error for a sandbox image whose login user is locked for SSH now advise rebuilding from `distributed-sandbox` 3.0.0 instead of 2.3.0, which is below the selectable image floor. A managed Docker boot failure names base 3.0.0 as the required base.
- The PDF viewer ships Liberation Sans 2.1.5 under the SIL Open Font License 1.1 instead of the GPL-licensed Liberation Sans 1.07 that pdf.js carries. pdf.js uses it to draw Helvetica text in PDFs that do not embed the font, when the browser has no local Helvetica or Arial.

#### Licence and source labels and a package manifest in the container images

The hubd and sandbox images carry `org.opencontainers.image.licenses` and `org.opencontainers.image.source` labels, and record every installed Debian package with its source package and version, in `/usr/share/doc/distributed-hubd/packages` and `/etc/distributed-sandbox/packages`, by which the source of a package in a published image is fetched from Debian.

The sandbox image carries the licence texts of the tools it downloads outside apt at a pinned version in `/etc/distributed-sandbox/THIRD_PARTY_NOTICES`.

#### The login plugin's third-party notices in the packages and the guest

The node's `.deb`, tarballs and Homebrew formula, the guest filesystem image and the OpenCode login plugin a sandboxed topic installs now carry the plugin's `THIRD_PARTY_NOTICES.txt` beside its `index.js` and `package.json`.

#### Licence texts and source notice for the sandbox runtime

The sandbox runtime in the node's `.deb`, tarballs and Homebrew formula carries in its directory the Apache-2.0, GPL-2.0 and LGPL-2.1 texts, the licence and notice texts of the Rust crates linked into `msb` and the FFI library, the Rust standard library's notices, and `SOURCE`, which names the runtime release, the `libkrunfw` commit, the Linux kernel version and its patches, and where their source is downloaded.

#### Third-party notices in the packages

The `.deb` packages, release tarballs, Homebrew formulae and the hub daemon's container image install `THIRD_PARTY_NOTICES`: the licence and notice texts of the Go runtime and of every Go module linked into their binaries. Debian packages and the image put it under `/usr/share/doc/<package>/`, Homebrew under the formula's `share/doc`.

### Upgrading

#### **The default sandbox image carries no agent**

The default sandbox image is 3.0.0 and installs neither Claude Code nor OpenCode. Image versions below 3.0.0 are no longer offered and are refused on create and on Destroy & recreate.

Existing topics lose:

- Brokered logins. A topic gets the Claude Code or OpenCode login, the OpenCode login plugin and its hosts only when `harnesses` in its project's `sandbox.yaml` names that harness. A stored topic that recorded no harnesses used to mean both and now means none.
- A topic on the default image whose configuration lists `harnesses` is refused at Restart with `harnesses: a harness is installed by a project image`. Remove `harnesses` from the project's `sandbox.yaml` and the hub's project configuration, then Destroy & recreate the topic.
- A `secrets.services` entry `anthropic` is refused unless `harnesses` names `claude-code`; `opencode-anthropic`, `openai`, `xai` and `github-copilot` are refused unless it names `opencode`. Remove the entry or declare the harness.

To run an agent in a topic terminal, install it in a project `image` or `build`, as root into `/usr/local/bin`, and list it under `harnesses`. `harnesses` is valid only beside `image` or `build`; a declared harness whose program is not on `PATH` fails preparation. A hub-held Dockerfile no longer requires `harnesses`. See `docs/sandbox-ci-toolchains.md` for an example.

Existing default-image topics show a configuration change until they are restarted, because their last boot brokered the Claude Code and OpenCode logins that the new configuration leaves out.

Claude Desktop keeps working on a default-image topic: it installs its own Claude Code in the guest and reaches `api.anthropic.com`, `downloads.claude.ai` and `platform.claude.com` through the topic's new **Claude Desktop** switch. The hub's database migration turns the switch on for an existing topic only when its last boot brokered the Claude Code login (`anthropic`): a default-image topic whose `harnesses` did not leave out `claude-code`, or a project image that declared `claude-code`. Every other booted topic gets the switch off, so no topic gains destinations it did not reach before. A topic that never booted gets it on. To change the switch, use the topic's **Claude Desktop** card and restart the topic.

### Housekeeping

- Tests and the repository's own sandbox take Claude Code and OpenCode from project images that install them, not from the default image.
- Add the contributor licence agreement (`CLA.md`), `CONTRIBUTING.md` and a `CLA` workflow that sets a failing `CLA` commit status on a pull request until its author has signed the agreement, with a pull request that adds a signature file in a commit signed with their own key, and every commit carries a signature GitHub verified for a signer. `CODEOWNERS` requests the owner's review for the agreement, the signature files and the check, and `.github/rulesets/main.json` defines the ruleset that makes both binding once the repository can use rulesets.
- The release workflow's check of the release commit accepts a Go file whose rewritten import block contains an unchanged blank line between two import groups; it refused such a file and stopped a major release before the push.
- The release workflow pushes the release commit and its tag to `main` with the `RELEASE_PUSH_TOKEN` secret instead of the workflow token, which the `main` ruleset refuses, from a separate job that checks the commit's content first; a first job fails the release before building when the secret is missing or Git cannot push with it.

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
