// @vitest-environment jsdom
import { act, type ReactNode, useRef } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { HOTKEY_STORAGE_KEY } from './hotkey-bindings.ts'
import { HotkeyProvider, ShortcutHint, useHotkey, useHotkeys } from './hotkeys.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
afterEach(() => {
  localStorage.clear()
  vi.restoreAllMocks()
})

it('should dispatch a stored modified function key with exact modifiers and native input exclusions', () => {
  // given
  localStorage.setItem(
    HOTKEY_STORAGE_KEY,
    '{"version":1,"bindings":{"screen.settings":"Mod+Shift+F13"}}',
  )
  const run = vi.fn()
  const page = mount(
    <>
      <Control onRun={run} />
      <input />
    </>,
  )
  try {
    const input = page.host.querySelector('input')
    if (!input) throw new Error('Missing native input')
    // when / then
    expect(page.host.textContent).toBe('Ctrl+Shift+F13')
    expect(press(page.host, 'F13')).toBe(false)
    expect(press(page.host, 'F13', { shiftKey: true, altKey: true })).toBe(false)
    expect(press(input, 'F13', { shiftKey: true })).toBe(false)
    expect(press(page.host, 'F13', { shiftKey: true })).toBe(true)
    expect(run).toHaveBeenCalledTimes(1)
  } finally {
    page.unmount()
  }
})

function mount(children: ReactNode) {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  act(() => root.render(<HotkeyProvider>{children}</HotkeyProvider>))
  return {
    host,
    render: (next: ReactNode) => act(() => root.render(<HotkeyProvider>{next}</HotkeyProvider>)),
    unmount: () => {
      act(() => root.unmount())
      host.remove()
    },
  }
}
function press(target: Element, key: string, extra: KeyboardEventInit = {}) {
  const event = new KeyboardEvent('keydown', {
    key,
    ctrlKey: true,
    bubbles: true,
    cancelable: true,
    ...extra,
  })
  act(() => {
    target.dispatchEvent(event)
  })
  return event.defaultPrevented
}
function Control({ onRun }: { onRun?: () => void }) {
  useHotkey('screen.settings', onRun)
  return <ShortcutHint id="screen.settings" />
}

it('should claim available handlers once, update their closure and unregister on unmount', () => {
  // given
  const first = vi.fn()
  const latest = vi.fn()
  const page = mount(<Control onRun={first} />)
  try {
    // when
    expect(press(page.host, ',')).toBe(true)
    page.render(<Control onRun={latest} />)
    expect(press(page.host, ',')).toBe(true)
    page.render(<Control />)
    expect(press(page.host, ',')).toBe(false)
    page.render(null)
    // then
    expect(press(page.host, ',')).toBe(false)
    expect(first).toHaveBeenCalledTimes(1)
    expect(latest).toHaveBeenCalledTimes(1)
  } finally {
    page.unmount()
  }
})

it('should leave terminal, editable, native page and keyboard overlay owners alone', () => {
  // given
  const run = vi.fn()
  const page = mount(
    <>
      <Control onRun={run} />
      <input />
      <div className="xterm">
        <button type="button">terminal</button>
      </div>
      <div data-hotkey-native>
        <button type="button">page</button>
      </div>
    </>,
  )
  try {
    // when
    for (const target of page.host.querySelectorAll('input, button'))
      expect(press(target, ',')).toBe(false)
    for (const role of ['dialog', 'alertdialog', 'menu', 'listbox']) {
      const overlay = document.createElement('div')
      overlay.setAttribute('role', role)
      document.body.append(overlay)
      expect(press(page.host, ',')).toBe(false)
      overlay.remove()
    }
    expect(press(page.host, ',', { repeat: true })).toBe(false)
    expect(press(page.host, ',', { isComposing: true })).toBe(false)
    expect(press(page.host, ',', { shiftKey: true })).toBe(false)
    // then
    expect(run).toHaveBeenCalledTimes(0)
    expect(press(page.host, ',')).toBe(true)
  } finally {
    page.unmount()
  }
})

