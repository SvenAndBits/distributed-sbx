# Retain killed descendant identities until confirmed gone

Status: accepted 2026-10-26

## The Problem

A retry must not report successful PTY termination merely because the root was reaped while a
previously targeted descendant remains unresolved.

## Options Considered

- Rediscover descendants from the root PID on each attempt.
- Treat root reaping as completion even when descendant confirmation failed.
- **Retain successfully targeted descendant lifetimes on `Process` and serialize termination through
  confirmation.**

## Rationale

Root exit removes ancestry links, and reaping permits root PID reuse. Neither establishes that an
escaped descendant has disappeared. A successful KILL can leave an unreaped descendant in the
process table; repeating signals does not make its reaper act sooner.

`Process` retains each descendant identity after its individual KILL or checked root-group KILL
succeeds, including when a later signal boundary fails. A retry confirms these identities before
attempting further root cleanup. It neither signals pending identities again nor uses the reaped
root PID to rediscover them. Existing native birth-token checks distinguish disappearance from PID
reuse. Only successful confirmation clears pending custody. The entire attempt is serialized
separately from the PTY mutex so the output pump can reap the root during confirmation.

This preserves the existing error-based node custody contract: a failed termination retains its
runtime or terminal for a later cleanup attempt. Shared-process classification and signal boundaries
remain governed by ADR 0029 ("Preserve shared opencode services during session cleanup", deleted)
and IDL 0022 ("Inject shared-process protection into PTY cleanup", deleted).

## Notes

Host PTYs and host-side sandbox PTYs use the same implementation. Guest exec termination and
whole-VM shutdown keep their separate boundaries. Confirmation and request deadlines are unchanged.
