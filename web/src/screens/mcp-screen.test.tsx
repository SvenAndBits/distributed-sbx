// @vitest-environment jsdom

import { once } from 'node:events'
import { createServer, type Server } from 'node:http'
import { act, type ReactNode, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { createClient, type HubClient } from '../api/client.ts'
import type { MCPApproval, MCPOverrides, MCPTool } from '../api/mcp.ts'
import { Modal } from '../ui/kit.tsx'
import { MCPScreen, NewTopicMCP, TopicMCP } from './mcp-screen.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const catalog: MCPTool[] = [
  {
    name: 'list_topics',
    group: 'Topics',
    title: 'List topics',
    description: 'List topics',
    defaultLevel: 'allow',
    level: 'allow',
    inputSchema: {},
  },
  {
    name: 'rename_topic',
    group: 'Topics',
    title: 'Rename topic',
    description: 'Rename a topic',
    info: 'Applies to any topic.',
    defaultLevel: 'allow',
    level: 'allow',
    inputSchema: {},
  },
  {
    name: 'close_terminal',
    group: 'Terminals',
    title: 'Close terminal',
    description: 'Close a terminal',
    defaultLevel: 'blocked',
    level: 'blocked',
    inputSchema: {},
  },
  {
    name: 'open_terminal',
    group: 'Terminals',
    title: 'Open terminal',
    description: 'Open a terminal',
    defaultLevel: 'allow',
    level: 'allow',
    inputSchema: {},
  },
]
let server: Server
let api: HubClient
let hub: MCPOverrides
let overrides: MCPOverrides
let enabled: boolean
let approvals: MCPApproval[]
let decisions: { decision: string }[]
let writes: { path: string; method: string }[]
const reads = new Set<Promise<Response>>()
const cleanups: (() => Promise<void>)[] = []

beforeEach(async () => {
  hub = {}
  overrides = {}
  enabled = true
  approvals = []
  decisions = []
  writes = []
  server = createServer(async (request, response) => {
    const path = request.url ?? ''
    const method = request.method ?? 'GET'
    const chunks: Buffer[] = []
    for await (const chunk of request) chunks.push(Buffer.from(chunk))
    const raw = Buffer.concat(chunks).toString()
    const body = raw ? (JSON.parse(raw) as Record<string, unknown>) : {}
    response.setHeader('Content-Type', 'application/json')
    if (method === 'GET') {
      if (path === '/api/mcp/catalog')
        response.end(
          JSON.stringify({
            tools: catalog.map((tool) => ({ ...tool, level: hub[tool.name] ?? tool.defaultLevel })),
            overrides: hub,
          }),
        )
      else if (path === '/api/topics/caller/mcp')
        response.end(JSON.stringify({ enabled, overrides }))
      else if (path === '/api/mcp/approvals') response.end(JSON.stringify({ approvals }))
      else {
        response.statusCode = 404
        response.end(JSON.stringify({ error: `Unexpected GET ${path}` }))
      }
      return
    }
    writes.push({ path, method })
    if (path === '/api/mcp/approvals/pending/decision') {
      decisions.push({ decision: String(body.decision) })
      if (body.decision === 'always') overrides.rename_topic = 'allow'
      approvals = []
    } else if (path === '/api/topics/caller/mcp') enabled = body.enabled === true
    else if (path.startsWith('/api/mcp/tools/')) {
      const name = path.split('/').at(-1) ?? ''
      if (method === 'DELETE') delete hub[name]
      else hub[name] = body.level as 'allow' | 'approval' | 'blocked'
    } else if (path.startsWith('/api/topics/caller/mcp/tools/')) {
      const name = path.split('/').at(-1) ?? ''
      if (method === 'DELETE') delete overrides[name]
      else overrides[name] = body.level as 'allow' | 'approval' | 'blocked'
    } else {
      response.statusCode = 404
      response.end(JSON.stringify({ error: `Unexpected ${method} ${path}` }))
      return
    }
    response.statusCode = 204
    response.end()
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  const address = server.address()
  if (!address || typeof address === 'string') throw new Error('Missing loopback address')
  api = createClient(`http://127.0.0.1:${address.port}`, {
    send: (input, init) => {
      const read = (async () => {
        const response = await fetch(input, init)
        const body = response.status === 204 ? null : await response.arrayBuffer()
        return new Response(body, { status: response.status, headers: response.headers })
      })()
      if ((init?.method ?? 'GET') === 'GET') {
        reads.add(read)
        const done = () => reads.delete(read)
        void read.then(done, done)
      }
      return read
    },
  })
})
afterEach(async () => {
  for (const cleanup of cleanups.splice(0)) await cleanup()
  server.closeAllConnections()
  await new Promise<void>((resolve, reject) =>
    server.close((error) => (error ? reject(error) : resolve())),
  )
})
async function render(children: ReactNode) {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () => root.render(children))
  // Initial effects issue independent HTTP reads; wait for those responses before asserting UI.
  await act(async () => {
    await Promise.all(reads)
  })
  cleanups.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
}
function button(name: string) {
  const label = [...document.querySelectorAll('label')].find((node) => node.textContent === name)
  const found = label?.htmlFor
    ? document.getElementById(label.htmlFor)
    : [...document.querySelectorAll<HTMLElement>('button,[role="radio"],[role="switch"]')].find(
        (node) => (node.getAttribute('aria-label') ?? node.textContent) === name,
      )
  if (!found) throw new Error(`Missing control ${name}`)
  return found
}
async function click(name: string) {
  await act(async () => {
    const control = button(name)
    control.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }))
    control.click()
  })
}
async function until(check: () => void) {
  await expect
    .poll(async () => {
      await act(async () => {})
      check()
    })
    .toBeUndefined()
}

