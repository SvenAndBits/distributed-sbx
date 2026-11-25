// @vitest-environment jsdom
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, onTestFailed, vi } from 'vitest'
import { createClient } from '../api/client.ts'
import type { Overview, TopicView } from '../api/types.ts'
import { type RememberedSelection, rememberView, storedView } from '../ui/view-memory.ts'
import { HubScreen } from './hub-screen.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
beforeEach(() => {
  // jsdom has no layout or system theme; selection and HTTP remain real.
  vi.stubGlobal('matchMedia', (media: string) =>
    Object.assign(new EventTarget(), {
      matches: media === '(min-width: 64rem)',
      media,
      onchange: null,
      addListener() {},
      removeListener() {},
    }),
  )
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  )
  Element.prototype.getAnimations = () => []
})
afterEach(async () => {
  try {
    for (const close of cleanup.splice(0).reverse()) await close()
  } finally {
    localStorage.clear()
    window.history.replaceState(null, '', window.location.pathname)
    vi.unstubAllGlobals()
  }
})

function topic(id: string): TopicView {
  return {
    nodeId: 'node',
    nodeName: 'Machine',
    topic: {
      id,
      name: `Topic ${id}`,
      repo: '',
      dir: '/project',
      createdAt: '2026-11-05T12:00:00Z',
    },
    archived: false,
    stopped: false,
  }
}

async function mount(selection?: RememberedSelection) {
  // Restored selection is resolved even when another top-level screen is remembered.
  if (selection) rememberView({ screen: 'projects', selection })
  const overview: Overview = {
    browserRequests: [],
    nodeNotices: {},
    topics: [topic('first'), topic('second')],
    unreachable: [],
    ending: [],
  }
  const bodies: Record<string, unknown> = {
    '/api/nodes': [{ id: 'node', name: 'Machine', connected: true }],
    '/api/overview': overview,
    '/api/fleet/requests': { requests: [] },
    '/api/mcp/approvals': { approvals: [] },
    '/api/github': { linked: false, connections: [], deviceFlow: false },
    '/api/gitlab': { linked: false, connections: [] },
    '/api/project-moves': { moves: [] },
    '/api/node-icons': [],
    '/api/repositories': { state: 'ready', errors: [], repositories: [] },
    '/api/projects': { projects: [] },
    '/api/project-icons': [],
    '/api/project-favorites': [],
    '/api/project-nodes': [],
    ...Object.fromEntries(
      ['first', 'second'].map((id) => [
        `/api/topics/${id}/config-drift`,
        {
          recorded: false,
          changed: false,
          buildChanged: false,
          buildKnown: false,
          runtimeChanged: false,
        },
      ]),
    ),
  }
  const unexpected: string[] = []
  const counts = new Map<string, number>()
  const waiters: { path: string; count: number; resolve: () => void }[] = []
  onTestFailed(() => {
    console.error({ completed: [...counts.keys()], unexpected })
  })
  const server = createServer((request, response) => {
    const path = new URL(request.url ?? '', 'http://127.0.0.1').pathname
    if (request.method !== 'GET' || !Object.hasOwn(bodies, path)) {
      unexpected.push(`${request.method} ${path}`)
      response.writeHead(404).end(JSON.stringify({ error: `Unexpected ${path}` }))
      return
    }
    response
      .writeHead(200, { 'content-type': 'application/json' })
      .end(JSON.stringify(bodies[path]))
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  cleanup.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
    expect(unexpected).toEqual([])
  })
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, {
    send: async (input, init) => {
      const response = await fetch(input, init)
      const body = await response.arrayBuffer()
      const path = new URL(String(input)).pathname
      counts.set(path, (counts.get(path) ?? 0) + 1)
      for (const waiter of waiters) {
        if (waiter.path === path && (counts.get(path) ?? 0) >= waiter.count) waiter.resolve()
      }
      return new Response(response.status === 204 ? null : body, {
        status: response.status,
        headers: response.headers,
      })
    },
  })
  const until = (path: string, count = 1) =>
    (counts.get(path) ?? 0) >= count
      ? Promise.resolve()
      : new Promise<void>((resolve) => waiters.push({ path, count, resolve }))
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  await act(async () => {
    root.render(<HubScreen api={api} hub={undefined} onLogOut={() => {}} />)
  })
  await act(async () => {
    await Promise.all(
      [
        '/api/nodes',
        '/api/overview',
        '/api/github',
        '/api/gitlab',
        '/api/project-moves',
        '/api/node-icons',
      ].map((path) => until(path)),
    )
  })
  return { host }
}

const selections = [{ id: 'first' }, { id: 'second' }]

it.each(selections)('stores the clicked topic row as the selection ($id)', async ({ id }) => {
  const page = await mount()
  expect(storedView().selection).toBeUndefined()
  const row = [...page.host.querySelectorAll<HTMLButtonElement>('button')].find((button) =>
    button.textContent?.includes(`Topic ${id}`),
  )
  expect(row, page.host.textContent ?? '').toBeDefined()
  const projects = [...page.host.querySelectorAll('button')].find(
    (button) => button.textContent === 'Projects',
  )
  expect(projects).toBeDefined()
  // Keep unrelated dashboard resource cards unmounted in jsdom. Both clicks
  // still run the real selection handler, including repeat selection.
  await act(async () => {
    row?.click()
    row?.click()
    projects?.click()
  })
  expect(storedView().selection).toEqual({ nodeId: 'node', topicId: id })
})

it.each(selections)('keeps a restored selection ($id)', async ({ id }) => {
  await mount({ nodeId: 'node', topicId: id })
  expect(storedView().selection).toEqual({ nodeId: 'node', topicId: id })
})
