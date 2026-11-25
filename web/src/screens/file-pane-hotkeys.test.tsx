// @vitest-environment jsdom
import { Blob as NodeBlob } from 'node:buffer'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { createClient } from '../api/client.ts'
import { HOTKEY_STORAGE_KEY, parsePreferences } from '../ui/hotkey-bindings.ts'
import { HotkeyProvider, useHotkeys } from '../ui/hotkeys.tsx'
import { rangeWithoutLayout } from '../ui/jsdom-range.test-support.ts'
import { draftKey, edited, opened } from './file-editor.ts'
import { type FileMemory, FilePane } from './file-pane.tsx'

rangeWithoutLayout()

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
afterEach(() => {
  localStorage.clear()
  vi.unstubAllGlobals()
})

it('should save the scoped file once with topic metadata and claim a clean save', async () => {
  // given
  vi.stubGlobal('Blob', NodeBlob)
  const send = vi
    .fn<typeof fetch>()
    .mockResolvedValue(new Response(null, { headers: { ETag: '"next"' } }))
  const api = createClient('https://hub.test', { send })
  const where = {
    nodeId: 'node',
    topicId: 'topic',
    root: '/work',
    path: '/work/note.md',
  }
  const drafts = new Map([
    [draftKey(where), { where, state: edited(opened('# Before', '"original"'), '# After') }],
  ])
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  let settings!: ReturnType<typeof useHotkeys>
  const editor = vi.fn()
  const onGone = vi.fn()
  const onDirty = vi.fn()
  const views = new Map<string, FileMemory>()
  function File() {
    settings = useHotkeys()
    return (
      <>
        <FilePane
          api={api}
          {...where}
          onGone={onGone}
          drafts={drafts}
          onDirty={onDirty}
          onEditor={editor}
          views={views}
        />
        <input aria-label="outside" />
      </>
    )
  }
  const press = async (target: Element, key: string) => {
    const event = new KeyboardEvent('keydown', {
      key,
      ctrlKey: true,
      bubbles: true,
      cancelable: true,
    })
    await act(async () => {
      target.dispatchEvent(event)
    })
    return event.defaultPrevented
  }
  try {
    await act(async () =>
      root.render(
        <HotkeyProvider>
          <File />
        </HotkeyProvider>,
      ),
    )
    const preview = host.querySelector('.markdown-body')
    const outside = host.querySelector('[aria-label="outside"]')
    if (!preview || !outside) throw new Error('Missing file preview or outside input')
    expect(preview.textContent).toBe('After\n')
    // when / then
    expect(await press(outside, 's')).toBe(false)
    expect(await press(preview, 's')).toBe(true)
    expect(send).toHaveBeenCalledTimes(1)
    const [address, request] = send.mock.calls[0] ?? []
    const url = new URL(String(address))
    expect(url.pathname).toBe('/api/nodes/node/files')
    expect(url.searchParams.get('root')).toBe('/work')
    expect(url.searchParams.get('path')).toBe('/work/note.md')
    expect(url.searchParams.get('etag')).toBe('"original"')
    expect(url.searchParams.get('topic')).toBe('topic')
    expect(request?.method).toBe('PUT')
    const body = request?.body
    if (!(body instanceof NodeBlob)) throw new Error('Missing file write body')
    expect(await body.text()).toBe('# After')
    expect(drafts.size).toBe(0)
    expect(await press(preview, 's')).toBe(true)
    expect(send).toHaveBeenCalledTimes(1)
    act(() => {
      expect(settings.assign('file.save', 'Mod+F10')).toBeNull()
    })
    expect(parsePreferences(localStorage.getItem(HOTKEY_STORAGE_KEY))).toEqual({
      'file.save': 'Mod+F10',
    })
    expect(await press(preview, 's')).toBe(false)
    expect(await press(preview, 'F10')).toBe(true)
    expect(send).toHaveBeenCalledTimes(1)
    act(() => {
      expect(settings.assign('file.save', null)).toBeNull()
    })
    expect(await press(preview, 'F10')).toBe(false)
    act(() => root.unmount())
    expect(editor).toHaveBeenLastCalledWith(undefined)
    expect(await press(host, 's')).toBe(false)
  } finally {
    act(() => root.unmount())
    host.remove()
  }
})
