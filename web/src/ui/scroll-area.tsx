import { ScrollArea } from '@base-ui/react/scroll-area'
import {
  type CSSProperties,
  type ReactElement,
  type ReactNode,
  type Ref,
  useCallback,
  useLayoutEffect,
  useRef,
} from 'react'

import { rememberScroll, storedScroll } from './view-memory.ts'

/**
 * Everything in the hub that scrolls, except the terminal and the editor.
 *
 * The native scrollbar is hidden and Base UI draws one over the content
 * instead. That is not a matter of taste: on Linux and Windows the native bar
 * is a permanent grey column beside every list, and on macOS it is a thin
 * overlay that appears only while scrolling. This makes every platform behave
 * like the second one — no gutter, a bar only while the pointer is over the
 * area or the content is moving — and paints it in the hub's own tokens so it
 * follows the theme the way the rest of the page does.
 *
 * The behaviour — when the bar shows, what dragging it does, what happens at
 * the edge — is Base UI's, which is the reason it is not a stylesheet rule on
 * `overflow: auto`: `scrollbar-color` can hide a thumb but it cannot remove the
 * gutter or reveal the bar for a wheel.
 *
 * Three boxes. The Root takes the place the scrolling element used to have in
 * the layout — the `min-h-0 flex-1` of a flex child, a `max-h-*` cap, the
 * background — and is a column so the Viewport can fill it whatever sized it.
 * The Viewport is the element that actually scrolls: a caller that follows a
 * tail or listens for `scroll` gets it through `viewportRef`. The Content is
 * what the children are laid out in — its padding, its grid — and what Base UI
 * watches so a list that grows gets a bar without waiting for the next scroll.
 *
 * `overscroll-contain`, so a wheel that reaches the end of a list does not
 * carry on into whatever scrolls behind it.
 */

/**
 * Only shown while pointing or scrolling; fades out afterwards. The thumb is
 * inset from the edge rather than flush against it, the way an overlay bar is,
 * so it never hides the last character of a row.
 */
const scrollbar = `pointer-events-none flex opacity-0 transition-opacity duration-150
  delay-300 data-hovering:pointer-events-auto data-hovering:opacity-100 data-hovering:delay-0
  data-scrolling:opacity-100 data-scrolling:delay-0`

const thumb = 'rounded-full bg-ink-3/40 hover:bg-ink-3/60'

