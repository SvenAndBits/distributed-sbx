// @vitest-environment jsdom
import { createServer, type Server } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'

import { createClient, memoryTokens } from '../api/client.ts'
import type { NoticeView, TopicDenial, TopicView } from '../api/types.ts'
import type { Selection } from './sidebar.tsx'
import { DenialsBadge, NoticesBadge } from './sidebar.tsx'

/**
 * What a topic row's counted badges hold: the freshest few of what they count,
 * and a way from any of them into the topic view — the hub is real, because a
 * stubbed client would only prove the stub.
 */

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const view: TopicView = {
  nodeId: 'nod_1',
  nodeName: 'mac-1',
  topic: {
    id: 'tpc_1',
    name: 'Start local stack',
    repo: 'applotf/pix',
    dir: '/project',
    createdAt: '2026-09-20T09:00:00Z',
  },
  archived: false,
  stopped: false,
  notices: 3,
  denials: 25,
}

/** Fixed distances from now, so what the lines say about age does not drift. */
const minutesAgo = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString()

function notice(id: string, fields: Partial<NoticeView> = {}): NoticeView {
  return {
    id,
    nodeId: 'nod_1',
    topicId: 'tpc_1',
    source: 'docker',
    key: `key-${id}`,
    title: `Notice ${id}`,
    count: 1,
    firstAt: minutesAgo(30),
    lastAt: minutesAgo(4),
    ...fields,
  }
}

function denial(hostname: string, fields: Partial<TopicDenial> = {}): TopicDenial {
  return {
    direction: 'egress',
    protocol: 'tcp',
    peerKind: 'domain',
    peer: hostname,
    port: '443',
    hostname,
    count: 14,
    firstSeen: minutesAgo(30),
    lastSeen: minutesAgo(2),
    state: 'denied',
    ...fields,
  }
}

let hub: Server | undefined
const mounted: Root[] = []

afterEach(async () => {
  await act(async () => {
    for (const root of mounted.splice(0)) root.unmount()
  })
  document.body.replaceChildren()
  const running = hub
  hub = undefined
  if (running) await new Promise<void>((resolve) => running.close(() => resolve()))
})

async function badge(
  which: 'notices' | 'denials',
  answer: { status?: number; body?: unknown },
): Promise<{ host: HTMLElement; chosen: Selection[] }> {
  hub = createServer((_request, response) => {
    response
      .writeHead(answer.status ?? 200, { 'content-type': 'application/json' })
      .end(JSON.stringify(answer.status === 500 ? { error: 'no' } : answer.body))
  })
  await new Promise<void>((resolve) => hub?.listen(0, '127.0.0.1', resolve))
  const { port } = hub.address() as AddressInfo
  const tokens = memoryTokens()
  tokens.write('the-operators-token')
  const api = createClient(`http://127.0.0.1:${port}`, { tokens })
  const chosen: Selection[] = []
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  mounted.push(root)
  const props = {
    api,
    view,
    count: which === 'notices' ? 3 : 25,
    onChoose: (selection: Selection) => {
      chosen.push(selection)
    },
  }
  await act(async () =>
    root.render(which === 'notices' ? <NoticesBadge {...props} /> : <DenialsBadge {...props} />),
  )

  return { host, chosen }
}

/** Opens the popup and waits for the hub's answer to be in it. */
async function open(host: HTMLElement, label: string): Promise<void> {
  const trigger = host.querySelector<HTMLButtonElement>(`[aria-label="${label}"]`)
  if (trigger === null) throw new Error(`there is no ${label} badge`)
  await act(async () => trigger.click())
  await settle(
    () => document.querySelector('[aria-busy="true"]') === null,
    'the hub’s answer never landed',
  )
}

function lines(): string[] {
  return [...document.querySelectorAll<HTMLElement>('[role="dialog"] button')].map(
    (one) => one.textContent ?? '',
  )
}

async function settle(until: () => boolean, complaint: string): Promise<void> {
  for (let turn = 0; turn < 200; turn += 1) {
    if (until()) return
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 1))
    })
  }
  throw new Error(complaint)
}

it('excludes silenced rows before taking the freshest badge lines', async () => {
  const { host } = await badge('denials', {
    body: {
      denials: [
        denial('quiet.example.com', {
          silenceMatches: [{ source: 'global', rule: '.example.com:443' }],
        }),
        denial('visible.example.org'),
      ],
    },
  })
  await open(host, '25 denied destinations')
  expect(lines().join(' ')).not.toContain('quiet.example.com')
  expect(lines().join(' ')).toContain('visible.example.org')
})

