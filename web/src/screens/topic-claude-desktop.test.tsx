// @vitest-environment jsdom

import { once } from 'node:events'
import { createServer, type Server } from 'node:http'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createClient, type HubClient } from '../api/client.ts'
import { TopicClaudeDesktop } from './topic-claude-desktop.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const PENDING = 'Network changes pending · restart to apply'

let server: Server
let api: HubClient
// The hub's two facts: the saved switch and the one the last boot applied.
let enabled: boolean
let applied: boolean
let writes: unknown[]
const cleanups: (() => Promise<void>)[] = []

beforeEach(async () => {
  enabled = true
  applied = true
  writes = []
  server = createServer(async (request, response) => {
    const path = request.url ?? ''
    const chunks: Buffer[] = []
    for await (const chunk of request) chunks.push(Buffer.from(chunk))
    response.setHeader('Content-Type', 'application/json')
    if (path !== '/api/topics/tpc_1/claude-desktop') {
      response.statusCode = 404
      response.end(JSON.stringify({ error: `Unexpected ${request.method} ${path}` }))
      return
    }
    if (request.method === 'GET') {
      response.end(JSON.stringify({ enabled, restartPending: enabled !== applied }))
      return
    }
    const body = JSON.parse(Buffer.concat(chunks).toString()) as { enabled: boolean }
    writes.push(body)
    enabled = body.enabled
    response.statusCode = 204
    response.end()
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  const address = server.address()
  if (!address || typeof address === 'string') throw new Error('Missing loopback address')
  api = createClient(`http://127.0.0.1:${address.port}`)
})

afterEach(async () => {
  for (const cleanup of cleanups.splice(0)) await cleanup()
  server.closeAllConnections()
  await new Promise<void>((resolve, reject) =>
    server.close((error) => (error ? reject(error) : resolve())),
  )
})

async function render() {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () => root.render(<TopicClaudeDesktop api={api} topicId="tpc_1" />))
  cleanups.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  return host
}

function toggle(host: HTMLElement): HTMLElement {
  const found = host.querySelector<HTMLElement>(
    '[role="switch"][aria-labelledby="switch-topic-claude-desktop-label"]',
  )
  if (!found) throw new Error('Missing Claude Desktop switch')
  return found
}

// Long enough for the card's two-second poll to read the hub again.
const NEXT_POLL_MS = 5000

async function rendered(assertion: () => void, timeout?: number) {
  await vi.waitFor(
    async () => {
      await act(async () => {})
      assertion()
    },
    { timeout },
  )
}

it('turns the switch off and says the restart that applies it is pending', async () => {
  const host = await render()
  await rendered(() => {
    expect(toggle(host).getAttribute('aria-checked')).toBe('true')
    expect(toggle(host).getAttribute('aria-disabled')).not.toBe('true')
  })
  expect(host.textContent).not.toContain(PENDING)

  await act(async () => toggle(host).click())
  await rendered(() => {
    expect(writes).toEqual([{ enabled: false }])
    expect(toggle(host).getAttribute('aria-checked')).toBe('false')
    expect(host.textContent).toContain(PENDING)
  })

  // The restart boots with the saved switch, and the line goes.
  applied = false
  await rendered(() => expect(host.textContent).not.toContain(PENDING), NEXT_POLL_MS)
})
