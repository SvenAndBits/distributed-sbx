// @vitest-environment jsdom
import { once } from 'node:events'
import { createServer, type ServerResponse } from 'node:http'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createClient } from '../api/client.ts'
import type { MCPApproval, MCPDecision } from '../api/mcp.ts'
import type { FleetRequest, Overview, TopicView } from '../api/types.ts'
import { rememberView } from '../ui/view-memory.ts'
import { HubScreen } from './hub-screen.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanups: (() => Promise<void>)[] = []
const stamp = '2026-11-21T12:00:00Z'
const workspace = '[aria-label="Terminal"]'
// The compact queues above the tabs; the dashboard draws its own, uncompacted.
const section = `${workspace} [aria-label="Pending MCP approvals"].border-b`
const fleetSection = `${workspace} [aria-label="Pending connections"].border-b`
// What the topic dashboard reads on mount, which these tests do not exercise.
const dashboardReads =
  /^\/api\/(google|fleet|settings|topics\/[^/]+\/(fleet|mcp|claude-desktop|vault|denials|lifecycle|stats|sandbox-storage))$/
const dialog = '[role="dialog"]'

function deferred() {
  let resolve = () => {}
  const promise = new Promise<void>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

beforeEach(() => {
  // jsdom has no viewport media queries, layout observer or animation engine.
  vi.stubGlobal('matchMedia', (media: string) =>
    Object.assign(new EventTarget(), {
      matches: media === '(min-width: 64rem)',
      media,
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
    for (const cleanup of cleanups.splice(0).reverse()) await cleanup()
  } finally {
    localStorage.clear()
    window.history.replaceState(null, '', window.location.pathname)
    vi.unstubAllGlobals()
  }
})

function topic(id: string): TopicView {
  return {
    nodeId: 'node',
    nodeName: 'Workstation',
    topic: { id, name: id, repo: '', dir: '/project', createdAt: stamp },
    archived: false,
    stopped: false,
  }
}

function approval(id: string, topicId: string, tool: string): MCPApproval {
  return {
    id,
    topicId,
    topicName: topicId,
    tool,
    arguments: { topicId: 'quiet', name: 'New name' },
    target: { topicId: 'quiet' },
    expiresAt: new Date(Date.now() + 60_000).toISOString(),
  }
}

async function serve(topics: TopicView[], approvals: MCPApproval[], hold?: Promise<void>) {
  const state = {
    approvals,
    fleet: [] as FleetRequest[],
    mcpFailure: '',
    mcpReads: 0,
    mcpReplies: 0,
    beforeMCPRead: () => hold,
  }
  const decisions: { id: string; decision: MCPDecision }[] = []
  const unexpected: string[] = []
  const overview: Overview = {
    topics,
    unreachable: [],
    ending: [],
    nodeNotices: {},
    browserRequests: [],
  }
  const bodies: Record<string, unknown> = {
    '/api/nodes': [{ id: 'node', name: 'Workstation', connected: true }],
    '/api/overview': overview,
    '/api/github': { linked: false, connections: [], deviceFlow: false },
    '/api/gitlab': { linked: false, connections: [] },
    '/api/project-moves': { moves: [] },
    '/api/node-icons': [],
    '/api/repositories': { state: 'ready', errors: [], repositories: [] },
    '/api/projects': { projects: [] },
    '/api/project-icons': [],
    '/api/project-favorites': [],
    '/api/project-nodes': [],
    '/api/nodes/node/files': { entries: [], truncated: false },
    '/api/mcp/catalog': { tools: [], overrides: {} },
  }
  for (const { topic } of topics) {
    bodies[`/api/topics/${topic.id}/notices`] = { notices: [] }
    bodies[`/api/topics/${topic.id}/config-drift`] = {
      recorded: false,
      changed: false,
      buildChanged: false,
      buildKnown: false,
      runtimeChanged: false,
    }
  }
  const json = (response: ServerResponse, body: unknown, status = 200) =>
    response.writeHead(status, { 'content-type': 'application/json' }).end(JSON.stringify(body))
  const server = createServer(async (request, response) => {
    const path = new URL(request.url ?? '', 'http://127.0.0.1').pathname
    if (request.method === 'GET') {
      if (path === '/api/mcp/approvals') {
        state.mcpReads++
        const { mcpFailure, approvals } = state
        await state.beforeMCPRead()
        if (mcpFailure) return json(response, { error: mcpFailure }, 503)
        return json(response, { approvals })
      }
      if (path === '/api/fleet/requests') return json(response, { requests: state.fleet })
      if (Object.hasOwn(bodies, path)) return json(response, bodies[path])
      if (dashboardReads.test(path)) return json(response, { error: 'not served' }, 404)
    } else if (request.method === 'POST') {
      const fleetId = /^\/api\/fleet\/requests\/([^/]+)\/decision$/.exec(path)?.[1]
      if (fleetId !== undefined && state.fleet.some((request) => request.requestId === fleetId)) {
        state.fleet = state.fleet.filter((request) => request.requestId !== fleetId)
        return response.writeHead(204).end()
      }
      const id = /^\/api\/mcp\/approvals\/([^/]+)\/decision$/.exec(path)?.[1]
      if (id !== undefined) {
        const chunks: Buffer[] = []
        for await (const chunk of request) chunks.push(Buffer.from(chunk))
        const { decision } = JSON.parse(Buffer.concat(chunks).toString()) as {
          decision: MCPDecision
        }
        decisions.push({ id, decision })
        if (!state.approvals.some((item) => item.id === id))
          return json(response, { error: 'MCP call is no longer pending' }, 404)
        state.approvals = state.approvals.filter((item) => item.id !== id)
        return response.writeHead(204).end()
      }
    }
    unexpected.push(`${request.method} ${path}`)
    return json(response, { error: `Unexpected ${path}` }, 404)
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  const address = server.address()
  if (!address || typeof address === 'string') throw new Error('Missing loopback address')
  cleanups.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
    expect(unexpected).toEqual([])
  })
  const api = createClient(`http://127.0.0.1:${address.port}`, {
    send: async (input, init) => {
      const response = await fetch(input, init)
      if (new URL(String(input)).pathname !== '/api/mcp/approvals') return response
      const body = await response.arrayBuffer()
      state.mcpReplies++
      return new Response(body, { status: response.status, headers: response.headers })
    },
  })
  return { api, state, decisions }
}

async function mount(api: Awaited<ReturnType<typeof serve>>['api']) {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  cleanups.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  const render = (api: Awaited<ReturnType<typeof serve>>['api']) =>
    act(async () => root.render(<HubScreen api={api} hub={undefined} onLogOut={() => {}} />))
  await render(api)
  return { render }
}

async function until(check: () => void, timeout = 4_000) {
  await expect
    .poll(
      async () => {
        await act(async () => {})
        check()
      },
      { timeout },
    )
    .toBeUndefined()
}

function button(name: string, scope = '') {
  const control = [...document.querySelectorAll<HTMLButtonElement>(`${scope} button`)].find(
    (element) => (element.getAttribute('aria-label') ?? element.textContent?.trim()) === name,
  )
  if (!control) throw new Error(`Missing button: ${name}`)
  return control
}

async function click(control: HTMLButtonElement) {
  await act(async () => {
    control.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }))
    control.click()
  })
}

