import type { FileEntry } from '../api/protocol.ts'
import { number } from './format.ts'

/**
 * The pure half of the file browser: path arithmetic and ordering, kept out of
 * the component so they can be tested without a tree on screen.
 */

/**
 * The absolute path of one entry, under the directory that listed it.
 *
 * String arithmetic rather than a path library, because the node is the one
 * that resolves paths — all this has to do is not double a slash when the
 * parent is the filesystem root.
 */
export function childPath(parent: string, name: string): string {
  return parent.endsWith('/') ? `${parent}${name}` : `${parent}/${name}`
}

/**
 * The path as spoken from inside the root: `docs/inside.md` under it, `.` for
 * the root itself. A path not under the root at all is answered absolutely —
 * a `../` chain would be arithmetic about a hierarchy nothing on screen shows,
 * and the absolute path is at least true.
 */
export function relativePath(root: string, path: string): string {
  const base = root === '/' ? '' : root.replace(/\/+$/, '')
  if (path === base || path === `${base}/`) return '.'
  if (path.startsWith(`${base}/`)) return path.slice(base.length + 1)

  return path
}

/** The last segment, which is what a header or a dialog calls a directory. */
export function baseName(path: string): string {
  const cut = path.replace(/\/+$/, '')
  if (cut === '') return '/'
  const last = cut.lastIndexOf('/')

  return last === -1 ? cut : cut.slice(last + 1)
}

/**
 * Directories first, each half keeping the server's name order. The node
 * sorts by name because that is the stable contract; putting directories
 * first is presentation, so it happens here.
 */
export function ordered(entries: FileEntry[]): FileEntry[] {
  return [...entries.filter((entry) => entry.dir), ...entries.filter((entry) => !entry.dir)]
}

/**
 * The directory one level up, which is what a mutation has to reload: a
 * rename changes the listing of the folder the entry sits in, and a move
 * changes two of them.
 *
 * The same string arithmetic as `childPath`, and its inverse: anything under
 * the filesystem root answers `/` rather than the empty string, because a
 * listing is asked for by absolute path and `""` is not one.
 */
export function parentPath(path: string): string {
  const cut = path.replace(/\/+$/, '')
  const last = cut.lastIndexOf('/')
  if (last <= 0) return '/'

  return cut.slice(0, last)
}

/**
 * The deepest directory both paths are inside, `/` when they share nothing
 * else.
 *
 * It is what a move across the two views is rooted at. The node confines both
 * `path` and `to` to the one root it is given, and the rail's tree and the
 * browser's table can be rooted anywhere — the tree at the topic's
 * directory, the table at whatever directory it has been walked to — so
 * neither view's own root is guaranteed to contain the other's paths. The
 * longest common ancestor is the narrowest root that contains both, which
 * keeps the request no wider than the move it is making.
 *
 * Component-wise rather than by string prefix: `/srv/work/docs` and
 * `/srv/work/docs-archive` share the characters of the first but not a
 * directory, and a root of `/srv/work/docs` would be a lie about where the
 * second one lives.
 */
export function commonAncestor(one: string, other: string): string {
  const here = one.replace(/\/+$/, '').split('/')
  const there = other.replace(/\/+$/, '').split('/')
  const shared: string[] = []
  for (let at = 0; at < Math.min(here.length, there.length); at += 1) {
    const segment = here[at]
    if (segment === undefined || segment !== there[at]) break
    shared.push(segment)
  }
  // The first component of an absolute path is the empty string before the
  // leading slash, so one shared component means only the filesystem root.
  return shared.length <= 1 ? '/' : shared.join('/')
}

/**
 * What is wrong with a single name typed for rename or a creation path component, or
 * undefined when nothing is.
 *
 * The refusals are about the app rather than about the filesystem: a name
 * that is empty or nothing but spaces; one that begins or ends with a space,
 * which the filesystem allows and nobody can see, so the entry that comes
 * back is not the one that was asked for; one carrying a separator, which
 * would make "rename" mean "move somewhere else" and the destination's parent
 * may not even exist; and the two names that are directories in every
 * directory. The node checks everything else and answers with what it
 * refused; this only keeps a dialog from sending a request that cannot
 * succeed, or one whose success would be a surprise.
 */
export function nameTrouble(name: string): string | undefined {
  if (name.trim() === '') return 'A name is needed.'
  if (name !== name.trim()) return 'A name cannot begin or end with a space.'
  if (name.includes('/')) return 'A name cannot contain “/”.'
  if (name === '.' || name === '..') return '“.” and “..” are not names.'

  return undefined
}