describe('MCP screens against loopback HTTP', () => {
  it('shows all collapsible groups, sets and resets hub permissions and group levels', async () => {
    await render(<MCPScreen api={api} />)
    await until(() => expect(document.body.textContent).toContain('Close terminal'))
    expect(document.querySelectorAll('[data-panel-open]').length).toBeGreaterThan(0)
    expect(document.querySelector('[role="tablist"]')).toBeNull()
    await click('Rename topic: Needs approval')
    await until(() => expect(hub.rename_topic).toBe('approval'))
    await until(() => expect(button('Reset Rename topic')).toBeTruthy())
    await click('Reset Rename topic')
    await until(() => expect(hub.rename_topic).toBeUndefined())
    await until(() => expect(button('Rename topic: Allow').hasAttribute('disabled')).toBe(false))
    expect(writes).toContainEqual({ path: '/api/mcp/tools/rename_topic', method: 'DELETE' })
    const topics = [...document.querySelectorAll('[role="radiogroup"]')].find(
      (node) => node.getAttribute('aria-label') === 'Topics access',
    )
    const block = [...(topics?.querySelectorAll<HTMLElement>('[role="radio"]') ?? [])].find(
      (node) => node.textContent?.includes('Block all'),
    )
    if (!block) throw new Error('Missing group control')
    await act(async () => {
      block.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }))
      block.click()
    })
    await until(() => expect(hub).toEqual({ list_topics: 'blocked', rename_topic: 'blocked' }))
  })

  it('shows editable topic overrides and a two-column Manage tools dialog', async () => {
    overrides = { rename_topic: 'approval' }
    await render(<TopicMCP api={api} topicId="caller" />)
    await until(() => expect(button('Reset Rename topic')).toBeTruthy())
    expect(document.body.textContent).not.toContain('List topics')
    await click('Manage tools')
    expect(document.querySelector('[role="tablist"]')?.getAttribute('aria-orientation')).toBe(
      'vertical',
    )
    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
    await click('Done')
    await click('Reset Rename topic')
    await until(() => expect(overrides).toEqual({}))
    await until(() => expect(button('Distributed MCP server').hasAttribute('disabled')).toBe(false))
    await click('Distributed MCP server')
    await until(() => expect(enabled).toBe(false))
  })

  it('edits new-topic permissions as a page of the original dialog without writing settings', async () => {
    function NewTopic() {
      const [enabled, setEnabled] = useState(false)
      const [overrides, setOverrides] = useState<MCPOverrides>({})
      return (
        <Modal title="New topic" wide onCancel={() => {}} footer={<span>New topic footer</span>}>
          <NewTopicMCP
            api={api}
            enabled={enabled}
            overrides={overrides}
            onEnabled={setEnabled}
            onOverrides={setOverrides}
            disabled={false}
          />
          <output>{JSON.stringify(overrides)}</output>
        </Modal>
      )
    }
    await render(<NewTopic />)
    await click('Distributed MCP server')
    await until(() => expect(button('Customize tools').hasAttribute('disabled')).toBe(false))
    await click('Customize tools')
    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
    expect(document.querySelector('[role="tablist"]')?.getAttribute('aria-orientation')).toBe(
      'vertical',
    )
    await click('Rename topic: Blocked')
    await click('Done')
    expect(document.querySelector('output')?.textContent).toBe('{"rename_topic":"blocked"}')
    expect(writes).toEqual([])
  })

  it('shows and resets an explicit permission equal to the default on the topic card', async () => {
    overrides = { open_terminal: 'allow' }
    await render(<TopicMCP api={api} topicId="caller" />)
    await until(() => expect(button('Reset Open terminal')).toBeTruthy())
    await click('Reset Open terminal')
    await until(() => expect(overrides).toEqual({}))
  })

  for (const decision of ['once', 'always', 'deny'] as const)
    it(`reviews a call and sends ${decision}`, async () => {
      approvals = [
        {
          id: 'pending',
          topicId: 'caller',
          topicName: 'Calling sandbox',
          tool: 'rename_topic',
          arguments: { topicId: 'target-topic', name: 'New name' },
          target: { topicId: 'target-topic', nodeId: 'target-node' },
          expiresAt: new Date(Date.now() + 300000).toISOString(),
        },
      ]
      await render(<MCPScreen api={api} />)
      await until(() => expect(button('Review rename_topic call')).toBeTruthy())
      await click('Review rename_topic call')
      expect(document.body.textContent).toContain('target-topic')
      expect(document.body.textContent).toContain('"nodeId": "target-node"')
      expect(document.body.textContent).toContain('"name": "New name"')
      expect(document.querySelector('dt')?.textContent).toBe('tool')
      if (decision === 'always') await click('Always')
      await click(
        decision === 'deny' ? 'Deny' : decision === 'always' ? 'Always allow' : 'Allow once',
      )
      await until(() => expect(decisions).toEqual([{ decision }]))
    })

  it('renders server-redacted credentials and preserves the review controls and nonsecret arguments', async () => {
    approvals = [
      {
        id: 'pending',
        topicId: 'caller',
        topicName: 'Calling sandbox',
        tool: 'add_npm_token',
        arguments: {
          registryUrl: 'https://registry.npmjs.org',
          scopes: ['@example'],
          token: '[redacted]',
        },
        expiresAt: new Date(Date.now() + 300000).toISOString(),
      },
    ]
    await render(<MCPScreen api={api} />)
    await until(() => expect(button('Review add_npm_token call')).toBeTruthy())
    await click('Review add_npm_token call')
    const argumentsText = [...document.querySelectorAll('pre')].at(-1)?.textContent ?? ''
    expect(JSON.parse(argumentsText)).toEqual(approvals[0]?.arguments)
    expect(argumentsText).toContain('"token": "[redacted]"')
    expect(button('Allow once').hasAttribute('disabled')).toBe(false)
    expect(button('Deny').hasAttribute('disabled')).toBe(false)
    await click('Deny')
    await until(() => expect(decisions).toEqual([{ decision: 'deny' }]))
  })

  it('keeps an expired review read-only and sends no decision', async () => {
    approvals = [
      {
        id: 'pending',
        topicId: 'caller',
        tool: 'rename_topic',
        arguments: {},
        expiresAt: new Date(Date.now() - 1000).toISOString(),
      },
    ]
    await render(<MCPScreen api={api} />)
    await until(() => expect(button('Review rename_topic call')).toBeTruthy())
    await click('Review rename_topic call')
    expect(document.body.textContent).toContain('MCP call is no longer pending')
    expect(button('Allow once').hasAttribute('disabled')).toBe(true)
    expect(button('Deny').hasAttribute('disabled')).toBe(true)
    expect(button('Always').getAttribute('aria-disabled')).toBe('true')
    expect(decisions).toEqual([])
  })

  it('shows only the calling topic approvals and displays an Always decision as an override', async () => {
    hub.rename_topic = 'approval'
    approvals = [
      {
        id: 'pending',
        topicId: 'caller',
        tool: 'rename_topic',
        arguments: {},
        expiresAt: new Date(Date.now() + 300000).toISOString(),
      },
      {
        id: 'other',
        topicId: 'other-caller',
        tool: 'list_topics',
        arguments: {},
        expiresAt: new Date(Date.now() + 300000).toISOString(),
      },
    ]
    await render(<TopicMCP api={api} topicId="caller" />)
    await until(() => expect(button('Review rename_topic call')).toBeTruthy())
    expect(document.body.textContent).not.toContain('other-caller')
    expect(document.body.textContent).not.toContain('List topics')
    await click('Review rename_topic call')
    await click('Always')
    await click('Always allow')
    await until(() => expect(button('Reset Rename topic')).toBeTruthy())
    expect(overrides).toEqual({ rename_topic: 'allow' })
    expect(decisions).toEqual([{ decision: 'always' }])
  })
})
