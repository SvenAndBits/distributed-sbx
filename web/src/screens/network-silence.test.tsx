// @vitest-environment jsdom
import { createServer, type IncomingMessage, type Server, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { createClient, type HubClient, memoryTokens } from '../api/client.ts'
import type { Project, TopicDenial, TopicView } from '../api/types.ts'
import { SilenceAction, SilencedDestinations } from '../ui/network-silence.tsx'
import { Denials } from './project-screen.tsx'
import { SilenceManagement } from './project-silence.tsx'
import { NetworkPanel, NetworkSummary } from './topic-dashboard.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let server: Server
let root: Root
let host: HTMLDivElement
const repository: Project = {
  projectId: 1,
  provider: 'github',
  instance: 'https://github.com',
  namespace: 'acme/repo',
  upstreamId: 101,
}
const projectKey = String(repository.projectId)

afterEach(async () => {
  await act(async () => root?.unmount())
  document.body.replaceChildren()
  if (server) await new Promise<void>((resolve) => server.close(() => resolve()))
})

async function setup(
  handler: (request: IncomingMessage, response: ServerResponse) => void,
): Promise<HubClient> {
  server = createServer(handler)
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const tokens = memoryTokens()
  tokens.write('operator')
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, { tokens })
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  return api
}

function json(response: ServerResponse, status: number, body: unknown) {
  response.writeHead(status, { 'content-type': 'application/json' }).end(JSON.stringify(body))
}

async function until(predicate: () => boolean) {
  await vi.waitFor(
    async () => {
      await act(async () => {
        await new Promise<void>((resolve) => setImmediate(resolve))
      })
      expect(predicate()).toBe(true)
    },
    { timeout: 2000 },
  )
}

function button(label: string): HTMLButtonElement {
  const found = [...document.querySelectorAll('button')].find(
    (b) => b.getAttribute('aria-label') === label || b.textContent === label,
  )
  if (!found) throw new Error(`Missing button ${label}`)
  return found
}

for (const status of [200, 503]) {
  it(`reports project silence loading until its first HTTP ${status} response`, async () => {
    let received!: (response: ServerResponse) => void
    const pending = new Promise<ServerResponse>((resolve) => {
      received = resolve
    })
    const api = await setup((request, response) => {
      expect(request.url).toBe('/api/project-network-silence/1')
      received(response)
    })
    await act(async () => root.render(<SilenceManagement api={api} repo={projectKey} />))
    const response = await pending
    const section = host.querySelector('[aria-label="Project silence rules"]')
    try {
      expect(section?.getAttribute('aria-busy')).toBe('true')
      await act(async () =>
        json(
          response,
          status,
          status === 200 ? { global: [], projects: [] } : { error: 'silence unavailable' },
        ),
      )
      await until(() => section?.getAttribute('aria-busy') === 'false')
      if (status === 503) expect(section?.textContent).toContain('silence unavailable')
    } finally {
      // Release the held socket even when the pre-response assertion fails.
      if (!response.writableEnded) response.end()
    }
  })
}

const denial: TopicDenial = {
  direction: 'egress',
  protocol: 'tcp',
  peerKind: 'domain',
  peer: 'telemetry.example.com',
  hostname: 'telemetry.example.com',
  port: '443',
  count: 9,
  firstSeen: new Date().toISOString(),
  lastSeen: new Date().toISOString(),
  state: 'pending-restart',
  silenceRule: 'telemetry.example.com:443',
}

it('shows an empty network state above silenced destinations', async () => {
  const api = await setup((_request, response) => json(response, 200, { rules: [] }))
  const view = {
    nodeId: 'node',
    nodeName: 'Node',
    projectId: repository.projectId,
    topic: { id: 'topic', repo: repository.namespace },
  } as TopicView
  await act(async () =>
    root.render(
      <NetworkPanel
        view={view}
        landing={undefined}
        onLanded={() => {}}
        denials={{
          api,
          report: [{ ...denial, silenceMatches: [{ source: 'global', rule: '.example.com:443' }] }],
          saturation: undefined,
          failed: '',
          busy: false,
          allow: () => {},
        }}
      />,
    ),
  )
  expect(host.textContent).toContain('No destinations are currently denied.')
  expect(host.textContent).toContain('Silenced destinations')
  expect(host.querySelector('.text-faint svg')).not.toBeNull()
})

