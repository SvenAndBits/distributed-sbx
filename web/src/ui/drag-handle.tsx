import { Button as AriaButton } from 'react-aria-components'

/**
 * The keyboard's way into a drag, on a row of either view of the filesystem and
 * on a row of the terminal shell list.
 *
 * A pointer drags the row itself, so React Aria renders this button with
 * `pointer-events: none` and gives it the name “Drag <entry>”: it is there for
 * whoever is on the keyboard or a screen reader, where Enter starts the drag,
 * Tab walks between the collections it could land in — the rail's tree and the
 * browser tab's table are two of them, on one page — the arrow keys walk the
 * folders inside whichever one it is on, Enter drops and Escape cancels.
 *
 * One component for both views rather than one each: its accessible name is
 * how every drag journey in the browser suite finds it, and two of these would
 * be two names to keep the same by hand.
 *
 * Off by default it is hidden until it takes focus, since it is nothing a
 * pointer can use. `shown` puts it on the screen, a little larger so that it
 * reads, and the shell list wears it: that list is five rows the operator is
 * expected to put in order, and a row that can be dragged with nothing on it
 * saying so is a row nobody drags. The file views leave it off — their rows
 * are dense, the rail has no width to spare, and dragging a file onto a folder
 * is a gesture the row already suggests.
 *
 * `placeholder` is for the tree's rows that stand for nothing on the machine —
 * loading, empty, truncated. React Aria will not let a disabled row be
 * dragged, but it asks every row in a draggable collection for a handle and
 * says so in the console when one is missing.
 */
export function DragHandle({
  placeholder = false,
  shown = false,
}: {
  placeholder?: boolean
  shown?: boolean
}) {
  return (
    <AriaButton
      slot="drag"
      className={
        placeholder
          ? 'hidden'
          : `w-3 shrink-0 border-0 bg-transparent p-0 text-faint outline-none
            data-[focus-visible]:opacity-100 data-[focus-visible]:ring-1
            data-[focus-visible]:ring-accent ${shown ? 'text-xs' : 'text-2xs opacity-0'}`
      }
    >
      <span aria-hidden="true">⠿</span>
    </AriaButton>
  )
}
