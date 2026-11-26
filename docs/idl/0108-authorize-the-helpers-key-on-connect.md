# Authorize the helper's key on connect

Status: accepted 2026-11-26

## The Problem

The guest sshd that `distributed-claude-desktop` reaches
([ADR 0060](../adr/0060-reach-a-topics-guest-sshd-through-hubd-and-the-node-tunnel.md)) needs a way
to authenticate the helper's SSH client, on topics that are already running and without a new column
in hubd's database.

## Options Considered

- **The helper holds an Ed25519 key. Its public half is sent with each operator-authenticated
  request to the sshd routes, in the `Distributed-SSH-Key` header; hubd checks that it is one
  `ssh-ed25519` key without options and passes it to the node in the body of the node's ensure
  request. Before the guest is dialled, the node appends it to a root-owned authorized-keys file in
  the guest that the node-written sshd configuration names. The append is idempotent and the file
  holds a capped number of keys.**
- Distribute the key through the topic's SSH snapshot, the public key collection captured at
  creation and restart ([SSH access and signing](../ssh-access-signing.md)). Rejected: the snapshot
  is pinned at boot, so adding the key would force a restart of every topic.
- sshd `none` authentication. Rejected: it requires accounts without a password, which means
  changing the image's account database, and any process in the guest that reaches the loopback port
  could log in.

## Rationale

The operator bearer already authorizes the request; the public key in the same request needs no
separate trust decision and no stored state in hubd. Writing it on connect works for running topics
without a restart. The file is root-owned because sshd's `StrictModes` refuses an authorized-keys
file, or a directory above it, that another user than root or the login user can write. It is not a
boundary against the guest: a key a guest process added would only let the operator's side log in as
the user that process already runs as, and guest root, which the default image's `docker` group
reaches, is not a boundary this design defends.

## Notes

- A second connect with the same key leaves one line in the file.
- The file is `/etc/distributed-sshd/authorized_keys` and holds at most 8 keys; appending a ninth
  drops the oldest.
- Keys stay in the file after the helper's key changes, for example after `logout` and `login`; the
  cap limits the file's size.
- The key and the hub credentials live under `~/.config/distributed/claude-desktop/` at mode 0600.
