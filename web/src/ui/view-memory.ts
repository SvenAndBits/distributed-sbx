/**
 * Where the operator was on the hub: the screen, the project page, the chosen
 * topic, the tab on top of the pane bar and the offset of each
 * scrolled list.
 *
 * Kept in `localStorage`, which belongs to one origin. The desktop app gives
 * every hub profile an origin of its own, so each profile remembers its own
 * view, and switching back to a profile, restarting the app or reloading the
 * page in a browser all come back to the same place.
 *
 * A remembered topic is restored only after the screen that uses it has
 * proved it still names something: a topic the fleet no longer holds selects
 * nothing. An address and a project page are restored as
 * written, as a pasted link or a topic's link to a project would open them, and
 * the screen reports what it cannot find.
 */

const VIEW = 'distributed.view'
const SCROLL_PREFIX = 'distributed.scroll.'

/** The chosen topic. */
export interface RememberedSelection {
  nodeId: string
  topicId: string
}

/** The tab on top of the pane bar, by what it shows. */
export type RememberedPane =
  | { kind: 'terminal'; topicId: string; terminalId: string }
  | { kind: 'file'; topicId: string; path: string }
  | { kind: 'browser'; topicId: string }

export interface View {
  screen?: string
  /**
   * The address of a screen that has one, without the `#`: it carries the
   * screen's own selection, such as the files being browsed.
   */
  address?: string
  /** The repository the project page shows. */
  project?: string
  selection?: RememberedSelection
  pane?: RememberedPane
}

/** What this origin remembers, with every field it cannot read left out. */
export function storedView(): View {
  let parsed: unknown
  try {
    const saved = localStorage.getItem(VIEW)
    if (saved === null) return {}
    parsed = JSON.parse(saved)
  } catch {
    // Storage switched off, or an entry that is not JSON: the hub opens on
    // its default screen, the way it opens on a first visit.
    return {}
  }
  if (typeof parsed !== 'object' || parsed === null) return {}

  const record = parsed as Record<string, unknown>
  const view: View = {}
  if (typeof record.screen === 'string') view.screen = record.screen
  if (typeof record.address === 'string') view.address = record.address
  if (typeof record.project === 'string') view.project = record.project
  if (isSelection(record.selection)) view.selection = record.selection
  if (isPane(record.pane)) view.pane = record.pane

  return view
}

/** Replaces the named fields, keeping the others. `undefined` forgets one. */
export function rememberView(change: Partial<View>): void {
  const next: View = { ...storedView(), ...change }
  try {
    localStorage.setItem(VIEW, JSON.stringify(next))
  } catch {
    // The view still changes; it is only not restored on the next load.
  }
}

/** A scrolled list's remembered offset in pixels, or 0. */
export function storedScroll(key: string): number {
  try {
    const saved = Number(localStorage.getItem(SCROLL_PREFIX + key))

    return Number.isFinite(saved) && saved > 0 ? saved : 0
  } catch {
    // Storage switched off: the list opens at its top.
    return 0
  }
}

/** Remembers a scrolled list's offset. The top is the same as no entry. */
export function rememberScroll(key: string, top: number): void {
  try {
    if (top <= 0) localStorage.removeItem(SCROLL_PREFIX + key)
    else localStorage.setItem(SCROLL_PREFIX + key, String(Math.round(top)))
  } catch {
    // The list still scrolls; the offset is only not restored.
  }
}

function isSelection(value: unknown): value is RememberedSelection {
  if (typeof value !== 'object' || value === null) return false

  const candidate = value as Record<string, unknown>
  return typeof candidate.nodeId === 'string' && typeof candidate.topicId === 'string'
}

function isPane(value: unknown): value is RememberedPane {
  if (typeof value !== 'object' || value === null) return false

  const candidate = value as Record<string, unknown>
  if (typeof candidate.topicId !== 'string') return false
  switch (candidate.kind) {
    case 'terminal':
      return typeof candidate.terminalId === 'string'
    case 'file':
      return typeof candidate.path === 'string'
    case 'browser':
      return true
    default:
      return false
  }
}
