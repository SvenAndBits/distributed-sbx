# Authorize media players with short-lived file links

## Status

accepted 2026-11-06

## Context

An audio or video element fetches its source itself, with range requests, and cannot attach an
`Authorization` header. In a browser the hub's same-site session cookie travels with the request. In
the desktop app the cookie lives in a private jar of the main process and API calls go through a
bridge, so a player URL loaded in the window carries no login
([ADR 0041](0041-serve-file-content-in-http-ranges-and-cap-only-whole-file-previews.md) has the
player stream).

Options considered: a hubd-minted link scoped to one file, used by browser and desktop alike; or a
desktop-only URL scheme whose main-process handler forwards range requests with the stored cookie,
leaving browsers on the cookie.

## Decision

hubd mints, for an authenticated operator, a short-lived media link that grants read access to one
file: a mount item version path, or a node file at a root and path in a topic and placement. The
link is valid for many range requests until it expires after five minutes, or until the login
session that minted it ends, whichever comes first. Browser and desktop use the same link. Agents
cannot mint media links. A link can also serve the file as an attachment, which gives Download a
streamed path for node files over the whole-file transfer limit.

## Consequences

- One player path for browser and desktop; no desktop-specific protocol handler.
- A new bearer credential exists: it is scoped to one file, read-only and short-lived, and it ends
  up in URLs, so it must be random, unguessable and never logged.
- A player that outlives the link must request a new one; the hub swaps the source and restores the
  playback position and paused state.
- The media route cannot use hubd's shared failure logging, which logs the request path.
- hubd chooses the link's content type and disposition at mint
  ([IDL 0072](../idl/0072-serve-inline-content-on-the-hub-origin-only-for-allowlisted-types.md));
  secret items and paths inside secret mounts are refused at mint.
