# Record the verified exported project image

Status: accepted 2026-11-02

## The Problem

Project-image preparation can reject a successful import and repeat expensive work because its
export does not reproduce the earlier cache probe's digest.

## Options Considered

- Keep importing again until an export reproduces the preceding build's digest.
- Always export once, removing the unchanged-image cache-probe fast path.
- **Retain the verified cache-probe fast path, but make the actual export authoritative on a miss.**

## Rationale

The probe is a lookup hint, not evidence of a later export's bytes. Cache eviction, changed inputs
or a repeated build step can change that result. A valid cache hit should still avoid transferring a
multi-gigabyte archive; a miss must not depend on successive builds agreeing.

On a miss, export at most one OCI archive. Use its actual digest to choose the canonical
digest-derived runtime reference. Import that exact archive at most once, unless the exported image
is already held and verified. Inspect the runtime's digest before recording a topic's claim or
booting. A probe/export difference is not a retry condition. Exporter/importer failure, failed
inspection or runtime bytes different from the export fail preparation instead of blessing the wrong
image.

## Notes

- Preserve digest-keyed sharing, topic claims, last-claim cleanup and existing index entries/fields.
  Existing images and references need no migration. This is a reversible node-internal policy, not a
  protocol or persisted-format change.
- Use a node-local per-digest lock shared by inspection/import/publication and release. Failed,
  cancelled or stale work must not remove an adopted image or another active import. Equal digests
  from different project builders require the same coordination; unrelated builds remain concurrent.
  Do not add a generic custody state machine for this critical section.
- A miss may still execute a probe build and an export build. It cannot repeat export/import to
  chase a changing digest. Archive transport is recorded in
  [IDL 0065](0065-stage-one-oci-archive-before-runtime-import.md).
- Temporary storage follows
  [ADR 0024](../adr/0024-keep-sandbox-runtime-state-under-one-node-owned-data-root.md). Builder
  identity remains governed by
  [IDL 0050](0050-key-sandbox-builders-by-upstream-project-identity.md).
