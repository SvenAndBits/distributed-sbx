/**
 * jsdom has no layout engine. Its elements answer empty client rects, but its
 * `Range` has neither `getClientRects` nor `getBoundingClientRect`. jsdom also
 * reports a mounted editor as off-screen, so CodeMirror skips measuring it,
 * except on the animation frame after a transaction that scrolls into view (an
 * `undo`, an Enter, an accepted completion): the scroll target makes it
 * measure text through a `Range`, which throws whenever that frame lands before
 * the editor is unmounted. Every jsdom test that mounts an editor calls this.
 * It gives `Range` the same empty answers an element gives.
 */
export function rangeWithoutLayout(): void {
  Range.prototype.getClientRects = () => document.createElement('span').getClientRects()
  Range.prototype.getBoundingClientRect = () => new DOMRect()
}
