import assert from 'node:assert/strict'
import test from 'node:test'

import { answerUnsavedClose, developerMenu, titleBar, unsavedPrompt } from '../build/chrome.js'

test('the developer menu inspects its target and toggles developer tools', () => {
  const calls = []
  const menu = developerMenu(
    {
      inspectElement: (x, y) => calls.push(['inspect', x, y]),
      toggleDevTools: () => calls.push(['toggle']),
    },
    17,
    29,
  )

  assert.deepEqual(
    menu.map(({ label, type }) => label ?? type),
    ['Inspect element', 'separator', 'Toggle developer tools'],
  )
  menu[0].click()
  menu[2].click()
  assert.deepEqual(calls, [['inspect', 17, 29], ['toggle']])
})

test('the native title bar matches the renderer header height', () => {
  assert.equal(titleBar.light.height, 52)
  assert.equal(titleBar.dark.height, 52)
})

// The window close on a page with unsaved edits. Only the decision is tested,
// with the dialog stubbed: a native message box cannot be driven headless, and
// the window suite cannot answer one either — see the comment on the case in
// tests/e2e/shell.spec.mjs.
test('discarding unsaved changes lets the window go, and cancelling keeps it', () => {
  const prevented = []
  const event = { preventDefault: () => prevented.push(true) }
  const discard = unsavedPrompt().buttons.indexOf('Discard')
  const cancel = unsavedPrompt().buttons.indexOf('Cancel')

  // Electron's sense, and the opposite of the renderer's: preventing the
  // default here overrides the page's objection and closes the window.
  answerUnsavedClose(() => discard, event)
  assert.deepEqual(prevented, [true])

  answerUnsavedClose(() => cancel, event)
  assert.deepEqual(prevented, [true], 'cancelling leaves the objection standing')
})

test('the unsaved question falls back to keeping the window', () => {
  const prompt = unsavedPrompt()
  // Escape and a dismissal by the window manager both answer `cancelId`, and
  // the default button is the same one: neither throws the work away.
  assert.equal(prompt.buttons[prompt.cancelId], 'Cancel')
  assert.equal(prompt.buttons[prompt.defaultId], 'Cancel')
  assert.equal(prompt.message, 'Discard unsaved changes?')
})
