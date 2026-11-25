# Restore NoNewPrivileges on the node system unit

## Status

accepted 2026-11-25, supersedes ADR 0022 ("Drop nonewprivileges from the node system unit for fuse
mounts", deleted)

## Context

ADR 0022 ("Drop nonewprivileges from the node system unit for fuse mounts", deleted) left
`NoNewPrivileges` out of the node's system unit so that host-topic mounts could be made with the
setuid `fusermount3`. FUSE mounts were the only stated reason.

This edition has no mounts
([ADR 0054](0054-carve-the-sandbox-only-edition-out-of-distributed-8-17-0-as-an-independent-repository.md)),
and the node package no longer carries `fuse3` or the AppArmor rule for `fusermount3`. The node
reaches `/dev/kvm` and the host Docker socket through the `kvm` and `docker` group memberships of
the `distributed` user; the microsandbox runtime, `git`, `ssh` and the e2fsprogs tools it runs are
ordinary executables. No program the node starts needs a setuid, setgid or file-capability
transition.

## Decision

The node's system unit sets `NoNewPrivileges=true`. The node's user unit, which runs as the
operator's own account and carries no hardening settings, is unchanged.

## Consequences

- Processes started from the system unit, including the node's agents and sandbox runtime, cannot
  gain privileges through setuid, setgid or file-capability binaries.
- A future feature that needs such a transition from the system unit needs a new decision.
