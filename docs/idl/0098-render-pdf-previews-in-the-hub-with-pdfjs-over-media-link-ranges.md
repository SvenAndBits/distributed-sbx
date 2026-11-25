# Render PDF previews in the hub with pdf.js over media-link ranges

Status: accepted 2026-11-22

## The Problem

The operator wants to read PDFs in the mounted-item pane and in session file tabs, on host and
sandbox nodes, in the browser and in the desktop app, without downloading them first.

## Options Considered

- The browser's built-in PDF viewer in an `iframe` on an inline media link. This needs the `sandbox`
  CSP dropped for PDFs on hubd's origin
  ([IDL 0072](0072-serve-inline-content-on-the-hub-origin-only-for-allowlisted-types.md)) and the
  PDF plugin enabled in the desktop app's webview, and the viewer differs between browsers.
- A server-rendered thumbnail of the first page. No pure-Go renderer exists, and a thumbnail does
  not let the operator read the document.
- **pdf.js (`pdfjs-dist`) in the hub, loaded only when a PDF preview opens. It reads the file
  through a short-lived media link
  ([ADR 0042](../adr/0042-authorize-media-players-with-short-lived-file-links.md)) with HTTP range
  requests
  ([ADR 0041](../adr/0041-serve-file-content-in-http-ranges-and-cap-only-whole-file-previews.md)),
  and draws each page on a canvas with a text layer for selection.**

## Rationale

pdf.js fetches the bytes as data, so hubd keeps serving PDFs as attachments with `nosniff` and the
`sandbox` CSP. No allowlist entry and no webview change are needed. The same code path works in the
browser and the desktop app because the media link carries its own authorization and hubd's CORS
already allows `Range` from both origins. Range reads let large PDFs open without the whole-file
preview cap. A PDF renderer is far larger than the few hundred lines below which the project writes
its own code, so it is a dependency and not code in this repository.

## Notes

- File details stay on the server
  ([ADR 0040](../adr/0040-parse-file-details-on-the-server-in-pure-go.md)): `filedetails` recognises
  a PDF by its `%PDF-` header as kind `document`, format `pdf`, with the header's PDF version. The
  parser version goes up so stored rows recompute (IDL 0070 ("Store file details per blob hash and
  recompute on a newer parser version", deleted)). pdf.js only renders; the page count comes from
  pdf.js.
- pdf.js runs without its scripting sandbox, so PDF JavaScript does not run, and the pinned build
  contains no `eval` or `new Function`. Links in a PDF are not followed.
- pdf.js's URL loader opens with a whole-file `GET` before switching to ranges, which sandbox node
  media refuses for files without a strong validator. The hub therefore hands pdf.js a range
  transport that sends every read with a `Range` header and renews an expired media link once on
  hubd's `404` without reopening the document.
- The pdf.js worker, CMaps, standard fonts and WASM decoders are bundled with the hub, as the hub
  cannot load scripts from another host.
- Secret items and paths in secret mounts get no media link, so they get no PDF preview.
