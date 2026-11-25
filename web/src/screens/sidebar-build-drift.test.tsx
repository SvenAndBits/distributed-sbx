// @vitest-environment jsdom
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act, createRef } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { createClient } from '../api/client.ts'
import type { TopicConfigDrift, TopicView } from '../api/types.ts'
import { ConfigDriftBadge } from './sidebar.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
})

it.each([
  {
    recorded: true,
    changed: true,
    buildKnown: true,
    buildChanged: false,
    action: 'Restart Sandbox…',
  },
  {
    recorded: true,
    changed: true,
    buildKnown: true,
    buildChanged: true,
    action: 'Destroy & recreate…',
  },
  {
    recorded: true,
    changed: false,
    buildKnown: true,
    buildChanged: true,
    action: 'Destroy & recreate…',
  },
  {
    recorded: true,
    changed: false,
    buildKnown: false,
    buildChanged: false,
    action: 'Restart Sandbox…',
  },
  { recorded: false, changed: false, buildKnown: false, buildChanged: false, action: null },
])(
  'presents accurate lifecycle controls for $buildKnown/$buildChanged',
  async ({ action, ...facts }) => {
    const drift: TopicConfigDrift = {
      runtimeChanged: facts.changed && !facts.buildChanged,
      ...facts,
    }
    const server = createServer((_request, response) => {
      response.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(drift))
    })
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
    cleanup.push(async () => {
      server.closeAllConnections()
      await new Promise<void>((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
    })
    let delivered!: () => void
    const received = new Promise<void>((resolve) => {
      delivered = resolve
    })
    const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, {
      send: async (input, init) => {
        const response = await fetch(input, init)
        const body = await response.arrayBuffer()
        delivered()
        return new Response(body, { status: response.status, headers: response.headers })
      },
    })
    const view: TopicView = {
      nodeId: 'node',
      nodeName: 'Node',
      topic: {
        id: 'topic',
        name: 'Topic',
        repo: 'acme/project',
        dir: '/project',
        createdAt: '2026-10-01T12:00:00Z',
      },
      archived: false,
      stopped: false,
    }
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    cleanup.push(async () => {
      await act(async () => root.unmount())
      host.remove()
    })
    const rowButton = createRef<HTMLButtonElement>()
    const restart = vi.fn()
    const recreate = vi.fn()
    await act(async () => {
      root.render(
        <>
          <button ref={rowButton} type="button">
            Topic
          </button>
          <ConfigDriftBadge
            api={api}
            view={view}
            rowButton={rowButton}
            onRestart={restart}
            onRecreate={recreate}
            onStart={() => {}}
          />
        </>,
      )
    })
    await act(async () => received)
    const trigger = host.querySelector<HTMLButtonElement>('[aria-label]')
    if (action === null) {
      expect(trigger).toBeNull()
      expect(restart).not.toHaveBeenCalled()
      expect(recreate).not.toHaveBeenCalled()
      return
    }
    if (!trigger) throw new Error('Configuration drift control missing')
    expect(trigger.getAttribute('aria-label')).toBe(
      facts.changed || facts.buildChanged
        ? 'Sandbox configuration changed'
        : 'Build history unknown',
    )
    await act(async () => trigger.click())
    expect(document.body.textContent?.includes('Build history · Unknown')).toBe(!facts.buildKnown)
    const control = [...document.querySelectorAll<HTMLButtonElement>('button')].find(
      (button) => button.textContent === action,
    )
    if (!control) throw new Error(`Lifecycle control ${action} missing`)
    await act(async () => control.click())
    expect(facts.buildChanged ? recreate : restart).toHaveBeenCalledWith(rowButton)
    expect(facts.buildChanged ? restart : recreate).not.toHaveBeenCalled()
  },
)

