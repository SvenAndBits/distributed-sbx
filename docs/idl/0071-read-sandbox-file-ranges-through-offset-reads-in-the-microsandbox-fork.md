# Read sandbox file ranges through offset reads in the microsandbox fork

Status: accepted 2026-11-06

## The Problem

Range requests and archive index reads need reads at an offset, but the microsandbox SDK's guest
file stream starts at the first byte only.

## Options Considered

- **Add offset reads, and inode and nanosecond mtime in file stat, to the gitii-labs microsandbox
  fork: the Go SDK, its native FFI library and request protocol, and the guest agent.**
- Run a `dd`-style command in the guest for each range, as the committed-copy read does.
- Serve sandbox files whole, under the transfer cap, with no ranges.

## Rationale

Offset reads make host and sandbox files behave the same. A guest process per range would make every
player seek start a process. Whole reads would leave sandbox videos over the cap without a player
and read whole zip files to list them.

## Notes

- Stat gains inode and nanosecond mtime so the node can build a validator that changes with the
  file; when the guest reports no mtime, the node sends no validator and treats `If-Range` as not
  matching.
- The guest reader reads in bounded blocks so parsers that walk many headers do not make one guest
  round trip per small read.
- The fork change ships as a fork release before the node uses it. The node moves `go.mod`'s replace
  directive, `setup/microsandbox.go`'s runtime tag and fork ref, and `packaging/runtime.sha256` to
  that release.
- Running VMs survive a node restart with their old guest agent. Offset reads are a new request
  type, so an agent without offset support rejects them as unknown instead of streaming from byte 0,
  and the node reports that refusal.
