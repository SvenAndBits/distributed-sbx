// @vitest-environment jsdom
import { createServer, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createClient } from '../api/client.ts'
import type { GithubPause, GithubState, Overview } from '../api/types.ts'
import { when } from '../ui/format.ts'
import { rememberView } from '../ui/view-memory.ts'
import { HubScreen } from './hub-screen.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
beforeEach(() => {
  // jsdom lacks media/layout observers; scheduling and HTTP remain real.
  vi.stubGlobal('matchMedia', (media: string) =>
    Object.assign(new EventTarget(), {
      matches: false,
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
  vi.useFakeTimers({ toFake: ['Date', 'setTimeout', 'clearTimeout'] })
  vi.setSystemTime(new Date('2026-10-22T16:00:00Z'))
})
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
  vi.useRealTimers()
  vi.unstubAllGlobals()
  localStorage.clear()
  window.history.replaceState(null, '', window.location.pathname)
})

async function mountRetry(pauses: GithubPause[], holdFirst = false) {
  let github: GithubState = {
    linked: true,
    deviceFlow: false,
    connections: [
      {
        id: 1,
        revision: 1,
        name: 'Gitii',
        login: 'octo',
        present: true,
        kind: 'pat',
        linkedAt: '',
        pauses,
      },
    ],
  }
  const counts = new Map<string, number>()
  const started = new Map<string, number>()
  const waiters: { path: string; count: number; resolve: () => void }[] = []
  const unexpected: string[] = []
  let held: ServerResponse | undefined
  let heldResolve!: () => void
  const heldArrival = new Promise<void>((resolve) => {
    heldResolve = resolve
  })
  let recovered = false
  let catalogFailure: string | undefined
  const catalogPause = pauses[0]
  // Typed so a missing field fails tsc.
  const overview: Overview = {
    browserRequests: [],
    nodeNotices: {},
    topics: [],
    unreachable: [],
    ending: [],
  }
  const bodies = () => ({
    '/api/nodes': [],
    '/api/gitlab': { linked: false, connections: [] },
    '/api/node-icons': [],
    '/api/overview': overview,
    '/api/fleet/requests': { requests: [] },
    '/api/mcp/approvals': { approvals: [] },
    '/api/github': github,
    '/api/project-moves': { moves: [] },
    '/api/repositories': {
      state: recovered ? 'ready' : 'failed',
      repositories: [],
      // Keep returning an overdue status to prove it cannot trigger a retry loop.
      errors: (!recovered && catalogPause ? [catalogPause] : []).map((rateLimit) => ({
        provider: 'github',
        instance: 'https://github.com',
        connectionId: 1,
        name: 'Gitii',
        message: 'rate limited',
        rateLimit,
      })),
    },
    '/api/projects': { projects: [] },
    '/api/project-icons': [],
    '/api/project-favorites': [],
    '/api/project-nodes': [],
  })
  const respond = (response: ServerResponse, path: string) => {
    if (path === '/api/repositories' && catalogFailure) {
      response
        .writeHead(500, { 'content-type': 'application/json' })
        .end(JSON.stringify({ error: catalogFailure }))
      return
    }
    const all = bodies()
    if (!(path in all)) {
      unexpected.push(path)
      response.writeHead(404).end(JSON.stringify({ error: `Unexpected ${path}` }))
      return
    }
    response
      .writeHead(200, { 'content-type': 'application/json' })
      .end(JSON.stringify(all[path as keyof typeof all]))
  }
  const server = createServer((request, response) => {
    const path = request.url ?? ''
    if (path === '/api/repositories' && holdFirst) {
      holdFirst = false
      held = response
      heldResolve()
      return
    }
    respond(response, path)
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
      const path = new URL(String(input)).pathname
      started.set(path, (started.get(path) ?? 0) + 1)
      const response = await fetch(input, init)
      const body = await response.arrayBuffer()
      counts.set(path, (counts.get(path) ?? 0) + 1)
      for (const waiter of waiters) {
        if (waiter.path === path && (counts.get(path) ?? 0) >= waiter.count) waiter.resolve()
      }
      return new Response(body, { status: response.status, headers: response.headers })
    },
  })
  const until = (path: string, count: number) =>
    (counts.get(path) ?? 0) >= count
      ? Promise.resolve()
      : new Promise<void>((resolve) => waiters.push({ path, count, resolve }))
  const fleetRound = (count: number) =>
    Promise.all(
      ['/api/nodes', '/api/github', '/api/gitlab', '/api/overview', '/api/project-moves'].map(
        (path) => until(path, count),
      ),
    ).then(() => {})
  const catalogRound = (count: number) =>
    Promise.all(
      [
        '/api/repositories',
        '/api/projects',
        '/api/project-icons',
        '/api/project-favorites',
        '/api/project-nodes',
      ].map((path) => until(path, count)),
    ).then(() => {})
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  let mounted = true
  const unmount = async () => {
    if (!mounted) return
    mounted = false
    await act(async () => root.unmount())
    host.remove()
  }
  cleanup.push(unmount)
  rememberView({ screen: 'projects', project: undefined, address: '' })
  await act(async () =>
    root.render(
      <HubScreen
        api={api}
        hub={undefined}
        onLogOut={() => {
          throw new Error('Unexpected logout')
        }}
      />,
    ),
  )
  await act(async () => fleetRound(1))
  await act(async () => until('/api/project-nodes', 1))
  return {
    host,
    counts,
    started,
    until,
    fleetRound,
    catalogRound,
    unmount,
    replace: (next: GithubState) => {
      github = next
    },
    state: () => github,
    waitHeld: () => heldArrival,
    recover: () => {
      recovered = true
      github = {
        ...github,
        connections: github.connections.map((connection) => ({ ...connection, pauses: [] })),
      }
    },
    holdNext: () => {
      holdFirst = true
    },
    failCatalog: (message: string) => {
      catalogFailure = message
    },
    release: () => {
      if (!held) throw new Error('First catalog request is not pending')
      respond(held, '/api/repositories')
      held = undefined
    },
  }
}

