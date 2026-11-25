# Serve inline content on the hub origin only for allowlisted types

Status: accepted 2026-11-06

## The Problem

Players and image previews need file content served inline, but stored items and node files are
written by agents, and content rendered inline on hubd's origin could run script with the operator's
session.

## Options Considered

- Pass through the node's sniffed `Content-Type`, or sniff stored content.
- Serve previews from the isolated artifact origin under the relay host (ADR 0002 ("Limit artifact
  origin writes to scenario acknowledgements", deleted)).
- **Serve inline on hubd's origin only with a type hubd chooses from parsed details and an allowlist
  of audio, video and raster image types; everything else as an attachment, with `nosniff` and a
  sandboxing CSP.**

## Rationale

Sniffed types include HTML and SVG, which run script. A relay host is optional for a hub, and
without one artifacts are unavailable, so previews on the artifact origin would disappear on hubs
without a relay. Audio, video and raster images do not execute in the document, so an allowlist on
hubd's origin is safe and always available.

## Notes

- Node file content through hubd's proxy (`/files/content`, `/files/head`) is always an attachment;
  inline node content is served only through media links
  ([ADR 0042](../adr/0042-authorize-media-players-with-short-lived-file-links.md)), whose type hubd
  chooses at mint.
- SVG stays an attachment on hubd's origin; the hub displays it from a `blob:` URL in an `img`
  element, which does not run its scripts.