/** Creation accepts relative paths; rename still accepts exactly one name. */
export function creationTrouble(path: string, dir: boolean): string | undefined {
  if (path.startsWith('/') || path.startsWith('~')) return 'Use a relative path.'
  const value = dir && path.endsWith('/') ? path.slice(0, -1) : path
  for (const part of value.split('/')) {
    const wrong = nameTrouble(part)
    if (wrong !== undefined) return wrong
    // biome-ignore lint/suspicious/noControlCharactersInRegex: reject invisible controls in a typed path.
    if (/[\x00-\x1f\x7f]/.test(part)) return 'A path cannot contain control characters.'
  }
  return undefined
}

/**
 * A file's size the way a details view says it: a number nobody has to count
 * digits in, with the unit beside it.
 *
 * Powers of 1024 with the short units, which is what every file manager the
 * operator already uses shows. One decimal below ten, none above it — the
 * column is scanned rather than added up, and "1.4 MB" and "312 KB" carry the
 * same amount of information in the same width.
 *
 * Spelled out a step at a time rather than looped over a table of units: a
 * loop over an array has to say what it does when it runs off the end, and
 * there is no honest answer to that. Terabytes is where it stops, and a file
 * larger than that is shown in thousands of them.
 */
export function humanSize(bytes: number): string {
  if (bytes < 1024) return `${number(bytes)} B`
  const kb = bytes / 1024
  if (kb < 1024) return `${scaled(kb)} KB`
  const mb = kb / 1024
  if (mb < 1024) return `${scaled(mb)} MB`
  const gb = mb / 1024
  if (gb < 1024) return `${scaled(gb)} GB`

  return `${scaled(gb / 1024)} TB`
}

/**
 * One decimal while that decimal says something, none once the whole number
 * does. Rounded before the comparison, so nothing is shown as "10.0".
 */
function scaled(value: number): string {
  return number(value, value < 9.95 ? 1 : 0)
}

/** Which column a details view is ordered by, and which way round. */
export interface Sort {
  column: 'name' | 'size' | 'modified'
  descending: boolean
}

/**
 * The entries of one directory in the order a sortable details view shows
 * them.
 *
 * Directories stay first whatever the column is — a details view is walked as
 * much as it is read, and folders scattered through the files by size is a
 * list nobody can step down. Sorting happens inside each half.
 *
 * Ascending by name is `ordered` itself rather than a re-sort: the node
 * answers listings sorted by name, so name order here is the node's order, and
 * the tree and the table never disagree about where two names fall. The other
 * columns are sorted here, which is what "client side" means — the listing is
 * already whole, so a sort is not a request.
 */
export function arranged(entries: FileEntry[], sort: Sort): FileEntry[] {
  if (sort.column === 'name' && !sort.descending) return ordered(entries)

  return [
    ...half(
      entries.filter((entry) => entry.dir),
      sort,
      true,
    ),
    ...half(
      entries.filter((entry) => !entry.dir),
      sort,
      false,
    ),
  ]
}

function half(entries: FileEntry[], sort: Sort, dirs: boolean): FileEntry[] {
  // Directories are ordered by the column only when it is one they have. Size
  // is blank for a folder and the time is the folder's own rather than the
  // work in it, so under those two they keep the node's name order, ascending,
  // whichever way the arrow points: they are not what is being sorted, and
  // there is nothing for reversing the column to reverse.
  if (dirs && sort.column !== 'name') return [...entries]

  if (sort.column === 'name') {
    // The node's own order, or that order backwards. Never re-collated here:
    // whose “A” sorts before whose “a” is the node's answer, and a second
    // opinion about it is how two views of one directory disagree. Names in a
    // directory are unique, so there is nothing to tie.
    const named = [...entries]

    return sort.descending ? named.reverse() : named
  }

  const column = sort.column
  const way = sort.descending ? -1 : 1

  return [...entries].sort((one, other) => {
    const compared = column === 'size' ? one.size - other.size : at(one.modTime) - at(other.modTime)
    // The comparator is what reverses, not the finished list, so that two
    // files of the same size — or written in the same second — keep name
    // order whichever way the arrow points. Reversing the array instead would
    // shuffle them against each other every time the heading is pressed.
    return compared === 0 ? byName(one, other) : way * compared
  })
}

/** Ties broken by name, ascending, in the plain string order. */
function byName(one: FileEntry, other: FileEntry): number {
  if (one.name < other.name) return -1

  return one.name > other.name ? 1 : 0
}

/**
 * A modification time as a number to compare. An entry whose time the node
 * could not give — an empty string — sorts as the oldest thing there is,
 * which is where "unknown" belongs in a column of dates.
 */
function at(modTime: string): number {
  const parsed = Date.parse(modTime)

  return Number.isNaN(parsed) ? 0 : parsed
}
