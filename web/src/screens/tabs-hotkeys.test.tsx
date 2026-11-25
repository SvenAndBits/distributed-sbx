// @vitest-environment jsdom
import { act, type ComponentProps } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { HOTKEY_STORAGE_KEY, parsePreferences } from '../ui/hotkey-bindings.ts'
import { HotkeyProvider, useHotkeys } from '../ui/hotkeys.tsx'
import { Tabs } from './tabs.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
afterEach(() => localStorage.clear())

function press(target: Element, key: string) {
  const event = new KeyboardEvent('keydown', {
    key,
    ctrlKey: true,
    bubbles: true,
    cancelable: true,
  })
  act(() => {
    target.dispatchEvent(event)
  })
  return event.defaultPrevented
}

it('should close the selected pane through its existing callback and leave the anchor and outside input alone', () => {
  // given
  localStorage.setItem(
    HOTKEY_STORAGE_KEY,
    JSON.stringify({
      version: 1,
      bindings: {
        'pane.close': 'Mod+F7',
        'pane.newTerminal': 'Mod+F8',
        'file.keepOpen': 'Mod+F9',
      },
    }),
  )
  expect(parsePreferences(localStorage.getItem(HOTKEY_STORAGE_KEY))).toEqual({
    'pane.close': 'Mod+F7',
    'pane.newTerminal': 'Mod+F8',
    'file.keepOpen': 'Mod+F9',
  })
  const close = vi.fn(),
    closeFile = vi.fn(),
    closeBrowser = vi.fn(),
    closeWeb = vi.fn(),
    add = vi.fn(),
    keep = vi.fn()
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const props: ComponentProps<typeof Tabs> = {
    topicName: 'Topic',
    root: '/work',
    terminals: [
      { id: 'shell', title: 'shell' } as NonNullable<
        ComponentProps<typeof Tabs>['terminals']
      >[number],
    ],
    files: [{ path: '/work/note.md', unsaved: true, preview: true }],
    browser: '/work',
    webPages: [
      { id: 'page', state: { title: 'Page' }, source: { title: 'Page' } } as NonNullable<
        ComponentProps<typeof Tabs>['webPages']
      >[number],
    ],
    onOpen: vi.fn(),
    onClose: close,
    onCloseFile: closeFile,
    onCloseBrowser: closeBrowser,
    onCloseWeb: closeWeb,
    onAdd: add,
    canCreateTerminal: true,
    onKeepFile: keep,
    onTrouble: vi.fn(),
    selectedTabRef: { current: null },
  }
  const render = (selection: Partial<ComponentProps<typeof Tabs>>) =>
    act(() =>
      root.render(
        <HotkeyProvider>
          <Tabs {...props} {...selection} />
          <input aria-label="outside" />
        </HotkeyProvider>,
      ),
    )
  const target = () => {
    const tab = host.querySelector('[role="tab"][aria-selected="true"]')
    if (!tab) throw new Error('Missing selected tab')
    return tab
  }
  try {
    // when / then
    render({})
    expect(press(target(), 'F7')).toBe(false)
    expect(press(target(), 'F8')).toBe(true)
    expect(add).toHaveBeenCalledTimes(1)
    render({ canCreateTerminal: false })
    expect(press(target(), 'F8')).toBe(false)
    // A topic that is not ready for a terminal has no `+` at all.
    expect(host.querySelector('[aria-label="Open a terminal"]')).toBeNull()
    render({ open: 'shell' })
    expect(press(target(), 'F7')).toBe(true)
    expect(close).toHaveBeenCalledExactlyOnceWith('shell')
    render({ browserOpen: true })
    expect(press(target(), 'F7')).toBe(true)
    expect(closeBrowser).toHaveBeenCalledTimes(1)
    render({ openFile: '/work/note.md' })
    expect(press(target(), 'F9')).toBe(true)
    expect(keep).toHaveBeenCalledExactlyOnceWith('/work/note.md')
    expect(press(target(), 'F7')).toBe(true)
    expect(closeFile).toHaveBeenCalledExactlyOnceWith('/work/note.md')
    render({ openWeb: 'page' })
    expect(press(target(), 'F7')).toBe(true)
    expect(closeWeb).toHaveBeenCalledExactlyOnceWith('page')
    expect(press(target(), 'F9')).toBe(false)
    const outside = host.querySelector('input')
    if (!outside) throw new Error('Missing outside input')
    expect(press(outside, 'F7')).toBe(false)
    expect(press(outside, 'F8')).toBe(false)
    // The dashboard anchors the bar; its terminals still open from it.
    render({ openWeb: undefined })
    expect(press(target(), 'F8')).toBe(true)
    expect(add).toHaveBeenCalledTimes(2)
    act(() => root.unmount())
    expect(press(host, 'F7')).toBe(false)
  } finally {
    act(() => root.unmount())
    host.remove()
  }
})

it('should show live file menu hints only for the selected command target', async () => {
  // given
  localStorage.setItem(
    HOTKEY_STORAGE_KEY,
    JSON.stringify({ version: 1, bindings: { 'file.keepOpen': 'Mod+F9' } }),
  )
  expect(parsePreferences(localStorage.getItem(HOTKEY_STORAGE_KEY))).toEqual({
    'file.keepOpen': 'Mod+F9',
  })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  let settings!: ReturnType<typeof useHotkeys>
  function Bar() {
    settings = useHotkeys()
    return (
      <Tabs
        topicName="Topic"
        root="/work"
        files={[
          { path: '/work/selected.md', unsaved: false, preview: true },
          { path: '/work/background.md', unsaved: false, preview: true },
        ]}
        openFile="/work/selected.md"
        onOpen={vi.fn()}
        onKeepFile={vi.fn()}
        onSaveFile={vi.fn()}
        onTrouble={vi.fn()}
        selectedTabRef={{ current: null }}
      />
    )
  }
  const menu = async (name: string) => {
    const tab = [...host.querySelectorAll('[role="tab"]')].find((tab) => tab.textContent === name)
    if (!tab) throw new Error('Missing file tab')
    await act(async () => {
      tab.dispatchEvent(
        new MouseEvent('contextmenu', { bubbles: true, button: 2, clientX: 10, clientY: 10 }),
      )
    })
    const entries = [...document.querySelectorAll('[role="menuitem"]')]
    expect(entries.length).toBeGreaterThan(0)
    return entries
  }
  try {
    await act(async () =>
      root.render(
        <HotkeyProvider>
          <Bar />
        </HotkeyProvider>,
      ),
    )
    // when / then
    let entries = await menu('selected.md')
    expect(entries[0]?.textContent).toBe('Keep OpenCtrl+F9')
    expect(entries[1]?.textContent).toBe('SaveCtrl+S')
    act(() => {
      expect(settings.assign('file.keepOpen', 'Mod+Shift+F9')).toBeNull()
    })
    expect(parsePreferences(localStorage.getItem(HOTKEY_STORAGE_KEY))).toEqual({
      'file.keepOpen': 'Mod+Shift+F9',
    })
    expect(entries[0]?.textContent).toBe('Keep OpenCtrl+Shift+F9')
    act(() => {
      expect(settings.assign('file.save', null)).toBeNull()
    })
    expect(entries[1]?.textContent).toBe('Save')
    await act(async () => {
      entries[0]?.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    })
    entries = await menu('background.md')
    expect(entries[0]?.textContent).toBe('Keep Open')
    expect(entries.some((entry) => entry.textContent?.startsWith('Save'))).toBe(false)
  } finally {
    await act(async () => root.unmount())
    host.remove()
  }
})
