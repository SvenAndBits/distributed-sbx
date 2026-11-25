import palette from '../../../protocol/terminal-palette.json'
import type { Theme } from './theme.ts'

/**
 * The colours a terminal is drawn in, read from the file the node reads.
 *
 * `protocol/terminal-palette.json` is the single source: the node compiles it in
 * and sets its emulator from it, so a program asking what colour this terminal
 * draws on gets an answer that is true of the window on the operator's screen.
 * Declaring the same colours here again would make that answer a coincidence.
 */

/**
 * The sixteen, the foreground, the cursor and the selection — everything that
 * does not move with the operator's theme.
 *
 * That is a decision rather than an omission. What is drawn on this screen is a
 * TUI choosing colours out of this palette on a machine somewhere else — it has
 * no idea the page around it has a theme, and a light terminal would mean asking
 * every harness a question none of them can be asked. So the terminal is a dark
 * well in both, and the only thing that moves is how deep it sits against the
 * page, which is the backdrop below.
 */
export const TERMINAL_THEME = {
  foreground: palette.foreground,
  cursor: palette.cursor,
  selectionBackground: palette.selectionBackground,
  ...palette.ansi,
}

/**
 * The one colour that moves with the theme: how deep the well is against the
 * page behind it.
 *
 * The same two values are `--color-term` in `globals.css`, which paints the
 * padding this canvas sits in — a shade of difference between them is a seam
 * the eye finds immediately. A stylesheet cannot read this file, so the test
 * beside it holds the two together.
 *
 * The node answers a program with the dark one. Both are the same answer to
 * the question a program is really asking, which is whether it is drawing on
 * something light or something dark.
 */
export const BACKDROP: Record<Theme, string> = palette.backdrop
