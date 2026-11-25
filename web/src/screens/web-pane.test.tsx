// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { nativeLayoutFixture } from '../ui/native-layout.test-support.ts'
import type { TopicPage } from '../ui/topic-pages.tsx'
import { WebPane } from './web-pane.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root | undefined
afterEach(async () => {
  await act(async () => root?.unmount())
  document.body.replaceChildren()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('keeps pending, crash and closed states in trusted DOM without showing native content', async () => {
  nativeLayoutFixture()
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {}
      disconnect() {}
    },
  )
  const show = vi.fn(async () => {})
  const command = vi.fn(async () => {})
  vi.stubGlobal('distributedDesktop', {
    browser: { show, command },
  })
  const host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  const page: TopicPage = {
    deduplicationKey: 'port',
    id: 'page',
    ready: false,
    source: {
      kind: 'port',
      topicId: 'topic',
      request: { port: 3000 },
      path: '/',
      title: 'Report',
    },
    state: {
      id: 'page',
      title: 'Report',
      url: '',
      loading: true,
      loaded: false,
      canGoBack: false,
      canGoForward: false,
    },
  }
  const api = {
    origin: 'https://hub.example',
    openRelayLease: async () => {
      throw new Error('not requested')
    },
  }
  const render = () =>
    act(async () =>
      root?.render(<WebPane page={page} api={api} focusRequested={{ current: false }} />),
    )
  await render()
  expect(host.textContent).toContain('Loading…')
  expect(host.querySelector<HTMLButtonElement>('[aria-label="Stop loading"]')?.disabled).toBe(true)
  page.ready = true
  page.state = {
    ...page.state,
    loading: false,
    url: 'https://page.relay.test/',
    error: 'The browser page crashed. Reload the tab to continue.',
  }
  await render()
  expect(host.querySelector('[role="alert"]')?.textContent).toContain('crashed')
  expect(show).not.toHaveBeenCalled()
  const reload = host.querySelector<HTMLButtonElement>('[aria-label="Reload page"]')
  expect(reload?.disabled).toBe(false)
  await act(async () => reload?.click())
  expect(command).toHaveBeenCalledExactlyOnceWith('page', 'reload')
  page.state = { ...page.state, error: undefined }
  await render()
  page.state = { ...page.state, closed: true, error: undefined }
  await render()
  expect(host.querySelector('[role="alert"]')?.textContent).toBe('The browser page was closed.')
  expect(host.querySelector<HTMLButtonElement>('[aria-label="Developer tools"]')?.disabled).toBe(
    true,
  )
  expect(show).toHaveBeenLastCalledWith(null)
})

it('shows the localhost condition and opens the original public source externally', async () => {
  const show = vi.fn(async () => {})
  const external = vi.fn(async () => {})
  vi.stubGlobal('distributedDesktop', { browser: { show }, openExternal: external })
  const host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  const page: TopicPage = {
    deduplicationKey: 'url:https://docs.example/',
    id: 'public',
    ready: true,
    source: { kind: 'url', topicId: 'topic', url: 'https://docs.example/start', title: 'Docs' },
    state: {
      id: 'public',
      title: 'Docs',
      url: 'https://login.example/auth',
      loading: false,
      loaded: false,
      canGoBack: true,
      canGoForward: false,
      error: 'Localhost redirects are not supported',
    },
  }
  const api = {
    origin: 'https://hub.example',
    openRelayLease: async () => {
      throw new Error('public pages do not need a relay')
    },
  }
  await act(async () =>
    root?.render(<WebPane page={page} api={api} focusRequested={{ current: false }} />),
  )
  expect(host.querySelector('[role="alert"]')?.textContent).toBe(
    'Localhost redirects are not supported',
  )
  expect(show).not.toHaveBeenCalled()
  await act(async () =>
    host.querySelector<HTMLButtonElement>('[aria-label="Open in system browser"]')?.click(),
  )
  expect(external).toHaveBeenCalledExactlyOnceWith('https://docs.example/start')
})
