import { MergeView as CodeMirrorMergeView, uncollapseUnchanged } from '@codemirror/merge'
import type { Extension } from '@codemirror/state'
import { EditorView } from '@codemirror/view'
import { useEffect, useLayoutEffect, useRef, useState } from 'react'

import { FIXED, SEALED } from './code-view.tsx'
import { grammarFor } from './highlight.ts'
import { Scrolled } from './scroll-area.tsx'
import { useTheme } from './theme.ts'
import { useScrollPosition, type ViewPosition } from './view-position.ts'

export interface MergePosition extends ViewPosition {
  horizontal?: { a: number; b: number }
  expanded?: { head: string; working: string; a: Set<number>; b: Set<number> }
}

/**
 * One file drawn twice, side by side, with what changed between the two
 * marked: what the file tab's Changes face shows — the committed copy on the
 * left, the working copy on the right.
 *
 * CodeMirror's own merge view rather than a diff of our own. A diff is easy
 * to compute and hard to draw: the two panes have to scroll as one, the
 * unchanged stretches have to fold away or a one-line change in a long file
 * is a scroll hunt, and both sides still want the gutter, the search panel
 * and the highlighting the Source face has. All of that is in the package,
 * and both halves are built out of the same extensions the single view uses,
 * so a file reads the same whichever face is showing.
 *
 * Read-only on both sides, and no revert controls: git here is observe-only —
 * this pane says what changed, and changing it back is the operator's own
 * gesture in their own checkout.
 */
export function MergeView({
  head,
  working,
  language,
  headLanguage,
  position,
}: {
  /** The file as it is committed at HEAD. */
  head: string
  /** The file as it is on the machine now. */
  working: string
  language?: string
  headLanguage?: string
  position: MergePosition
}) {
  const host = useRef<HTMLDivElement>(null)
  const viewport = useRef<HTMLDivElement>(null)
  const dark = useTheme() === 'dark'
  // The grammar once its chunk has landed, and an empty extension until then.
  // The view is rebuilt when it arrives rather than reconfigured through a
  // compartment: two editors would need two of those, and a diff that redraws
  // once as the colours arrive costs a paint where the single view's
  // compartment saves one.
  const [grammar, setGrammar] = useState<[Extension, Extension]>([[], []])

  useEffect(() => {
    let wanted = true
    Promise.all([
      headLanguage === undefined ? [] : grammarFor(headLanguage),
      language === undefined ? [] : grammarFor(language),
    ]).then(
      (loaded) => {
        if (wanted) setGrammar(loaded)
      },
      // A chunk fetched over a hub that went away leaves the diff plain
      // rather than blank. Logged, not swallowed.
      (error: unknown) => console.error('highlighting the diff failed', error),
    )

    return () => {
      wanted = false
    }
  }, [headLanguage, language])

  useLayoutEffect(() => {
    if (host.current === null) return
    // Expansion offsets belong to these exact documents; a refetch can replace either.
    if (position.expanded?.head !== head || position.expanded.working !== working) {
      position.expanded = { head, working, a: new Set(), b: new Set() }
    }
    const expanded = position.expanded
    const remember = (side: 'a' | 'b') =>
      EditorView.updateListener.of((update) => {
        for (const transaction of update.transactions) {
          for (const effect of transaction.effects) {
            if (effect.is(uncollapseUnchanged)) expanded[side].add(effect.value)
          }
        }
      })
    const shared = [...FIXED, SEALED, EditorView.darkTheme.of(dark), MERGE_THEME]
    const view = new CodeMirrorMergeView({
      a: { doc: head, extensions: [...shared, grammar[0], remember('a')] },
      b: { doc: working, extensions: [...shared, grammar[1], remember('b')] },
      parent: host.current,
      // The gutter marks which lines changed, and the long unchanged
      // stretches fold to a clickable band: a file with one edited line in a
      // thousand opens on that line rather than on line one.
      gutter: true,
      highlightChanges: true,
      collapseUnchanged: { margin: 3, minSize: 4 },
    })
    position.horizontal ??= { a: 0, b: 0 }
    const horizontal = position.horizontal
    const forget = (['a', 'b'] as const).map((side) => {
      view[side].dispatch({ effects: [...expanded[side]].map((at) => uncollapseUnchanged.of(at)) })
      const lane = view[side]
      const remember = () => {
        horizontal[side] = lane.scrollDOM.scrollLeft
      }
      // CodeMirror must measure its virtual document before restoring pixels.
      lane.requestMeasure({
        read: () => null,
        write: () => {
          lane.scrollDOM.scrollLeft = horizontal[side]
          lane.scrollDOM.addEventListener('scroll', remember)
        },
      })

      return () => lane.scrollDOM.removeEventListener('scroll', remember)
    })

    return () => {
      for (const remove of forget) remove()
      view.destroy()
    }
  }, [head, working, grammar, dark, position])
  useScrollPosition(viewport, position, grammar)

  // Share vertical scrolling, but constrain the width so CodeMirror's own
  // scrollers handle long lines independently in each lane.
  return (
    <Scrolled viewportRef={viewport} className="h-full">
      <div ref={host} />
    </Scrolled>
  )
}

/**
 * What the app dresses in the merge view. The marks on the changed lines
 * themselves are CodeMirror's own reds and greens, kept deliberately: added
 * and removed are the one place in this app where those two colours mean
 * something everybody already knows, and the package draws a light and a dark
 * set off the same theme facet the rest of the view reads.
 *
 * The folded band is the exception — its default is a grey gradient painted
 * for a white page, which under a dark hub is a bar of light across the file.
 */
const MERGE_THEME = EditorView.theme({
  '.cm-collapsedLines': {
    color: 'var(--color-dim)',
    background: 'var(--color-wash-2)',
    fontFamily: 'inherit',
    fontSize: 'var(--text-2xs)',
  },
})
