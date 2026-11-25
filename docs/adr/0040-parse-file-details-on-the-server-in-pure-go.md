# Parse file details on the server in pure Go

## Status

accepted 2026-11-06

## Context

The hub previews files in two places: the mounted-item pane on the Files & Folders screen, which
reads content from hubd's mount store (ADR 0018 ("Store mounted item content as content addressed
files in hubd", deleted)), and session file tabs, which read working-tree files from a node on the
host or in a sandbox.

The operator wants image, audio, video and archive previews with format details: dimensions, color
model, EXIF, codec, bitrate, sample rate, channels, duration, frame rate, archive entries. Browsers
expose no codec of a playing file, so something must parse the file.

Options considered: JavaScript libraries in the hub over partial downloads; one WASM MediaInfo build
in the hub; ffprobe on hubd and every node; pure-Go parsers on the server.

## Decision

- One pure-Go package parses file details for images, audio, video and archives. hubd and the node
  both import it. No external binary such as ffprobe is required.
- hubd computes details for stored mount content and saves them; the node computes details for a
  working-tree file on request and keeps nothing.
- Secret mount items get no details, and the node refuses details for paths inside a secret mount,
  so no MCP caller receives secret-derived data.

## Consequences

- One parser implementation serves both views, both placements and the MCP details tools; the hub
  carries no parsing libraries.
- Each container format needs its own Go parser; adding a format is Go work in one package, shipped
  with hubd and node.
- Details can be computed when content is stored, before anyone opens a preview; how they are
  stored: IDL 0070 ("Store file details per blob hash and recompute on a newer parser version",
  deleted).
- Parsers read through an `io.ReaderAt`, which in a sandbox needs offset reads of guest files
  ([IDL 0071](../idl/0071-read-sandbox-file-ranges-through-offset-reads-in-the-microsandbox-fork.md)).
  Players and Download use HTTP ranges
  ([ADR 0041](0041-serve-file-content-in-http-ranges-and-cap-only-whole-file-previews.md)).
