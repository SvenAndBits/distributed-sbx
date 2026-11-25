# Bound reconciliation requests individually

Status: accepted 2026-10-19

## The Problem

A shared drain deadline makes a healthy reconciliation fail when cumulative topic work exceeds the
deadline.

## Options Considered

- Keep or enlarge the fixed aggregate reconciliation deadline.
- Parallelize reconciliation under the aggregate deadline.
- **Keep reconciliation free of an aggregate deadline, bound network requests individually, and give
  the subsequent drain its own budget.**

## Rationale

A fixed aggregate budget depends on topic count rather than the health of an individual dependency.
Existing per-HTTP GitHub timeouts and per-node request budgets permit finite sequential
reconciliation without adding concurrency, stricter provider timeouts, or retries. Keep GitHub's
ten-second HTTP timeout, five-second node request budgets, and a separate one-minute drain budget.

## Notes

Stop cancels the active parent throughout reconciliation and drain; completion cancels it after
drain finishes. Replacement is detected between bounded requests and before new topic-binding or
lifecycle commits, not through eager cancellation of a pre-registration reconciliation. Enrollment
ordering and registration/barrier semantics remain unchanged. A large pass may keep admission
waiting longer than a minute, and an in-flight provider request can finish before stale work exits.

This decision does not change lifecycle/admission policy. Genuine inventory/file transport or store
failures may still disconnect the exact current connection. Non-destructive topic-validation
isolation requires a separate design. See
[source retention](0029-retain-validated-topic-sources.md).
