import { useSyncExternalStore } from 'react'

/**
 * Which of the two palettes the hub is drawn in.
 *
 * Almost none of the app has to know. The colours are `light-dark()` pairs in
 * `globals.css` and the browser picks between them from the `color-scheme` on
 * the root element, so switching theme is one attribute and no re-render. This
 * module owns that attribute: what the operator chose, what the system says
 * when they have not chosen, and telling the places that genuinely need the
 * answer in JavaScript: the terminal and the code view, whose palettes are
 * objects rather than stylesheets; the desktop shell's title bar; the port
 * icons, whose light twins are separate SVGs; and the control in the header
 * that says which theme is on.
 */

export type Theme = 'light' | 'dark'
export type ThemeChoice = Theme | 'system'

const KEY = 'distributed.theme'

/**
 * What the desktop says, asked once.
 *
 * Lazily, because a module evaluated in a test runner has no window — and kept,
 * because `theme()` is what every subscribing component reads on every render,
 * and a fresh MediaQueryList each time is an allocation for an answer that has
 * not moved.
 */
let system: MediaQueryList | undefined
function desktop(): MediaQueryList {
  system ??= window.matchMedia('(prefers-color-scheme: dark)')

  return system
}

/**
 * What the operator picked, or nothing if they never did.
 *
 * Nothing is the interesting case: it means the page follows the system, which
 * it does through CSS alone and therefore on the very first paint, before this
 * module has run.
 */
let chosen: Theme | undefined = stored()

const watchers = new Set<() => void>()
const systemColors = new Map<HTMLMetaElement, string>()

function systemColor(meta: HTMLMetaElement): string {
  const original = systemColors.get(meta)
  if (original !== undefined) return original

  systemColors.set(meta, meta.content)
  return meta.content
}

/** Which palette is actually on screen right now. */
export function theme(): Theme {
  return chosen ?? (desktop().matches ? 'dark' : 'light')
}

/**
 * Draws the hub in `next` from now on, here and in every later visit.
 */
export function chooseTheme(next: ThemeChoice): void {
  chosen = next === 'system' ? undefined : next
  try {
    if (chosen === undefined) localStorage.removeItem(KEY)
    else localStorage.setItem(KEY, chosen)
  } catch {
    // A browser with storage switched off still gets to change theme; it just
    // starts from the system's answer again next time.
  }
  apply()
  for (const watcher of watchers) watcher()
}

/** What the operator selected, distinct from the palette the system resolves. */
export function themeChoice(): ThemeChoice {
  return chosen ?? 'system'
}

/**
 * Puts what was chosen on the document, and keeps the browser's own furniture —
 * the address bar on a phone, the shell around an installed app — in step.
 *
 * Called as early as a module can be, which is after the stylesheet but before
 * anything is drawn. An operator whose stored choice disagrees with their
 * desktop can still catch a frame of the desktop's answer: the fix for that is
 * an inline script, and `script-src 'self'` refuses one for a better reason
 * than this is a problem.
 */
export function apply(): void {
  const root = document.documentElement
  const metas = document.querySelectorAll<HTMLMetaElement>('meta[name="theme-color"]')
  for (const meta of metas) systemColor(meta)

  if (chosen === undefined) {
    root.removeAttribute('data-theme')
    for (const meta of metas) meta.content = systemColor(meta)

    return
  }

  root.setAttribute('data-theme', chosen)

  // Both tags, because one of them matches the desktop and the desktop is the
  // thing being overridden. Read back off the page rather than looked up in a
  // table here, so the colour the browser is told is the one the stylesheet
  // resolved — off the body's own background and not out of `--color-paper`,
  // because a custom property holds the `light-dark()` pair verbatim.
  const paper = getComputedStyle(document.body).backgroundColor
  if (paper === '') return

  for (const meta of metas) meta.content = paper
}

/** The theme, for a component that has to redraw when it changes. */
export function useTheme(): Theme {
  return useSyncExternalStore(watch, theme)
}

/** The selected position of the theme control. */
export function useThemeChoice(): ThemeChoice {
  return useSyncExternalStore(watch, themeChoice)
}

/**
 * Tells `listener` about a change, whether it came from the control in the
 * header or from the operator changing their desktop while the hub is open.
 */
function watch(listener: () => void): () => void {
  watchers.add(listener)
  // The desktop moving is only news while nobody has overridden it, but this
  // asks anyway: `theme()` answers with the override when there is one, so a
  // listener that fires for nothing costs a comparison and no render.
  const media = desktop()
  media.addEventListener('change', listener)

  return () => {
    watchers.delete(listener)
    media.removeEventListener('change', listener)
  }
}

function stored(): Theme | undefined {
  try {
    const saved = localStorage.getItem(KEY)

    return saved === 'light' || saved === 'dark' ? saved : undefined
  } catch {
    return undefined
  }
}
