import { afterEach, beforeEach, describe, expect, it } from 'vitest'

import type { NodeView, Overview, TopicView } from '../api/types.ts'
import { chooseFormats } from '../ui/format.ts'
import { type NodeFact, nodeFacts, projectsOn, room, topicsOn } from './nodes-screen.tsx'

// The separators these values are written with, whatever the runner's locale.
beforeEach(() => {
  chooseFormats({ date: 'system', time: 'system', number: 'comma-dot' })
})
afterEach(() => {
  chooseFormats({ date: 'system', time: 'system', number: 'system' })
})

function node(overrides: Partial<NodeView> = {}): NodeView {
  return {
    id: 'node_1',
    name: 'laptop',
    displayName: '',
    platform: 'linux/amd64',
    version: 'v4.2.0',
    projectDir: '/srv/projects',
    home: '/home/op',
    sandboxLogRoot: '/home/op/.distributed/data/logs',
    sandboxDiagnosticsRoot: '/home/op/.distributed/data/instrumentation',
    canCheckout: true,
    enrolledAt: '2026-08-01T12:00:00Z',
    lastSeenAt: '2026-08-04T12:00:00Z',
    connected: true,
    health: {
      projectDir: '/srv/projects',
      writable: true,
      trouble: '',
      freeBytes: 42 * 1024 * 1024 * 1024,
      startedAt: '2026-08-04T11:00:00Z',
      sandbox: { supported: true, healthy: true, reason: '' },
      sandboxDisk: {
        known: true,
        trouble: '',
        snapshotBytes: 7 * 1024 * 1024 * 1024,
        volumeBytes: 512 * 1024 * 1024,
      },
    },
    ...overrides,
  }
}

function fact(facts: NodeFact[], name: string): NodeFact {
  const found = facts.find((candidate) => candidate.name === name)
  if (found === undefined) throw new Error(`no fact called ${name}`)

  return found
}

describe('nodeFacts', () => {
  it('lays out every fact of a healthy machine, none of them wrong', () => {
    const facts = nodeFacts(node(), '2 topics')

    expect(facts.map((row) => row.name)).toEqual([
      'platform',
      'version',
      'last seen',
      'topics',
      'projects',
      'checkout',
      'free',
      'snapshots',
      'volumes',
      'sandbox',
    ])
    expect(fact(facts, 'platform').value).toBe('linux/amd64')
    expect(fact(facts, 'version').value).toBe('v4.2.0')
    expect(fact(facts, 'topics').value).toBe('2 topics')
    expect(fact(facts, 'projects').value).toBe('→ /srv/projects')
    expect(fact(facts, 'checkout').value).toBe('gh ✓')
    expect(fact(facts, 'free').value).toBe('42GiB')
    expect(fact(facts, 'snapshots').value).toBe('7.0GiB')
    expect(fact(facts, 'volumes').value).toBe('512MiB')
    expect(fact(facts, 'sandbox')).toEqual({ name: 'sandbox', value: 'ready', wrong: false })
    expect(facts.filter((row) => row.wrong === true)).toEqual([])
  })

  // The card is titled by the operator's name once there is one, so the
  // machine's own name becomes a fact — it is what identifies the machine on
  // the network, and a rename must not take it off the screen.
  it('shows the hostname once the machine has been renamed', () => {
    expect(nodeFacts(node(), 'no topics').some((row) => row.name === 'hostname')).toBe(false)
    expect(fact(nodeFacts(node({ displayName: 'bench' }), 'no topics'), 'hostname').value).toBe(
      'laptop',
    )
  })

  it('marks missing gh and an unwritable project directory as faults', () => {
    const facts = nodeFacts(
      node({
        canCheckout: false,
        health: {
          projectDir: '/srv/projects',
          writable: false,
          trouble: '/srv/projects cannot be created',
          freeBytes: 0,
          startedAt: '2026-08-04T11:00:00Z',
          sandbox: {
            supported: false,
            healthy: false,
            reason: 'this build has no sandbox support',
          },
          sandboxDisk: { known: false, trouble: '', snapshotBytes: 0, volumeBytes: 0 },
        },
      }),
      'no topics',
    )

    expect(fact(facts, 'checkout')).toEqual({ name: 'checkout', value: 'gh missing', wrong: true })
    expect(fact(facts, 'projects').wrong).toBe(true)
    // Nothing to measure is no row at all — "0B free" would read as a full
    // disk rather than as the truth.
    expect(facts.some((row) => row.name === 'free')).toBe(false)
    // A node with no sandbox runtime has no storage to weigh: no rows.
    expect(facts.some((row) => ['snapshots', 'volumes', 'sandbox disk'].includes(row.name))).toBe(
      false,
    )
    // A node that cannot sandbox can host no topic, so its reason is a fault.
    expect(fact(facts, 'sandbox')).toEqual({
      name: 'sandbox',
      value: 'this build has no sandbox support',
      wrong: true,
    })
  })

  it('says nothing the machine did not say, when it did not answer', () => {
    const facts = nodeFacts(node({ connected: false, health: undefined }), 'no topics')

    expect(facts.some((row) => row.name === 'free')).toBe(false)
    // No health to judge by, but it was told where projects go — that is not a
    // fault.
    expect(fact(facts, 'projects').wrong).toBe(false)
  })

  it('calls a never-configured project directory a fault', () => {
    const facts = nodeFacts(node({ projectDir: '', health: undefined }), 'no topics')

    expect(fact(facts, 'projects')).toEqual({
      name: 'projects',
      value: 'not configured',
      wrong: true,
    })
  })
})