it('should allow only scoped file save in editable input and never in the terminal', () => {
  // given
  const save = vi.fn()
  const stop = vi.fn()
  localStorage.setItem(
    HOTKEY_STORAGE_KEY,
    JSON.stringify({ version: 1, bindings: { 'topic.stop': 'Mod+Shift+M' } }),
  )
  function File() {
    const element = useRef<HTMLDivElement>(null)
    useHotkey('file.save', save, { element, allowInEditable: true, allowBody: true })
    useHotkey('topic.stop', stop, { element, allowInEditable: true })
    return (
      <>
        <div ref={element}>
          <textarea />
          <div className="xterm">
            <input />
          </div>
        </div>
        <input aria-label="outside" />
      </>
    )
  }
  const page = mount(<File />)
  try {
    const editor = page.host.querySelector('textarea')
    const terminal = page.host.querySelector('.xterm input')
    const outside = page.host.querySelector('[aria-label="outside"]')
    if (!editor || !terminal || !outside) throw new Error('Missing input owners')
    // when / then
    expect(press(editor, 's')).toBe(true)
    expect(press(document.body, 's')).toBe(true)
    expect(press(editor, 'm', { shiftKey: true })).toBe(false)
    expect(press(terminal, 's')).toBe(false)
    expect(press(outside, 's')).toBe(false)
    expect(save).toHaveBeenCalledTimes(2)
    expect(stop).toHaveBeenCalledTimes(0)
  } finally {
    page.unmount()
  }
})

it('should reject conflicts, persist removal, update other windows and reset preferences', () => {
  // given
  let settings!: ReturnType<typeof useHotkeys>
  const run = vi.fn()
  function Settings() {
    settings = useHotkeys()
    return <Control onRun={run} />
  }
  const page = mount(<Settings />)
  try {
    // when / then
    act(() =>
      expect(settings.assign('topic.stop', 'Mod+,')).toBe(
        'Already assigned to Settings. Remove that binding first.',
      ),
    )
    expect(localStorage.getItem(HOTKEY_STORAGE_KEY)).toBeNull()
    act(() => expect(settings.assign('screen.settings', null)).toBeNull())
    expect(JSON.parse(localStorage.getItem(HOTKEY_STORAGE_KEY) ?? '{}')).toEqual({
      version: 1,
      bindings: { 'screen.settings': null },
    })
    expect(press(page.host, ',')).toBe(false)
    act(() => expect(settings.assign('topic.stop', 'Mod+,')).toBeNull())
    act(() => expect(settings.reset()).toBeNull())
    expect(settings.bindings['screen.settings']).toBe('Mod+,')
    localStorage.setItem(
      HOTKEY_STORAGE_KEY,
      '{"version":1,"bindings":{"screen.settings":"Mod+Shift+M"}}',
    )
    act(() =>
      window.dispatchEvent(
        new StorageEvent('storage', { key: HOTKEY_STORAGE_KEY, storageArea: localStorage }),
      ),
    )
    expect(page.host.textContent).toBe('Ctrl+Shift+M')
    expect(press(page.host, ',')).toBe(false)
    expect(press(page.host, 'm', { shiftKey: true })).toBe(true)
    act(() => settings.setRecording(true))
    expect(press(page.host, 'm', { shiftKey: true })).toBe(false)
    expect(run).toHaveBeenCalledTimes(1)
  } finally {
    page.unmount()
  }
})

it('should visibly report refused writes without changing usable bindings', () => {
  // given
  const saved = '{"version":1,"bindings":{"topic.stop":"Mod+Shift+M"}}'
  localStorage.setItem(HOTKEY_STORAGE_KEY, saved)
  let settings!: ReturnType<typeof useHotkeys>
  function Settings() {
    settings = useHotkeys()
    return <Control />
  }
  const page = mount(<Settings />)
  try {
    // when
    expect(page.host.querySelector('[role="alert"]')).toBeNull()
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('quota exceeded')
    })
    act(() =>
      expect(settings.assign('screen.settings', null)).toBe(
        'Could not save keyboard shortcuts: quota exceeded',
      ),
    )
    // then
    expect(settings.bindings['screen.settings']).toBe('Mod+,')
    expect(localStorage.getItem(HOTKEY_STORAGE_KEY)).toBe(saved)
    expect(page.host.querySelector('[role="alert"]')?.textContent).toBe(
      'Could not save keyboard shortcuts: quota exceeded',
    )
  } finally {
    page.unmount()
  }
})

