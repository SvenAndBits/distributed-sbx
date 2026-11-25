# Retain checkout read releases until node acknowledgment

Status: accepted 2026-11-05

## The Problem

A sandbox preparation holds a node checkout read lock from the hub's configuration read through the
VM's source copy. Configuration assembly can fail before the node accepts preparation. If the
release request then fails during a disconnect, no preparation remains to release the lock. A cache
check waiting for the write lock also prevents later preparations from acquiring read locks.

## Options Considered

- Send a best-effort release and abandon the failed operation immediately.
- Release read locks on disconnect or after a timeout.
- **Persist each potential read before sending its request, retain its release obligation until the
  node acknowledges deletion, and retry terminal or superseded releases through lifecycle draining
  and before reconnect reconciliation.**

## Rationale

A lost response does not establish whether the node acquired the lock. Recording the obligation
before the request covers both known reads and uncertain delivery. Disconnects and time limits do
not establish that an active preparation has finished copying its source, so they cannot authorize
unlocking. The node's existing retirement path waits for in-flight readers and preparation before
releasing the shared interval.

Lifecycle operation rows are replaced by later operations. A separate hub table retains release
obligations across replacement and hub restart. The existing drain provides retry opportunities
without another timer; reconnect settles releases before reconciliation can wait behind a cache
writer. Explicit successful release removes the obligation.

## Notes

- Current accepted or running operations retain their read intervals. A lost configuration response
  can be retried under the same operation identity.
- A failed file read does not retire its operation. When every reader in an interval failed and no
  preparation owns it, the node releases the lock and removes that retryable interval. A successful
  concurrent read keeps the interval held. Explicit retirement always retains its tombstone, even
  when a reader subsequently fails or is canceled.
- Topic deletion transfers cleanup to the durable topic-forget backlog, which retires that topic's
  reads before resource cleanup. The release table's topic foreign key can then cascade.
- The node retains one in-memory tombstone per retired operation until daemon exit, including when
  DELETE precedes GET or follows an already completed read. Late reads and preparation transfers are
  rejected rather than reacquiring an unstamped interval. Active HTTP readers and preparations still
  finish before their shared lock is released. Tombstones cannot expire or be dropped while the
  daemon runs: delayed transport requests may still arrive. They need no persistence because those
  requests cannot survive a daemon restart.
- This implements the checkout consistency boundary in
  [ADR 0039](../adr/0039-clone-sandbox-docker-working-disks-from-a-project-golden-disk.md).