async function select(id: string) {
  const row = `li[data-topic="${id}"]`
  const control = () =>
    document.querySelector<HTMLButtonElement>(`${row} button[class*="text-left"]`)
  await until(() => expect(control()).not.toBeNull())
  const found = control()
  if (!found) throw new Error(`Missing topic: ${id}`)
  await click(found)
  expect(document.querySelector(row)?.getAttribute('aria-current')).toBe('true')
}

/** Puts a tab other than the dashboard in front: the file browser. */
async function browse() {
  await click(button('Browse files'))
  expect(document.querySelector('[role="tab"][aria-selected="true"]')?.textContent).toContain(
    'project',
  )
}

it('reviews the calling sandbox list beside an open tab and follows topic selection', async () => {
  const hub = await serve(
    [topic('quiet'), topic('caller'), topic('other')],
    [
      approval('named', 'caller', 'rename_topic'),
      approval('shared', 'caller', 'list_topics'),
      approval('other', 'other', 'create_topic'),
    ],
  )
  await mount(hub.api)
  await select('quiet')
  await until(() => expect(hub.state.mcpReads).toBeGreaterThan(0))
  expect(document.querySelector(section)).toBeNull()

  await select('caller')
  // The dashboard carries the topic's reviews itself; the queue is above other tabs.
  expect(document.querySelector(section)).toBeNull()
  await browse()
  await until(() => expect(button('Review rename_topic call', section)).toBeTruthy())
  const buttons = () =>
    [...(document.querySelector(section)?.querySelectorAll('button') ?? [])].map((entry) =>
      entry.getAttribute('aria-label'),
    )
  expect(buttons()).toEqual(['Review rename_topic call', 'Review list_topics call'])
  await click(button('Review rename_topic call', section))
  expect(document.querySelector(dialog)?.textContent).toContain('quiet')
  await click(button('Later', dialog))
  expect(hub.decisions).toEqual([])
  await until(() => expect(document.querySelector(dialog)).toBeNull())

  await select('other')
  await browse()
  expect(buttons()).toEqual(['Review create_topic call'])
  expect(hub.decisions).toEqual([])

  await select('caller')
  await browse()
  await click(button('Review list_topics call', section))
  await click(button('Allow once', dialog))
  await until(() => expect(buttons()).toEqual(['Review rename_topic call']))
  await click(button('Review rename_topic call', section))
  await click(button('Deny', dialog))
  await until(() => expect(document.querySelector(section)).toBeNull())
  expect(hub.decisions).toEqual([
    { id: 'shared', decision: 'once' },
    { id: 'named', decision: 'deny' },
  ])
})

