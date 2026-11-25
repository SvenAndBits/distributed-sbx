import type { Plugin } from 'vite'

import palette from '../../protocol/terminal-palette.json' with { type: 'json' }

/**
 * Writing the terminal's backdrop into the stylesheet at build time.
 *
 * `protocol/terminal-palette.json` is the one place the terminal's colours are
 * written: the node compiles it in and answers programs out of it, and the
 * bundle hands it to xterm. The stylesheet needs two of those values as well —
 * the padding around the canvas is painted by Tailwind, and a shade between it
 * and the cells is a seam the eye finds immediately — and a stylesheet cannot
 * import a JSON file.
 *
 * So this puts them there, before Tailwind reads the file. `globals.css` names
 * the token and leaves the value to this, which means there is no second copy
 * of a colour to go stale, and no build that quietly ships one: a stylesheet
 * that reaches Tailwind still saying `from-palette` is a build that failed
 * loudly rather than a terminal with a seam in it.
 */

/** What `globals.css` writes where the value goes. */
const SENTINEL = '--color-term: from-palette;'

/** paint writes the backdrop into `css`, or says why it could not. */
export function paint(css: string): string {
  if (!css.includes(SENTINEL)) {
    throw new Error(`terminal-palette: globals.css no longer says \`${SENTINEL}\``)
  }

  const { light, dark } = palette.backdrop

  return css.replace(SENTINEL, `--color-term: light-dark(${light}, ${dark});`)
}

/** terminalPalette is the plugin, which is `paint` and where to apply it. */
export function terminalPalette(): Plugin {
  return {
    name: 'terminal-palette',
    // Before `@tailwindcss/vite`, which is what turns this file into the
    // stylesheet everything else is painted from.
    enforce: 'pre',
    transform(code, id) {
      if (!id.endsWith('globals.css')) return null

      return paint(code)
    },
  }
}
