import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'

import { paint } from '../../vite/terminal-palette.ts'
import { BACKDROP, TERMINAL_THEME } from './palette.ts'

/**
 * The palette has three readers — the node, this bundle and the stylesheet —
 * and the third cannot import a JSON file, so a build step puts the value in.
 * This is what fails if that step stops finding where to put it.
 */

const css = readFileSync(join(import.meta.dirname, '..', 'globals.css'), 'utf8')

describe('the terminal palette', () => {
  it('leaves the backdrop token for the build to fill in', () => {
    // The stylesheet names the token and nothing else. A colour written here as
    // well would be a second copy, which is the thing this file exists to stop.
    expect(css).toContain('--color-term: from-palette;')
    expect(css).not.toContain(BACKDROP.dark)
  })

  it('fills it with the same two shades xterm fills the cells with', () => {
    // `--color-term` paints the padding the canvas sits in, BACKDROP paints the
    // cells. A shade between them is a seam the eye finds immediately.
    expect(paint(css)).toContain(`--color-term: light-dark(${BACKDROP.light}, ${BACKDROP.dark});`)
  })

  it('fails the build rather than shipping a stylesheet it could not fill', () => {
    expect(() => paint(':root { --color-term: #000; }')).toThrow('from-palette')
  })

  it('names the sixteen xterm draws with', () => {
    expect(Object.keys(TERMINAL_THEME)).toEqual([
      'foreground',
      'cursor',
      'selectionBackground',
      'black',
      'red',
      'green',
      'yellow',
      'blue',
      'magenta',
      'cyan',
      'white',
      'brightBlack',
      'brightRed',
      'brightGreen',
      'brightYellow',
      'brightBlue',
      'brightMagenta',
      'brightCyan',
      'brightWhite',
    ])
  })

  it('is written in one spelling, so nobody has to translate it', () => {
    for (const [name, colour] of Object.entries({ ...TERMINAL_THEME, ...BACKDROP })) {
      expect(colour, name).toMatch(/^#[0-9a-f]{6}$/)
    }
  })
})
