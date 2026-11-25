// @vitest-environment jsdom
import { createServer, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it } from 'vitest'
import { createClient, type HubClient } from '../api/client.ts'
import type { SandboxProbeAnswer, TopicView } from '../api/types.ts'
import { useTopicVaultProbe } from './topic-vault.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => {
    resolve = done
  })
  return { promise, resolve }
}
const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
})

async function hub() {
  const requests = new Map<string, ReturnType<typeof deferred<ServerResponse>>>()
  const delivered = new Map<string, ReturnType<typeof deferred<void>>>()
  const bodies: unknown[] = []
  const requested = (node: string) => {
    let entry = requests.get(node)
    if (!entry) {
      entry = deferred<ServerResponse>()
      requests.set(node, entry)
    }
    return entry
  }
  const delivery = (node: string) => {
    let entry = delivered.get(node)
    if (!entry) {
      entry = deferred<void>()
      delivered.set(node, entry)
    }
    return entry
  }
  const server = createServer((request, response) => {
    const node = request.url?.split('/')[3]
    if (!node || !request.url?.endsWith('/sandbox-probes')) {
      response.writeHead(404).end()
      return
    }
    const chunks: Buffer[] = []
    request.on('data', (chunk: Buffer) => chunks.push(chunk))
    request.on('end', () => {
      bodies.push(JSON.parse(Buffer.concat(chunks).toString()))
      requested(node).resolve(response)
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
      const response = await fetch(input, init)
      const body = await response.arrayBuffer()
      const node = new URL(String(input)).pathname.split('/')[3]
      if (!node) throw new Error('A node route is required')
      delivery(node).resolve()
      return new Response(body, { status: response.status, headers: response.headers })
    },
  })
  return {
    api,
    bodies,
    requested,
    answer: async (
      node: string,
      answer: SandboxProbeAnswer | { failure: { stage: string; error: string } },
    ) => {
      const response = await requested(node).promise
      response.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(answer))
      await delivery(node).promise
    },
  }
}

function view(nodeId: string, topicId: string): TopicView {
  return {
    projectId: 1,
    nodeId,
    nodeName: nodeId,
    topic: {
      id: topicId,
      name: topicId,
      repo: 'acme/project',
      dir: '/checkout',
      createdAt: '',
    },
    archived: false,
    stopped: false,
  }
}
const report: SandboxProbeAnswer = {
  capable: true,
  eligible: true,
  dir: '/checkout',
  integrations: { profiles: null, registries: null, secrets: null },
  registryHosts: ['docker.io'],
  registryDiscovery: { mode: 'image', diagnostics: [] },
}

for (const replacement of ['topic', 'hub'] as const) {
  for (const outcome of ['success', 'failure'] as const) {
    it(`ignores a late ${outcome} after ${replacement} replacement over real HTTP`, async () => {
      const first = await hub()
      const second = replacement === 'hub' ? await hub() : first
      const host = document.createElement('div')
      document.body.append(host)
      const root = createRoot(host)
      cleanup.push(async () => {
        await act(async () => root.unmount())
        host.remove()
      })
      let result: ReturnType<typeof useTopicVaultProbe> | undefined
      function Observer({ api, target }: { api: HubClient; target: TopicView }) {
        result = useTopicVaultProbe(api, target)
        return null
      }
      await act(async () => {
        root.render(<Observer api={first.api} target={view('first', 'old-topic')} />)
      })
      await first.requested('first').promise
      await act(async () => {
        root.render(<Observer api={second.api} target={view('second', 'new-topic')} />)
      })
      expect(result?.loading).toBe(true)
      expect(result?.probe).toBeUndefined()
      await act(async () => second.answer('second', report))
      expect(result?.probe).toEqual(report)
      await act(async () =>
        first.answer(
          'first',
          outcome === 'success'
            ? { ...report, registryHosts: ['stale.example.test'] }
            : { failure: { stage: 'config read or parse', error: 'old checkout failure' } },
        ),
      )
      expect(result?.probe).toEqual(report)
      expect(result?.failure).toBe('')
      expect(result?.loading).toBe(false)
      expect(first.bodies).toContainEqual({ projectId: 1, clone: false })
      expect(second.bodies).toContainEqual({ projectId: 1, clone: false })
    })
  }
}