function pause(resource: GithubPause['resource'], after: number): GithubPause {
  return {
    resource,
    kind: resource === 'shared' ? 'secondary' : 'primary',
    retryAt: new Date(Date.now() + after).toISOString(),
    deadlineKnown: true,
  }
}

it('shows a failed due catalog refresh on projects after its retained pause expires', async () => {
  const view = await mountRetry([pause('core', 500)], false)
  await act(async () => view.catalogRound(1))
  expect(view.host.textContent).toContain('REST core · primary rate limit')
  expect(view.started.get('/api/repositories')).toBe(1)
  view.failCatalog('Catalog refresh failed')
  await act(async () => {
    await vi.advanceTimersByTimeAsync(500)
    await view.catalogRound(2)
    await view.until('/api/github', 2)
  })
  expect(view.host.textContent).not.toContain('rate limit')
  expect(view.host.textContent).toContain('Catalog refresh failed')
  expect(view.started.get('/api/repositories')).toBe(2)
  await act(async () => vi.advanceTimersByTimeAsync(10_000))
  expect(view.started.get('/api/repositories')).toBe(2)
  expect(view.host.textContent).toContain('Catalog refresh failed')
})

it('expires warnings while recovery is pending and publishes success only after the fresh read', async () => {
  const view = await mountRetry([pause('core', 500)])
  await act(async () => view.catalogRound(1))
  expect(view.host.textContent).toContain('REST core · primary rate limit')
  expect(view.host.textContent).not.toContain('0 projects')
  view.recover()
  view.holdNext()
  await act(async () => {
    await vi.advanceTimersByTimeAsync(500)
    await view.until('/api/github', 2)
    await view.waitHeld()
  })
  expect(view.host.textContent).not.toContain('rate limit')
  expect(view.host.textContent).not.toContain('0 projects')
  expect(view.started.get('/api/repositories')).toBe(2)
  await act(async () => {
    view.release()
    await view.catalogRound(2)
  })
  expect(view.host.textContent).toContain('0 projects')
  await view.unmount()
})

