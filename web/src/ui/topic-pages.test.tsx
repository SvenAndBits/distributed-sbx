// @vitest-environment jsdom
import { createServer, type Server, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act, useState } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { createClient, type HubClient, memoryTokens } from '../api/client.ts'
import type {
  DesktopBrowser,
  DesktopBrowserNewWindow,
  DesktopBrowserState,
} from '../api/desktop.ts'
import { Tabs } from '../screens/tabs.tsx'
import { HotkeyProvider } from './hotkeys.tsx'
import {
  openPageExternally,
  TopicPageContext,
  type TopicPageRequest,
  useTopicPageOpener,
  useTopicPages,
} from './topic-pages.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root | undefined
let server: Server | undefined
afterEach(async () => {
  await act(async () => root?.unmount())
  document.body.replaceChildren()
  vi.unstubAllGlobals()
  await new Promise<void>((resolve) => (server ? server.close(() => resolve()) : resolve()))
})

async function fixture(
  hold = false,
  onTrouble: (message: string) => void = (message) => {
    throw new Error(message)
  },
) {
  const requests: { url: string; body: string }[] = []
  const waiting: ServerResponse[] = []
  const requestObservers: (() => void)[] = []
  let ticket = 0
  const answer = (response: ServerResponse) => {
    ticket += 1
    response.writeHead(200, { 'content-type': 'application/json' }).end(
      JSON.stringify({
        leaseId: 'lease',
        url: 'https://page.relay.test/',
        bootstrapUrl: `https://page.relay.test/__distributed/bootstrap?t=ticket-${ticket}&to=%2Fviewer`,
      }),
    )
  }
  server = createServer(async (request, response) => {
    let body = ''
    for await (const chunk of request) body += String(chunk)
    requests.push({ url: request.url ?? '', body })
    if (hold) waiting.push(response)
    else answer(response)
    for (const observe of requestObservers.splice(0)) observe()
  })
  await new Promise<void>((resolve) => server?.listen(0, '127.0.0.1', resolve))
  const port = (server.address() as AddressInfo).port
  const api = createClient(`http://127.0.0.1:${port}`, { tokens: memoryTokens() })
  const listeners = new Set<(state: DesktopBrowserState) => void>()
  const newWindowListeners = new Set<(event: DesktopBrowserNewWindow) => void>()
  const close = vi.fn(async (_id: string) => true)
  const dispose = vi.fn(async (_id: string) => {})
  const nativeURL = (raw: string) => {
    const url = new URL(raw)
    return new URL(url.searchParams.get('to') ?? url.href, url.origin).href
  }
  const create = vi.fn(async ({ id, title, url }: { id: string; url: string; title: string }) => ({
    id,
    title,
    url: nativeURL(url),
    loading: false,
    loaded: true,
    canGoBack: false,
    canGoForward: false,
  }))
  const browser: DesktopBrowser = {
    create,
    capture: vi.fn(async () => new Uint8Array(new ArrayBuffer(0))),
    close,
    dispose,
    show: vi.fn(async () => {}),
    command: vi.fn(async () => {}),
    onState: (listener) => {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
    onNewWindow: (listener) => {
      newWindowListeners.add(listener)
      return () => newWindowListeners.delete(listener)
    },
  }
  const external = vi.fn(async (_url: string) => {})
  vi.stubGlobal('distributedDesktop', { browser, openExternal: external })
  const host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  let model: ReturnType<typeof useTopicPages> | undefined
  const selections: { topicId: string; id: string }[] = []
  function Pane({ topicId }: { topicId: string }) {
    const [selected, select] = useState('')
    const pages = useTopicPages(
      api,
      (topicId, id) => {
        selections.push({ topicId, id })
        select(id)
      },
      onTrouble,
    )
    model = pages
    return (
      <Tabs
        topicName={topicId}
        root="/work"
        webPages={pages.pages.filter((page) => page.source.topicId === topicId)}
        openWeb={selected}
        onOpenWeb={select}
        onCloseWeb={(id) => void pages.close(id)}
        selectedTabRef={{ current: null }}
        onOpen={() => select('')}
        onTrouble={() => {}}
      />
    )
  }
  const render = async (topicId: string) => {
    await act(async () =>
      root?.render(
        <HotkeyProvider>
          <Pane topicId={topicId} />
        </HotkeyProvider>,
      ),
    )
  }
  await render('host-topic')
  const modelNow = () => {
    if (!model) throw new Error('pane not mounted')
    const current = model
    return { ...current, open: (source: TopicPageRequest) => current.openInTab({ source }) }
  }
  return {
    api,
    requests,
    browser,
    create,
    close,
    dispose,
    external,
    listeners,
    newWindowListeners,
    host,
    selections,
    render,
    model: modelNow,
    setHold: (value: boolean) => {
      hold = value
    },
    nextRequest: () => new Promise<void>((resolve) => requestObservers.push(resolve)),
    release: () => waiting.splice(0).forEach(answer),
  }
}

it('keeps pages at topic scope across topic selection', async () => {
  const f = await fixture()
  await act(async () =>
    f.model().open({
      kind: 'port',
      topicId: 'host-topic',
      request: { port: 3000, scheme: 'https', rewriteHost: false },
      path: '/a?b=c#d',
      title: 'Host preview',
    }),
  )
  await f.render('host-topic')
  expect(f.host.textContent).toContain('Host preview')
  await f.render('sandbox-topic')
  expect(f.host.textContent).not.toContain('Host preview')
  await act(async () =>
    f.model().open({
      kind: 'port',
      topicId: 'sandbox-topic',
      request: { port: 8080 },
      path: '/',
      title: 'Sandbox preview',
    }),
  )
  expect(f.host.textContent).toContain('Sandbox preview')
  expect(f.host.querySelector('[aria-label="Open a terminal"]')).toBeNull()
  await f.render('host-topic')
  expect(f.host.textContent).toContain('Host preview')
  expect(f.model().pages).toHaveLength(2)
  expect(f.close).not.toHaveBeenCalled()
  expect(f.requests.map((one) => one.url)).toEqual([
    '/api/topics/host-topic/relay-leases',
    '/api/topics/sandbox-topic/relay-leases',
  ])
  expect(JSON.parse(f.requests[0]?.body ?? '')).toEqual({
    port: 3000,
    scheme: 'https',
    rewriteHost: false,
  })
  expect(new URL(f.create.mock.calls[0]?.[0].url ?? '').searchParams.get('to')).toBe('/a?b=c#d')
})

it('mints new port tickets for every external open without retaining the bootstrap', async () => {
  const f = await fixture()
  const source = {
    kind: 'port' as const,
    topicId: 'host-topic',
    request: { port: 3000 },
    path: '/docs#top',
    title: 'Preview',
  }
  await act(async () => f.model().open(source))
  await openPageExternally(f.api, source)
  await openPageExternally(f.api, source)
  expect(f.external.mock.calls.map(([url]) => new URL(url).searchParams.get('t'))).toEqual([
    'ticket-2',
    'ticket-3',
  ])
  expect(JSON.stringify(f.model().pages)).not.toContain('ticket-')
  expect(new URL(f.external.mock.calls[1]?.[0] ?? '').searchParams.get('to')).toBe('/docs#top')
  expect(f.create).toHaveBeenCalledTimes(1)
})

it('closing a pending tab prevents late native creation and preserves beforeunload vetoes', async () => {
  const f = await fixture(true)
  let pending: Promise<void> | undefined
  await act(async () => {
    pending = f.model().open({
      kind: 'port',
      topicId: 'host-topic',
      request: { port: 3001 },
      path: '/viewer',
      title: 'Pending report',
    })
  })
  await vi.waitFor(() => expect(f.requests).toHaveLength(1))
  const id = f.model().pages[0]?.id
  expect(id).toBeDefined()
  await act(async () => {
    await f.model().close(id ?? '')
  })
  await act(async () => {
    f.release()
    await expect(pending).rejects.toThrow('The browser page was closed')
  })
  expect(f.create).not.toHaveBeenCalled()
  expect(f.model().pages).toEqual([])
  await act(async () => {
    pending = f.model().open({
      kind: 'port',
      topicId: 'host-topic',
      request: { port: 3002 },
      path: '/viewer',
      title: 'Live report',
    })
  })
  await vi.waitFor(() => expect(f.requests).toHaveLength(2))
  await act(async () => {
    f.release()
    await pending
  })
  f.close.mockResolvedValueOnce(false)
  await act(async () => expect(await f.model().close(f.model().pages[0]?.id ?? '')).toBe(false))
  expect(f.model().pages).toHaveLength(1)
})

it('retains pages on ordinary rerenders, removes deleted topics, and disposes on unmount', async () => {
  const f = await fixture()
  await act(async () =>
    f.model().open({
      kind: 'port',
      topicId: 'host-topic',
      request: { port: 3001 },
      path: '/viewer',
      title: 'Report',
    }),
  )
  await f.render('host-topic')
  await act(async () => f.model().retain(new Set(['host-topic'])))
  expect(f.close).not.toHaveBeenCalled()
  await act(async () => f.model().retain(new Set()))
  expect(f.model().pages).toEqual([])
  expect(f.dispose).toHaveBeenCalledTimes(1)
  expect(f.close).not.toHaveBeenCalled()
  await act(async () =>
    f.model().open({
      kind: 'port',
      topicId: 'host-topic',
      request: { port: 3002 },
      path: '/viewer',
      title: 'Another report',
    }),
  )
  await act(async () => root?.unmount())
  root = undefined
  expect(f.listeners.size).toBe(0)
  expect(f.dispose).toHaveBeenCalledTimes(2)
  expect(f.browser.show).toHaveBeenLastCalledWith(null)
})

it('the web provider keeps popup reservation in the click gesture', async () => {
  const f = await fixture()
  vi.stubGlobal('distributedDesktop', undefined)
  const order: string[] = []
  const popup = {
    opener: {},
    document: { title: '', body: { textContent: '' } },
    location: { replace: vi.fn() },
    close: vi.fn(),
  }
  const open = vi.spyOn(window, 'open').mockImplementation(() => {
    order.push('popup')
    return popup as unknown as Window
  })
  const api: Pick<HubClient, 'origin' | 'openRelayLease'> = {
    origin: f.api.origin,
    openRelayLease: async (topicId, request) => {
      order.push('ticket')
      return f.api.openRelayLease(topicId, request)
    },
  }
  function Trigger() {
    const open = useTopicPageOpener(api)
    return (
      <button
        type="button"
        onClick={() =>
          void open({
            source: {
              kind: 'port',
              topicId: 'host-topic',
              request: { port: 3001 },
              path: '/viewer',
              title: 'Report',
            },
          })
        }
      >
        Open
      </button>
    )
  }
  function Web() {
    const pages = useTopicPages(
      api,
      () => {
        throw new Error('web selected a native tab')
      },
      () => {},
    )
    return (
      <TopicPageContext.Provider value={pages.openInTab}>
        <Trigger />
      </TopicPageContext.Provider>
    )
  }
  await act(async () => root?.render(<Web />))
  await act(async () => f.host.querySelector('button')?.click())
  expect(order).toEqual(['popup', 'ticket'])
  await vi.waitFor(() => expect(popup.location.replace).toHaveBeenCalledTimes(1))
  expect(f.create).not.toHaveBeenCalled()
  open.mockRestore()
})

it('a create reply arriving after unmount closes the newly created native view', async () => {
  const f = await fixture()
  let finish: ((state: DesktopBrowserState) => void) | undefined
  f.create.mockImplementationOnce(
    () =>
      new Promise<DesktopBrowserState>((resolve) => {
        finish = resolve
      }),
  )
  let pending: Promise<void> | undefined
  await act(async () => {
    pending = f.model().open({
      kind: 'port',
      topicId: 'host-topic',
      request: { port: 3001 },
      path: '/viewer',
      title: 'Report',
    })
  })
  await vi.waitFor(() => expect(f.create).toHaveBeenCalledTimes(1))
  const page = f.model().pages[0]
  if (!page || !finish) throw new Error('native creation was not pending')
  await act(async () => root?.unmount())
  root = undefined
  await act(async () => {
    finish?.({ ...page.state, url: 'https://page.relay.test/viewer' })
    await expect(pending).rejects.toThrow('The browser page was closed')
  })
  expect(f.dispose).toHaveBeenLastCalledWith(page.id)
  expect(f.dispose).toHaveBeenCalledTimes(2)
  expect(f.listeners.size).toBe(0)
})

it('opens public URLs natively for each topic and hands the original source to the system browser', async () => {
  const f = await fixture()
  for (const topicId of ['host-topic', 'sandbox-topic']) {
    const source = {
      kind: 'url' as const,
      topicId,
      title: 'Docs',
      url: 'https://docs.example/a?q=1#top',
    }
    await act(async () => f.model().open(source))
    const page = f.model().pages.at(-1)
    expect(page?.ready).toBe(true)
    expect(f.selections.at(-1)).toEqual({ topicId, id: page?.id })
    expect(f.create).toHaveBeenLastCalledWith({
      id: page?.id,
      kind: 'public',
      title: source.title,
      url: source.url,
    })
    await openPageExternally(f.api, source)
    expect(f.external).toHaveBeenLastCalledWith(source.url)
  }
  expect(f.requests).toEqual([])
  expect(f.browser.command).not.toHaveBeenCalled()
})

it('rejects failed API and native creates with safe text while retaining a visible failed tab', async () => {
  const f = await fixture()
  f.create.mockRejectedValueOnce(new Error('IPC failed with ticket-private'))
  await act(async () => {
    await expect(
      f.model().open({
        kind: 'port',
        topicId: 'host-topic',
        request: { port: 3001 },
        path: '/viewer',
        title: 'Report',
      }),
    ).rejects.toThrow('The page could not open')
  })
  expect(f.model().pages[0]).toMatchObject({
    ready: false,
    state: { loading: false, error: 'The page could not open. Close the tab and try again.' },
  })
  expect(JSON.stringify(f.model().pages)).not.toContain('ticket-private')
  const failedAPI = {
    ...f.api,
    openRelayLease: async () => {
      throw new Error('API failed with ticket-private')
    },
  }
  // A rerender changes the real hook's API, without substituting its error-handling path.
  let opener: ReturnType<typeof useTopicPages> | undefined
  function FailedAPI() {
    opener = useTopicPages(
      failedAPI,
      () => {},
      () => {},
    )
    return null
  }
  await act(async () => root?.render(<FailedAPI />))
  await act(async () => {
    await expect(
      opener?.openInTab({
        source: {
          kind: 'port',
          topicId: 'host-topic',
          request: { port: 3002 },
          path: '/viewer',
          title: 'Report',
        },
      }),
    ).rejects.toThrow('The page could not open')
  })
  expect(f.create).toHaveBeenCalledTimes(1)
  expect(JSON.stringify(opener?.pages)).not.toContain('ticket-private')
})

it('routes initial localhost URLs through the topic relay and rejects credential URLs', async () => {
  const f = await fixture()
  for (const url of ['http://127.1/', 'http://[::ffff:127.0.0.1]/', 'https://sub.localhost./']) {
    await act(async () =>
      f.model().open({ kind: 'url', topicId: 'host-topic', title: 'Local', url }),
    )
    expect(f.model().pages.at(-1)?.source.kind).toBe('port')
  }
  for (const url of ['https://user:secret@public.example/', '/relative', 'file:///tmp/page']) {
    await act(async () => {
      await expect(
        f.model().open({ kind: 'url', topicId: 'host-topic', title: 'Invalid', url }),
      ).rejects.toThrow('absolute HTTP(S)')
    })
    await expect(
      openPageExternally(f.api, { kind: 'url', topicId: 'host-topic', title: 'Invalid', url }),
    ).rejects.toThrow('absolute HTTP(S)')
  }
  expect(f.create).toHaveBeenCalledTimes(2)
  expect(f.external).not.toHaveBeenCalled()
  expect(f.requests).toHaveLength(2)
})

it('the opener settles only after public native creation succeeds', async () => {
  const f = await fixture()
  let finish: ((state: DesktopBrowserState) => void) | undefined
  f.create.mockImplementationOnce(
    () =>
      new Promise<DesktopBrowserState>((resolve) => {
        finish = resolve
      }),
  )
  let settled = false
  let opening: Promise<void> | undefined
  await act(async () => {
    opening = f
      .model()
      .open({ kind: 'url', topicId: 'host-topic', title: 'Docs', url: 'https://docs.example/' })
      .then(() => {
        settled = true
      })
  })
  expect(f.create).toHaveBeenCalledTimes(1)
  expect(f.model().pages[0]?.ready).toBe(false)
  expect(settled).toBe(false)
  const page = f.model().pages[0]
  if (!page || !finish) throw new Error('pending page missing')
  await act(async () => {
    finish?.({ ...page.state, url: 'https://docs.example/', loading: false })
    await opening
  })
  expect(settled).toBe(true)
  expect(f.model().pages[0]?.ready).toBe(true)
})

it('public external opening preserves popup refusals and shell failures', async () => {
  const f = await fixture()
  const source = {
    kind: 'url' as const,
    topicId: 'host-topic',
    title: 'Docs',
    url: 'https://docs.example/',
  }
  f.external.mockRejectedValueOnce(new Error('OS handoff failed'))
  await expect(openPageExternally(f.api, source)).rejects.toThrow('OS handoff failed')
  vi.stubGlobal('distributedDesktop', undefined)
  const popup = { opener: {} }
  const open = vi
    .spyOn(window, 'open')
    .mockReturnValueOnce(popup as unknown as Window)
    .mockReturnValueOnce(null)
  await openPageExternally(f.api, source)
  expect(open).toHaveBeenCalledWith(source.url, '_blank')
  expect(popup.opener).toBeNull()
  await expect(openPageExternally(f.api, source)).rejects.toThrow('The browser blocked the new tab')
  expect(f.requests).toEqual([])
  open.mockRestore()
})

it('reuses a matching PR only within its topic and selects without reloading', async () => {
  const f = await fixture()
  const source = {
    kind: 'url' as const,
    topicId: 'host-topic',
    title: 'PR #42',
    url: 'https://github.com/team/repo/pull/42',
  }
  await act(async () => f.model().openInTab({ source }))
  const first = f.model().pages[0]
  await act(async () => f.model().openInTab({ source: { ...source, topicId: 'sandbox-topic' } }))
  expect(f.create).toHaveBeenCalledTimes(2)
  await act(async () => f.model().openInTab({ source }))
  expect(f.model().pages).toHaveLength(2)
  expect(f.selections.at(-1)).toEqual({ topicId: 'host-topic', id: first?.id })
  expect(f.browser.command).not.toHaveBeenCalled()
})

it('creates a new tab when the original navigated away or the requested destination changed', async () => {
  const f = await fixture()
  const source = {
    kind: 'url' as const,
    topicId: 'host-topic',
    title: 'PR #42',
    url: 'https://github.com/team/repo/pull/42',
  }
  await act(async () => f.model().openInTab({ source }))
  const first = f.model().pages[0]
  if (!first) throw new Error('Initial PR tab missing')
  await act(async () => {
    for (const listener of f.listeners) listener({ ...first.state, url: `${source.url}/files` })
  })
  await act(async () => f.model().openInTab({ source }))
  expect(f.create).toHaveBeenCalledTimes(2)
  await act(async () =>
    f.model().openInTab({ source: { ...source, url: `${source.url}?q=review#discussion` } }),
  )
  expect(f.create).toHaveBeenCalledTimes(3)
})

it('joins pending creation and rejects an opening closed before native creation', async () => {
  const f = await fixture(true)
  const source = {
    kind: 'port' as const,
    topicId: 'host-topic',
    request: { port: 3001 },
    path: '/viewer',
    title: 'Report',
  }
  let first: Promise<void> | undefined
  let second: Promise<void> | undefined
  await act(async () => {
    first = f.model().openInTab({ source })
    second = f.model().openInTab({ source, safeToReload: true })
  })
  await vi.waitFor(() => expect(f.requests).toHaveLength(1))
  expect(f.model().pages).toHaveLength(1)
  const page = f.model().pages[0]
  if (!page) throw new Error('Pending port tab missing')
  await act(async () => f.model().close(page.id))
  await act(async () => {
    f.release()
    await expect(first).rejects.toThrow('closed')
    await expect(second).rejects.toThrow('closed')
  })
  expect(f.create).not.toHaveBeenCalled()
})

it('modified opens bypass tab reuse without selecting or reloading the internal tab', async () => {
  const f = await fixture()
  const source = {
    kind: 'port' as const,
    topicId: 'host-topic',
    request: { port: 3001 },
    path: '/viewer',
    title: 'Report',
  }
  await act(async () => f.model().openInTab({ source }))
  for (const modifiers of [
    { ctrlKey: true, metaKey: false },
    { ctrlKey: false, metaKey: true },
    { ctrlKey: true, metaKey: false, altKey: true },
  ])
    await act(async () => f.model().openInTab({ source, modifiers, safeToReload: true }))
  expect(f.create).toHaveBeenCalledTimes(1)
  expect(f.selections).toHaveLength(1)
  expect(f.browser.command).not.toHaveBeenCalled()
  expect(f.external.mock.calls.map(([url]) => new URL(url).searchParams.get('t'))).toEqual([
    'ticket-2',
    'ticket-3',
    'ticket-4',
  ])
})

it('does not reuse failed or created loading pages', async () => {
  const f = await fixture()
  const source = {
    kind: 'url' as const,
    topicId: 'host-topic',
    title: 'Docs',
    url: 'https://docs.example/',
  }
  await act(async () => f.model().openInTab({ source }))
  const page = f.model().pages[0]
  if (!page) throw new Error('Docs tab missing')
  await act(async () => {
    for (const listener of f.listeners) listener({ ...page.state, loading: true })
  })
  await act(async () => f.model().openInTab({ source }))
  const next = f.model().pages[1]
  if (!next) throw new Error('Replacement Docs tab missing')
  await act(async () => {
    for (const listener of f.listeners) listener({ ...next.state, error: 'Failed' })
  })
  await act(async () => f.model().openInTab({ source }))
  expect(f.create).toHaveBeenCalledTimes(3)
})

it('includes scheme, rewrite settings and full path in port identity', async () => {
  const f = await fixture()
  const source = {
    kind: 'port' as const,
    topicId: 'host-topic',
    title: 'Preview',
    request: { port: 3000, scheme: 'http' as const, rewriteHost: false },
    path: '/a?q=1#top',
  }
  await act(async () => f.model().openInTab({ source }))
  await act(async () => f.model().openInTab({ source }))
  expect(f.create).toHaveBeenCalledTimes(1)
  await act(async () =>
    f
      .model()
      .openInTab({ source: { ...source, request: { ...source.request, rewriteHost: true } } }),
  )
  await act(async () =>
    f.model().openInTab({ source: { ...source, request: { ...source.request, scheme: 'https' } } }),
  )
  await act(async () => f.model().openInTab({ source: { ...source, path: '/a?q=2#top' } }))
  expect(f.create).toHaveBeenCalledTimes(4)
})

it('web opens always reserve a new external tab, including repeat opens', async () => {
  const f = await fixture()
  vi.stubGlobal('distributedDesktop', undefined)
  await f.render('host-topic')
  const popup = { opener: {} }
  const open = vi.spyOn(window, 'open').mockImplementation(() => popup as unknown as Window)
  const source = {
    kind: 'url' as const,
    topicId: 'host-topic',
    title: 'Docs',
    url: 'https://docs.example/',
  }
  await act(async () => f.model().openInTab({ source }))
  await act(async () => f.model().openInTab({ source, safeToReload: true }))
  expect(open).toHaveBeenCalledTimes(2)
  expect(popup.opener).toBeNull()
  expect(f.model().pages).toEqual([])
  expect(f.create).not.toHaveBeenCalled()
  open.mockRestore()
})

it('website new-window requests create distinct same-topic tabs without minting tickets', async () => {
  const f = await fixture()
  const source = {
    kind: 'port' as const,
    topicId: 'host-topic',
    request: { port: 3001 },
    path: '/viewer',
    title: 'Report',
  }
  await act(async () => f.model().openInTab({ source }))
  const opener = f.model().pages[0]
  if (!opener) throw new Error('Port opener missing')
  const event = { openerId: opener.id, url: 'https://page.relay.test/details?q=1#section' }
  for (let attempt = 0; attempt < 2; attempt += 1) {
    await act(async () => {
      for (const listener of f.newWindowListeners) listener(event)
    })
  }
  expect(f.create).toHaveBeenCalledTimes(3)
  expect(f.requests).toHaveLength(1)
  expect(f.create.mock.calls[1]?.[0]).toMatchObject({ openerId: opener.id, url: event.url })
  expect(f.create.mock.calls[1]?.[0]).not.toHaveProperty('kind')
  expect(f.model().pages[1]?.source).toMatchObject({
    kind: 'port',
    path: '/details?q=1#section',
  })
  expect(f.selections.every((selection) => selection.topicId === 'host-topic')).toBe(true)
  // Reopening the port still selects the original page, not a child of the same lease.
  await act(async () => f.model().openInTab({ source }))
  expect(f.selections.at(-1)?.id).toBe(opener.id)
  await act(async () => f.model().close(opener.id))
  await act(async () => {
    for (const listener of f.newWindowListeners) listener(event)
  })
  expect(f.create).toHaveBeenCalledTimes(3)
  const child = f.model().pages[0]
  if (!child) throw new Error('Port child missing')
  await openPageExternally(f.api, child.source)
  expect(new URL(f.external.mock.calls[0]?.[0] ?? '').searchParams.get('to')).toBe(
    '/details?q=1#section',
  )
})
