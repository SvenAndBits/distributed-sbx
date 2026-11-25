# Authorize golden builder pulls through a node-minted project caller

Status: accepted 2026-11-02

## The Problem

The golden disk builder pulls from registries approved with `guest: true`, but every vault grant and
every registry-token caller is a topic, and a builder is not one.

## Options Considered

- Borrow the bearer of the topic whose lifecycle triggered the build.
- A hub-issued project bearer and a new token-issuing route.
- **The node mints a `golden` bearer scoped to the node and project, exactly as it mints topic
  bearers, and the hub's registry-token route gains a golden variant that takes a project instead of
  a topic. hubd resolves the grant among the unretired `guest` grants of the project's non-archived
  topics on that node, with vault enabled and a current access epoch, newest approval first. A host
  without such a grant is skipped and named in the cache report.**
- The same, but archived topics' grants also authorize the builder.

## Rationale

Topic bearers are already node-minted and checked against node memory; the hub trusts the node's
tunnel identity, not the bearer. A hub-issued bearer would add a route and a second trust path for
no gain. Borrowing a topic's bearer breaks when that topic is archived or deleted during the build,
which is the archival rebuild case. Approvals stay per topic because a project-level approval would
be a new table and screen. The operator kept today's invariant that archived topics authorize
nothing: when every topic of a project on a node is archived, a rebuild skips private refs and the
next Unarchive or creation triggers a check that has credentials again.

## Notes

- `golden` is the caller kind because `build` is already the grant kind of the guest registry path
  in `vault/grants.go`.
- See [ADR 0039](../adr/0039-clone-sandbox-docker-working-disks-from-a-project-golden-disk.md).
