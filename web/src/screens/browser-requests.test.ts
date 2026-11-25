import { expect, it, vi } from 'vitest'
import type { BrowserRequest } from '../api/types.ts'
import type { OpenInTabOptions } from '../ui/topic-pages.tsx'
import { BrowserRequests, browserRequestAddress } from './browser-requests.ts'

const request = (
  id: string,
  topicId = 'topic',
  url = 'https://example.com/auth?secret=private#token',
): BrowserRequest => ({ id, topicId, url, createdAt: '2026-10-01T00:00:00Z' })

function fixture() {
  const values = new Map<string, string>()
  const storage = {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => {
      values.set(key, value)
    },
  }
  const api = {
    origin: 'https://hub.example',
    handleBrowserRequest: vi.fn(async (_id: string) => {}),
  }
  const openInTab = vi.fn(async (_options: OpenInTabOptions) => {})
  const changed = vi.fn()
  const mount = () => new BrowserRequests(api, storage, openInTab, changed)
  return { api, openInTab, storage, changed, mount }
}

it('keeps malformed persisted URLs renderable without exposing login secrets', () => {
  expect(
    browserRequestAddress(request('invalid', 'topic', 'http://example.com:99999/?secret=value')),
  ).toBe('Invalid browser URL')
})

it('attempts every identity across topics and sees new requests when the count is unchanged', async () => {
  const f = fixture()
  const processor = f.mount()
  await processor.process([request('one', 'host'), request('two', 'sandbox')])
  await processor.process([request('two', 'sandbox'), request('three', 'host')])
  expect(f.openInTab).toHaveBeenCalledTimes(3)
  expect(f.api.handleBrowserRequest.mock.calls.map(([id]) => id)).toEqual(['one', 'two', 'three'])
  expect(f.openInTab.mock.calls[0]?.[0]).toEqual({
    source: {
      kind: 'url',
      topicId: 'host',
      url: request('one').url,
      title: 'https://example.com/auth',
    },
    modifiers: undefined,
  })
})

it('retains blocked requests across remount and propagates a manual gesture before awaiting', async () => {
  const f = fixture()
  const pending = request('local', 'sandbox', 'http://127.1:5173/a?secret=private#section')
  f.openInTab.mockRejectedValueOnce(new Error('The browser blocked the new tab'))
  const processor = f.mount()
  await processor.process([pending])
  expect(processor.status('local').error).toBe('Popup blocked')
  expect(f.api.handleBrowserRequest).not.toHaveBeenCalled()
  const reloaded = f.mount()
  await reloaded.process([pending])
  expect(f.openInTab).toHaveBeenCalledTimes(1)
  let finish: (() => void) | undefined
  f.openInTab.mockImplementationOnce(
    () =>
      new Promise<void>((resolve) => {
        finish = resolve
      }),
  )
  const modifiers = { ctrlKey: true, metaKey: false }
  const opening = reloaded.open(pending, modifiers)
  expect(f.openInTab).toHaveBeenCalledTimes(2)
  expect(f.openInTab.mock.calls[1]?.[0]).toMatchObject({
    modifiers,
    source: { topicId: 'sandbox', url: pending.url },
  })
  expect(reloaded.status('local').busy).toBe(true)
  expect(f.api.handleBrowserRequest).not.toHaveBeenCalled()
  await reloaded.open(pending)
  expect(f.openInTab).toHaveBeenCalledTimes(2)
  if (!finish) throw new Error('Page opening must be pending')
  finish()
  await opening
  expect(f.api.handleBrowserRequest).toHaveBeenCalledWith('local')
  await f.mount().process([pending])
  expect(f.openInTab).toHaveBeenCalledTimes(2)
})

it('retries failed acknowledgement on future polls without reopening', async () => {
  const f = fixture()
  f.api.handleBrowserRequest.mockRejectedValueOnce(new Error('ticket=private'))
  const processor = f.mount()
  const pending = request('one')
  await processor.process([pending])
  expect(processor.status('one')).toMatchObject({
    handedOff: true,
    error: 'Acknowledgement failed',
    busy: false,
  })
  await f.mount().process([pending])
  expect(f.openInTab).toHaveBeenCalledTimes(1)
  expect(f.api.handleBrowserRequest).toHaveBeenCalledTimes(2)
  expect(f.mount().status('one').error).toBeUndefined()
})

it('does not acknowledge failed opening and redacts failures', async () => {
  const f = fixture()
  f.openInTab.mockRejectedValueOnce(new Error('secret=private'))
  const processor = f.mount()
  await processor.process([request('failed')])
  expect(f.api.handleBrowserRequest).not.toHaveBeenCalled()
  expect(processor.status('failed').error).toBe('Browser request could not open')
  await processor.process([])
  expect(processor.status('failed').error).toBeUndefined()
})

it('isolates durable reservations by API origin and keeps dismissal acknowledgement-only', async () => {
  const f = fixture()
  f.api.handleBrowserRequest.mockRejectedValueOnce(new Error('offline'))
  await f.mount().dismiss(request('one'))
  await f.mount().process([request('one')])
  expect(f.openInTab).not.toHaveBeenCalled()
  const other = new BrowserRequests(
    { ...f.api, origin: 'https://other.example' },
    f.storage,
    f.openInTab,
    f.changed,
  )
  await other.process([request('one')])
  expect(f.openInTab).toHaveBeenCalledOnce()
  expect(
    browserRequestAddress(
      request('one', 'topic', 'https://user:password@example.com/auth?secret=private#token'),
    ),
  ).toBe('https://example.com/auth')
})
