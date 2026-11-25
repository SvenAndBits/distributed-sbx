import { EditorSelection } from '@codemirror/state'
import { expect, test } from 'vitest'

import { selectionWithin } from './editor-position.ts'

test('keeps selection direction and clamps endpoints after a file shrinks', () => {
  const selection = EditorSelection.single(20, 5)
  expect(selectionWithin(selection, 10)?.main).toMatchObject({ anchor: 10, head: 5 })
  expect(selectionWithin(selection, 0)?.main).toMatchObject({ anchor: 0, head: 0 })
  expect(selectionWithin(selection, 30)?.eq(selection)).toBe(true)
  expect(selectionWithin(undefined, 10)).toBeUndefined()
})
