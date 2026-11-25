import type { FileStatus } from '../api/protocol.ts'

/**
 * How one entry's git status is drawn beside its name: a letter, the colour
 * token it takes, and what it is called out loud.
 *
 * A letter rather than a dot because a dot has to be learned and four of them
 * are four colours with no names; the letters are git's own — `M`, `A`, `?`
 * for a path git has never been told about and `U` for one a merge left
 * unmerged, exactly as `git status --short` writes them — and the label is on
 * the row for anyone who does not read them, as a `title` for a pointer and
 * as the accessible name for a screen reader.
 */
export interface Mark {
  /** The single character shown after the name. */
  letter: string
  /** The colour token class the letter takes. */
  className: string
  /** What the mark means, said in words. */
  label: string
}

/**
 * The mark for one status, or undefined when there is nothing to draw — a
 * clean entry, an entry outside a work tree, and an entry whose listing came
 * back without git's answer, which are one and the same on the wire.
 *
 * The colours are the state palette the rest of the hub already uses rather
 * than a set of their own: a conflict is bad, a change is the waiting amber,
 * something new to git is green, and something git has never been told about
 * is the calmer blue — it is a fact about the file, not a problem with it.
 */
export function statusMark(status: FileStatus | undefined): Mark | undefined {
  switch (status) {
    case 'modified':
      return { letter: 'M', className: 'text-waiting-ink', label: 'modified' }
    case 'added':
      return { letter: 'A', className: 'text-running', label: 'added' }
    case 'untracked':
      return { letter: '?', className: 'text-done', label: 'untracked' }
    case 'conflicted':
      return { letter: 'U', className: 'text-bad', label: 'conflicted' }
    default:
      return undefined
  }
}

/**
 * The accessible text for a mark on a named entry — "app.ts, modified" — so a
 * screen reader hears which row the status belongs to rather than a bare
 * adjective floating after a name.
 */
export function statusText(name: string, mark: Mark): string {
  return `${name}, ${mark.label}`
}

/**
 * What git says about one entry, drawn: the letter, coloured, named for a
 * pointer and for a screen reader — or nothing at all, which is a clean entry,
 * one outside a work tree and one whose listing came back without git's
 * answer.
 *
 * A component rather than the mark inlined twice, because both views draw it:
 * the tree puts it after the name and the browser's table gives it a column of
 * its own, and the two would drift into two different letters or two different
 * labels the moment either was touched. What differs between them is where it
 * sits, which is what `className` is for — the row's own layout, never the
 * colour, which comes with the mark.
 */
export function StatusMark({
  name,
  status,
  className = '',
}: {
  /** The entry's name, which the accessible label is built from. */
  name: string
  status: FileStatus | undefined
  /** Layout the view adds around it — sizing, and how it behaves in a flex row. */
  className?: string
}) {
  const mark = statusMark(status)
  if (mark === undefined) return null
  const said = statusText(name, mark)

  return (
    <span
      role="img"
      className={`font-mono ${mark.className}${className === '' ? '' : ` ${className}`}`}
      title={said}
      aria-label={said}
    >
      {mark.letter}
    </span>
  )
}