for (const stopped of ['operator', 'idle'] as const) {
  it(`offers Start instead of Restart on a ${stopped}-stopped topic whose configuration changed`, async () => {
    const drift: TopicConfigDrift = {
      recorded: true,
      changed: true,
      buildKnown: true,
      buildChanged: false,
      runtimeChanged: true,
    }
    const server = createServer((_request, response) => {
      response.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(drift))
    })
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
    cleanup.push(async () => {
      server.closeAllConnections()
      await new Promise<void>((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
    })
    let delivered!: () => void
    const received = new Promise<void>((resolve) => {
      delivered = resolve
    })
    const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, {
      send: async (input, init) => {
        const response = await fetch(input, init)
        const body = await response.arrayBuffer()
        delivered()
        return new Response(body, { status: response.status, headers: response.headers })
      },
    })
    const view: TopicView = {
      nodeId: 'node',
      nodeName: 'Node',
      topic: {
        id: 'topic',
        name: 'Topic',
        repo: 'acme/project',
        dir: '/project',
        createdAt: '2026-10-01T12:00:00Z',
      },
      archived: false,
      stopped: stopped === 'operator',
      ...(stopped === 'idle'
        ? { lifecycle: { state: 'stopped' as const, generation: 1, revision: 2 } }
        : {}),
    }
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    cleanup.push(async () => {
      await act(async () => root.unmount())
      host.remove()
    })
    const rowButton = createRef<HTMLButtonElement>()
    const restart = vi.fn()
    const recreate = vi.fn()
    const start = vi.fn()
    await act(async () => {
      root.render(
        <>
          <button ref={rowButton} type="button">
            Topic
          </button>
          <ConfigDriftBadge
            api={api}
            view={view}
            rowButton={rowButton}
            onRestart={restart}
            onRecreate={recreate}
            onStart={start}
          />
        </>,
      )
    })
    await act(async () => received)
    const trigger = host.querySelector<HTMLButtonElement>('[aria-label]')
    if (!trigger) throw new Error('Configuration drift control missing')
    await act(async () => trigger.click())
    const buttons = [...document.querySelectorAll<HTMLButtonElement>('button')]
    expect(buttons.some((button) => button.textContent === 'Restart Sandbox…')).toBe(false)
    const control = buttons.find((button) => button.textContent === 'Start topic')
    if (!control) throw new Error('Start topic missing')
    await act(async () => control.click())
    expect(start).toHaveBeenCalledOnce()
    expect(restart).not.toHaveBeenCalled()
    expect(recreate).not.toHaveBeenCalled()
  })
}

for (const buildChanged of [false, true]) {
  it(`offers ${buildChanged ? 'only Destroy & recreate' : 'no lifecycle control'} on an archived topic whose ${buildChanged ? 'build' : 'configuration'} changed`, async () => {
    const drift: TopicConfigDrift = {
      recorded: true,
      changed: true,
      buildKnown: true,
      buildChanged,
      runtimeChanged: !buildChanged,
    }
    const server = createServer((_request, response) => {
      response.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(drift))
    })
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
    cleanup.push(async () => {
      server.closeAllConnections()
      await new Promise<void>((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
    })
    let delivered!: () => void
    const received = new Promise<void>((resolve) => {
      delivered = resolve
    })
    const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, {
      send: async (input, init) => {
        const response = await fetch(input, init)
        const body = await response.arrayBuffer()
        delivered()
        return new Response(body, { status: response.status, headers: response.headers })
      },
    })
    // Archived with its suspend settled: the sandbox reads stopped.
    const view: TopicView = {
      nodeId: 'node',
      nodeName: 'Node',
      topic: {
        id: 'topic',
        name: 'Topic',
        repo: 'acme/project',
        dir: '/project',
        createdAt: '2026-10-01T12:00:00Z',
      },
      archived: true,
      stopped: false,
      lifecycle: { state: 'stopped', generation: 1, revision: 2 },
    }
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    cleanup.push(async () => {
      await act(async () => root.unmount())
      host.remove()
    })
    const rowButton = createRef<HTMLButtonElement>()
    const restart = vi.fn()
    const recreate = vi.fn()
    const start = vi.fn()
    await act(async () => {
      root.render(
        <>
          <button ref={rowButton} type="button">
            Topic
          </button>
          <ConfigDriftBadge
            api={api}
            view={view}
            rowButton={rowButton}
            onRestart={restart}
            onRecreate={recreate}
            onStart={start}
          />
        </>,
      )
    })
    await act(async () => received)
    const trigger = host.querySelector<HTMLButtonElement>('[aria-label]')
    if (!trigger) throw new Error('Configuration drift control missing')
    await act(async () => trigger.click())
    const labels = [...document.querySelectorAll<HTMLButtonElement>('button')].map(
      (button) => button.textContent,
    )
    expect(labels).not.toContain('Restart Sandbox…')
    expect(labels).not.toContain('Start topic')
    expect(labels.includes('Destroy & recreate…')).toBe(buildChanged)
    expect(restart).not.toHaveBeenCalled()
    expect(start).not.toHaveBeenCalled()
  })
}
