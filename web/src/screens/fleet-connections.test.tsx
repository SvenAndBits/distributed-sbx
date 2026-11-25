// @vitest-environment jsdom
import { createServer, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { setImmediate } from 'node:timers'
import { act, type ReactNode, useLayoutEffect } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it } from 'vitest'
import { createClient, type HubClient } from '../api/client.ts'
import type { FleetRequest, NodeView, TopicView } from '../api/types.ts'
import { FleetConnections, PolledFleetConnections, useFleetRequests } from './fleet-connections.tsx'
import { FleetScreen } from './fleet-screen.tsx'
import { TopicFleet } from './topic-fleet.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
})
const request: FleetRequest = {
  requestId: 'request/id',
  topicId: 'topic',
  machineId: 'machine',
  nodeId: 'node',
  machine: 'production-db',
  account: 'diagnostics',
  address: '::1',
  port: 2222,
  deadline: '2026-10-14T20:30:00Z',
}
const other: FleetRequest = {
  ...request,
  requestId: 'second',
  topicId: 'other-topic',
  machine: 'staging-api',
}
const node: NodeView = {
  id: 'node',
  name: 'office-node',
  displayName: 'Office',
  connected: true,
  version: '',
  enrolledAt: '',
  lastSeenAt: '',
  platform: 'linux',
  projectDir: '',
  home: '',
  sandboxLogRoot: '',
  sandboxDiagnosticsRoot: '',
  canCheckout: false,
}
const topic = {
  nodeId: 'node',
  nodeName: 'Office',
  topic: { id: 'topic', name: 'Investigate latency' },
} as TopicView

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

