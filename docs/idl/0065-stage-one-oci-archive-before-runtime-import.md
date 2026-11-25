# Stage one OCI archive before runtime import

Status: accepted 2026-11-02

## The Problem

The node needs the exported image's actual digest before importing it under a digest-derived
reference, without rebuilding the image or keeping two complete temporary archives.

## Options Considered

- Stream directly into an importer named after the probe, before the actual digest is known.
- Stream under a provisional reference, then add runtime retagging and provisional-reference
  custody.
- **On a cache miss, export once into a node-owned temporary OCI archive, then import the completed
  file with the existing `msb image load --input` command.**

## Rationale

BuildKit's export metadata identifies the completed archive before import begins. The runtime can
then receive its canonical digest-derived reference, preserving the existing index structure and
sharing model described by [IDL 0066](0066-record-the-verified-exported-project-image.md).

The current stdin importer already spools the entire stream to a temporary file before loading it.
Passing an existing file moves ownership of that one spool to the node; it does not require a second
full archive, a new runtime API or extra image tags. Import reads the completed file directly.

## Notes

- Staging is private, operation-owned temporary data under a node-named directory of the configured
  data root, following
  [ADR 0024](../adr/0024-keep-sandbox-runtime-state-under-one-node-owned-data-root.md). It is not a
  retained archive cache or a new configuration setting.
- Retain the current uncompressed OCI export options. Do not buffer the archive in memory, re-export
  to rename it, or feed the completed file back through stdin and create another spool.
- Restrict staging-directory and archive permissions. Give every operation a fresh directory and
  archive path. Delete owned staging artifacts after success, failure and cancellation. Sweep the
  dedicated staging directory once at node/builder startup, before accepting preparations, not while
  this node has active exports. A surviving orphan exporter may finish writing its unlinked file
  descriptor but cannot affect a new operation's unique path. One node owns the data root;
  shared-root multiprocess coordination is not introduced here. Do not sweep runtime images, claims
  or operator data, and report cleanup failures.
- Import only completed exports. Preserve the actual filesystem, exporter and importer errors,
  cancellation and progress reporting; do not reclassify them as a digest mismatch.
- Existing cached images, index fields, builder keys and runtime paths are not renamed or migrated.
  A newly added staging directory introduces no installed-machine key rename or data relocation.
