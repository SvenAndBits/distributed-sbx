// @vitest-environment jsdom
import { completionStatus, selectedCompletion, startCompletion } from '@codemirror/autocomplete'
import { yaml } from '@codemirror/lang-yaml'
import { EditorState } from '@codemirror/state'
import { EditorView, runScopeHandlers } from '@codemirror/view'
import { compileSchema } from 'json-schema-library'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { FIXED } from './code-view.tsx'
import { rangeWithoutLayout } from './jsdom-range.test-support.ts'
import { schemaAutocompletion } from './json-schema.ts'

rangeWithoutLayout()

/**
 * Enter accepts a completion through the editor's keymap, once CodeMirror's
 * interactionDelay has passed since the list opened — the browser suite picks
 * options by click, so this is where the keyboard path is proved. The clock is
 * faked so the delay is crossed by advancing it, never by waiting.
 */

const SCHEMA = compileSchema({
  type: 'object',
  properties: { mode: { type: 'string', enum: ['plan', 'auto'] }, verbose: { type: 'boolean' } },
})

/** CodeMirror's default interactionDelay is 75 ms; this is past it. */
const PAST_INTERACTION_DELAY_MS = 100

beforeEach(() => {
  vi.useFakeTimers()
})

afterEach(() => {
  vi.useRealTimers()
  document.body.replaceChildren()
})

function editor(doc: string): EditorView {
  return new EditorView({
    state: EditorState.create({
      doc,
      selection: { anchor: doc.length },
      extensions: [...FIXED, yaml(), schemaAutocompletion(SCHEMA)],
    }),
    parent: document.body,
  })
}

const enter = (view: EditorView) =>
  runScopeHandlers(view, new KeyboardEvent('keydown', { key: 'Enter' }), 'editor')

/** Types text as the operator would, so completion opens on its own. */
function type(view: EditorView, text: string) {
  const at = view.state.selection.main.head
  view.dispatch({
    changes: { from: at, insert: text },
    selection: { anchor: at + text.length },
    userEvent: 'input.type',
  })
}

it('accepts the selected key and value on Enter once the list has been open past the delay', async () => {
  const view = editor('verbose: true\n')
  type(view, 'mod')
  await vi.advanceTimersByTimeAsync(PAST_INTERACTION_DELAY_MS)
  expect(completionStatus(view.state)).toBe('active')
  await vi.advanceTimersByTimeAsync(PAST_INTERACTION_DELAY_MS)

  expect(enter(view)).toBe(true)
  expect(view.state.doc.toString()).toBe('verbose: true\nmode: ')
  // The value list opens on request, as Ctrl-Space does.
  startCompletion(view)
  await vi.advanceTimersByTimeAsync(PAST_INTERACTION_DELAY_MS)
  expect(completionStatus(view.state)).toBe('active')
  await vi.advanceTimersByTimeAsync(PAST_INTERACTION_DELAY_MS)
  const picked = selectedCompletion(view.state)?.label
  expect(['"plan"', '"auto"']).toContain(picked)
  expect(enter(view)).toBe(true)
  expect(view.state.doc.toString()).toBe(`verbose: true\nmode: ${picked}`)
  view.destroy()
})

it('leaves an Enter pressed as the list opens to the editor, which breaks the line', async () => {
  const view = editor('verbose: true\n')
  type(view, 'mod')
  // Long enough for the list to open; the clock then stands still, so the
  // Enter lands inside the delay.
  await vi.advanceTimersByTimeAsync(PAST_INTERACTION_DELAY_MS)
  expect(completionStatus(view.state)).toBe('active')
  enter(view)
  expect(view.state.doc.toString()).toBe('verbose: true\nmod\n')
  view.destroy()
})
