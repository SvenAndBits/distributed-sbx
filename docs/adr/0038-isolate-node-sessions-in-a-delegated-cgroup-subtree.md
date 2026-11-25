# Isolate node sessions in a delegated cgroup subtree

## Status

accepted 2026-11-04

## Context

Session processes share the node service's cgroup and can starve the node under CPU load. A
service-level weight alone cannot separate the node from its children. Both the node and hubd must
remain responsive, without limiting session CPU or memory capacity.

Alternatives include transient systemd scopes per session, requiring D-Bus and system-unit polkit
permissions; nice values, which offer no OOM protection and cannot be negative in user units; and
per-session groups, which add unnecessary lifecycle management. Hard caps can kill builds,
memory.low depends on ancestor slices, and IO weights depend on the disk scheduler.

## Decision

On Linux, delegate the node unit's cgroup to the node. Move the node into a `daemon` leaf with CPU
weight 10000, and place every PTY child and sandbox VM process in a sibling `sessions` group with
CPU weight 100 and OOM score adjustment 500. Use one shared sessions group, not one per session.
Keep short-lived node helpers in the daemon leaf.

Set CPUWeight=1000 on both daemons' system and user units. System units use OOMScoreAdjust=-500;
user-unit daemons retain OOM score adjustment 100. Values are fixed in units and code; operators can
override systemd settings with drop-ins.

Preserve the node system unit's FUSE hardening contract from ADR 0022 ("Drop nonewprivileges from
the node system unit for fuse mounts", deleted). The runtime still owns VM processes and state under
[ADR 0024](0024-keep-sandbox-runtime-state-under-one-node-owned-data-root.md); the node only
relocates the VM process.

## Consequences

- Linux only: macOS remains unprotected. A node without a writable delegated cgroup v2 CPU tree runs
  unprotected and logs the reason once at startup. No doctor finding or repair is added.
- PTY children use UseCgroupFD at clone time. The node then raises their OOM score; descendants
  forked before that write may retain the inherited score.
- Locate sandbox VMs by their exact `msb machine` name in `/proc`, after boot and reattachment, and
  move their host processes into the sessions group. Missing processes are logged.
- Cgroup membership is not an ownership signal for cleanup or statistics. Never kill the shared
  sessions group. Process-based cleanup and shared OpenCode protection remain governed by ADR 0029
  ("Preserve shared opencode services during session cleanup", deleted) and IDL 0022 ("Inject
  shared-process protection into PTY cleanup", deleted).
- Package updates carry the unit changes through the existing reload and restart flow. Tarball and
  hand-written unit migration is outside this change.
