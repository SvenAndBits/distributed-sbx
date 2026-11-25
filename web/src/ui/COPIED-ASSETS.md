# Copied icon sources

## Lucide

The comparison baseline is Lucide 1.70.0, commit `b826f0c527e1498f5e46f41ca0277ccab144bf31`:

- Source: <https://codeload.github.com/lucide-icons/lucide/tar.gz/refs/tags/1.70.0>
- Archive SHA-256: `d8bcc20e40d81fb8fd63026f93a862a60bd2ee587079a91a083432176796e0bf`
- Drawings: `icons/<name>.svg` in that archive.
- License: `LICENSE.lucide`, byte-identical to the archive's `LICENSE`, including the ISC and
  Feather MIT notices.
- License SHA-256: `b495047bd93a9b06913511076f504daba17d5bbeb3e0650f3bb53a4220329c57`.

`icons.tsx` retains the product's drawing variants, 24-unit view box, round strokes, menu marker,
sizes and filled favourite state. The following copied glyphs have the same drawing nodes as the
baseline, ignoring attribute and node order:

`code`, `plus`, `info`, `archive`, `rotate-ccw`, `circle-x`, `activity`, `upload`, `chevron-left`,
`chevron-right`, `key-round`, `bot`, `folder-input`.

These retain local drawing nodes that differ from the baseline:

`external-link`, `globe`, `box`, `server`, `star`, `pencil`, `download`, `bookmark`, `notebook-pen`,
`circle-check`, `bookmark-x`, `archive-restore`, `users`, `trash-2`, `move`, `log-out`, `ban`,
`triangle-alert`, `ethernet-port`, `search`, `copy`.

Upstream names `archive-restore`, `trash-2` and `triangle-alert` resolve through the release's own
aliases to `archive-arrow-up`, `trash` and `triangle-exclamation-point` respectively. No alias
handling is needed in the product: these are copied drawings, not runtime imports.

`shared-conversation.tsx` retains its local `link-2` variant and accessible shared-conversation
mark.

The release no longer contains `github`. `GithubIcon` matches the drawing nodes at the last
pre-removal primary source:
<https://raw.githubusercontent.com/lucide-icons/lucide/7327637532989a179109fec48c760a75ce1518b4/icons/github.svg>.
That SVG's SHA-256 is `793554449a3078923edeeff585ecc04c44b0d8de17f7e6b5b0e74399f0fd744b`. The
retained drawing remains covered by `LICENSE.lucide`.

Material file and port icons have their own generated provenance in
[`file-icons/PROVENANCE.md`](file-icons/PROVENANCE.md).

## Animated rocket

Primary source:
<https://raw.githubusercontent.com/pqoqubbw/icons/4662fff2b60fdcf4751b32013606756caf7c4c26/icons/rocket.tsx>.
Source SHA-256: `661a7590d1b8eb5b4187c7994dfa1cee203c2f432b81281641cb6716ea7f4d31`.

The MIT license at the same commit is
<https://raw.githubusercontent.com/pqoqubbw/icons/4662fff2b60fdcf4751b32013606756caf7c4c26/LICENSE>,
SHA-256 `b77c01c81935b05f8f5ec43652cd6a29675e1b1b7505ac66cd9ac1f4ef4ac3ef`. Its complete text is
retained in `rocket.tsx` and, with an attribution header, in
`web/public/lucide-animated-LICENSE.txt`.

`rocket.tsx` retains the upstream static paths, five flame paths, movement targets and durations.
The local adaptation uses explicit idle, once and running modes instead of hover/ref controls,
honours reduced motion, uses the hub's size/colour tokens, and restarts timing on mode changes. It
retains its local easing, repeat direction and default keyframe spacing rather than changing
animation behaviour to match upstream's hover animation.
