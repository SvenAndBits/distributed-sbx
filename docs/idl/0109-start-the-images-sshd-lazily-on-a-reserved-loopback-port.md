# Start the image's sshd lazily on a reserved loopback port

Status: accepted 2026-11-26

## The Problem

A topic reached over SSH
([ADR 0060](../adr/0060-reach-a-topics-guest-sshd-through-hubd-and-the-node-tunnel.md)) needs an
sshd with SFTP in its guest. The guest runs the topic's image, the default image or a project's own,
and every boot runs the managed contract check (`daemon/sandbox/vm/managed_contract.sh`), which
refuses any image whose `/etc/distributed-sandbox/contract` is not exactly `2`. SSH sessions must
get the same environment as hub terminals.

## Options Considered

- **The node starts the image's own `sshd` binary on the first connect, with `systemd-run`, using a
  node-written configuration on a reserved loopback port. sshd is optional for an image; the
  contract number stays 2.**
- Listen on port 22 or use the image's `ssh.service`. Rejected: a project image may run its own
  `ssh.service` on port 22.
- Make sshd part of the managed contract and raise the contract number to 3. Rejected: the check
  runs at every boot and requires the exact number, so every existing topic would be refused on its
  next boot.

## Rationale

Starting sshd on connect costs nothing for topics nobody connects to. A node-written configuration
fixes the listen address, port, allowed user and authentication regardless of what the image's own
`/etc/ssh` contains. Keeping the contract number keeps every existing topic booting.

## Notes

- The reserved port is 29022: below Linux's ephemeral range, so no outgoing connection holds it, and
  away from the ports an image's own sshd or a development server commonly takes.
- The configuration listens on the guest loopback interface only, on the reserved port, allows only
  the image user, refuses passwords and root, and forces every session through a node-written
  session script. Its files live in `/etc/distributed-sshd`, which is root-owned. The listener is
  hidden from the topic's port list.
- SFTP runs the image's `sftp-server` binary, not `internal-sftp`: the forced session script applies
  to subsystems too, and `internal-sftp` runs only inside sshd.
- The host key is generated once per guest disk: it survives Restart and is new after Destroy &
  recreate. The helper fetches the current host keys before each connect.
- An image without `sshd`: the topic is created and usable. A connect fails with a named error and
  raises a topic notice. Nothing probes at boot, so a topic nobody connects to shows no notice.
- A login user whose shadow password field starts with `!` is locked, and sshd without PAM refuses
  every login of a locked user, public-key login included. `useradd` writes `!` by default, so the
  `agent` user of an image built from base 2.2.0 or older, and a user a project image creates
  itself, are locked. The ensure script checks the field before it starts sshd; a locked user fails
  the connect with its own named error (HTTP 424, like a missing sshd) and a topic notice that names
  the fix: build from `distributed-sandbox:2.3.0`, whose `agent` has `*` (no password, not locked),
  or run `usermod -p '*' <user>` in the image's Dockerfile. The node does not unlock the user
  itself: that would change the image's account database on every guest disk. The check reads only
  the shadow field and misses two rare cases that sshd also refuses, where the connect succeeds, the
  login fails and the node reports no cause: a user without a shadow entry whose passwd password
  field starts with `!`, and an expired account.
- The default image installs `openssh-server` and masks `ssh.service` and `ssh.socket`.
- Existing topics get sshd only with the new image, through Destroy & recreate or a new topic.
- Session environment: the node writes the terminal environment of the topic to a root-owned file in
  the guest, `session.env`, mode 0640 and readable by the login user's group: the MCP and Vault
  credentials, the declared environment, the hub's relay environment, the image's environment with
  its `PATH`, and the checkout as start directory. The forced session script sources it, enters the
  start directory and runs the client's command or a login shell. sshd's `SetEnv` and the
  authorized-keys `environment=` option are single configuration lines, so they cannot carry a
  multi-line value or a start directory. The file is built by the same steps as a hub terminal's
  environment, without `TERM`, which the SSH client sets, and rewritten on every connect, because
  the Vault credential rotates.
- Trade-off of the environment file: the MCP and Vault credentials are on the guest disk and in its
  snapshots.
- The ensure script receives session.env on its standard input, not as an environment variable:
  Linux caps a single environment string at 128 KiB, which a large declared environment can exceed.
  The script checks the received size before it replaces the file.
- The SSH session owns some variables: `SSH_ORIGINAL_COMMAND`, `SSH_CONNECTION`, `SSH_CLIENT`,
  `SSH_TTY`, and the session script's own `distributed_sshd_` names. They are dropped from
  session.env, not refused, because a topic's environment has no say over them. The session script
  also takes the client's command and the login shell, which sshd sets from the passwd entry, into
  its positional parameters before it sources session.env, so a variable in the file cannot replace
  the command a client runs. `SHELL` from the topic environment stays in the session's environment.
  The variables bash makes readonly (`UID`, `EUID`, `PPID`, `SHELLOPTS`, `BASHOPTS`,
  `BASH_VERSINFO`) are dropped as well: on an image whose `/bin/sh` is bash, exporting one ends the
  session script, and every SSH session would fail.
- Forwarding: `ForceCommand` covers sessions and subsystems, not forwarding channels, so the
  configuration sets each one. Allowed: TCP forwarding from the client to the guest
  (`AllowTcpForwarding local`, which `ssh -L` and `-W` use), because a remote-session client may
  reach its remote server on a guest port that way. Refused: remote forwarding (`-R`), which would
  open a listener in the guest that reaches the operator's machine; agent forwarding, which would
  hand guest processes the operator's SSH agent; Unix socket forwarding, X11, tunnel devices,
  `GatewayPorts`, user rc files and user environment files. Which forwarding Claude Desktop's remote
  server needs is settled with the real client; a need beyond client-to-guest TCP is a new decision.
- Port 29022 on the guest loopback is open to every guest process. A process of the sandbox's own
  user can bind it before the first connect, so sshd cannot listen: a denial of service by the
  sandbox's own user, which cannot impersonate the node's sshd because the helper checks the host
  key. The connect then fails with an error that names the port and says another process in the
  sandbox holds it.