it('should lock corrupt preferences against assignment until an explicit reset succeeds', () => {
  // given
  localStorage.setItem(HOTKEY_STORAGE_KEY, '{broken')
  let settings!: ReturnType<typeof useHotkeys>
  const run = vi.fn()
  function Settings() {
    settings = useHotkeys()
    return <Control onRun={run} />
  }
  const page = mount(<Settings />)
  try {
    // when / then
    expect(settings.unusable).toBe(true)
    expect(settings.bindings['screen.settings']).toBeNull()
    expect(page.host.querySelector('[role="alert"]')?.textContent).toContain(
      'Use Reset all to clear these preferences.',
    )
    act(() =>
      expect(settings.assign('screen.settings', null)).toBe(
        'Keyboard shortcut preferences are unavailable. Use Reset all before assigning shortcuts.',
      ),
    )
    expect(localStorage.getItem(HOTKEY_STORAGE_KEY)).toBe('{broken')
    expect(press(page.host, ',')).toBe(false)
    const removal = vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
      throw new Error('reset denied')
    })
    act(() => expect(settings.reset()).toBe('Could not reset keyboard shortcuts: reset denied'))
    expect(settings.unusable).toBe(true)
    act(() =>
      expect(settings.assign('topic.stop', 'Mod+Shift+M')).toBe(
        'Keyboard shortcut preferences are unavailable. Use Reset all before assigning shortcuts.',
      ),
    )
    expect(localStorage.getItem(HOTKEY_STORAGE_KEY)).toBe('{broken')
    removal.mockRestore()
    act(() => expect(settings.reset()).toBeNull())
    expect(settings.unusable).toBe(false)
    expect(localStorage.getItem(HOTKEY_STORAGE_KEY)).toBeNull()
    expect(press(page.host, ',')).toBe(true)
    act(() => expect(settings.assign('topic.stop', 'Mod+Shift+M')).toBeNull())
    expect(run).toHaveBeenCalledTimes(1)
  } finally {
    page.unmount()
  }
})

it('should lock preferences after a corrupt or unreadable storage event', () => {
  // given
  let settings!: ReturnType<typeof useHotkeys>
  function Settings() {
    settings = useHotkeys()
    return <Control />
  }
  const page = mount(<Settings />)
  try {
    // when
    localStorage.setItem(HOTKEY_STORAGE_KEY, '{broken')
    act(() =>
      window.dispatchEvent(
        new StorageEvent('storage', { key: HOTKEY_STORAGE_KEY, storageArea: localStorage }),
      ),
    )
    // then
    expect(settings.unusable).toBe(true)
    act(() =>
      expect(settings.assign('topic.stop', 'Mod+Shift+M')).toBe(
        'Keyboard shortcut preferences are unavailable. Use Reset all before assigning shortcuts.',
      ),
    )
    expect(localStorage.getItem(HOTKEY_STORAGE_KEY)).toBe('{broken')
    const getter = vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('read denied')
    })
    act(() =>
      window.dispatchEvent(
        new StorageEvent('storage', { key: HOTKEY_STORAGE_KEY, storageArea: localStorage }),
      ),
    )
    expect(settings.unusable).toBe(true)
    expect(page.host.querySelector('[role="alert"]')?.textContent).toBe(
      'Keyboard shortcuts unavailable: read denied Use Reset all to clear these preferences.',
    )
    getter.mockRestore()
    act(() => expect(settings.reset()).toBeNull())
    expect(settings.unusable).toBe(false)
  } finally {
    page.unmount()
  }
})

