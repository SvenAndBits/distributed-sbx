// @vitest-environment jsdom
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { WebSocket as NodeWebSocket } from 'ws'
import { createClient } from '../api/client.ts'
import type { Overview, TopicView } from '../api/types.ts'
import { rememberView, storedView } from '../ui/view-memory.ts'
import { HubScreen } from './hub-screen.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
beforeEach(() => {
  // jsdom has no layout or system theme; the poll and HTTP remain real.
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
  // jsdom's events are not Node's: the terminal's socket is the ws client.
  vi.stubGlobal('WebSocket', NodeWebSocket)
  // jsdom has no font loading; the terminal's faces count as present.
  Object.defineProperty(document, 'fonts', {
    configurable: true,
    value: Object.assign(new EventTarget(), {
      check: () => true,
      load: () => Promise.resolve([]),
      ready: Promise.resolve(),
    }),
  })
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

const shell = {
  id: 'trm_1',
  topicId: 'sandbox',
  title: 'build shell',
  createdAt: '2026-11-24T12:00:00Z',
}

function sandboxTopic(nodeAway: boolean, terminals = [shell]): TopicView {
  return {
    nodeId: 'node',
    nodeName: 'Machine',
    topic: {
      id: 'sandbox',
      name: 'Topic sandbox',
      repo: '',
      dir: '/project',
      createdAt: '2026-11-24T12:00:00Z',
    },
    terminals,
    archived: false,
    stopped: false,
    ...(nodeAway ? { nodeAway } : {}),
  }
}

function overviewWith(view: TopicView): Overview {
  return {
    browserRequests: [],
    nodeNotices: {},
    topics: [view],
    unreachable:
      view.nodeAway === true
        ? [{ id: 'node', name: 'Machine', reason: 'Could not list terminals: timeout' }]
        : [],
    ending: [],
  }
}

async function mount() {
  rememberView({
    selection: { nodeId: 'node', topicId: 'sandbox' },
    pane: { kind: 'terminal', topicId: 'sandbox', terminalId: 'trm_1' },
  })
  let overview = overviewWith(sandboxTopic(false))
  const bodies: Record<string, unknown> = {
    '/api/nodes': [{ id: 'node', name: 'Machine', connected: true }],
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
  }
  const server = createServer((request, response) => {
    const path = new URL(request.url ?? '', 'http://127.0.0.1').pathname
    const body = path === '/api/overview' ? overview : bodies[path]
    // The terminal's own attachment and the dashboard's side requests are not
    // what this test is about; they get a plain refusal.
    if (request.method !== 'GET' || body === undefined) {
      response.writeHead(404, { 'content-type': 'application/json' })
      response.end(JSON.stringify({ error: `Unexpected ${path}` }))
      return
    }
    response.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(body))
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  cleanup.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })
  let polls = 0
  const waiters: { count: number; resolve: () => void }[] = []
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, {
    send: async (input, init) => {
      const response = await fetch(input, init)
      const body = await response.arrayBuffer()
      if (new URL(String(input)).pathname === '/api/overview') {
        polls += 1
        for (const waiter of waiters) if (polls >= waiter.count) waiter.resolve()
      }
      return new Response(response.status === 204 ? null : body, {
        status: response.status,
        headers: response.headers,
      })
    },
  })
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
  // Serve the next overview, then wait for a poll that read it.
  const next = async (view: TopicView) => {
    overview = overviewWith(view)
    const after = polls + 2
    await act(
      () =>
        new Promise<void>((resolve) => {
          waiters.push({ count: after, resolve })
        }),
    )
  }
  await act(
    () =>
      new Promise<void>((resolve) => {
        waiters.push({ count: 1, resolve })
      }),
  )
  const selected = () =>
    host.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]')?.textContent ?? ''
  return { host, next, selected }
}

it('keeps an open terminal tab across a poll with the node away and closes it once the node says it is gone', async () => {
  const page = await mount()
  expect(page.selected()).toContain('build shell')

  // The node did not answer: its terminals are unknown, not closed.
  await page.next(sandboxTopic(true, []))
  expect(page.host.textContent).toContain('Machine is unreachable')
  expect(page.selected()).toContain('build shell')
  expect(storedView().pane).toEqual({ kind: 'terminal', topicId: 'sandbox', terminalId: 'trm_1' })

  // Back, and the shell really ended.
  await page.next(sandboxTopic(false, []))
  expect(page.host.textContent).not.toContain('build shell')
  expect(storedView().pane).toBeUndefined()
}, 15_000)