it.each([500, 2 ** 31 + 500])(
  'keeps deadline %d scheduled without overflow and cancels on unmount',
  async (after) => {
    const view = await mountRetry([pause('core', after)])
    await act(async () => view.catalogRound(1))
    expect(view.host.textContent).toContain('REST core · primary rate limit')
    await act(async () => vi.advanceTimersByTimeAsync(1))
    expect(view.started.get('/api/repositories')).toBe(1)
    await view.unmount()
    await act(async () => vi.advanceTimersByTimeAsync(500))
    expect(view.started.get('/api/repositories')).toBe(1)
    expect(view.started.get('/api/github')).toBe(1)
  },
)

it('coalesces simultaneous and overdue resource deadlines and removes expired warnings', async () => {
  const view = await mountRetry([pause('core', 500), pause('shared', 500)])
  await act(async () => view.catalogRound(1))
  expect(view.host.textContent).toContain('REST core · primary rate limit')
  expect(view.state().connections[0]?.pauses).toHaveLength(2)
  expect(view.counts.get('/api/repositories')).toBe(1)
  await act(async () => {
    await vi.advanceTimersByTimeAsync(500)
    await view.catalogRound(2)
    await view.until('/api/github', 2)
  })
  expect(view.host.textContent).not.toContain('rate limit')
  expect(view.counts.get('/api/repositories')).toBe(2)
  await act(async () => vi.advanceTimersByTimeAsync(1))
  expect(view.counts.get('/api/repositories')).toBe(2)
})

it('queues one due refresh after an in-flight catalog rather than overlapping requests', async () => {
  const view = await mountRetry([pause('shared', 500)], true)
  await view.waitHeld()
  expect(view.counts.get('/api/repositories')).toBeUndefined()
  await act(async () => {
    await vi.advanceTimersByTimeAsync(500)
    await view.until('/api/github', 2)
  })
  expect(view.counts.get('/api/repositories')).toBeUndefined()
  await act(async () => {
    view.release()
    await view.catalogRound(2)
  })
  expect(view.counts.get('/api/repositories')).toBe(2)
  await act(async () => vi.advanceTimersByTimeAsync(1))
  expect(view.counts.get('/api/repositories')).toBe(2)
})

it('reschedules changed deadlines and cancels removed credentials and unmounted timers', async () => {
  const view = await mountRetry([pause('core', 3000)])
  await act(async () => view.catalogRound(1))
  const extended = pause('core', 7000)
  view.replace({
    ...view.state(),
    connections: view
      .state()
      .connections.map((connection) => ({ ...connection, pauses: [extended] })),
  })
  await act(async () => {
    await vi.advanceTimersByTimeAsync(2000)
    await view.fleetRound(2)
  })
  expect(view.host.textContent).toContain(`retry ${when(extended.retryAt)}`)
  await act(async () => vi.advanceTimersByTimeAsync(1001))
  expect(view.host.textContent).toContain('REST core · primary rate limit')
  expect(view.host.textContent).toContain(`retry ${when(extended.retryAt)}`)
  expect(view.started.get('/api/repositories')).toBe(1)
  // The next local status poll removes the account before its replacement deadline.
  view.replace({ linked: false, deviceFlow: false, connections: [] })
  await act(async () => {
    await vi.advanceTimersByTimeAsync(999)
    await view.fleetRound(3)
  })
  await act(async () => view.catalogRound(2))
  await act(async () => vi.advanceTimersByTimeAsync(3000))
  expect(view.counts.get('/api/repositories')).toBe(2)
  await view.unmount()
  const count = view.started.get('/api/github')
  await act(async () => vi.advanceTimersByTimeAsync(10_000))
  expect(view.started.get('/api/repositories')).toBe(2)
  expect(view.started.get('/api/github')).toBe(count)
})