it('should ignore hidden kept-mounted overlays while retaining visible exiting popup ownership', () => {
  // given
  const run = vi.fn()
  const page = mount(<Control onRun={run} />)
  const portal = document.createElement('div')
  const popup = document.createElement('div')
  popup.setAttribute('role', 'dialog')
  popup.setAttribute('data-closed', '')
  portal.append(popup)
  document.body.append(portal)
  try {
    // when / then
    expect(press(page.host, ',')).toBe(false)
    popup.hidden = true
    expect(press(page.host, ',')).toBe(true)
    popup.hidden = false
    portal.style.display = 'none'
    expect(press(page.host, ',')).toBe(true)
    portal.style.display = ''
    expect(press(page.host, ',')).toBe(false)
    expect(run).toHaveBeenCalledTimes(2)
  } finally {
    portal.remove()
    page.unmount()
  }
})

it('should dispatch Cmd on macOS and leave Ctrl and extra modifiers alone', () => {
  // given
  vi.spyOn(navigator, 'platform', 'get').mockReturnValue('MacIntel')
  const run = vi.fn()
  const page = mount(<Control onRun={run} />)
  try {
    // when / then
    expect(page.host.textContent).toBe('⌘,')
    expect(press(page.host, ',')).toBe(false)
    expect(press(page.host, ',', { ctrlKey: false, metaKey: true, altKey: true })).toBe(false)
    expect(press(page.host, ',', { ctrlKey: false, metaKey: true })).toBe(true)
    expect(run).toHaveBeenCalledTimes(1)
  } finally {
    page.unmount()
  }
})

it('should choose the deepest available scope and refuse ambiguous owners', () => {
  // given
  const outer = vi.fn()
  const inner = vi.fn()
  function Scoped() {
    const outerScope = useRef<HTMLDivElement>(null)
    const innerScope = useRef<HTMLDivElement>(null)
    useHotkey('screen.settings', outer, { element: outerScope })
    useHotkey('screen.settings', inner, { element: innerScope })
    return (
      <div ref={outerScope}>
        <div ref={innerScope}>
          <button type="button">inner</button>
        </div>
      </div>
    )
  }
  const page = mount(<Scoped />)
  try {
    const target = page.host.querySelector('button')
    if (!target) throw new Error('Missing scoped control')
    // when / then
    expect(press(target, ',')).toBe(true)
    expect(inner).toHaveBeenCalledTimes(1)
    expect(outer).toHaveBeenCalledTimes(0)
    page.render(
      <>
        <Control onRun={outer} />
        <Control onRun={inner} />
      </>,
    )
    expect(press(page.host, ',')).toBe(false)
    expect(inner).toHaveBeenCalledTimes(1)
    expect(outer).toHaveBeenCalledTimes(0)
  } finally {
    page.unmount()
  }
})

it('should retain bindings when reset storage fails and accept origin-wide clear events', () => {
  // given
  localStorage.setItem(HOTKEY_STORAGE_KEY, '{"version":1,"bindings":{"screen.settings":null}}')
  let settings!: ReturnType<typeof useHotkeys>
  function Settings() {
    settings = useHotkeys()
    return <Control />
  }
  const page = mount(<Settings />)
  try {
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
      throw new Error('storage unavailable')
    })
    // when / then
    act(() =>
      expect(settings.reset()).toBe('Could not reset keyboard shortcuts: storage unavailable'),
    )
    expect(settings.bindings['screen.settings']).toBeNull()
    expect(page.host.querySelector('[role="alert"]')?.textContent).toBe(
      'Could not reset keyboard shortcuts: storage unavailable',
    )
    localStorage.clear()
    act(() =>
      window.dispatchEvent(new StorageEvent('storage', { key: null, storageArea: localStorage })),
    )
    expect(settings.bindings['screen.settings']).toBe('Mod+,')
    expect(page.host.querySelector('[role="alert"]')).toBeNull()
  } finally {
    page.unmount()
  }
})
