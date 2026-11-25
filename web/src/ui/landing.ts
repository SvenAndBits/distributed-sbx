import { useCallback, useRef } from 'react'

/**
 * Where a line in a topic badge's popover leads, and what it lands on.
 *
 * A badge on a topic row lists the two freshest things it counts — notices,
 * denied destinations — and every line is a way into the topic view. The line
 * says which tab holds the full list and which row on it it stands for; the
 * topic view opens that tab and washes that row.
 */

/** The tab of the topic view a line leads to. */
export type TopicPane = 'dashboard' | 'network'

/** What a line asks the topic view to show. */
export interface TopicFocus {
  pane: TopicPane
  /**
   * The row to land on — a notice's id, or a denial's key. Absent for a line
   * that asks for the list itself rather than one row of it.
   */
  landing?: string
}

/** One landing on a row, as the topic view hands it to the list that holds it. */
export interface Landing {
  /** Which row: a notice's id, or a denial's key. */
  id: string
  /**
   * Which landing. Two clicks on the same line are two landings, and the row
   * has to say so both times — the wash is the whole answer to "which one".
   */
  nonce: number
}

/**
 * The row a line landed on: scrolled into view, and washed once.
 *
 * A ref callback rather than an effect, because the row the landing names may
 * not be on screen when the landing arrives — a list still being read, a tab
 * that has not painted — and a ref fires when the row itself appears. It is
 * attached to the matching row alone; every other row gets `undefined`, and
 * moving the callback from one row to the next is what React reports.
 */
export function useLanding(
  landing: Landing | undefined,
  /**
   * The landing is over. The caller drops it, so a list that is rebuilt later
   * — a tab left and come back to — does not wash a row nobody asked about.
   */
  onLanded?: () => void,
): (element: HTMLElement | null) => void {
  const nonce = landing?.nonce
  const done = useRef(onLanded)
  done.current = onLanded

  // The nonce is the dependency: a second landing on the row a first one is
  // still on has to change the callback, or React never calls it again.
  // biome-ignore lint/correctness/useExhaustiveDependencies: the nonce is the signal, and nothing here reads it.
  return useCallback(
    (element: HTMLElement | null) => {
      if (element === null) return

      element.scrollIntoView({ block: 'center', behavior: scrolls() })
      // The attribute drives the wash, so a row still wearing one from the last
      // landing has to lose it and be laid out again before it takes another.
      element.removeAttribute('data-landed')
      element.getBoundingClientRect()
      element.setAttribute('data-landed', '')
      // The keyboard lands where the line pointed, so what the row says is what
      // a screen reader reads: the answer to which of them was meant. Not a
      // stop on the way through the screen — it is reachable by pointing at it
      // alone, the way the dialogs' own containers are.
      element.tabIndex = -1
      element.focus({ preventScroll: true })
      done.current?.()
    },
    [nonce],
  )
}

/** How the page travels to the row: not at all, for an operator who asked. */
function scrolls(): ScrollBehavior {
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth'
}
