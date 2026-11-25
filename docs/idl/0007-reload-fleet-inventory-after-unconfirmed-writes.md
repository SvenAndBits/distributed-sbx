# Reload Fleet inventory after unconfirmed writes

Status: accepted 2026-10-20

## The Problem

A disconnected or unreadable write response can leave the Fleet editor unable to determine whether
hubd committed a change.

## Options Considered

- Retry the mutation automatically or adopt the next background poll in the open editor.
- Block only the editor that submitted the mutation.
- **Block inventory writes in the Fleet screen's `useFleet` instance until an explicit reload, with
  all inventory dialogs closed.**

## Rationale

Automatic retries can create duplicate credentials, and an editor-local block disappears on close.
The hook owns both the write lock and inventory installation, so it can block before unlocking and
reject late reads. Only HTTP 400–499 failures are definitive refusals; transport errors, malformed
success responses, HTTP 5xx and inconsistent credential inventories require recovery. The client
cannot infer rollback from a server error.

The recovery banner retains the observed inventory and has its own loading/error state. Ordinary
refreshes and polls cannot unlock writes. An open editor remains closeable; an open Remove
confirmation remains cancelable. A successful explicit reload supplies the next editor's snapshot,
without replaying the old draft.

## Notes

A server write may still finish after a recovery read. Fleet's revision check rejects a later
mutation based on an older observation; that conflict requires review rather than silent retry. This
decision does not change pending-connection approvals or terminate SSH connections.
