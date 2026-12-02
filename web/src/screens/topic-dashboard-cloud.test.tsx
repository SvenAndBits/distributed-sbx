// @vitest-environment jsdom
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import { createClient } from '../api/client.ts'
import type { TopicView } from '../api/types.ts'
import { TopicDashboard } from './topic-dashboard.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it.each([0, 7])(
  'offers dashboard cloud integrations only for a project sandbox (project %s)',
  async (projectId) => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    const requests: { path: string; body: unknown }[] = []
    const unexpected: string[] = []
    const topicPath = '/api/topics/topic'
    const responses: Record<string, unknown> = {
      '/api/settings': { relay: {} },
      '/api/google': { configured: false, connected: false, secretsAvailable: false, revision: 0 },
      '/api/fleet': { revision: 0, credentials: [], machines: [] },
      '/api/fleet/requests': { requests: [] },
      '/api/mcp/catalog': { tools: [], overrides: {} },
      '/api/mcp/approvals': { approvals: [] },
      '/api/repositories': { state: 'ready', repositories: [], errors: [] },
      '/api/projects': { projects: [] },
      [`${topicPath}/lifecycle`]: {
        topicId: 'topic',
        state: 'ready',
        generation: 1,
        revision: 1,
        profile: {},
      },
      [`${topicPath}/denials`]: { denials: [], changesPending: false },
      [`${topicPath}/notices`]: { notices: [] },
      [`${topicPath}/fleet`]: { revision: 0, shares: [] },
      [`${topicPath}/mcp`]: { enabled: false, overrides: {} },
      [`${topicPath}/claude-desktop`]: { enabled: true, restartPending: false },
      [`${topicPath}/mounts`]: [],
      [`${topicPath}/vault`]: { revision: 0, enabled: false, grants: [] },
      '/api/nodes/node/sandbox-probes': {
        capable: true,
        eligible: true,
        dir: '/checkout',
        integrations: { profiles: {}, registries: [], secrets: [] },
        registryHosts: [],
        registryDiscovery: { mode: 'image', diagnostics: [] },
      },
    }
    const server = createServer(async (request, response) => {
      const chunks: Buffer[] = []
      for await (const chunk of request) chunks.push(Buffer.from(chunk))
      const path = request.url ?? ''
      const source = Buffer.concat(chunks).toString()
      requests.push({ path, body: source ? (JSON.parse(source) as unknown) : undefined })
      if (path === `${topicPath}/stats` || path === `${topicPath}/sandbox-storage`) {
        // No sample or disk report is needed to exercise the dashboard's cloud cards.
        response
          .writeHead(503, { 'content-type': 'application/json' })
          .end(JSON.stringify({ error: 'No fixture observation' }))
      } else if (path in responses) {
        response
          .writeHead(200, { 'content-type': 'application/json' })
          .end(JSON.stringify(responses[path]))
      } else {
        unexpected.push(path)
        response
          .writeHead(500, { 'content-type': 'application/json' })
          .end(JSON.stringify({ error: `Unexpected fixture route ${path}` }))
      }
    })
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
    const pending = new Set<Promise<Response>>()
    const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, {
      send: (input, init) => {
        const answer = fetch(input, init).then(
          async (response) =>
            new Response(await response.arrayBuffer(), {
              status: response.status,
              headers: response.headers,
            }),
        )
        pending.add(answer)
        void answer.finally(() => pending.delete(answer))
        return answer
      },
    })
    const settle = async () => {
      while (pending.size > 0)
        await act(async () => {
          await Promise.all([...pending])
        })
    }
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    const view: TopicView = {
      projectId,
      nodeId: 'node',
      nodeName: 'Node',
      topic: {
        id: 'topic',
        name: 'Topic',
        repo: projectId === 0 ? '' : 'acme/project',
        dir: '/checkout',
        createdAt: '2026-11-09T09:00:00Z',
      },
      archived: false,
      stopped: false,
    }
    try {
      await act(async () =>
        root.render(
          <TopicDashboard
            api={api}
            platform="linux/amd64"
            view={view}
            nodeNoticeCount={0}
            focus={undefined}
            actions={null}
            links={{ project: () => {}, nodes: () => {} }}
            onChange={async () => {}}
          />,
        ),
      )
      await settle()
      const hasProject = projectId !== 0
      expect(host.textContent?.includes('GCP auth integration')).toBe(hasProject)
      expect(host.textContent?.includes('Build integration')).toBe(hasProject)
      expect(requests.filter(({ path }) => path.endsWith('/sandbox-probes'))).toEqual(
        hasProject
          ? [{ path: '/api/nodes/node/sandbox-probes', body: { projectId, clone: false } }]
          : [],
      )
      expect(requests.some(({ path }) => path === `${topicPath}/vault`)).toBe(hasProject)
      // The shared Google status hook always reads once; only project sandboxes keep watching it.
      expect(requests.filter(({ path }) => path === '/api/google')).toHaveLength(1)
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2000)
      })
      await settle()
      expect(requests.filter(({ path }) => path === '/api/google')).toHaveLength(hasProject ? 2 : 1)
      expect(unexpected).toEqual([])
    } finally {
      await act(async () => root.unmount())
      host.remove()
      server.closeAllConnections()
      await new Promise<void>((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
      vi.useRealTimers()
    }
  },
)
