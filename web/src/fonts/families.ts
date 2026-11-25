/**
 * The two embedded Nerd Font families, by the names their own name tables
 * carry — `make fonts` writes the files, `globals.css` declares the faces
 * under these names, and a unit test holds the three together.
 *
 * Two families on purpose: the terminal is CaskaydiaMono so a TUI reads like
 * a terminal, and file and code views are Mononoki so a file pane visibly is
 * not one. Both are Nerd Fonts with the full glyph set, so prompt and TUI
 * icons render on machines that never installed a font.
 */

/** What the terminal draws with. Only xterm names it in JavaScript — the
 * canvas font string cannot read a CSS variable — so the fallback is spelled
 * here too. */
export const TERMINAL_FAMILY = 'CaskaydiaMono NF'
export const TERMINAL_FONT = `"${TERMINAL_FAMILY}", monospace`

/**
 * Every face of the terminal family at `size`, as the font strings
 * `document.fonts` speaks.
 *
 * Four, because the family is four files and a font string names exactly one of
 * them: asking for the regular face asks for nothing else. xterm takes the cell
 * width from the regular face and then draws bold, italic and bold-italic from
 * whatever is available at the time — so a face that has not been asked for is
 * a run of text that does not sit on the grid, and with a texture atlas behind
 * it, one that stays off the grid.
 */
export function terminalFaces(size: number): { regular: string; all: string[] } {
  const regular = `${size}px "${TERMINAL_FAMILY}"`

  return {
    regular,
    all: [regular, `bold ${regular}`, `italic ${regular}`, `bold italic ${regular}`],
  }
}

/** What file and code views are set in, reached in markup as `font-code`
 * via the `--font-code` token. */
export const CODE_FAMILY = 'Mononoki Nerd Font'