it('waits for accepted writes, reports failures, and removes each global match without losing project coverage', async () => {
  let complete: (() => void) | undefined
  let received: (() => void) | undefined
  const requestArrived = new Promise<void>((resolve) => {
    received = resolve
  })
  const api = await setup((request, response) => {
    if (request.method === 'PUT') {
      complete = () => json(response, 503, { error: 'hub unavailable' })
      received?.()
    } else json(response, 200, { rules: [] })
  })
  let changes = 0
  api.onNetworkSilenceChanged(() => changes++)
  await act(async () => root.render(<SilenceAction api={api} rule="telemetry.example.com:443" />))
  await act(async () => {
    button('Silence telemetry.example.com:443 · all projects').click()
    await requestArrived
  })
  expect(button('Silence telemetry.example.com:443 · all projects').disabled).toBe(true)
  expect(host.textContent).toContain('Saving…')
  await act(async () => complete?.())
  await until(() => host.textContent?.includes('hub unavailable') === true)
  expect(changes).toBe(0)
  expect(button('Silence telemetry.example.com:443 · all projects').disabled).toBe(false)
  await act(async () =>
    root.render(
      <SilencedDestinations
        api={api}
        denials={[
          {
            ...denial,
            silenceMatches: [
              { source: 'global', rule: '.example.com:443' },
              { source: 'global', rule: 'telemetry.example.com:443' },
              { source: 'project', rule: '.example.com:443' },
            ],
          },
        ]}
      />,
    ),
  )
  expect(host.textContent).not.toContain('pending restart')
  const disclosure = host.querySelector<HTMLButtonElement>('[aria-expanded="false"]')
  expect(disclosure).not.toBeNull()
  await act(async () => disclosure?.click())
  expect(host.textContent).toContain('pending restart')
  expect(host.textContent).toContain('Project config')
  await act(async () => button('Remove global silence rule .example.com:443').click())
  await until(() => !button('Remove global silence rule .example.com:443').disabled)
  expect(changes).toBe(1)
  expect(host.textContent).toContain('Project config')
  expect(button('Remove global silence rule telemetry.example.com:443')).toBeDefined()
})

it('uses only unsilenced attention and server-approved batch rules while preserving explicit allow', async () => {
  const api = await setup((_request, response) => json(response, 200, { rules: [] }))
  const silent = {
    ...denial,
    state: 'denied' as const,
    silenceMatches: [{ source: 'global' as const, rule: '.example.com:443' }],
  }
  await act(async () =>
    root.render(
      <NetworkSummary report={[silent]} saturation={undefined} failed="" onOpen={() => {}} />,
    ),
  )
  expect(host.querySelector('[data-recent]')).toBeNull()
  expect(host.textContent).not.toContain('1 denied destination')
  const view = {
    nodeId: 'node',
    nodeName: 'Node',
    projectId: repository.projectId,
    topic: { id: 'topic', repo: repository.namespace },
  } as TopicView
  const explicit = {
    ...denial,
    state: 'denied' as const,
    allow: '.example.com:443',
    known: ['Telemetry'],
  }
  const renderPanel = async (batchAllow?: string, nodeAway = false) => {
    await act(async () =>
      root.render(
        <NetworkPanel
          view={{ ...view, nodeAway }}
          landing={undefined}
          onLanded={() => {}}
          denials={{
            api,
            report: [
              silent,
              { ...explicit, peer: 'other.example.com', hostname: 'other.example.com', batchAllow },
            ],
            saturation: undefined,
            failed: '',
            busy: false,
            allow: () => {},
          }}
        />,
      ),
    )
  }
  await renderPanel()
  expect(host.textContent).not.toContain('Allow 1 known domain')
  expect(button('Allow domain .example.com:443')).toBeDefined()
  await renderPanel('other.example.com:443')
  await act(async () => button('Allow 1 known domain').click())
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain('other.example.com:443')
  expect(document.querySelector('[role="dialog"]')?.textContent).not.toContain(
    '.example.com:443Telemetry',
  )
  await act(async () => button('Cancel').click())
  await renderPanel(undefined, true)
  expect(button('Allow domain .example.com:443').disabled).toBe(true)
  expect(button('Silence telemetry.example.com:443 · all projects').disabled).toBe(false)
})

