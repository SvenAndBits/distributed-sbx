---
default: patch
---

The PDF viewer ships Liberation Sans 2.1.5 under the SIL Open Font License 1.1 instead of the GPL-licensed Liberation Sans 1.07 that pdf.js carries. pdf.js uses it to draw Helvetica text in PDFs that do not embed the font, when the browser has no local Helvetica or Arial.
