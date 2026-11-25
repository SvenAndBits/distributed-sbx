import { EditorSelection } from '@codemirror/state'
import { EditorView } from '@codemirror/view'

import type { ViewPosition } from './view-position.ts'

/** A refetched file may have shrunk since its selection was saved. */
export function selectionWithin(selection: EditorSelection | undefined, length: number) {
  return selection === undefined
    ? undefined
    : EditorSelection.create(
        selection.ranges.map((range) =>
          EditorSelection.range(Math.min(range.anchor, length), Math.min(range.head, length)),
        ),
        selection.mainIndex,
      )
}

export function rememberEditor(position: ViewPosition) {
  return EditorView.updateListener.of((update) => {
    position.selection = update.state.selection
  })
}
