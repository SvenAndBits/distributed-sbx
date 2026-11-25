// @vitest-environment jsdom
import { EditorView } from '@codemirror/view'
import { act, type ReactNode, useEffect, useRef } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { CodeView } from './code-view.tsx'
import { HOTKEY_STORAGE_KEY, parsePreferences } from './hotkey-bindings.ts'
import { HotkeyProvider, useHotkey, useHotkeys } from './hotkeys.tsx'
import { rangeWithoutLayout } from './jsdom-range.test-support.ts'
import { chooseTheme } from './theme.ts'

rangeWithoutLayout()

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
// jsdom has no media queries; theme subscription only needs their event surface.
Object.assign(window, {
  matchMedia: (media: string) =>
    Object.assign(new EventTarget(), {
      media,
      matches: false,
    }),
})
afterEach(() => localStorage.clear())

function mount(children: ReactNode) {
  chooseTheme('light')
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const render = (next: ReactNode) => act(() => root.render(next))
  render(children)
  return {
    host,
    render,
    unmount: () => {
      act(() => root.unmount())
      host.remove()
    },
  }
}
function press(host: Element, key: string) {
  const content = host.querySelector('.cm-content')
  if (!content) throw new Error('Missing real CodeMirror content')
  const event = new KeyboardEvent('keydown', {
    key,
    ctrlKey: true,
    bubbles: true,
    cancelable: true,
  })
  act(() => {
    content.dispatchEvent(event)
  })
  return event.defaultPrevented
}

it('should retain input arriving after a controlled render commits but before passive effects', () => {
  // CodeMirror owns input independently of React. Force the next input into
  // the gap between a committed echo of the previous input and passive effects.
  let view!: EditorView
  const changed = vi.fn()
  const navigate = vi.fn()
  const save = vi.fn(() => changed.mock.lastCall?.[0])
  function NextInput({ active }: { active: boolean }) {
    useEffect(() => {
      if (active) {
        for (const key of 'hu') {
          const event = new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true })
          view.contentDOM.dispatchEvent(event)
          expect(event.defaultPrevented).toBe(false)
          // jsdom has no native content editing; use a real editor transaction
          // for the input following each uncancelled keydown.
          view.dispatch({ changes: { from: view.state.doc.length, insert: key } })
        }
      }
    }, [active])
    return null
  }
  function File({
    text,
    active = false,
    writable = true,
  }: {
    text: string
    active?: boolean
    writable?: boolean
  }) {
    const pane = useRef<HTMLDivElement>(null)
    useHotkey('screen.hub', navigate)
    useHotkey('file.save', save, { element: pane, allowInEditable: true })
    return (
      <div ref={pane}>
        <NextInput active={active} />
        <CodeView
          key={`${writable}`}
          text={text}
          editable={writable}
          managedSave
          onChange={changed}
        />
      </div>
    )
  }
  const page = mount(
    <HotkeyProvider>
      <File text={'# Billing export\n'} writable={false} />
    </HotkeyProvider>,
  )
  try {
    expect(page.host.querySelector('.cm-content')?.getAttribute('contenteditable')).toBe('false')
    page.render(
      <HotkeyProvider>
        <File text={'# Billing export\n'} />
      </HotkeyProvider>,
    )
    expect(page.host.querySelector('.cm-content')?.getAttribute('contenteditable')).toBe('true')
    const editor = page.host.querySelector<HTMLElement>('.cm-editor')
    if (!editor) throw new Error('Missing editor')
    const found = EditorView.findFromDOM(editor)
    if (!found) throw new Error('Missing real CodeMirror view')
    view = found
    act(() => view.dispatch({ changes: { from: view.state.doc.length, insert: 'edited in the ' } }))
    expect(changed).toHaveBeenLastCalledWith('# Billing export\nedited in the ')
    page.render(
      <HotkeyProvider>
        <File text={'# Billing export\nedited in the '} active />
      </HotkeyProvider>,
    )
    expect(view.state.doc.toString()).toBe('# Billing export\nedited in the hu')
    act(() => view.dispatch({ changes: { from: view.state.doc.length, insert: 'b' } }))
    expect(changed).toHaveBeenLastCalledWith('# Billing export\nedited in the hub')
    expect(press(page.host, 's')).toBe(true)
    expect(save).toHaveReturnedWith('# Billing export\nedited in the hub')
    expect(navigate).not.toHaveBeenCalled()
    // A genuine external replacement must still reach the same editor.
    page.render(
      <HotkeyProvider>
        <File text="restored version" />
      </HotkeyProvider>,
    )
    expect(page.host.querySelector('.cm-editor')).toBe(editor)
    expect(view.state.doc.toString()).toBe('restored version')
  } finally {
    page.unmount()
  }
})

it('should keep standalone save and reconfigure managed save without replacing the editor or its document', () => {
  // given
  const save = vi.fn()
  const page = mount(<CodeView text="original" editable onSave={save} />)
  try {
    const editor = page.host.querySelector<HTMLElement>('.cm-editor')
    if (!editor) throw new Error('Missing editor')
    const view = EditorView.findFromDOM(editor)
    if (!view) throw new Error('Missing real CodeMirror view')
    act(() => view.dispatch({ changes: { from: 0, to: 8, insert: 'edited' } }))
    // when / then
    expect(press(page.host, 's')).toBe(true)
    expect(save).toHaveBeenCalledTimes(1)
    page.render(<CodeView text="original" editable onSave={save} managedSave />)
    expect(press(page.host, 's')).toBe(false)
    expect(page.host.querySelector('.cm-editor')).toBe(editor)
    expect(view.state.doc.toString()).toBe('edited')
    page.render(<CodeView text="original" editable onSave={save} />)
    expect(press(page.host, 's')).toBe(true)
    expect(save).toHaveBeenCalledTimes(2)
  } finally {
    page.unmount()
  }
})

it('should save once through the provider and immediately honor remapping and removal inside real CodeMirror', () => {
  // given
  const save = vi.fn(),
    nativeSave = vi.fn()
  let settings!: ReturnType<typeof useHotkeys>
  function File() {
    const pane = useRef<HTMLDivElement>(null)
    settings = useHotkeys()
    useHotkey('file.save', save, { element: pane, allowInEditable: true })
    return (
      <div ref={pane}>
        <CodeView text="file" editable onSave={nativeSave} managedSave />
      </div>
    )
  }
  const page = mount(
    <HotkeyProvider>
      <File />
    </HotkeyProvider>,
  )
  try {
    // when / then
    expect(press(page.host, 's')).toBe(true)
    expect(save).toHaveBeenCalledTimes(1)
    act(() => {
      expect(settings.assign('file.save', 'Mod+F10')).toBeNull()
    })
    expect(parsePreferences(localStorage.getItem(HOTKEY_STORAGE_KEY))).toEqual({
      'file.save': 'Mod+F10',
    })
    expect(press(page.host, 's')).toBe(false)
    expect(press(page.host, 'F10')).toBe(true)
    expect(save).toHaveBeenCalledTimes(2)
    act(() => {
      expect(settings.assign('file.save', null)).toBeNull()
    })
    expect(press(page.host, 's')).toBe(false)
    expect(press(page.host, 'F10')).toBe(false)
    expect(save).toHaveBeenCalledTimes(2)
    expect(nativeSave).toHaveBeenCalledTimes(0)
  } finally {
    page.unmount()
  }
})
