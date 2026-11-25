# Pin open file descriptors for media authorization

Status: accepted 2026-11-10

## The Problem

A media link names a node path for five minutes. An agent can replace that path with a symlink after
minting, including before the first byte range. Checking the path at mint is insufficient. Resolving
and checking it again immediately before an ordinary path-based read still leaves a window in which
the read can follow a different target. Each assembled chunk has this boundary.

## Decision

The hub fetches node media through `/files/media-content`, a range-only hub route. The node checks
secret exclusion against the file that will supply the bytes on every request, not just at mint.
Node file details use the same pinned opens so the mint's parser also cannot follow a replacement
target after checking it.

On the host, canonical confinement resolution is followed by descriptor-relative `openat` calls with
`O_NOFOLLOW` on every component. The final descriptor supplies both metadata and bytes. A symlink
introduced after resolution fails, and changing a name after opening cannot retarget the descriptor.

In the sandbox, the SDK filesystem API supports offset reads but does not return an opened-file
handle. Its existing streaming exec and stdin APIs can hold a shell descriptor open instead. The
node obtains that descriptor's actual target from `/proc`, excludes secret targets, and directs all
stat and offset reads for the chunk through `/proc/<holder-pid>/fd/3`. The holder remains live until
the chunk is read and validated. A newline sent through the SDK's cancellation-aware `WriteCtx`
releases it; production cleanup never calls the uncancellable stdin `Close`. Release and the
graceful wait share a five-second deadline. A failed write or wait, or a cancelled request, requires
`Kill` and a confirming `Wait` under an independent ten-second cleanup deadline.

Only confirmed exit or confirmed failure to start permits the SDK's local exec/stdin registry
entries to be released. If exit cannot be confirmed, cleanup returns an error and retains the SDK
control handle rather than discarding ownership of an unknown process. Successful HTTP responses
close their pin before sending headers; earlier error paths report cleanup failures without request
URLs or file paths. No new SDK protocol, helper binary or installed file is required.

## Alternatives

- Re-resolve and check before each ordinary read: rejected because the checked path and read can
  still refer to different files.
- Pin only the first chunk's validator: retained for version integrity, but not authorization; a
  secret can become the first snapshot before any validator has been selected.
- Add descriptor operations to the runtime SDK and guest agent: provides a direct API, but the
  existing exec lifecycle and filesystem offset reader already supply the required descriptor
  ownership without another runtime release.

## Consequences

Both placements exclude secret targets even after minting and at subsequent chunk boundaries. Node
media never falls back to the ordinary secret-capable whole-file reader. A changed validator causes
hubd to abort as before. Each sandbox chunk starts a small descriptor holder, adding exec overhead
while keeping buffering bounded and requiring no frontend API change.
