# Retain validated repository sources per topic

Status: accepted 2026-10-19

## The Problem

Reconciliation must recover missing topic checkout provenance without repeatedly querying the
provider or inventing a repository hostname.

## Options Considered

- Backfill public GitHub clone URLs from project names and numeric IDs.
- Discover endpoints on every reconciliation and configuration check.
- Initialize all unbound topics of a project from one discovery.
- **Retain validated provider discovery per topic, reusing discovery results within one
  reconciliation pass.**

## Rationale

Project names and IDs do not establish the hostname when GitHub Enterprise is configured. Discovery
initializes missing provenance; it does not authorize changing an established binding or all sibling
topics. Accepted Move is explicit operator-authorized project-wide namespace authority and remains
distinct from discovery. Topic-specific conditional initialization under the owning node gate and
exact-connection fence limits the new authority to the topic being reconciled.

## Notes

No schema migration is needed. Existing bindings and immutable command/SSH history stay intact.
Empty bindings still need provider access on their first discovery; failures are cached only for the
active pass, never persisted as bindings. New boot refresh and accepted Move keep their existing
authority. Existing project-fact settlement and credential fallback ordering remain unchanged; this
decision adds no deferred settlement mechanism. See
[request lifetime](0031-bound-reconciliation-requests-individually.md).
