/**
 * How the file browser tab gets from one directory to another: the trail of
 * ancestors above it, the path a person types by hand, and the visit's own
 * back and forward.
 *
 * All of it is arithmetic on strings and arrays, kept out of the pane so it
 * can be tested without a table on screen. A guest's paths are absolute, so the
 * crumbs and refusals are plain path arithmetic.
 */

/** One step of the trail: what it is called, and the directory it names. */
export interface Crumb {
  /** The segment itself. The filesystem root is called `/`. */
  name: string
  /** The absolute directory that segment stands for. */
  path: string
}

/**
 * The trail above a directory, root first and the directory itself last.
 *
 * `/home/ada/src` is `/`, `home`, `ada`, `src` — four crumbs, each naming a
 * real directory, so every one of them is somewhere the browser can go. The
 * root is always the first, including for `/` itself, which is a trail of one.
 */
export function crumbs(dir: string): Crumb[] {
  const trail: Crumb[] = [{ name: '/', path: '/' }]
  let walked = ''
  for (const segment of dir.split('/')) {
    if (segment === '') continue
    walked = `${walked}/${segment}`
    trail.push({ name: segment, path: walked })
  }

  return trail
}

/**
 * What is wrong with a path typed into the browser's path field, or undefined
 * when nothing is.
 *
 * Only what the field itself can know. The path has to be absolute, because
 * the request the pane makes is rooted at the path and there is nothing for a
 * relative one to be relative to — the browser is not a shell and has no
 * working directory of its own beyond the directory on screen. `~` is a shell
 * expansion rather than a filesystem path, and the node would look for a
 * directory literally called `~`, so it is refused by name instead of being
 * sent and coming back as "no such file". Everything else — a path that does
 * not exist, one that is a file, one the node will not read — is the node's
 * answer, not this.
 */
export function pathTrouble(path: string): string | undefined {
  const typed = path.trim()
  if (typed === '') return 'A path is needed.'
  if (typed.startsWith('~')) return '“~” is not expanded here — type the whole path.'
  if (!typed.startsWith('/')) return 'A path has to be absolute, beginning with “/”.'

  return undefined
}

/** What the path field says when there is nothing wrong with what is in it. */
export const PATH_HELPER = 'An absolute path, anywhere on the machine. “~” is not expanded.'

/**
 * Where the browser has been this visit, and where it is in that trail.
 *
 * A value rather than an object with state: every move answers a new one, so
 * the pane holds it the way it holds anything else it renders. It is not
 * persisted — see `storedBrowserDir` — because a "back" that stepped into
 * somewhere the operator has not been this visit would be a button that
 * lies.
 */
export interface History {
  /** Everywhere visited on this line, oldest first. Never empty. */
  readonly places: readonly string[]
  /** Which of them is on screen. */
  readonly at: number
}

/** A history of one place: what the tab starts with, wherever it opens. */
export function began(dir: string): History {
  return { places: [dir], at: 0 }
}

/** Where the history says the browser is. */
export function here(history: History): string {
  return history.places[history.at] ?? '/'
}

/**
 * A step to somewhere new. Everything ahead of where we are is dropped: going
 * back three folders and then somewhere else is a new line, and a "forward"
 * that returned to the abandoned one would be a button nobody could predict.
 *
 * Navigating to where we already are is not a step — a breadcrumb click on the
 * current directory, or a refresh — and answers the same history.
 */
export function push(history: History, dir: string): History {
  if (here(history) === dir) return history

  return { places: [...history.places.slice(0, history.at + 1), dir], at: history.at + 1 }
}

export function canBack(history: History): boolean {
  return history.at > 0
}

export function canForward(history: History): boolean {
  return history.at < history.places.length - 1
}

/**
 * One step back, or the same history at the end of the trail. Total rather
 * than throwing: the buttons are disabled at the ends and a keyboard shortcut
 * pressed there should do nothing, which is exactly this.
 */
export function back(history: History): History {
  return canBack(history) ? { ...history, at: history.at - 1 } : history
}

/** One step forward, or the same history at the end of the trail. */
export function forward(history: History): History {
  return canForward(history) ? { ...history, at: history.at + 1 } : history
}
