// @vitest-environment jsdom
import { EditorView } from '@codemirror/view'
import { expect, it } from 'vitest'

import { rangeWithoutLayout } from './jsdom-range.test-support.ts'

rangeWithoutLayout()

function frame(): Promise<void> {
  return new Promise((done) => requestAnimationFrame(() => done()))
}

it('lets CodeMirror measure text on the frame after a scroll into view', async () => {
  // jsdom reports an exception thrown from an animation frame as an `error`
  // event on the window, which is where the measure's failure would land.
  const thrown: unknown[] = []
  const record = (event: ErrorEvent) => thrown.push(event.error)
  window.addEventListener('error', record)
  const view = new EditorView({ doc: 'first\nsecond', parent: document.body })
  try {
    view.dispatch({ changes: { from: 0, insert: 'x' }, scrollIntoView: true })
    await frame()
    await frame()
  } finally {
    view.destroy()
    window.removeEventListener('error', record)
  }

  expect(thrown).toEqual([])
})
