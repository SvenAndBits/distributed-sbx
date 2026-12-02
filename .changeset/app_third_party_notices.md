---
default: patch
---

The hub bundle and the desktop app carry `THIRD_PARTY_NOTICES.txt` with the licence of every bundled npm package and of the embedded fonts, the Nerd Fonts glyph sets, Lucide and the Material file icons, and of the pdf.js character maps, standard fonts (among them Liberation Sans under the GPL v.2 with font exceptions), image decoders and colour profile shipped under `pdfjs/`. The desktop app also carries `THIRD_PARTY_NOTICES.txt` for the npm packages its main process loads. The guest OpenCode login plugin bundle carries its own. A bundled package with a licence outside the permissive allowlist fails the build.
