// @vitest-environment jsdom
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { setImmediate } from 'node:timers'
import { act, useLayoutEffect } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it } from 'vitest'
import { createClient, type HubClient } from '../api/client.ts'
import type { NodeView } from '../api/types.ts'
import { Readiness } from './project-screen.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
})

const node = (id: string, connected: boolean): NodeView => ({
  id,
  name: id,
  displayName: '',
  connected,
  platform: 'linux/amd64',
  version: 'test',
  projectDir: '/projects',
  home: '/home/operator',
  sandboxLogRoot: '',
  sandboxDiagnosticsRoot: '',
  canCheckout: true,
  enrolledAt: '',
  lastSeenAt: '',
})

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

/**
 * Records the section as it stands in each commit of the parent, including the
 * commit that hands Readiness a new node list and precedes its own effects.
 */
function Witness({ host, seen }: { host: HTMLElement; seen: string[] }) {
  useLayoutEffect(() => {
    seen.push(host.querySelector('[aria-label="Readiness"]')?.getAttribute('aria-busy') ?? 'none')
  })
  return null
}

async function fixture() {
  let release = () => {}
  const hold = () => {
    const answered = new Promise<void>((resolve) => {
      release = resolve
    })
    return answered
  }
  let answered = hold()
  cleanup.push(async () => release())
  const probes: string[] = []
  const server = createServer(async (request, response) => {
    probes.push(request.url ?? '')
    await answered
    response
      .writeHead(200, { 'content-type': 'application/json' })
      .end(
        JSON.stringify({ failure: { stage: 'probe', error: 'invalid repository: a long reason' } }),
      )
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  cleanup.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  const api: HubClient = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`)
  const seen: string[] = []
  const render = async (nodes: NodeView[] | undefined) => {
    await act(async () =>
      root.render(
        <>
          <Readiness repo="42" nodes={nodes} api={api} />
          <Witness host={host} seen={seen} />
        </>,
      ),
    )
  }
  const section = () => {
    const found = host.querySelector('[aria-label="Readiness"]')
    if (!found) throw new Error('The Readiness section is required')
    return found
  }
  return {
    render,
    section,
    probes,
    seen,
    release: async () => {
      const current = release
      answered = hold()
      await act(async () => current())
    },
  }
}

it('is busy until every connected node has answered, because the answers resize the table', async () => {
  const { render, section, probes, release } = await fixture()
  await render([node('linux', true), node('mac', false)])
  await until(() => expect(probes).toEqual(['/api/nodes/linux/sandbox-probes']))
  expect(section().getAttribute('aria-busy')).toBe('true')
  expect(section().textContent).toContain('asking the node…')
  await release()
  await until(() => expect(section().getAttribute('aria-busy')).toBe('false'))
  expect(section().textContent).toContain('invalid repository: a long reason')
  expect(section().textContent).not.toContain('asking the node…')
})

it('is not busy when no node is connected to ask', async () => {
  const { render, section, probes } = await fixture()
  await render([node('mac', false)])
  expect(section().getAttribute('aria-busy')).toBe('false')
  expect(probes).toEqual([])
})

it('is busy while the node list is unknown and from the first render of a changed connected set', async () => {
  const { render, section, probes, seen, release } = await fixture()
  await render(undefined)
  expect(section().getAttribute('aria-busy')).toBe('true')
  expect(section().textContent).toBe('Readiness')

  await render([])
  expect(section().getAttribute('aria-busy')).toBe('false')
  expect(section().textContent).toContain('No node is enrolled.')

  seen.length = 0
  await render([node('linux', true)])
  expect(seen[0]).toBe('true')
  await until(() => expect(probes).toEqual(['/api/nodes/linux/sandbox-probes']))
  await release()
  await until(() => expect(section().getAttribute('aria-busy')).toBe('false'))

  seen.length = 0
  await render([node('linux', true), node('mac', true)])
  // The previous round's answer belongs to another connected set.
  expect(seen[0]).toBe('true')
  expect(section().textContent).not.toContain('invalid repository')
  await until(() => expect(probes).toHaveLength(3))
  await release()
  await until(() => expect(section().getAttribute('aria-busy')).toBe('false'))
  expect(section().textContent).toContain('invalid repository: a long reason')
})
