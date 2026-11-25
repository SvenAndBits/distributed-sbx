import { describe, expect, it } from 'vitest'

import { redraw, redrawNeeded } from './faces.ts'

/** A terminal that records what was done to it. */
function terminal(): {
  options: { fontFamily?: string }
  rows: number
  refresh(start: number, end: number): void
  refreshed: [number, number][]
} {
  const refreshed: [number, number][] = []

  return {
    options: { fontFamily: 'monospace' },
    rows: 24,
    refresh(start, end) {
      refreshed.push([start, end])
    },
    refreshed,
  }
}

describe('a terminal waiting for its faces', () => {
  // The states a pane goes through between opening and having all four files,
  // named by what the operator would be looking at.
  it('opens in the fallback and stays there until the regular face lands', () => {
    expect(redrawNeeded({ arrived: 0, drawn: 0, promoted: false, regular: false })).toBe(false)
  })

  it('takes the family the moment the regular face lands', () => {
    expect(redrawNeeded({ arrived: 1, drawn: 0, promoted: false, regular: true })).toBe(true)
  })

  it('redraws again when bold follows the regular face', () => {
    expect(redrawNeeded({ arrived: 2, drawn: 1, promoted: true, regular: true })).toBe(true)
  })

  it('redraws for the italics too, one file at a time', () => {
    expect(redrawNeeded({ arrived: 3, drawn: 2, promoted: true, regular: true })).toBe(true)
    expect(redrawNeeded({ arrived: 4, drawn: 3, promoted: true, regular: true })).toBe(true)
  })

  it('leaves a terminal alone once nothing has moved', () => {
    expect(redrawNeeded({ arrived: 4, drawn: 4, promoted: true, regular: true })).toBe(false)
  })
})

describe('redraw', () => {
  it('sets the family, clears the atlas, refits and repaints every row', () => {
    const screen = terminal()
    const cleared: number[] = []
    const refits: number[] = []
    const atlas = {
      clearTextureAtlas() {
        cleared.push(screen.refreshed.length)
      },
    }

    redraw(screen, '"CaskaydiaMono NF", monospace', atlas, () => refits.push(1))

    expect(screen.options.fontFamily).toBe('"CaskaydiaMono NF", monospace')
    // Cleared once, and before the rows were repainted — the glyphs rasterized
    // without this face are what the atlas is holding, so dropping that line
    // leaves bold half a cell out of the grid with every other assertion here
    // still passing.
    expect(cleared).toEqual([0])
    expect(refits).toHaveLength(1)
    expect(screen.refreshed).toEqual([[0, 23]])
  })

  it('redraws a terminal that has no atlas, because WebGL was refused', () => {
    const screen = terminal()

    redraw(screen, '"CaskaydiaMono NF", monospace', null, () => {})

    expect(screen.refreshed).toEqual([[0, 23]])
  })
})
