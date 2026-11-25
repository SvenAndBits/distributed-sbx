# Image fixtures

The 3×2 PNG, JPEG, GIF, BMP and TIFF images are generated with Go's image encoders and
`golang.org/x/image`. The EXIF variants retain the original image pixels and add camera,
orientation, exposure, timestamp and signed GPS tags. The SVG files exercise physical units and
viewBox dimensions.

`lossless.webp` and `lossy.webp` are the `blue-purple-pink.lossless.webp` and
`blue-purple-pink.lossy.webp` fixtures from `golang.org/x/image` v0.45.0's `testdata` directory.
Their BSD license is in `XIMAGE-LICENSE`.

`text.pdf` is a hand-written one-page PDF 1.4 file with a cross-reference table and the text
"Distributed PDF fixture" in Helvetica. The hub's PDF preview tests render it.
