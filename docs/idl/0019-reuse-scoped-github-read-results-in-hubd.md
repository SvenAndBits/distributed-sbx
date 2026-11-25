# Reuse scoped GitHub read results in hubd

Status: accepted 2026-10-22

## The Problem

Independent hubd callers repeat validated GitHub repository reads even when upstream metadata has
not changed.

## Options Considered

- Slow all review polling while retaining repeated metadata reads.
- Cache only in each browser or within one poll pass.
- **Reuse validated metadata and complete connection catalogs in bounded, in-memory hubd caches with
  concurrent-request coalescing.**

## Rationale

Hubd is shared by all windows and both host and sandbox topics. Sharing upstream reads there removes
repeated traffic without making browser count determine GitHub load or reducing the normal PR
refresh frequency. Catalog discovery already supplies clone endpoints; reading them again every
minute adds no authority.

Cache identity includes the GitHub deployment, exact credential scope, and repository identity for
metadata. Account scopes use connection ID and revision. Project credential scopes use the project
ID and binding plus a SHA-256 digest of the current token, only as a private in-memory key. The
current project credential is read from the store before reuse; removal or a digest change evicts
the old scope. Never persist, log or expose that digest. Reuse must not combine credentials'
permission sets, reconnect a changed binding, or authorize an unaccepted Move. Topic-held provenance
remains distinct from cached provider metadata, following
[topic source retention](0029-retain-validated-topic-sources.md) and verified review identity (ADR
0028, deleted).

## Notes

Use a five-minute freshness interval, matching the existing catalog refresh cadence. Expiry prevents
new validation from old data. Credential changes, deployment changes and accepted project binding
changes invalidate cached authority. Only complete, validated successful results enter the success
cache. Concurrent callers share acquisition without letting one cancelled waiter cancel every
caller. Bound cache lifetime and remove obsolete revision entries. No persistent cache or schema
migration is introduced.

Catalog seeding preserves the listing credential and upstream ID, and serves a reader only if the
row supplies every provider-origin fact that reader validates. A generated web URL is not a
provider-returned web URL. Project-credential entries cannot be seeded from account catalogs.

While REST is paused, the same cache may retain an expired entry solely to match an exact watch
already verified before the pause. Only the PR matching lookup can request this mode; ordinary
lookups remain fresh-only. Fence retained evidence by deployment, credential scope, project and
upstream ID, session/topic and exact remote/branch or review evidence. Evict pins absent from the
current watched set. A fresh refusal, mismatch or failed refresh invalidates the pin. Pins cannot
provide candidates for new remotes, authorize a new binding, or change a Move. Existing review
identity verification still governs publication. This is retention within the metadata cache, not a
second store.

Fresh-validation operations, including credential Check, reconnect and both identity checks around
revision reads, never accept a cached validation. These caches do not change existing topic
initialization or Move settlement authority. Applicable pause behavior is owned by
[resource-scoped backoff](0020-scope-github-backoff-to-the-exhausted-resource.md).
