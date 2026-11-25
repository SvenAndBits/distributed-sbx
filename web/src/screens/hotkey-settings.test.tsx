// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { HOTKEY_STORAGE_KEY } from '../ui/hotkey-bindings.ts'
import { HotkeyProvider } from '../ui/hotkeys.tsx'
import { HotkeySettings } from './hotkey-settings.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
afterEach(() => {
  localStorage.clear()
  vi.restoreAllMocks()
})

async function mount() {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () =>
    root.render(
      <HotkeyProvider>
        <HotkeySettings />
      </HotkeyProvider>,
    ),
  )
  return {
    host,
    unmount: async () => {
      await act(async () => root.unmount())
      host.remove()
    },
  }
}
function button(name: string) {
  const found = [...document.querySelectorAll<HTMLButtonElement>('button')].find(
    (element) => (element.getAttribute('aria-label') ?? element.textContent) === name,
  )
  if (!found) throw new Error(`No button: ${name}`)
  return found
}
async function record(key: string, shiftKey = false) {
  const field = document.querySelector<HTMLInputElement>('[aria-label="Record shortcut"]')
  if (!field) throw new Error('Recording dialog did not open')
  await act(async () => {
    field.dispatchEvent(
      new KeyboardEvent('keydown', {
        key,
        ctrlKey: true,
        shiftKey,
        bubbles: true,
        cancelable: true,
      }),
    )
  })
}

it('should record, validate, reject conflicts and save a replacement shortcut', async () => {
  // given
  const page = await mount()
  try {
    // when
    await act(async () => button('Edit shortcut for Stop / start topic').click())
    await record('w')
    // then
    expect(document.querySelector('[role="alert"]')?.textContent).toBe(
      'This shortcut is reserved by the browser, operating system or native editing.',
    )
    expect(button('Save shortcut').disabled).toBe(true)
    await record(',')
    await act(async () => button('Save shortcut').click())
    expect(document.querySelector('[role="alert"]')?.textContent).toBe(
      'Already assigned to Settings. Remove that binding first.',
    )
    expect(localStorage.getItem(HOTKEY_STORAGE_KEY)).toBeNull()
    await record('m', true)
    const field = document.querySelector<HTMLInputElement>('[aria-label="Record shortcut"]')
    if (!field) throw new Error('Missing recording field')
    await act(async () => {
      field.dispatchEvent(
        new KeyboardEvent('keydown', {
          key: 'w',
          ctrlKey: true,
          repeat: true,
          bubbles: true,
          cancelable: true,
        }),
      )
    })
    expect(field.value).toBe('Ctrl+Shift+M')
    await act(async () => button('Save shortcut').click())
    expect(document.querySelector('[role="dialog"]')).toBeNull()
    expect(button('Edit shortcut for Stop / start topic').textContent).toBe('Ctrl+Shift+M')
    expect(JSON.parse(localStorage.getItem(HOTKEY_STORAGE_KEY) ?? '{}')).toEqual({
      version: 1,
      bindings: { 'topic.stop': 'Mod+Shift+M' },
    })
  } finally {
    await page.unmount()
  }
})

it('should clear an earlier settings action failure after a successful recorded assignment', async () => {
  // given
  const page = await mount()
  try {
    const write = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('quota exceeded')
    })
    // when
    await act(async () => button('Remove shortcut for Settings').click())
    expect(page.host.textContent).toContain('Could not save keyboard shortcuts: quota exceeded')
    write.mockRestore()
    await act(async () => button('Edit shortcut for Stop / start topic').click())
    await record('m', true)
    await act(async () => button('Save shortcut').click())
    // then
    expect(page.host.querySelector('[role="alert"]')).toBeNull()
    expect(page.host.textContent).not.toContain('quota exceeded')
    expect(button('Edit shortcut for Stop / start topic').textContent).toBe('Ctrl+Shift+M')
  } finally {
    await page.unmount()
  }
})

it('should disable preference edits until corrupt stored choices are explicitly reset', async () => {
  // given
  localStorage.setItem(HOTKEY_STORAGE_KEY, '{broken')
  const page = await mount()
  try {
    // when / then
    expect(button('Edit shortcut for Settings').disabled).toBe(true)
    expect(button('Remove shortcut for Settings').disabled).toBe(true)
    await act(async () => button('Reset all').click())
    await act(async () => button('Cancel').click())
    expect(localStorage.getItem(HOTKEY_STORAGE_KEY)).toBe('{broken')
    expect(button('Edit shortcut for Settings').disabled).toBe(true)
    await act(async () => button('Reset all').click())
    const confirm = document.querySelector<HTMLButtonElement>('[role="dialog"] .btn-primary')
    if (!confirm) throw new Error('Missing reset confirmation')
    await act(async () => confirm.click())
    expect(button('Edit shortcut for Settings').disabled).toBe(false)
    expect(button('Edit shortcut for Settings').textContent).toBe('Ctrl+,')
    expect(page.host.querySelector('[role="alert"]')).toBeNull()
  } finally {
    await page.unmount()
  }
})

it('should preserve removal across remounts and require confirmation before resetting all', async () => {
  // given
  const first = await mount()
  await act(async () => button('Remove shortcut for Settings').click())
  await first.unmount()
  const page = await mount()
  try {
    // when / then
    expect(button('Edit shortcut for Settings').textContent).toBe('Unbound')
    expect(button('Remove shortcut for Settings').disabled).toBe(true)
    await act(async () => button('Reset all').click())
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain(
      'Reset all keyboard shortcuts?',
    )
    await act(async () => button('Cancel').click())
    expect(button('Edit shortcut for Settings').textContent).toBe('Unbound')
    await act(async () => button('Reset all').click())
    const confirm = document.querySelector<HTMLButtonElement>('[role="dialog"] .btn-primary')
    if (!confirm) throw new Error('Missing reset confirmation')
    await act(async () => confirm.click())
    expect(button('Edit shortcut for Settings').textContent).toBe('Ctrl+,')
    expect(localStorage.getItem(HOTKEY_STORAGE_KEY)).toBeNull()
  } finally {
    await page.unmount()
  }
})
