// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import { createClient } from '../api/client.ts'
import { HotkeyProvider } from '../ui/hotkeys.tsx'
import { rangeWithoutLayout } from '../ui/jsdom-range.test-support.ts'
import { draftKey, opened } from './file-editor.ts'
import { FilePane } from './file-pane.tsx'

rangeWithoutLayout()

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it('follows document links through file tabs', async () => {
  const where = {
    nodeId: 'node',
    topicId: 'topic',
    root: '/work',
    path: '/work/docs/current.md',
  }
  const source =
    '[Next](../next.md#heading)\n\n[Heading](#heading)\n\n[External](https://example.com)\n\n[Outside](../../secret)\n\n## Heading'
  const drafts = new Map([[draftKey(where), { where, state: opened(source, 'etag') }]])
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const open = vi.fn()
  try {
    await act(async () =>
      root.render(
        <HotkeyProvider>
          <FilePane
            api={createClient('https://hub.test')}
            {...where}
            drafts={drafts}
            views={new Map()}
            onDirty={() => undefined}
            onEditor={() => undefined}
            onGone={() => undefined}
            onOpenLink={open}
          />
        </HotkeyProvider>,
      ),
    )
    const link = (name: string) => {
      const element = [...host.querySelectorAll('a')].find((anchor) => anchor.textContent === name)
      if (!element) throw new Error(`Missing link ${name}`)
      return element
    }
    const click = async (name: string, options: MouseEventInit = {}, type = 'click') => {
      const event = new MouseEvent(type, { bubbles: true, cancelable: true, ...options })
      await act(async () => {
        link(name).dispatchEvent(event)
      })
      return event.defaultPrevented
    }
    expect(await click('Next')).toBe(true)
    expect(open).toHaveBeenLastCalledWith('/work/next.md', true, 'heading')
    for (const options of [{ ctrlKey: true }, { metaKey: true }, { shiftKey: true }]) {
      expect(await click('Next', options)).toBe(true)
      expect(open).toHaveBeenLastCalledWith('/work/next.md', false, 'heading')
    }
    expect(await click('Next', { button: 1 }, 'auxclick')).toBe(true)
    expect(open).toHaveBeenLastCalledWith('/work/next.md', false, 'heading')
    const heading = host.querySelector('h2')
    if (!heading) throw new Error('Missing heading')
    const scroll = vi.fn()
    heading.scrollIntoView = scroll
    open.mockClear()
    expect(await click('Heading')).toBe(true)
    expect(scroll).toHaveBeenCalledWith({ block: 'start' })
    expect(open).not.toHaveBeenCalled()
    for (const options of [{ ctrlKey: true }, { metaKey: true }, { shiftKey: true }]) {
      expect(await click('Heading', options)).toBe(true)
      expect(open).toHaveBeenLastCalledWith(where.path, false, 'heading')
    }
    expect(await click('Heading', { button: 1 }, 'auxclick')).toBe(true)
    expect(open).toHaveBeenLastCalledWith(where.path, false, 'heading')
    open.mockClear()
    expect(await click('Outside')).toBe(true)
    expect(host.querySelector('[role="alert"]')?.textContent).toContain('outside')
    expect(open).not.toHaveBeenCalled()
    // Inspect external attributes without asking jsdom to navigate.
    expect(link('External').target).toBe('_blank')
    expect(link('External').rel).toBe('noopener noreferrer')
  } finally {
    act(() => root.unmount())
    host.remove()
  }
})
