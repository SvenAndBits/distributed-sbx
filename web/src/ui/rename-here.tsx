import { useEffect, useRef } from 'react'

/**
 * Renaming without leaving the row.
 *
 * Enter commits, Escape abandons, and losing focus commits too — because the
 * next thing an operator does after typing a name is click on something, and
 * throwing the name away at that moment is the behaviour nobody wants. An empty
 * name is abandoned rather than sent: the Hub refuses it, and a topic called
 * nothing was not what was being asked for.
 */
export function RenameHere({
  was,
  className = 'text-sm',
  onRename,
  onCancel,
}: {
  was: string
  /** The type the name is set in, so the box is the size of what it replaces. */
  className?: string
  onRename: (name: string) => void
  onCancel: () => void
}) {
  // Uncontrolled, for the reason the rail's name box is: this row re-renders
  // every time the list is polled, and a value that comes from state is a value
  // one of those renders can put back to whatever the node last said. What was
  // typed stays typed.
  const box = useRef<HTMLInputElement>(null)

  // Focused on mount rather than with `autofocus`, which is an attribute about
  // page load and is the wrong tool for a box that appears mid-session. The row
  // was just double-clicked; typing is the only reason this exists.
  useEffect(() => box.current?.focus(), [])

  const commit = () => {
    const wanted = box.current?.value.trim() ?? ''
    if (wanted === '' || wanted === was) onCancel()
    else onRename(wanted)
  }

  return (
    <input
      ref={box}
      defaultValue={was}
      aria-label={`Rename ${was}`}
      className={`min-w-0 flex-1 rounded-md border border-accent/40 bg-paper px-2 py-1.5 text-ink
        ${className}`}
      onBlur={commit}
      onKeyDown={(event) => {
        if (event.key !== 'Enter' && event.key !== 'Escape') return
        // Cancelled, so the rest of the key's dispatch never happens. Seen on
        // the dashboard's title: Enter here closed the box and put the
        // keyboard back on the title button, and the same press then
        // activated that button and opened the box again.
        event.preventDefault()
        if (event.key === 'Enter') commit()
        else onCancel()
      }}
    />
  )
}
