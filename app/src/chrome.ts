import type { MenuItemConstructorOptions, WebContents } from 'electron'

export type Theme = 'light' | 'dark'

export const titleBar = {
  light: { color: '#fbfaf8', symbolColor: '#1b1a17', height: 52 },
  dark: { color: '#151413', symbolColor: '#ece9e2', height: 52 },
} as const

export function developerMenu(
  contents: Pick<WebContents, 'inspectElement' | 'toggleDevTools'>,
  x: number,
  y: number,
): MenuItemConstructorOptions[] {
  return [
    {
      label: 'Inspect element',
      click: () => contents.inspectElement(x, y),
    },
    { type: 'separator' },
    {
      label: 'Toggle developer tools',
      click: () => contents.toggleDevTools(),
    },
  ]
}

/**
 * Closing the window on a page that has unsaved work in it.
 *
 * A renderer's `beforeunload` is the whole of this question in a browser, and
 * on its own it does nothing here: Electron hands the objection to the main
 * process as `will-prevent-unload` and, with nobody listening, closes the
 * window anyway. So the shell has to ask the question itself, with a native
 * dialog, because the page it would have been asked in is the one going away.
 */
export const UNSAVED_BUTTONS = ['Discard', 'Cancel'] as const

/** The native question, fresh each time: Electron's options take a mutable array. */
export function unsavedPrompt(): {
  type: 'question'
  buttons: string[]
  defaultId: number
  cancelId: number
  message: string
  detail: string
} {
  return {
    type: 'question',
    buttons: [...UNSAVED_BUTTONS],
    // Cancel on both, so Escape and the window manager's own dismissal keep
    // the window rather than throwing the work away.
    defaultId: UNSAVED_BUTTONS.indexOf('Cancel'),
    cancelId: UNSAVED_BUTTONS.indexOf('Cancel'),
    message: 'Discard unsaved changes?',
    detail: 'Closing this window discards unsaved edits. Saved files are unchanged.',
  }
}

/**
 * Puts the question and acts on the answer. `ask` is the dialog, passed in
 * rather than reached for, so the decision can be tested without a window
 * server — a native dialog cannot be driven headless.
 *
 * `event.preventDefault()` is Electron's sense and the opposite of the
 * renderer's: preventing the default here means overriding the page's
 * objection and letting the window go. Keeping the window is therefore doing
 * nothing at all — which is why this is one branch with no else, and why
 * reading it as "prevent the close" gets it exactly backwards.
 */
export function answerUnsavedClose(ask: () => number, event: { preventDefault: () => void }): void {
  if (ask() === UNSAVED_BUTTONS.indexOf('Discard')) event.preventDefault()
}
