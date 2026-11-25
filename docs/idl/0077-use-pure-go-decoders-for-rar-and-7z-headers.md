# Use pure-Go decoders for RAR and 7z headers

Status: accepted 2026-11-09

## The Problem

Archive listings need RAR metadata and compressed 7z headers without external programs or reading
entry payloads, following [ADR 0040](../adr/0040-parse-file-details-on-the-server-in-pure-go.md).

## Options Considered

- Implement RAR metadata and LZMA/LZMA2 decoding in `filedetails/`.
- Invoke an installed archive tool.
- **Use `github.com/nwaples/rardecode/v2` for RAR metadata and `github.com/ulikunitz/xz` for LZMA
  and LZMA2, with the 7z structural header reader in `filedetails/`.**

## Rationale

RAR's versioned headers and LZMA/LZMA2 decoding each exceed a few hundred lines of reliable code.
The two libraries are pure Go and expose the metadata or decoder operations needed by the shared
parser. RAR entries can be skipped by seeking, and 7z needs only its structural metadata and any
compressed header, not entry extraction. An installed archive program would add a dependency on
every node and hubd and would not satisfy the pure-Go decision.

## Notes

The project owns the 7z structural parser and malformed-input tests. Dependency updates must retain
seek-only RAR listing and bounded header reads; this adds two upstream libraries to maintain.
