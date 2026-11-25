# Serve file content in HTTP ranges and cap only whole-file previews

## Status

accepted 2026-11-06

## Context

Both file views read the whole file in one response. The node reads the file into memory first and
refuses files over 32 MiB, and hubd's proxy aborts a response still streaming 30 s after the request
started. A whole-file download before every preview does not scale to long videos, and parsers
([ADR 0040](0040-parse-file-details-on-the-server-in-pure-go.md)) need reads at an offset, for
example a zip's central directory at its end.

Node responses cross the reverse tunnel, which keeps no per-stream flow control: a stream whose
reader stops draining (a paused player) is dropped once more than its backlog (1 MiB) is queued for
longer than its stall interval.

Options considered: keep whole downloads with one cap on every rich preview; serve HTTP range
requests and cap only the previews that need the whole file.

## Decision

- hubd mount content, node file content and hubd's node proxy serve HTTP range requests, so players
  stream and seek and parsers read only the bytes they need. Ranged reads are not subject to the
  node's whole-file transfer limit.
- A ranged response from a node carries at most a chunk smaller than the tunnel's backlog. When a
  client needs more than one chunk in one response (a download, a long range), hubd assembles it
  from successive bounded node ranges, pinned to the first chunk's validator, and cuts the response
  if the file changes.
- Previews that need the whole file (image display, compressed tarball listings) are refused above
  an operator-set cap, 32 MiB by default. Node whole reads stay under the node's transfer limit.

## Consequences

- Audio and video play and seek at any size; zip, 7z and rar list at any size.
- hubd's proxy deadline applies to response headers, not to streamed bodies.
- Ranged reads need a validator that changes with the file, on host and in the guest.
- Sandbox files need offset reads in the microsandbox fork
  ([IDL 0071](../idl/0071-read-sandbox-file-ranges-through-offset-reads-in-the-microsandbox-fork.md)).
- Players cannot carry the login in the desktop app:
  [ADR 0042](0042-authorize-media-players-with-short-lived-file-links.md).
- Inline content on hubd's origin is limited to allowlisted types:
  [IDL 0072](../idl/0072-serve-inline-content-on-the-hub-origin-only-for-allowlisted-types.md).
