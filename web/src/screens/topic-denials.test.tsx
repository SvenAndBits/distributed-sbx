// @vitest-environment jsdom
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import { createClient } from '../api/client.ts'
import type { TopicView } from '../api/types.ts'
import { useTopicDenials } from './topic-dashboard.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it.each([0, 7])('allows denied hosts using the configuration for project %s', async (projectId) => {
  const requests: { url: string; body: unknown }[] = []
  let delivered!: () => void
  const complete = new Promise<void>((resolve) => {
    delivered = resolve
  })
  const server = createServer((request, response) => {
    const chunks: Buffer[] = []
    request.on('data', (chunk: Buffer) => chunks.push(chunk))
    request.on('end', () => {
      const source = Buffer.concat(chunks).toString()
      requests.push({
        url: request.url ?? '',
        body: source ? (JSON.parse(source) as unknown) : undefined,
      })
      // The refresh the allow asks for: a denials read after the allow.
      if (
        request.url === '/api/topics/topic/denials' &&
        requests.some((one) => one.url.endsWith('/allow'))
      )
        delivered()
      response
        .writeHead(200, { 'content-type': 'application/json' })
        .end(JSON.stringify({ denials: [], changesPending: true }))
    })
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const onPending = () => undefined
  function Subject() {
    const denials = useTopicDenials(
      api,
      {
        projectId,
        nodeId: 'node',
        topic: { id: 'topic' },
      } as TopicView,
      onPending,
    )
    return (
      <button type="button" onClick={() => denials.allow(['example.com'])}>
        Allow
      </button>
    )
  }
  try {
    await act(async () => root.render(<Subject />))
    await act(async () => {
      host.querySelector('button')?.click()
      await complete
    })
    const allowed = requests.findIndex((one) => one.url.endsWith('/allow'))
    expect(requests[allowed]).toEqual({
      url: projectId === 0 ? '/api/adhoc-sandbox-config/allow' : '/api/project-config/7/allow',
      body: { hosts: ['example.com'] },
    })
    expect(requests.slice(allowed + 1).map((one) => one.url)).toContain('/api/topics/topic/denials')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  }
})