async function hub(initial: FleetRequest[] = [request]) {
  let requests = structuredClone(initial)
  let readFailure = false
  let holdRead = false
  let keepRequests = false
  let decisionStatus = 204
  let holdDecision = false
  let heldRead = deferred<void>()
  let releasedRead = deferred<void>()
  const readResponses: (() => void)[] = []
  const decisionResponses: (() => void)[] = []
  const writes: { requestId: string; decision: string }[] = []
  const delivered: ReturnType<typeof deferred<void>>[] = []
  let outgoing = 0
  const json = (response: ServerResponse, body: unknown, code = 200) =>
    response.writeHead(code, { 'content-type': 'application/json' }).end(JSON.stringify(body))
  const server = createServer((asked, response) => {
    const path = asked.url ?? ''
    if (asked.method === 'GET') {
      if (path === '/api/fleet/requests') {
        // A held response must send what hubd knew when it received the GET.
        const body = readFailure ? { error: 'Could not load Fleet connections' } : { requests }
        const status = readFailure ? 503 : 200
        if (holdRead) {
          holdRead = false
          readResponses.push(() => {
            response.setHeader('x-held-read', 'true')
            json(response, body, status)
          })
          heldRead.resolve()
        } else json(response, body, status)
      } else if (path === '/api/fleet')
        json(response, { revision: 3, credentials: [], machines: [] })
      else if (path === '/api/topics/topic/fleet') json(response, { revision: 3, shares: [] })
      else json(response, { error: `Unexpected path: ${path}` }, 404)
      return
    }
    const chunks: Buffer[] = []
    asked.on('data', (chunk: Buffer) => chunks.push(chunk))
    asked.on('end', () => {
      const { decision } = JSON.parse(Buffer.concat(chunks).toString()) as { decision: string }
      const requestId = decodeURIComponent(path.split('/')[4] ?? '')
      writes.push({ requestId, decision })
      const finish = () => {
        if (decisionStatus === 204) {
          if (!keepRequests)
            requests = requests.filter((request) => request.requestId !== requestId)
          response.writeHead(204).end()
        } else json(response, { error: 'Fleet decision failed' }, decisionStatus)
      }
      if (holdDecision) decisionResponses.push(finish)
      else finish()
    })
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  cleanup.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, {
    send: async (input, init) => {
      let signal: ReturnType<typeof deferred<void>> | undefined
      if (init?.method === 'POST') {
        signal = deferred<void>()
        delivered[outgoing++] = signal
      }
      const response = await fetch(input, init)
      const body = await response.arrayBuffer()
      if (response.headers.has('x-held-read')) releasedRead.resolve()
      signal?.resolve()
      return new Response(response.status === 204 ? null : body, {
        status: response.status,
        headers: response.headers,
      })
    },
  })
  return {
    api,
    writes,
    error: (value: boolean) => {
      readFailure = value
    },
    status: (value: number) => {
      decisionStatus = value
    },
    keep: () => {
      keepRequests = true
    },
    remove: () => {
      requests = []
    },
    requests: (value: FleetRequest[]) => {
      requests = structuredClone(value)
    },
    holdRead: () => {
      holdRead = true
      return heldRead.promise
    },
    releaseReads: async () => {
      holdRead = false
      for (const respond of readResponses.splice(0)) respond()
      await releasedRead.promise
      heldRead = deferred<void>()
      releasedRead = deferred<void>()
    },
    hold: () => {
      holdDecision = true
    },
    finish: async (index = 0) => {
      holdDecision = false
      for (const finish of decisionResponses.splice(0)) finish()
      await delivered[index]?.promise
    },
  }
}

async function mount(content: ReactNode) {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  await act(async () => root.render(content))
  return {
    render: async (content: ReactNode) => {
      await act(async () => root.render(content))
    },
  }
}

async function until(check: () => void) {
  const deadline = Date.now() + 5000
  for (;;) {
    await act(async () => {
      await new Promise<void>((resolve) => setImmediate(resolve))
    })
    try {
      check()
      return
    } catch (error) {
      if (Date.now() >= deadline) throw error
    }
  }
}

function button(name: string): HTMLButtonElement {
  const found = [...document.querySelectorAll<HTMLButtonElement>('button')].find(
    (element) => (element.getAttribute('aria-label') ?? element.textContent) === name,
  )
  if (!found) throw new Error(`Button ${name} is required`)
  return found
}
async function click(name: string) {
  await act(async () => button(name).click())
}
async function scope(label: string) {
  const choice = [...document.querySelectorAll<HTMLElement>('[role="radio"]')].find(
    (element) => element.textContent === label,
  )
  if (!choice) throw new Error(`Approval scope ${label} is required`)
  await act(async () => choice.click())
}

function Workspace({
  api,
  topicId,
  onList,
}: {
  api: HubClient
  topicId?: string
  onList: (requests: FleetRequest[] | undefined) => void
}) {
  const list = useFleetRequests(api)
  useLayoutEffect(() => {
    onList(list.requests)
  }, [list.requests, onList])
  return topicId ? (
    <FleetConnections
      api={api}
      nodes={[node]}
      topics={[topic]}
      topicId={topicId}
      compact
      {...list}
    />
  ) : null
}

it('shows live connection facts and reviewed fixed scopes; Later does not deny', async () => {
  const server = await hub()
  const reading = server.holdRead()
  await mount(<FleetScreen api={server.api} nodes={[node]} topics={[topic]} />)
  expect(
    document.querySelector('[aria-label="Pending connections"] [aria-busy="true"]'),
  ).not.toBeNull()
  await reading
  await act(async () => server.releaseReads())
  await until(() => expect(document.body.textContent).toContain(request.machine))
  expect(document.body.textContent).toContain('diagnostics@[::1]:2222')
  expect(document.body.textContent).toContain('Investigate latency · Office')
  expect(document.body.textContent).toContain('Expires')
  await click(`Review ${request.machine} connection`)
  expect(
    [...document.querySelectorAll('[role="radio"]')].map((choice) => choice.textContent),
  ).toEqual(['Once', '15 minutes', 'Topic'])
  expect(document.querySelector('[role="dialog"] input:not([type="radio"])')).toBeNull()
  await click('Later')
  expect(server.writes).toEqual([])
  expect(document.body.textContent).toContain(request.machine)
})

it('hides a confirmed empty Fleet section but keeps loading and failed reads visible', async () => {
  const server = await hub([])
  const reading = server.holdRead()
  await mount(<PolledFleetConnections api={server.api} nodes={[node]} topics={[topic]} />)
  expect(
    document.querySelector('[aria-label="Pending connections"] [aria-busy="true"]'),
  ).not.toBeNull()
  await reading
  await act(async () => server.releaseReads())
  await until(() => expect(document.querySelector('[aria-label="Pending connections"]')).toBeNull())
  server.requests([request])
  await until(() => expect(document.body.textContent).toContain(request.machine))
  server.remove()
  await until(() => expect(document.querySelector('[aria-label="Pending connections"]')).toBeNull())
  server.error(true)
  await until(() =>
    expect(document.querySelector('[role="alert"]')?.textContent).toBe(
      'Could not load Fleet connections',
    ),
  )
  expect(document.querySelector('[aria-label="Pending connections"]')).not.toBeNull()
  server.error(false)
  await click('Retry')
  await until(() => expect(document.querySelector('[aria-label="Pending connections"]')).toBeNull())
})

it('preserves an open Fleet review when the last pending request disappears', async () => {
  const server = await hub()
  await mount(<PolledFleetConnections api={server.api} nodes={[node]} topics={[topic]} />)
  await until(() => expect(document.body.textContent).toContain(request.machine))
  await click(`Review ${request.machine} connection`)
  server.remove()
  await until(() =>
    expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toBe(
      'Authentication request is no longer pending',
    ),
  )
  expect(document.querySelector('[aria-label="Pending connections"]')).not.toBeNull()
  expect(button('Allow once').disabled).toBe(true)
  await click('Close')
  expect(document.querySelector('[aria-label="Pending connections"]')).toBeNull()
})

for (const [label, decision, submit] of [
  ['Once', 'once', 'Allow once'],
  ['15 minutes', 'timed', 'Allow for 15 minutes'],
  ['Topic', 'topic', 'Allow for this topic'],
  ['Deny', 'deny', 'Deny'],
] as const) {
  it(`sends ${label} for the owning topic only and waits for authoritative removal`, async () => {
    const server = await hub([request, other])
    await mount(<TopicFleet api={server.api} view={topic} />)
    await until(() => expect(document.body.textContent).toContain(request.machine))
    expect(document.body.textContent).not.toContain(other.machine)
    await click(`Review ${request.machine} connection`)
    if (decision !== 'deny') await scope(label)
    await click(submit)
    await until(() => expect(server.writes).toEqual([{ requestId: request.requestId, decision }]))
    await until(() => expect(document.body.textContent).not.toContain(request.machine))
    expect(document.querySelector('[aria-label="Pending connections"]')).toBeNull()
    expect(document.body.textContent).not.toContain('Connected')
  })
}

it('disables only the deciding request and never removes it optimistically', async () => {
  const server = await hub([request, other])
  server.keep()
  server.hold()
  await mount(<FleetScreen api={server.api} nodes={[node]} topics={[topic]} />)
  await until(() => expect(document.body.textContent).toContain(other.machine))
  await click(`Review ${request.machine} connection`)
  await click('Allow once')
  await until(() => expect(server.writes).toHaveLength(1))
  expect(button(`Review ${request.machine} connection`).disabled).toBe(true)
  expect(button(`Review ${other.machine} connection`).disabled).toBe(false)
  expect(button('Deny').disabled).toBe(true)
  expect(button('Saving…').disabled).toBe(true)
  await act(async () => server.finish())
  await until(() => expect(button(`Review ${request.machine} connection`).disabled).toBe(false))
  expect(document.body.textContent).toContain(request.machine)
  expect(document.body.textContent).not.toContain('approved')
})

it('keeps a decision error through successful polls and removes it only with its request', async () => {
  const server = await hub([request, other])
  server.status(500)
  await mount(<FleetScreen api={server.api} nodes={[node]} topics={[topic]} />)
  await until(() => expect(document.body.textContent).toContain(other.machine))
  await click(`Review ${request.machine} connection`)
  await click('Allow once')
  await until(() =>
    expect(document.querySelector('[role="alert"]')?.textContent).toBe('Fleet decision failed'),
  )
  await click('Later')
  expect(document.querySelector('[role="alert"]')?.textContent).toBe('Fleet decision failed')
  server.status(204)
  await click(`Review ${other.machine} connection`)
  await click('Deny')
  await until(() => expect(document.body.textContent).not.toContain(other.machine))
  expect(document.querySelector('[role="alert"]')?.textContent).toBe('Fleet decision failed')
  server.remove()
  await until(() => expect(document.body.textContent).not.toContain(request.machine))
  expect(document.querySelector('[role="alert"]')).toBeNull()
})

it('shows read errors, disables decisions and retries the authoritative list', async () => {
  const server = await hub()
  server.error(true)
  await mount(<PolledFleetConnections api={server.api} nodes={[node]} topics={[topic]} />)
  await until(() =>
    expect(document.querySelector('[role="alert"]')?.textContent).toBe(
      'Could not load Fleet connections',
    ),
  )
  expect(document.body.textContent).not.toContain(request.machine)
  server.error(false)
  await click('Retry')
  await until(() => expect(button(`Review ${request.machine} connection`).disabled).toBe(false))
  server.error(true)
  await until(() =>
    expect(document.querySelector('[role="alert"]')?.textContent).toBe(
      'Could not load Fleet connections',
    ),
  )
  expect(button(`Review ${request.machine} connection`).disabled).toBe(true)
})

it('does not resurrect a withdrawn request when its in-flight decision fails', async () => {
  const server = await hub()
  server.hold()
  server.status(410)
  await mount(<TopicFleet api={server.api} view={topic} />)
  await until(() => expect(document.body.textContent).toContain(request.machine))
  await click(`Review ${request.machine} connection`)
  await click('Allow once')
  await until(() => expect(server.writes).toHaveLength(1))
  server.remove()
  await until(() =>
    expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toBe(
      'Authentication request is no longer pending',
    ),
  )
  expect(document.querySelector(`[aria-label="Review ${request.machine} connection"]`)).toBeNull()
  expect(button('Allow once').disabled).toBe(true)
  expect(button('Deny').disabled).toBe(true)
  await act(async () => server.finish())
  expect(document.body.textContent).not.toContain('Fleet decision failed')
  await click('Close')
  expect(document.querySelector('[role="dialog"]')).toBeNull()
})

it('ignores a detached authenticated client decision failure', async () => {
  const old = await hub()
  const replacement = await hub([other])
  old.hold()
  old.status(500)
  const page = await mount(<PolledFleetConnections api={old.api} nodes={[node]} topics={[topic]} />)
  await until(() => expect(document.body.textContent).toContain(request.machine))
  await click(`Review ${request.machine} connection`)
  await click('Allow once')
  await until(() => expect(old.writes).toHaveLength(1))
  await page.render(
    <PolledFleetConnections api={replacement.api} nodes={[node]} topics={[topic]} />,
  )
  await until(() => expect(document.body.textContent).toContain(other.machine))
  await act(async () => old.finish())
  expect(document.querySelector('[role="alert"]')).toBeNull()
  expect(document.body.textContent).not.toContain(request.machine)
  expect(replacement.writes).toEqual([])
})

it('shows the owning topic’s requests and keeps an open review read-only after expiry', async () => {
  const server = await hub([request, other])
  await mount(<Workspace api={server.api} topicId={topic.topic.id} onList={() => {}} />)
  await until(() => expect(document.body.textContent).toContain(request.machine))
  expect(document.body.textContent).not.toContain(other.machine)
  expect(document.querySelector('[aria-label="Pending connections"]')?.className).toContain(
    'border-b',
  )
  await click(`Review ${request.machine} connection`)
  server.remove()
  await until(() =>
    expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toBe(
      'Authentication request is no longer pending',
    ),
  )
  expect(button('Allow once').disabled).toBe(true)
  expect(button('Deny').disabled).toBe(true)
  await click('Close')
  expect(document.querySelector('[aria-label="Pending connections"]')).toBeNull()
  expect(server.writes).toEqual([])
})

it('loads without a selected topic, preserves the last list on failure and refreshes after a decision', async () => {
  const server = await hub([request, other])
  let requests: FleetRequest[] | undefined
  const onList = (value: FleetRequest[] | undefined) => {
    requests = value
  }
  const page = await mount(<Workspace api={server.api} onList={onList} />)
  await until(() => expect(requests).toEqual([request, other]))
  expect(document.querySelector('[aria-label="Pending connections"]')).toBeNull()
  await page.render(<Workspace api={server.api} topicId={topic.topic.id} onList={onList} />)
  await click(`Review ${request.machine} connection`)
  await click('Later')
  expect(requests).toEqual([request, other])
  expect(server.writes).toEqual([])

  server.error(true)
  await until(() =>
    expect(document.querySelector('[role="alert"]')?.textContent).toBe(
      'Could not load Fleet connections',
    ),
  )
  expect(requests).toEqual([request, other])
  expect(button(`Review ${request.machine} connection`).disabled).toBe(true)
  // Hold the next scheduled reply so Retry alone can recover the list.
  await server.holdRead()
  server.error(false)
  await click('Retry')
  await until(() => expect(button(`Review ${request.machine} connection`).disabled).toBe(false))
  await act(async () => server.releaseReads())
  expect(button(`Review ${request.machine} connection`).disabled).toBe(false)
  // Hold the scheduled read so only the decision's refresh can deliver the new list.
  await server.holdRead()
  await click(`Review ${request.machine} connection`)
  await click('Allow once')
  await until(() => expect(requests).toEqual([other]))
  expect(server.writes).toEqual([{ requestId: request.requestId, decision: 'once' }])
  await until(() => expect(document.querySelector('[aria-label="Pending connections"]')).toBeNull())
  await act(async () => server.releaseReads())
  expect(requests).toEqual([other])
  expect(document.querySelector('[aria-label="Pending connections"]')).toBeNull()
})

it('never presents the prior client’s requests on switch, even if its in-flight read returns', async () => {
  const old = await hub()
  const replacement = await hub([other])
  const replacementRead = replacement.holdRead()
  const oldObservations: (FleetRequest[] | undefined)[] = []
  const newObservations: (FleetRequest[] | undefined)[] = []
  const page = await mount(
    <Workspace
      api={old.api}
      topicId={topic.topic.id}
      onList={(list) => oldObservations.push(list)}
    />,
  )
  await until(() => expect(oldObservations).toEqual([undefined, [request]]))
  await click(`Review ${request.machine} connection`)
  expect(document.querySelector('[role="dialog"]')).not.toBeNull()
  await old.holdRead()
  await page.render(
    <Workspace
      api={replacement.api}
      topicId={topic.topic.id}
      onList={(list) => newObservations.push(list)}
    />,
  )
  await replacementRead
  expect(newObservations).toEqual([undefined])
  expect(document.querySelector('[role="dialog"]')).toBeNull()
  expect(document.querySelector('[aria-label="Pending connections"]')).toBeNull()
  await act(async () => old.releaseReads())
  expect(newObservations).toEqual([undefined])
  await act(async () => replacement.releaseReads())
  await until(() => expect(newObservations).toEqual([undefined, [other]]))
  expect(document.querySelector('[aria-label="Pending connections"]')).toBeNull()
  expect(old.writes).toEqual([])
  expect(replacement.writes).toEqual([])
})