export function Scrolled({
  className,
  content = '',
  viewportRef,
  axis = 'y',
  render,
  style,
  remember,
  children,
}: {
  /** Where the area sits: what the scrolling element's classes used to be. */
  className?: string
  /** What the children are laid out in: padding, a grid, spacing between them. */
  content?: string
  /** The element that scrolls. */
  viewportRef?: Ref<HTMLDivElement>
  /** `'both'` for content wider than the pane, like a file's longest line. */
  axis?: 'y' | 'both'
  /** The landmark the area is — `<main />`, `<aside />` — when it is one. */
  render?: ReactElement
  /** A cap that is computed, like a list's height in rows. */
  style?: CSSProperties
  /**
   * Restores the offset this area had on the last visit, and remembers it as
   * it changes. `key` names the list; `ready` is true once the list holds the
   * rows the offset was measured against, and the offset is applied then.
   */
  remember?: { key: string; ready: boolean }
  children: ReactNode
}) {
  const viewport = useRef<HTMLDivElement | null>(null)
  const attach = useCallback(
    (element: HTMLDivElement | null) => {
      viewport.current = element
      if (typeof viewportRef === 'function') return viewportRef(element)
      if (viewportRef) viewportRef.current = element
      return undefined
    },
    [viewportRef],
  )
  useRememberedScroll(viewport, remember?.key, remember?.ready === true)

  return (
    /*
      `min-w-0` as well as `min-h-0`: the element this replaces was a scroll
      container, which a flex layout may shrink below its content; the Root is
      not one, and without this it would push a narrow screen sideways.

      Base UI marks the Root `presentation`, which on a `<main>` deletes the
      landmark. A rendered landmark keeps its own role.

      Base UI also positions the Root `relative`, inline, so a caller cannot
      make one `fixed` or `absolute`: it wraps the area in a box that is.

      Left to itself, Base UI would write a `<style>` into the page to hide the
      viewport's native bar; `main.tsx` tells it not to, and the rule is in
      `globals.css` under the class Base UI puts on the viewport.
    */
    <ScrollArea.Root
      render={render}
      role={render === undefined ? 'presentation' : undefined}
      style={style}
      className={`flex min-h-0 min-w-0 flex-col ${className ?? ''}`}
    >
      {/*
        `scroller` is the hook for a test that wants the element that scrolls.
        A viewport with overflow is in the tab order, and keeps the focus ring
        that says so — except the topic dashboard's, which `globals.css` opts
        out and says why.
      */}
      <ScrollArea.Viewport ref={attach} className="scroller min-h-0 flex-1 overscroll-contain">
        {/*
          Base UI gives the Content `min-width: fit-content`, so it grows to the
          widest thing in it and every child laid out against it grows with it.
          That is right for an area that scrolls sideways and wrong for one that
          does not: a topic row with a long name made the sidebar's content
          wider than the pane, which pushed every other row out past the edge —
          the machine's name off the visible column, the truncation that keeps
          the row inside it undone — with no bar to scroll any of it back.

          So a `y` area says the content is as wide as the viewport and no
          wider, and what does not fit is clipped by the rows themselves — which
          is on them: a child that cannot shrink still makes the viewport scroll
          sideways, and a `y` area draws no bar to scroll it back with. A `both`
          area keeps Base UI's, because there the overflow is reachable.
        */}
        <ScrollArea.Content className={content} style={axis === 'y' ? { minWidth: 0 } : undefined}>
          {children}
        </ScrollArea.Content>
      </ScrollArea.Viewport>
      <ScrollArea.Scrollbar
        orientation="vertical"
        className={`${scrollbar} w-2.5 justify-center py-0.5`}
      >
        <ScrollArea.Thumb className={`${thumb} w-1.5`} />
      </ScrollArea.Scrollbar>
      {axis === 'both' ? (
        <ScrollArea.Scrollbar
          orientation="horizontal"
          className={`${scrollbar} h-2.5 flex-col justify-center px-0.5`}
        >
          <ScrollArea.Thumb className={`${thumb} h-1.5`} />
        </ScrollArea.Scrollbar>
      ) : null}
    </ScrollArea.Root>
  )
}

/**
 * Puts the area back at its remembered offset once its rows are there, and
 * stores the offset as the page goes away or the area unmounts: a reload, a
 * profile switch, the app closing, another screen. One write then, rather
 * than one per scroll event.
 *
 * The offset is applied once per key: a list that reloads its rows, as a
 * search or a page change does, leaves the operator where they are.
 */
function useRememberedScroll(
  viewport: { current: HTMLDivElement | null },
  key: string | undefined,
  ready: boolean,
) {
  const restored = useRef<string | undefined>(undefined)
  // Where the restore left the area. A list not yet tall enough for the
  // stored offset clamps it, and the browser reports that as a scroll. Held
  // across effect runs, since StrictMode runs this effect twice.
  const landed = useRef<number | undefined>(undefined)
  useLayoutEffect(() => {
    const element = viewport.current
    // Areas without memory, and lists whose rows have not arrived yet.
    if (element === null || key === undefined || !ready) return
    if (restored.current !== key) {
      restored.current = key
      element.scrollTop = storedScroll(key)
      landed.current = element.scrollTop
    }
    // Undefined until the operator scrolls. The scroll the restore itself
    // caused is not theirs, so a clamped restore keeps the stored offset.
    let top: number | undefined
    const follow = () => {
      if (top === undefined && element.scrollTop === landed.current) return
      top = element.scrollTop
    }
    const write = () => {
      if (top !== undefined) rememberScroll(key, top)
    }
    element.addEventListener('scroll', follow)
    window.addEventListener('pagehide', write)

    return () => {
      element.removeEventListener('scroll', follow)
      window.removeEventListener('pagehide', write)
      write()
    }
  }, [viewport, key, ready])
}
