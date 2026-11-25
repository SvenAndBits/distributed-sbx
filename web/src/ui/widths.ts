/**
 * How wide the resizable sidebars are allowed to be, and where that is remembered.
 *
 * The numbers only: the defaults, the clamps, the reserve the terminal column
 * keeps, and the `localStorage` entry per side — beside the theme and the hub
 * address, because chrome is per-device, not something the fleet has an opinion
 * about. What *does* the clamping is the panel library, in `resize.tsx`, which
 * is handed these as its constraints.
 */

/** The columns an operator can widen. */
export type Side = 'sidebar' | 'rail'

/** No narrower than this, in rem. Below it the lists inside start truncating everything. */
export const MIN = 14
/** No wider than this, in rem. Past it the sidebar is the screen. */
export const MAX = 36
/**
 * What the terminal column always keeps, in rem. It is the middle panel's
 * minimum, so the two sidebars cannot crush it between them.
 */
export const TERMINAL_MIN = 20

/** Where each side starts, in rem — the widths that used to be hard-coded. */
export const DEFAULTS: Record<Side, number> = { sidebar: 19, rail: 18 }

/**
 * How many pixels a rem is, asked of the document because these widths are all
 * in rem while a panel reports what it measured in pixels.
 */
export function remPx(): number {
  return Number.parseFloat(getComputedStyle(document.documentElement).fontSize)
}

/**
 * What this browser remembered for a side, or the default.
 *
 * Not clamped here. It is handed to the panel as its `defaultSize`, against
 * `minSize` and `maxSize` taken from the same constants, and the library
 * validates a layout against those before it applies one — so a width stored on
 * a monitor this window is not comes back fitted rather than off screen.
 *
 * What is refused is an entry that is not a width at all. Nothing this app
 * writes is zero or negative, so a value that is came from somebody editing
 * their own storage — and the library would read `-5rem` as a request for a
 * very narrow column rather than as nonsense, because to a clamp it is simply a
 * small number.
 */
export function storedWidth(side: Side): number {
  try {
    const saved = localStorage.getItem(key(side))
    const rem = saved === null ? Number.NaN : Number(saved)

    return Number.isFinite(rem) && rem > 0 ? rem : DEFAULTS[side]
  } catch {
    // A browser with storage switched off starts from the default every time.
    return DEFAULTS[side]
  }
}

/** Remembers a width for every later visit. */
export function storeWidth(side: Side, rem: number): void {
  try {
    localStorage.setItem(key(side), String(rem))
  } catch {
    // Same browser as above: the drag still works, it just does not stick.
  }
}

function key(side: Side): string {
  return side === 'sidebar' ? 'distributed.sidebar' : 'distributed.rail'
}
