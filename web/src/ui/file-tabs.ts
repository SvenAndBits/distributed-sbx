/**
 * Which files are open in the tab bar, per topic, where the browser tab is
 * looking, and where both are remembered.
 *
 * The set lives in `localStorage` under one key per topic, beside the theme
 * and the sidebar widths — chrome is per-device, not something the fleet has
 * an opinion about. Which tab is *selected* is in the view memory,
 * `view-memory.ts`, beside the chosen topic it belongs to.
 *
 * Each entry keeps the root it was opened under as well as the path, because
 * the fetch is confined to a root: the tab reopens against the root that could
 * see the file.
 */

export interface FileTab {
  /** The root the file was opened under, absolute — what confines the fetch. */
  root: string
  /** The file itself, absolute, inside that root. */
  path: string
  /** Replaceable browsing tab; only retained tabs are persisted. */
  preview?: boolean
}

const PREFIX = 'distributed.files.'
const BROWSER_PREFIX = 'distributed.browser.'
const VIEW_PREFIX = 'distributed.fileviews.'

/** Open once by path, replacing the preview slot when browsing a new file. */
export function openedFile(tabs: FileTab[], tab: FileTab): FileTab[] {
  const existing = tabs.find((one) => one.path === tab.path)
  // The caller may preview an already retained file; never demote it.
  if (existing !== undefined)
    return !tab.preview && existing.preview ? keptFile(tabs, tab.path) : tabs
  const preview = tabs.findIndex((one) => one.preview)
  if (tab.preview && preview >= 0) return tabs.map((one, at) => (at === preview ? tab : one))
  return [...tabs, tab]
}

/** Keep a preview in its current position, with its original fetch root. */
export function keptFile(tabs: FileTab[], path: string): FileTab[] {
  // Repeated editor notifications must leave already-retained tabs untouched.
  if (!tabs.some((one) => one.path === path && one.preview)) return tabs
  return tabs.map((one) =>
    one.path === path && one.preview ? { ...one, preview: undefined } : one,
  )
}

/** `tabs` without the file at `path`. */
export function closedFile(tabs: FileTab[], path: string): FileTab[] {
  return tabs.filter((one) => one.path !== path)
}

/** What this browser remembers being open for a topic, or nothing. */
export function storedFileTabs(topicId: string): FileTab[] {
  try {
    const saved = localStorage.getItem(PREFIX + topicId)
    if (saved === null) return []

    const parsed: unknown = JSON.parse(saved)

    return Array.isArray(parsed) && parsed.every(isFileTab) ? parsed : []
  } catch {
    // A browser with storage switched off — or an entry an older visit wrote
    // as something else — starts the topic with no file tabs, which is
    // where every topic starts anyway.
    return []
  }
}

/** Remembers a topic's open files for every later visit. */
export function storeFileTabs(topicId: string, tabs: FileTab[]): void {
  const retained = tabs.filter((tab) => !tab.preview)
  try {
    if (retained.length === 0) {
      // An empty set is the same as no entry, and no entry is one fewer key
      // left behind when the topic itself is eventually forgotten. The
      // positions go with the last tab.
      localStorage.removeItem(PREFIX + topicId)
      localStorage.removeItem(VIEW_PREFIX + topicId)
    } else {
      localStorage.setItem(PREFIX + topicId, JSON.stringify(retained))
      // A closed tab's offsets go with it, so reopening the file starts at
      // its top as any newly opened file does.
      storeFileViews(
        topicId,
        storedFileViews(topicId),
        retained.map((tab) => tab.path),
      )
    }
  } catch {
    // Same browser as above: the tab still opens, it just does not stick.
  }
}

function isFileTab(value: unknown): value is FileTab {
  return (
    typeof value === 'object' &&
    value !== null &&
    typeof (value as FileTab).root === 'string' &&
    typeof (value as FileTab).path === 'string'
  )
}

/**
 * Where the topic's file browser is looking, remembered the same way and for
 * the same reason: the tab is chrome, so it is per device, and coming back to
 * a topic should put it back where it was rather than at the top of the
 * workspace again.
 *
 * The directory alone, and nothing else. Not the history behind it — back and
 * forward are about this visit, and a "back" that stepped into somewhere the
 * operator has not been this visit would be a button that lies. Whether
 * the tab is selected is in the view memory, as it is for a file tab. A
 * stored directory *is* the tab being open; nothing stored is no tab.
 */
export function storedBrowserDir(topicId: string): string | undefined {
  try {
    const saved = localStorage.getItem(BROWSER_PREFIX + topicId)

    return saved === null || saved === '' ? undefined : saved
  } catch {
    // A browser with storage switched off opens the topic with no browser
    // tab, which is where every topic starts anyway.
    return undefined
  }
}

/** Remembers where the browser is looking, or that it is closed. */
export function storeBrowserDir(topicId: string, dir: string | undefined): void {
  try {
    if (dir === undefined) localStorage.removeItem(BROWSER_PREFIX + topicId)
    else localStorage.setItem(BROWSER_PREFIX + topicId, dir)
  } catch {
    // Same browser as above: the tab still opens, it just does not stick.
  }
}

/** A scroll offset in pixels. */
export interface FileOffset {
  top?: number
  left?: number
}

/**
 * Where an open file tab was scrolled to, per face, and which face it showed,
 * so a reload or a profile switch reopens the tab where it was read. Offsets
 * only: the editor's selection is not kept across loads.
 */
export interface StoredFileView {
  face?: string
  preview?: FileOffset
  source?: FileOffset
}

/** The positions remembered for a topic's file tabs, by path. */
export function storedFileViews(topicId: string): Record<string, StoredFileView> {
  let parsed: unknown
  try {
    const saved = localStorage.getItem(VIEW_PREFIX + topicId)
    if (saved === null) return {}
    parsed = JSON.parse(saved)
  } catch {
    // Storage switched off, or an entry that is not JSON: the tabs open at
    // their top.
    return {}
  }
  if (typeof parsed !== 'object' || parsed === null) return {}

  const views: Record<string, StoredFileView> = {}
  for (const [path, value] of Object.entries(parsed)) {
    if (typeof value !== 'object' || value === null) continue
    const entry = value as Record<string, unknown>
    views[path] = {
      face: typeof entry.face === 'string' ? entry.face : undefined,
      preview: offsetOf(entry.preview),
      source: offsetOf(entry.source),
    }
  }

  return views
}

/**
 * Replaces the positions remembered for a topic's file tabs, keeping only
 * the paths in `open`, the tabs the topic still has.
 */
export function storeFileViews(
  topicId: string,
  views: Record<string, StoredFileView>,
  open: string[],
): void {
  const kept = Object.fromEntries(Object.entries(views).filter(([path]) => open.includes(path)))
  try {
    if (Object.keys(kept).length === 0) localStorage.removeItem(VIEW_PREFIX + topicId)
    else localStorage.setItem(VIEW_PREFIX + topicId, JSON.stringify(kept))
  } catch {
    // The tabs still open; they are only not restored at their offsets.
  }
}

function offsetOf(value: unknown): FileOffset | undefined {
  if (typeof value !== 'object' || value === null) return undefined
  const entry = value as Record<string, unknown>

  return {
    top: typeof entry.top === 'number' ? entry.top : undefined,
    left: typeof entry.left === 'number' ? entry.left : undefined,
  }
}