it('keeps the compact heading on failure and after the open request disappears', async () => {
  const pending = approval('held', 'caller', 'rename_topic')
  const read = deferred()
  const hub = await serve([topic('caller')], [pending], read.promise)
  hub.state.mcpFailure = 'Could not read pending approvals'
  rememberView({
    selection: { nodeId: 'node', topicId: 'caller' },
    pane: { kind: 'browser', topicId: 'caller' },
  })
  localStorage.setItem('distributed.browser.caller', '/project')
  await mount(hub.api)
  await until(() => {
    expect(document.querySelector('li[data-topic="caller"][aria-current="true"]')).not.toBeNull()
    expect(hub.state.mcpReads).toBe(1)
  })
  expect(document.querySelector(section)).toBeNull()
  read.resolve()
  await until(() =>
    expect(document.querySelector(`${section} [role="alert"]`)?.textContent).toBe(
      hub.state.mcpFailure,
    ),
  )
  expect(document.querySelector(`${section} h2`)?.textContent).toBe('Pending approvals')
  // Block the scheduled read until an explicit Retry refreshes the panel.
  const automatic = deferred()
  hub.state.beforeMCPRead = () => {
    hub.state.beforeMCPRead = () => undefined
    return automatic.promise
  }
  await until(() => expect(hub.state.mcpReads).toBeGreaterThan(hub.state.mcpReplies))
  hub.state.mcpFailure = ''
  await click(button('Retry', section))
  await until(() => expect(button('Review rename_topic call', section).disabled).toBe(false))
  expect(document.querySelector(`${section} [role="alert"]`)).toBeNull()
  automatic.resolve()
  await until(() => expect(hub.state.mcpReads).toBe(hub.state.mcpReplies))
  expect(document.querySelector(`${section} [role="alert"]`)).toBeNull()

  await click(button('Review rename_topic call', section))
  expect(button('Allow once', dialog).disabled).toBe(false)
  hub.state.approvals = []
  await until(() =>
    expect(document.querySelector(`${dialog} [role="alert"]`)?.textContent).toBe(
      'MCP call is no longer pending',
    ),
  )
  expect(document.querySelector(`${section} h2`)?.textContent).toBe('Pending approvals')
  expect(button('Allow once', dialog).disabled).toBe(true)
  expect(button('Deny', dialog).disabled).toBe(true)
  await click(button('Close', dialog))
  await until(() => expect(document.querySelector(section)).toBeNull())
  expect(hub.decisions).toEqual([])
})

it('reviews Fleet connections and MCP calls in separate queues beside an open tab', async () => {
  const pending = approval('held', 'caller', 'rename_topic')
  const hub = await serve([topic('caller')], [pending])
  hub.state.fleet = [
    {
      requestId: 'fleet',
      topicId: 'caller',
      machineId: 'database',
      nodeId: 'node',
      machine: 'Database',
      account: 'diagnostics',
      address: '127.0.0.1',
      port: 2222,
      deadline: pending.expiresAt,
    },
  ]
  await mount(hub.api)
  await select('caller')
  await browse()
  await until(() => {
    expect(document.querySelector(fleetSection)).not.toBeNull()
    expect(document.querySelector(section)).not.toBeNull()
  })
  const fleetViewport = document.querySelector(fleetSection)?.closest('.scroller')
  const mcpViewport = document.querySelector(section)?.closest('.scroller')
  expect(fleetViewport).toBeInstanceOf(HTMLElement)
  expect(mcpViewport).toBeInstanceOf(HTMLElement)
  expect(fleetViewport).not.toBe(mcpViewport)

  await click(button('Review Database connection', fleetSection))
  await click(button('Allow once', dialog))
  await until(() => expect(document.querySelector(fleetSection)).toBeNull())
  expect(document.querySelector(section)).not.toBeNull()
})

it('discards an open review and a late poll from the previous hub', async () => {
  const topics = [topic('caller')]
  const call = approval('old', 'caller', 'rename_topic')
  const old = await serve(topics, [call])
  const replacement = await serve(topics, [])
  const page = await mount(old.api)
  await select('caller')
  await browse()
  await until(() => expect(button('Review rename_topic call', section)).toBeTruthy())
  await click(button('Review rename_topic call', section))
  const late = deferred()
  old.state.beforeMCPRead = () => late.promise
  await until(() => expect(old.state.mcpReads).toBeGreaterThan(old.state.mcpReplies))

  await page.render(replacement.api)
  await until(() => expect(replacement.state.mcpReplies).toBeGreaterThan(0))
  expect(document.querySelector(dialog)).toBeNull()
  expect(document.querySelector(section)).toBeNull()

  late.resolve()
  await until(() => expect(old.state.mcpReplies).toBe(old.state.mcpReads))
  expect(document.querySelector(dialog)).toBeNull()
  expect(document.querySelector(section)).toBeNull()
  expect(old.decisions).toEqual([])
  expect(replacement.decisions).toEqual([])
})
