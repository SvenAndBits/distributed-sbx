import { Menu } from '@base-ui/react/menu'
import type { ComponentProps, ReactNode } from 'react'
import { HeldInDialog } from './kit.tsx'

/**
 * What every menu in the app is made of.
 *
 * The behaviour — where the popup goes, what closes it, what the arrow keys do
 * — is Base UI's, and that is the whole reason it is a dependency: this app had
 * four hand-written menus and no two of them agreed on when to close. What is
 * left here is the appearance, in one place, so that the next menu cannot drift
 * either.
 *
 * `Menu.Portal`, `Menu.Positioner` and `Menu.Popup` are the same components a
 * context menu is built from — only `Root` and `Trigger` differ between the two
 * — so one surface serves the `⋯` menus and the right-click menus alike.
 */

/**
 * The box. `w-*` is the caller's, because the widths already differ and a menu
 * whose longest item is a sentence is not the width of one that says "Download".
 * `grid-cols-1` holds the column to that width: an implicit column grows to its
 * longest item, so a truncated title would push its row past the border.
 */
const popup = `grid grid-cols-1 gap-0.5 rounded-lg border border-line bg-card p-1 shadow-lg
  outline-none`

/**
 * One item. `data-highlighted` is where the keyboard is, and it is painted the
 * same as hover on purpose: the arrow keys and the pointer are two ways to point
 * at the same row, and two different highlights would read as two selections.
 */
export const item = `flex cursor-pointer items-center gap-2 rounded border-0 bg-transparent px-2
  py-1 text-left text-xs
  text-ink-2 outline-none hover:bg-wash hover:text-ink data-highlighted:bg-wash
  data-highlighted:text-ink`

/** The item that ends something, in the ink the app reserves for that. */
export const gravely = `flex cursor-pointer items-center gap-2 rounded border-0 bg-transparent px-2
  py-1 text-left text-xs text-bad-ink outline-none hover:bg-wash data-highlighted:bg-wash`

/**
 * One named section of a menu. The label carries the section's name, and the
 * hairline beside it is what used to be a bare separator — so a boundary now
 * says which commands it opens rather than only that something changed.
 */
export const group = 'grid gap-0.5'

/**
 * The name of a section, in the treatment a field's label gets: mono,
 * uppercase, quiet. A label rather than a command, which is why it takes the
 * size and ink of the app's other labels and not of the items under it.
 */
export const groupLabel = `mt-[3px] mb-px ml-2 flex items-center gap-2 font-mono text-2xs
  font-medium tracking-[0.07em] text-dim uppercase
  after:h-px after:flex-1 after:bg-line after:content-['']`

/** A boundary between groups of related commands. */
export const separator = 'my-1 h-px bg-line'

/** The sentence a two-step item puts in the menu in place of its list. */
export const asks = 'px-2 py-1 text-xs text-ink-2'

/**
 * The popup, portalled and positioned.
 *
 * `z-40` rather than nothing: the portal lands at the end of `<body>` and needs
 * an explicit place above the app. A menu opened inside a modal supplies that
 * modal's layer explicitly; a menu that opens a modal closes before it appears.
 */
export function Surface({
  width,
  layer = 'z-40',
  finalFocus,
  children,
}: {
  width: string
  /** A menu raised from a modal has to sit above that modal's z-50 surface. */
  layer?: string
  /**
   * Where the keyboard goes when the menu closes, when it is not the trigger.
   * A menu whose item hands the keyboard somewhere else says so here, or Base
   * UI puts it back on the trigger a moment later.
   */
  finalFocus?: ComponentProps<typeof Menu.Popup>['finalFocus']
  children: ReactNode
}) {
  return (
    <Menu.Portal>
      {/*
        `align="end"` because every `⋯` in the app sits at the right-hand end of
        its row, which is where its menu hung before. A context menu ignores it:
        it is anchored to the pointer rather than to a trigger.
      */}
      <Menu.Positioner align="end" sideOffset={4} className={`${layer} outline-none`}>
        <Menu.Popup className={`${popup} ${width}`} finalFocus={finalFocus}>
          <HeldInDialog />
          {children}
        </Menu.Popup>
      </Menu.Positioner>
    </Menu.Portal>
  )
}
