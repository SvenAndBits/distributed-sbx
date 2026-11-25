import { afterEach, describe, expect, it } from 'vitest'

import { DEFAULTS, MAX, MIN, storedWidth, storeWidth, TERMINAL_MIN } from './widths.ts'

/**
 * What this browser remembers about the two sidebars.
 *
 * The clamping is not here any more — the panel library does it, from `MIN`,
 * `MAX` and `TERMINAL_MIN`, and `e2e-browser/resizing.spec.ts` is where that is
 * asserted against a real layout. What is left is the storage, and the numbers
 * the constraints are built from.
 */

describe('the widths a column may be', () => {
  it('leaves the terminal room for both sidebars at the breakpoint they appear at', () => {
    // 64rem is `lg`, the width at which the columns stop stacking. Below it
    // there is no handle at all, so this is the narrowest window a constraint
    // has to hold in — and both floors and the reserve have to fit inside it,
    // or the library would be asked for a layout that cannot exist.
    expect(MIN + MIN + TERMINAL_MIN).toBeLessThanOrEqual(64)
    expect(DEFAULTS.sidebar + DEFAULTS.rail + TERMINAL_MIN).toBeLessThanOrEqual(64)
  })

  it('starts each side between its clamps', () => {
    expect(DEFAULTS.sidebar).toBeGreaterThanOrEqual(MIN)
    expect(DEFAULTS.rail).toBeGreaterThanOrEqual(MIN)
    expect(DEFAULTS.sidebar).toBeLessThanOrEqual(MAX)
    expect(DEFAULTS.rail).toBeLessThanOrEqual(MAX)
  })
})

describe('a remembered width', () => {
  afterEach(() => {
    Reflect.deleteProperty(globalThis, 'localStorage')
  })

  it('is the default when nothing was ever stored', () => {
    remember()
    expect(storedWidth('sidebar')).toBe(DEFAULTS.sidebar)
    expect(storedWidth('rail')).toBe(DEFAULTS.rail)
  })

  it('comes back per side, from its own key', () => {
    const store = remember()
    storeWidth('sidebar', 22)
    storeWidth('rail', 15)

    // The keys sit beside `distributed.theme` and `distributed.hub`, and each
    // side has its own — one entry for both would forget one side's answer.
    expect(store.get('distributed.sidebar')).toBe('22')
    expect(store.get('distributed.rail')).toBe('15')
    expect(storedWidth('sidebar')).toBe(22)
    expect(storedWidth('rail')).toBe(15)
  })

  it('hands back what was stored, out of bounds and all', () => {
    // Deliberately not clamped here: it goes to the panel as a default size,
    // against the same `MIN` and `MAX` as its constraints, and the library
    // fits it to the window it is actually in. Clamping twice would be one
    // place too many for the answer to be decided.
    const store = remember()
    store.set('distributed.sidebar', '90')
    expect(storedWidth('sidebar')).toBe(90)
    expect(storedWidth('sidebar')).toBeGreaterThan(MAX)
  })

  it('falls back to the default when the entry is not a number', () => {
    const store = remember()
    store.set('distributed.rail', 'wide')
    expect(storedWidth('rail')).toBe(DEFAULTS.rail)
  })

  it('falls back to the default when the entry is not a width', () => {
    // Nothing here writes either of these, so a browser holding one is a
    // browser somebody has edited. The negative is the one that matters: it is
    // a perfectly good number, and the panel's own clamp would take it for a
    // request for a very narrow column rather than for nonsense.
    const store = remember()
    store.set('distributed.sidebar', '-5')
    store.set('distributed.rail', '0')
    expect(storedWidth('sidebar')).toBe(DEFAULTS.sidebar)
    expect(storedWidth('rail')).toBe(DEFAULTS.rail)
  })

  it('is the default in a browser with storage switched off', () => {
    // No stub at all: touching `localStorage` throws, which is what a browser
    // that refuses storage looks like from here.
    expect('localStorage' in globalThis).toBe(false)
    expect(storedWidth('sidebar')).toBe(DEFAULTS.sidebar)
    expect(() => storeWidth('sidebar', 20)).not.toThrow()
  })
})

/**
 * The slice of `Storage` these tests exercise, over a real map. Node has no
 * `localStorage`; the module reads the global, so the tests put one there.
 */
function remember(): Map<string, string> {
  const store = new Map<string, string>()
  const stub: Pick<Storage, 'getItem' | 'setItem'> = {
    getItem: (name) => store.get(name) ?? null,
    setItem: (name, value) => void store.set(name, value),
  }
  Object.defineProperty(globalThis, 'localStorage', { value: stub, configurable: true })

  return store
}
