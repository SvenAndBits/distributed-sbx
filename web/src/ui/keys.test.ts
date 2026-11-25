import { describe, expect, it } from 'vitest'

import { KEYS } from './keys.ts'

describe('the keys menu', () => {
  const all = KEYS.flat()

  it('sends every Ctrl chord as the control code a keyboard would', () => {
    for (const key of all) {
      const letter = /^Ctrl\+([A-Z])$/.exec(key.chord)?.[1]
      if (letter === undefined) continue

      expect(key.bytes, key.chord).toBe(String.fromCharCode(letter.charCodeAt(0) & 0x1f))
    }
  })

  it('sends the keys a phone keyboard has not got', () => {
    const bytes = Object.fromEntries(all.map((key) => [key.chord, key.bytes]))

    expect(bytes).toMatchObject({
      Esc: '\x1b',
      Tab: '\t',
      'Shift+Tab': '\x1b[Z',
      'Ctrl+\\': '\x1c',
    })
  })

  it('names every chord once, and says what each does', () => {
    const chords = all.map((key) => key.chord)

    expect(new Set(chords).size).toBe(chords.length)
    for (const key of all) expect(key.means, key.chord).not.toBe('')
  })
})
