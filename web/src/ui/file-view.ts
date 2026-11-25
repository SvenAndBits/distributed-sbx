import { number } from './format.ts'
import { HIGHLIGHT_CAP, languageFor } from './highlight.ts'

/**
 * What a file's bytes are shown as: the pure half of the file pane, kept out
 * of the component so the decision can be tested without a fetch or a screen.
 *
 * Five answers, decided in order. A name with an image extension is an image
 * — the extension rather than the server's sniff, because the sniff cannot
 * tell an SVG from any other XML and the object URL needs a type the browser
 * will render. Anything else that decodes as UTF-8 is markdown, highlighted
 * code, or plain text, by the name and shebang — with `HIGHLIGHT_CAP` sending anything
 * huge to plain text, whatever it is called, because rendering it would hang
 * the tab. What is left is none of those, and the pane can only say what it
 * is and how big.
 */

export type Decided =
  | { kind: 'image'; mime: string }
  | { kind: 'markdown'; source: string }
  | { kind: 'code'; text: string; language: string }
  | { kind: 'text'; text: string }
  | { kind: 'other'; type: string; size: number }

/** The images the pane shows, by extension, with the type the `img` needs. */
const IMAGES: Record<string, string> = {
  png: 'image/png',
  jpg: 'image/jpeg',
  jpeg: 'image/jpeg',
  gif: 'image/gif',
  webp: 'image/webp',
  avif: 'image/avif',
  svg: 'image/svg+xml',
}

/** Rendered as a document rather than shown as source, by extension. */
const MARKDOWN = new Set(['md', 'markdown'])

/**
 * How `bytes`, arrived under `name` with the server's `sniffed` type, should
 * be shown. The name decides images and markdown; the name or shebang picks
 * a grammar. The bytes decide whether there is a text at all.
 */
export function decide(name: string, bytes: Uint8Array, sniffed: string): Decided {
  const mime = IMAGES[extension(name)]
  // An empty new file has no image bytes yet; it must open as editable text.
  if (mime !== undefined && bytes.length > 0) return { kind: 'image', mime }

  let text: string
  try {
    text = new TextDecoder('utf-8', { fatal: true }).decode(bytes)
  } catch {
    return { kind: 'other', type: sniffed, size: bytes.length }
  }

  // The cap gates markdown too: marked walks the text on the main thread the
  // same way the highlighter does, and a huge one is better plain than frozen.
  if (bytes.length > HIGHLIGHT_CAP) return { kind: 'text', text }
  if (MARKDOWN.has(extension(name))) return { kind: 'markdown', source: text }

  const language = languageFor(name, text)
  if (language !== undefined) return { kind: 'code', text, language }

  return { kind: 'text', text }
}

/**
 * Whether what `decide` answered is a file the pane opens editable.
 *
 * The same cap that gates highlighting gates editing, for the same reason:
 * past it CodeMirror is given the characters and nothing else — no grammar,
 * and now no history or indentation either — because the state those need for
 * a file that big is what freezes the tab. Everything the pane cannot show as
 * text is read-only because there is nothing to type into: an image is
 * pixels, and bytes that are not UTF-8 would be destroyed by a round trip
 * through a string.
 *
 * `size` is the byte count and not the string's length: the cap is about the
 * bytes on the wire, and a file of multi-byte characters is bigger than its
 * text is long.
 */
export function editable(shown: Decided, size: number): boolean {
  if (size > HIGHLIGHT_CAP) return false

  return shown.kind === 'text' || shown.kind === 'code' || shown.kind === 'markdown'
}

/**
 * Whether a file of this size gets the Changes face at all.
 *
 * The diff is computed and drawn on the main thread the same way the
 * highlighter parses, so the cap that keeps a huge file plain keeps it
 * undiffed too. Both copies are asked: a working copy over the cap is not
 * offered the face, and a committed copy over it — a file that shrank since
 * the commit — says so instead of freezing the tab it was opened in.
 */
export function diffable(bytes: number): boolean {
  return bytes <= HIGHLIGHT_CAP
}

/** The extension, lowercased, or nothing for a name without one. */
function extension(name: string): string {
  const dot = name.lastIndexOf('.')

  return dot <= 0 ? '' : name.slice(dot + 1).toLowerCase()
}

/**
 * A byte count said the way a person reads one. Two units are enough: the
 * transfer is capped at 32 MiB, so nothing here is ever gigabytes.
 */
export function sized(bytes: number): string {
  if (bytes < 1024) return `${number(bytes)} B`
  if (bytes < 1024 * 1024) return `${number(bytes / 1024, 1)} KiB`

  return `${number(bytes / (1024 * 1024), 1)} MiB`
}