it('loads rules without denial events and refreshes management after removal', async () => {
  let global = ['.example.com:443']
  const api = await setup((request, response) => {
    if (request.method === 'DELETE') {
      global = []
      json(response, 200, { rules: global })
      return
    }
    expect(request.url).toBe('/api/project-network-silence/1')
    json(response, 200, {
      global,
      projects: [
        {
          topicId: 'topic',
          nodeId: 'node',
          rules: ['.example.com:443'],
        },
      ],
    })
  })
  await act(async () => root.render(<SilenceManagement api={api} repo={projectKey} />))
  await until(() => host.textContent?.includes('topic') === true)
  expect(host.textContent).not.toContain('config-hash')
  await act(async () => button('View YAML for .example.com:443').click())
  expect(document.querySelector('pre')?.textContent).toBe(
    'network:\n  silence:\n    - ".example.com:443"',
  )
  await act(async () => button('Close').click())
  await act(async () => button('Remove global silence rule .example.com:443').click())
  await until(
    () =>
      !host
        .querySelector('[aria-label="Global silence rules"]')
        ?.textContent?.includes('.example.com:443'),
  )
  expect(host.querySelector('[aria-label="Project silence rules"]')?.textContent).toContain(
    '.example.com:443',
  )
})

it('keeps a rejected manual rule for correction and clears it only after hubd accepts it', async () => {
  let global: string[] = []
  let accept = false
  let finish: (() => void) | undefined
  let received: (() => void) | undefined
  const arrived = new Promise<void>((resolve) => {
    received = resolve
  })
  const api = await setup((request, response) => {
    if (request.method !== 'PUT') {
      json(response, 200, { global, projects: [] })
      return
    }
    const chunks: Buffer[] = []
    request.on('data', (chunk: Buffer) => chunks.push(chunk))
    request.on('end', () => {
      expect(JSON.parse(Buffer.concat(chunks).toString())).toEqual({ rule: '.example.com:443' })
      if (!accept) {
        finish = () => json(response, 503, { error: 'write unavailable' })
        received?.()
      } else {
        global = ['.example.com:443']
        json(response, 200, { rules: global })
      }
    })
  })
  await act(async () => root.render(<SilenceManagement api={api} repo={projectKey} />))
  const input = host.querySelector<HTMLInputElement>('input')
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set
  if (!input || !setter) throw new Error('Manual rule input is missing')
  await act(async () => {
    setter.call(input, '.example.com:443')
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
  await act(async () => {
    button('Add global rule').click()
    await arrived
  })
  expect(input.disabled).toBe(true)
  expect(button('Saving…').disabled).toBe(true)
  await act(async () => finish?.())
  await until(() => host.textContent?.includes('write unavailable') === true)
  expect(input.value).toBe('.example.com:443')
  expect(input.disabled).toBe(false)
  accept = true
  await act(async () => button('Add global rule').click())
  await until(
    () => host.querySelector('[aria-label="Remove global silence rule .example.com:443"]') !== null,
  )
  expect(input.value).toBe('')
  expect(host.textContent).not.toContain('write unavailable')
})

it('retains separate project packet and topic totals for the same destination in both buckets', async () => {
  const project = {
    direction: denial.direction,
    protocol: denial.protocol,
    peerKind: denial.peerKind,
    peer: denial.peer,
    hostname: denial.hostname,
    port: denial.port,
    firstSeen: denial.firstSeen,
    lastSeen: denial.lastSeen,
  }
  const api = await setup((request, response) => {
    expect(request.url).toBe('/api/project-denials/1')
    json(response, 200, {
      destinations: [
        {
          ...project,
          packets: 3,
          topics: 1,
        },
        {
          ...project,
          packets: 17,
          topics: 2,
          silenceMatches: [{ source: 'project', rule: '.example.com:443' }],
        },
      ],
    })
  })
  await act(async () => root.render(<Denials api={api} repo={projectKey} />))
  await until(() => host.querySelector('tbody tr') !== null)
  expect(host.querySelectorAll('tbody tr')).toHaveLength(1)
  const cells = [...host.querySelectorAll('tbody td')].map((cell) => cell.textContent)
  expect(cells.slice(1, 3)).toEqual(['3', '1'])
  const disclosure = host.querySelector<HTMLButtonElement>('[aria-expanded="false"]')
  expect(disclosure).not.toBeNull()
  await act(async () => disclosure?.click())
  expect(host.textContent).toContain('blocked 17 times · 2 topics')
})

it('keeps pending and failed removal on the same hostname when shared-address quiet rows reorder', async () => {
  let accept = false
  let finish: (() => void) | undefined
  let received: (() => void) | undefined
  const arrived = new Promise<void>((resolve) => {
    received = resolve
  })
  const api = await setup((request, response) => {
    expect(request.method).toBe('DELETE')
    if (accept) {
      json(response, 200, { rules: [] })
      return
    }
    finish = () => json(response, 503, { error: 'removal unavailable' })
    received?.()
  })
  let changes = 0
  api.onNetworkSilenceChanged(() => changes++)
  const rows = ['first.example.com', 'second.example.com'].map((hostname) => ({
    ...denial,
    peerKind: 'ip',
    peer: '192.0.2.1',
    hostname,
    silenceMatches: [{ source: 'global' as const, rule: '.example.com:443' }],
  }))
  const render = async (report: TopicDenial[]) => {
    await act(async () => root.render(<SilencedDestinations api={api} denials={report} />))
  }
  const row = (hostname: string) => {
    const found = [...host.querySelectorAll('li')].find((li) =>
      li.textContent?.includes(`${hostname}:443`),
    )
    if (!found) throw new Error(`Missing quiet row ${hostname}`)
    return found
  }
  await render(rows)
  const disclosure = host.querySelector<HTMLButtonElement>('[aria-expanded="false"]')
  expect(disclosure).not.toBeNull()
  await act(async () => disclosure?.click())
  const second = row('second.example.com')
  const remove = second.querySelector('button')
  if (!remove) throw new Error('Missing remove control')
  await act(async () => {
    remove.click()
    await arrived
  })
  expect(remove.disabled).toBe(true)
  await render([...rows].reverse())
  expect(row('second.example.com')).toBe(second)
  expect(row('second.example.com').textContent).toContain('Saving…')
  expect(row('first.example.com').querySelector('button')?.disabled).toBe(false)
  await act(async () => finish?.())
  await until(() => row('second.example.com').textContent?.includes('removal unavailable') === true)
  expect(remove.disabled).toBe(false)
  expect(row('first.example.com').textContent).not.toContain('removal unavailable')
  expect(changes).toBe(0)
  accept = true
  await act(async () => remove.click())
  await until(() => !remove.disabled && changes === 1)
  expect(row('second.example.com').textContent).not.toContain('removal unavailable')
})

it('names the Claude Desktop switch for a closed Claude Desktop host and offers no allow', async () => {
  const api = await setup((_request, response) => json(response, 200, { rules: [] }))
  const view = {
    nodeId: 'node',
    nodeName: 'Node',
    projectId: repository.projectId,
    topic: { id: 'topic', repo: repository.namespace },
  } as TopicView
  await act(async () =>
    root.render(
      <NetworkPanel
        view={view}
        landing={undefined}
        onLanded={() => {}}
        denials={{
          api,
          report: [
            {
              ...denial,
              peer: 'api.anthropic.com',
              hostname: 'api.anthropic.com',
              state: 'claude-desktop-off',
              silenceRule: undefined,
            },
          ],
          saturation: undefined,
          failed: '',
          busy: false,
          allow: () => {},
        }}
      />,
    ),
  )
  expect(host.textContent).toContain('api.anthropic.com')
  expect(host.textContent).toContain('Claude Desktop switch off')
  expect(host.textContent).not.toContain('Allow')
})