it.each(['global', 'project'] as const)(
  'refreshes an open denial popup after remote %s silence changes without a count change',
  async (source) => {
    const answer = {
      body: { denials: [denial('old.example.com'), denial('remaining.example.org')] },
    }
    const { host } = await badge('denials', answer)
    await open(host, '25 denied destinations')
    expect(lines().join(' ')).toContain('old.example.com')
    // A different client or a node's YAML report changes membership, not the badge count.
    answer.body.denials = [
      denial('old.example.com', { silenceMatches: [{ source, rule: 'old.example.com:443' }] }),
      denial('new.example.com'),
      denial('remaining.example.org'),
    ]
    await vi.waitFor(
      async () => {
        await act(async () => {
          await new Promise<void>((resolve) => setImmediate(resolve))
        })
        expect(lines().join(' ')).toContain('new.example.com')
        expect(lines().join(' ')).not.toContain('old.example.com')
      },
      { timeout: 3500 },
    )
    expect(host.querySelector('[aria-label="25 denied destinations"]')).not.toBeNull()
  },
)

// The hub answers both lists freshest first, so the first two it returns are
// the two the popup is for; the order itself is hubd's and is tested there.
it('lists the first two notices the hub returns and counts the rest, and leads to each', async () => {
  const { host, chosen } = await badge('notices', {
    body: {
      notices: [
        notice('ntc_1', { title: 'Claude Code login expired', source: 'harness' }),
        notice('ntc_2', { title: 'Compose build fell back' }),
        notice('ntc_3', { title: 'Guest clock drifted' }),
      ],
    },
  })
  await open(host, '3 notices')

  expect(lines()).toEqual([
    'topic · harness4mClaude Code login expired',
    'topic · docker4mCompose build fell back',
    '1 more notice›',
  ])

  const first = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')][0]
  await act(async () => first?.click())

  expect(chosen).toEqual([
    { nodeId: 'nod_1', topicId: 'tpc_1', focus: { pane: 'dashboard', landing: 'ntc_1' } },
  ])
  // The popup is gone with the click: what it was about is now on the screen.
  expect(document.querySelector('[role="dialog"]')).toBeNull()
})

it('leaves the node’s own notices out, because the badge does not count them', async () => {
  const { host } = await badge('notices', {
    body: {
      notices: [
        notice('ntc_node', { topicId: undefined, title: 'Node disk is nearly full' }),
        notice('ntc_1', { title: 'Compose build fell back' }),
      ],
    },
  })
  await open(host, '3 notices')

  expect(lines()).toEqual(['topic · docker4mCompose build fell back', '2 more notices›'])
})

it('lists the first two denied destinations and leads to the row on the Network tab', async () => {
  const { host, chosen } = await badge('denials', {
    body: {
      denials: [
        denial('registry.npmjs.org'),
        denial('api.github.com', { count: 1 }),
        denial('proxy.golang.org'),
      ],
      policyAvailable: true,
      changesPending: false,
    },
  })
  await open(host, '25 denied destinations')

  expect(lines()).toEqual([
    'registry.npmjs.org:443blocked 14 times2m',
    'api.github.com:443blocked once2m',
    '23 more denied destinations›',
  ])

  const second = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')][1]
  await act(async () => second?.click())

  expect(chosen).toEqual([
    {
      nodeId: 'nod_1',
      topicId: 'tpc_1',
      focus: { pane: 'network', landing: 'egress:tcp:domain:api.github.com:443:api.github.com' },
    },
  ])
})

it('still offers the whole list when the hub could not be read', async () => {
  const { host, chosen } = await badge('denials', { status: 500 })
  await open(host, '25 denied destinations')

  expect(document.querySelector('[role="dialog"]')?.textContent).toContain(
    'The hub could not be reached.',
  )
  // Nothing was listed, so the last line offers the list rather than counting
  // what is missing from one.
  expect(lines()).toEqual(['All denied destinations›'])

  const rest = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].at(-1)
  await act(async () => rest?.click())

  expect(chosen).toEqual([
    { nodeId: 'nod_1', topicId: 'tpc_1', focus: { pane: 'network', landing: undefined } },
  ])
})

it('says a destination a rule now allows is one, rather than calling it blocked', async () => {
  const { host } = await badge('denials', {
    body: {
      denials: [denial('registry.npmjs.org', { state: 'rule-active' })],
      policyAvailable: true,
      changesPending: false,
    },
  })
  await open(host, '25 denied destinations')

  expect(lines()).toEqual(['registry.npmjs.org:443rule active2m', '24 more denied destinations›'])
})

it('mints a focus per click, so the same line lands twice', async () => {
  const { host, chosen } = await badge('notices', {
    body: { notices: [notice('ntc_1', { title: 'Compose build fell back' })] },
  })
  await open(host, '3 notices')
  const line = document.querySelector<HTMLButtonElement>('[role="dialog"] button')
  await act(async () => line?.click())
  await open(host, '3 notices')
  const again = document.querySelector<HTMLButtonElement>('[role="dialog"] button')
  await act(async () => again?.click())

  expect(chosen).toHaveLength(2)
  expect(chosen[0]?.focus).not.toBe(chosen[1]?.focus)
})
