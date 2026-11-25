# Show a snapshot of a native page under overlays

Status: accepted 2026-11-03

## The Problem

A topic browser tab is a `WebContentsView`, a native child composited above the whole hub document.
No tooltip, menu, select or dialog from the hub can paint over it, so the hub hides the view while
any overlay is open and the pane goes blank for as long as a tooltip is shown.

## Options Considered

- Keep hiding the view and accept the blank pane.
- Replace `WebContentsView` with the `<webview>` tag, which embeds the guest in the hub's layer tree
  so the DOM stacks over it.
- Render the page offscreen (`offscreen: true`) into a canvas in the hub document.
- Render overlays that cover the pane as transparent frameless child windows.
- **Capture the page with `capturePage` before hiding the view, show the image at the view's
  rectangle while the overlay is open, and remove it after the view is shown again.**

## Rationale

The blank pane is the only visible defect; the view's isolation (separate nonpersistent session, no
preload, navigation confined by the main process) is wanted and stays. `<webview>` would give the
DOM stacking for free but Electron ships it disabled and documents it as unstable, and it changes
the security boundary of every tab. Offscreen rendering is a canvas, but input, scrolling and typing
latency make it unsuitable for a pane people use. Transparent child windows need a second rendering
path per overlay and have known problems on Wayland.

A snapshot keeps the view, its isolation and its input path unchanged. The cost is one capture per
hide and a frozen image under the overlay instead of a live page. The capture runs while the view is
still visible: an IPC round trip, `capturePage`, a PNG encode on the main process and the image
decode in the hub. For a large high-DPI pane this is tens of milliseconds, so an opening overlay is
drawn clipped under the live view for several frames before the hide. Tooltips open with zero delay
in the hub, so this flip is visible and accepted.

## Notes

- Every overlay hides the view, whether or not it overlaps the pane; the hub does not test
  intersection. This was a deliberate choice: one rule, no geometry.
- A failed capture hides the view without an image, the behaviour before this record.
- A hidden or minimised window hides without a capture.