function topic(nodeId: string, archived: boolean): TopicView {
  return {
    nodeId,
    nodeName: 'laptop',
    topic: {
      id: 'top_1',
      name: 'a topic',
      repo: '',
      dir: '/srv/work',
      createdAt: '2026-08-04T12:00:00Z',
    },
    archived,
    stopped: false,
  }
}

it('shows the id and the sandbox log path where nothing can copy them', () => {
  // The menu's two copy items do not exist on a page with no clipboard, and
  // these two strings exist nowhere else on the screen.
  const facts = nodeFacts(node(), '2 topics', false)

  expect(fact(facts, 'id').value).toBe('node_1')
  expect(fact(facts, 'sandbox log').value).toBe('/home/op/.distributed/data/logs')
  // A machine that does not sandbox has no such path, and no such row.
  const plain = nodeFacts(node({ sandboxLogRoot: '' }), '2 topics', false)
  expect(plain.some((row) => row.name === 'sandbox log')).toBe(false)
  // Where the menu can copy them, neither is a row: they are not read.
  const copied = nodeFacts(node(), '2 topics')
  expect(copied.some((row) => ['id', 'sandbox log'].includes(row.name))).toBe(false)
})

describe('topicsOn', () => {
  const overview = (topics: TopicView[]): Overview => ({
    browserRequests: [],
    topics,
    unreachable: [],
    ending: [],
    nodeNotices: {},
  })

  it('counts only the topics on that node', () => {
    const here = overview([topic('node_1', false), topic('node_1', false), topic('node_2', false)])

    expect(topicsOn(here, 'node_1')).toBe('2 topics')
    expect(topicsOn(here, 'node_2')).toBe('1 topic')
    expect(topicsOn(here, 'node_3')).toBe('no topics')
  })

  it('says which of them are archived, when any are', () => {
    const here = overview([topic('node_1', false), topic('node_1', true)])

    expect(topicsOn(here, 'node_1')).toBe('2 topics · 1 archived')
  })
})

describe('sandbox disk facts', () => {
  it('renders a collection failure as unknown, never as zero usage', () => {
    const base = node()
    if (base.health === undefined) throw new Error('the fixture has health')
    const facts = nodeFacts(
      node({
        health: {
          ...base.health,
          sandboxDisk: {
            known: true,
            trouble: 'sandbox disk usage cannot be read: walking snapshots: permission denied',
            snapshotBytes: 0,
            volumeBytes: 0,
          },
        },
      }),
      '2 topics',
    )

    expect(facts.some((row) => row.name === 'snapshots')).toBe(false)
    expect(facts.some((row) => row.name === 'volumes')).toBe(false)
    const trouble = fact(facts, 'sandbox disk')
    expect(trouble.wrong).toBe(true)
    expect(trouble.value).toContain('unknown')
    expect(trouble.value).not.toBe('0B')
  })
})

describe('projectsOn', () => {
  const overview = (topics: TopicView[]): Overview => ({
    browserRequests: [],
    topics,
    unreachable: [],
    ending: [],
    nodeNotices: {},
  })

  function inProject(nodeId: string, repo: string): TopicView {
    const view = topic(nodeId, false)

    return { ...view, projectId: repo === 'acme/docs-site' ? 1 : 2, topic: { ...view.topic, repo } }
  }

  it('counts the topics of each project on that node, and nothing on another', () => {
    const here = overview([
      inProject('node_1', 'acme/docs-site'),
      inProject('node_1', 'acme/docs-site'),
      inProject('node_1', 'acme/ledger'),
      inProject('node_2', 'acme/payments-api'),
      // An ad-hoc topic has no repository and is not a project.
      topic('node_1', false),
    ])

    expect(projectsOn(here, 'node_1')).toEqual([
      { projectId: 1, project: 'acme/docs-site', topics: 2 },
      { projectId: 2, project: 'acme/ledger', topics: 1 },
    ])
  })

  it('has nothing to show for a machine without project topics', () => {
    expect(projectsOn(overview([topic('node_1', false)]), 'node_1')).toEqual([])
  })
})

describe('room', () => {
  it('renders each magnitude with its explicit binary suffix', () => {
    expect(room(0)).toBe('0B')
    expect(room(512)).toBe('512B')
    expect(room(2048)).toBe('2.0KiB')
    expect(room(5 * 1024 * 1024)).toBe('5.0MiB')
    expect(room(42 * 1024 * 1024 * 1024)).toBe('42GiB')
    expect(room(3 * 1024 ** 4)).toBe('3.0TiB')
  })
})
