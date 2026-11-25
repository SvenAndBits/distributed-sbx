# Stop private roots without freezing their process groups

Status: accepted 2026-10-24

## The Problem

Linux vfork blocks the spawning thread until its child execs or exits. The child initially shares
the parent's process group, including when its launcher will later call setsid. A group-wide STOP
can freeze a child created after the ancestry census, preventing both its exec and its parent's stop
acknowledgement. Waiting longer cannot resolve that dependency.

## Options Considered

- Retain group STOP and lengthen the deadline: the child still cannot exec while stopped.
- Accept blocked root threads as stopped: an arbitrary blocked thread may resume and fork.
- **Stop private processes individually, root first, with the existing all-thread barrier and
  repeated ancestry census. Retain the checked final group KILL.**

## Rationale

An individual root STOP does not reach an unseen vfork child. That child can finish exec, allowing
the parent to acknowledge STOP. Subsequent censuses capture escaped descendants after the root can
no longer fork. The final private-group KILL still covers unlisted group members. Individual
lifetime checks, shared-subtree classification, foreground-group refusal and rollback remain in
place.

Linux task death is distinct from whole-process death: a zombie leader can still have live worker
threads. Such a leader remains in ancestry capture, and the stop barrier checks the surviving
workers rather than accepting leader death as their acknowledgement. Unreadable executable metadata
still fails policy-enabled cleanup instead of authorizing signals.

A confirmed final-thread exit needs no further signal. An exiting leaf can leave the private set
even after its executable metadata disappears; an unresolved parent still fails classification
because its captured or retained children might belong to shared work. Native lifetime validation
precedes this omission.

## Notes

Native gated vfork and pthread-exit fixtures exercise the kernel dependencies without sleeps or
retrying cleanup. Shared-service preservation remains governed by ADR 0029 ("Preserve shared
opencode services during session cleanup", deleted) and IDL 0022 ("Inject shared-process protection
into PTY cleanup", deleted). Linux PTYs use these checks in both host and sandbox processes; macOS
retains its native stop acknowledgement and uses individual root stopping too.
