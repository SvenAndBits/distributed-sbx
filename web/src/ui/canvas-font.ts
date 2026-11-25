/**
 * Chromium 152 and 156 reject a canvas `font` value that starts with whitespace
 * and keep the previous font, which on a new canvas is `10px sans-serif`.
 * Chromium 150 and 158 accept it, as CSS does. Electron 44.11.1, 45.2.3 and
 * 45.3.1 ship the rejecting versions.
 *
 * xterm's WebGL renderer writes such a value for every glyph that is not
 * italic: its font string is `${style} ${weight} ${size}px ${family}` with an
 * empty style. The desktop app therefore drew regular and bold terminal text in
 * the canvas default font. The renderer draws glyphs on `HTMLCanvasElement`
 * contexts only, so `CanvasRenderingContext2D` is the one prototype to correct.
 */

/** A font value no canvas starts with, so an engine that keeps it accepted it. */
const PROBE = ' 11px monospace'

/** What holds a canvas context's `font` accessor. */
interface FontHolder {
  font: string
}

/** Whether `context` accepts a `font` value that starts with whitespace. */
export function acceptsLeadingWhitespace(context: FontHolder): boolean {
  context.font = PROBE

  return context.font.startsWith('11px')
}

/**
 * Replaces the `font` setter on `prototype` with one that removes leading
 * whitespace before the engine parses the value.
 */
export function acceptLeadingFontWhitespace(prototype: object, probe: FontHolder | null): void {
  // Caller validation: a browser that refuses a 2D context draws no canvas text.
  if (probe === null) return
  // Version handling: an engine that accepts the value keeps its own setter.
  if (acceptsLeadingWhitespace(probe)) return

  const accessor = Object.getOwnPropertyDescriptor(prototype, 'font')
  const set = accessor?.set
  // Caller validation: `prototype` must be the object that declares `font`.
  if (accessor === undefined || set === undefined) {
    throw new Error('The canvas context prototype has no font setter')
  }

  Object.defineProperty(prototype, 'font', {
    ...accessor,
    set(this: unknown, value: unknown) {
      Reflect.apply(set, this, [String(value).trimStart()])
    },
  })
}
