import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'

import { createClient } from '../api/client.ts'
import {
  isTopicLifecycle,
  type SandboxDockerObservation,
  type SandboxStorageObservation,
  type TopicLifecycle,
  type TopicProcess,
  type TopicSandboxStorage,
} from '../api/protocol.ts'
import type { TopicDenial } from '../api/types.ts'
import { chooseFormats } from '../ui/format.ts'
import {
  bytes,
  DENIAL_ATTENTION_MS,
  denialsRecent,
  elapsed,
  networkState,
  reordered,
  sandboxDetail,
  sandboxStatus,
  sortProcesses,
  TopicDashboard,
  visibleProcesses,
} from './topic-dashboard.tsx'

it('offers the relay on either host OS', () => {
  for (const platform of ['linux/amd64', 'darwin/arm64']) {
    const markup = renderToStaticMarkup(
      createElement(TopicDashboard, {
        api: createClient('https://hub.example'),
        platform,
        nodeNoticeCount: 0,
        focus: undefined,
        view: {
          nodeId: 'node_1',
          nodeName: 'node',
          topic: {
            id: 'tpc_1',
            name: 'topic',
            repo: 'acme/project',
            dir: '/project',
            createdAt: '2026-09-08T00:00:00Z',
          },
          archived: false,
          stopped: false,
        },
        actions: null,
        links: { project: () => {}, nodes: () => {} },
        onChange: async () => {},
      }),
    )
    expect(markup).toContain('Loading relay settings...')
  }
})

describe('what the status card says an operation went ahead despite', () => {
  const warned = (warnings?: string[]): TopicLifecycle => {
    const lifecycle: TopicLifecycle = {
      topicId: 'tpc_1',
      state: 'ready',
      generation: 1,
      revision: 4,
      profile: {},
      operation: {
        id: 'opn_1',
        kind: 'prepare',
        status: 'succeeded',
        generation: 1,
        ...(warnings ? { warnings } : {}),
      },
    }
    if (!isTopicLifecycle(lifecycle)) throw new Error('the snapshot is malformed')

    return lifecycle
  }

  // A warning is not a failure: the environment is still what the state says.
  it('leaves the card’s state alone', () => {
    expect(sandboxStatus(warned(['something was withheld']), false, '', false).state).toBe('ready')
  })
})

/** A durable record in the given state, with an optional running operation. */
function recordedAt(
  state: TopicLifecycle['state'],
  operation?: TopicLifecycle['operation'],
): TopicLifecycle {
  const lifecycle: TopicLifecycle = {
    topicId: 'tpc_1',
    state,
    generation: 1,
    revision: 7,
    profile: {},
    ...(operation ? { operation } : {}),
  }
  if (!isTopicLifecycle(lifecycle)) throw new Error('the snapshot is malformed')

  return lifecycle
}

describe('selected-topic dashboard state', () => {
  it('keeps node-away distinct from a failed preparation', () => {
    expect(sandboxStatus(undefined, true, '', true)).toEqual({
      state: 'away',
      label: 'Node away',
      detail: 'Current Sandbox state is unavailable until the node reconnects.',
    })
    expect(
      sandboxStatus(
        recordedAt('failed', {
          id: 'opn_1',
          kind: 'prepare',
          status: 'failed',
          generation: 1,
          failure: {
            category: 'infrastructure',
            code: 'preparation_failed',
            message: 'guest did not boot',
            retryable: false,
            at: '2026-08-22T10:00:00Z',
            generation: 1,
          },
        }),
        false,
        '',
        false,
      ),
    ).toMatchObject({ state: 'failed', detail: 'guest did not boot' })
  })

  it('keeps the durable facts an away node cannot refresh, and says they are last', () => {
    // SBX-16.6: the record survives being unreachable, so the card keeps
    // reading it — marked as the hub's last, never as current, and with no
    // fallback to anything the node once said.
    expect(sandboxStatus(recordedAt('ready'), false, '', true)).toEqual({
      state: 'away',
      label: 'Ready · node away',
      detail:
        'The hub’s last durable record. Live state and operation output are unavailable until the node reconnects.',
    })
    expect(sandboxStatus(recordedAt('stopped'), false, '', true).label).toBe('Stopped · node away')
  })

  it('reads the hub’s durable record without inventing a lifecycle', () => {
    expect(sandboxStatus(undefined, true, '', false).state).toBe('loading')
    expect(sandboxStatus(undefined, false, '', false)).toEqual({
      state: 'error',
      label: 'Unavailable',
      detail: 'The hub has no lifecycle record for this topic.',
    })
    expect(sandboxStatus(undefined, false, 'the hub refused', false).state).toBe('error')
    expect(sandboxStatus(recordedAt('ready'), false, '', false).state).toBe('ready')
    expect(sandboxStatus(recordedAt('ready'), false, '', false, true)).toMatchObject({
      state: 'ready',
      label: 'Ready · network changes pending',
    })
    expect(sandboxStatus(recordedAt('stopped'), false, '', false).state).toBe('stopped')
    expect(
      sandboxStatus(
        recordedAt('preparing', {
          id: 'opn_1',
          kind: 'prepare',
          status: 'running',
          generation: 1,
          phase: 'setup 2/5: pnpm install',
        }),
        false,
        '',
        false,
      ),
    ).toMatchObject({ state: 'preparing', detail: 'running setup · setup 2/5: pnpm install' })
  })
})

describe('denied destination action availability', () => {
  const denial = (over: Partial<TopicDenial> = {}): TopicDenial => ({
    direction: 'egress',
    protocol: 'tcp',
    peerKind: 'domain',
    peer: 'api.example.test',
    port: '443',
    hostname: 'api.example.test',
    count: 1,
    firstSeen: '2026-08-22T10:00:00Z',
    lastSeen: '2026-08-22T10:00:00Z',
    state: 'denied',
    ...over,
  })

  it('keeps every network loading and result state explicit', () => {
    const one = denial()
    const saturation = { count: 2, lastSeen: one.lastSeen }
    expect(networkState(undefined, undefined, '')).toBe('loading')
    expect(networkState([], undefined, '')).toBe('empty')
    expect(networkState([], undefined, 'hub refused')).toBe('error')
    expect(networkState([one], undefined, '')).toBe('populated')
    expect(networkState([one], saturation, '')).toBe('saturation')
  })

  describe('what the dashboard keeps noticing', () => {
    const now = Date.parse('2026-08-22T10:00:00Z')

    it('notices a denial inside the window and not one before it', () => {
      const justInside = denial({
        lastSeen: new Date(now - DENIAL_ATTENTION_MS + 1000).toISOString(),
      })
      const justOutside = denial({ lastSeen: new Date(now - DENIAL_ATTENTION_MS).toISOString() })
      expect(denialsRecent([justInside], now)).toBe(true)
      expect(denialsRecent([justOutside], now)).toBe(false)
      expect(denialsRecent([], now)).toBe(false)
    })

    it('does not count a rule that is already written', () => {
      const pending = denial({
        state: 'pending-restart',
        lastSeen: new Date(now - 1000).toISOString(),
      })
      expect(denialsRecent([pending], now)).toBe(false)
    })

    it('notices a denied-again row, which is the denial itself happening again', () => {
      const again = denial({
        state: 'denied-again',
        lastSeen: new Date(now - 1000).toISOString(),
      })
      expect(denialsRecent([again], now)).toBe(true)
    })
  })
})

describe('the numbers in a process row', () => {
  // The separators these sizes are written with, whatever the runner's locale.
  beforeEach(() => {
    chooseFormats({ date: 'system', time: 'system', number: 'comma-dot' })
  })
  afterEach(() => {
    chooseFormats({ date: 'system', time: 'system', number: 'system' })
  })

  it('reads bytes in the unit the size belongs in', () => {
    // Whole numbers below a kibibyte and at ten of any unit or more, one
    // decimal in between: three figures wherever three fit, so a column of
    // them is the same width and is read down rather than across.
    expect(bytes(0)).toBe('0 B')
    expect(bytes(512)).toBe('512 B')
    expect(bytes(1024)).toBe('1.0 KiB')
    expect(bytes(1536)).toBe('1.5 KiB')
    expect(bytes(48 * 1024 * 1024)).toBe('48 MiB')
    expect(bytes(1024 * 1024 * 1024)).toBe('1.0 GiB')
    expect(bytes(30 * 1024 * 1024 * 1024)).toBe('30 GiB')
    // The ladder stops rather than inventing a unit past it.
    expect(bytes(5 * 1024 ** 5)).toBe('5,120 TiB')
  })

  it('says how long in the two largest units it needs', () => {
    expect(elapsed(0)).toBe('0m 0s')
    expect(elapsed(45)).toBe('0m 45s')
    expect(elapsed(3_599)).toBe('59m 59s')
    expect(elapsed(3_600)).toBe('1h 0m')
    expect(elapsed(86_399)).toBe('23h 59m')
    expect(elapsed(86_400)).toBe('1d 0h')
    expect(elapsed(200_000)).toBe('2d 7h')
    // A clock that went backwards between two samples is not a negative age.
    expect(elapsed(-5)).toBe('0m 0s')
  })
})

describe('the order of the process table', () => {
  const process = (pid: number, fields: Partial<TopicProcess> = {}): TopicProcess => ({
    pid,
    ppid: 1,
    cpu: 0,
    resident: 0,
    elapsed: 0,
    command: '',
    ...fields,
  })
  const pids = (rows: TopicProcess[]) => rows.map((row) => row.pid)

  it('hides only exactly idle kernel workers, preserving idle user processes and active workers', () => {
    const rows = [
      process(1, { command: '[kworker/0:0]' }),
      process(2, { command: '[kworker/u8:1-events]' }),
      process(3, { command: '[kworker/0:2]', cpu: 0.001 }),
      process(4, { command: 'kworker/user-program' }),
      process(5, { command: 'bash' }),
      process(6, { command: '[ksoftirqd/0]' }),
    ]
    expect(pids(visibleProcesses(rows))).toEqual([3, 4, 5, 6])
    expect(rows).toHaveLength(6)
  })

  it('starts busiest first', () => {
    const rows = [process(1, { cpu: 1 }), process(2, { cpu: 9 }), process(3, { cpu: 4 })]
    expect(pids(sortProcesses(rows, { column: 'cpu', descending: true }))).toEqual([2, 3, 1])
  })

  it('holds idle rows still by pid, whichever way the sort goes', () => {
    // Every cpu at zero, every snapshot: a table that reshuffled on ties would
    // jump every two seconds for no reason.
    const rows = [process(30), process(10), process(20)]
    expect(pids(sortProcesses(rows, { column: 'cpu', descending: true }))).toEqual([10, 20, 30])
    expect(pids(sortProcesses(rows, { column: 'resident', descending: false }))).toEqual([
      10, 20, 30,
    ])
  })

  it('sorts the command column by what the row shows', () => {
    const rows = [process(1, { command: 'node' }), process(2, { command: 'bash' })]
    expect(pids(sortProcesses(rows, { column: 'command', descending: true }))).toEqual([1, 2])
    expect(pids(sortProcesses(rows, { column: 'command', descending: false }))).toEqual([2, 1])
  })

  it('a header click turns the sorted column round and starts another its natural way', () => {
    expect(reordered({ column: 'cpu', descending: true }, 'cpu')).toEqual({
      column: 'cpu',
      descending: false,
    })
    // A number is read biggest first; a name is read in alphabetical order.
    expect(reordered({ column: 'cpu', descending: true }, 'resident')).toEqual({
      column: 'resident',
      descending: true,
    })
    expect(reordered({ column: 'cpu', descending: true }, 'command')).toEqual({
      column: 'command',
      descending: false,
    })
  })
})

describe('what the status card reports for the cards around it', () => {
  const GIB = 1024 ** 3
  const capacities = { rootBytes: 8 * GIB, workingBytes: 32 * GIB, volumeBytes: 8 * GIB }
  const report: TopicSandboxStorage = {
    topicId: 'tpc_1',
    revision: 4,
    desired: { enabled: true, capacities },
    applied: { enabled: true, capacities },
    restartRequired: false,
    stale: false,
    workingIdentity: 'working',
    volumeIdentity: 'volumes',
    volumeIncarnation: 1,
  }
  const engine: SandboxDockerObservation = {
    applied: report.desired,
    health: 'ready',
    at: '2026-09-16T08:00:00Z',
  }
  const observation: SandboxStorageObservation = {
    at: new Date(Date.now() - 14 * 60_000).toISOString(),
    root: { identity: 'root' },
    working: { identity: 'working' },
    volumes: { identity: 'volumes' },
    docker: engine,
  }
  it('says what the environment is running, and nothing until it has read it', () => {
    expect(sandboxDetail(report, observation)).toBe('Docker on · storage read 14m')
    expect(sandboxDetail({ ...report, desired: { enabled: false, capacities } }, undefined)).toBe(
      'Docker off · no storage reading',
    )
    expect(sandboxDetail(undefined, undefined)).toBeUndefined()
  })
})

describe('the image version a topic is pinned to', () => {
  it('is a row on the topic’s details', () => {
    const screen = () =>
      renderToStaticMarkup(
        createElement(TopicDashboard, {
          api: createClient('https://hub.example'),
          platform: 'linux/amd64',
          nodeNoticeCount: 0,
          focus: undefined,
          view: {
            nodeId: 'node_1',
            nodeName: 'node',
            topic: {
              id: 'tpc_1',
              name: 'topic',
              repo: 'acme/project',
              dir: '/project',
              createdAt: '2026-09-08T00:00:00Z',
            },
            archived: false,
            stopped: false,
          },
          actions: null,
          links: { project: () => {}, nodes: () => {} },
          onChange: async () => {},
        }),
      )
    expect(screen()).toContain('>image</dt>')
  })
})

describe('the header’s lifecycle button', () => {
  const screen = (fields: { stopped?: boolean; archived?: boolean; state?: 'ready' | 'stopped' }) =>
    renderToStaticMarkup(
      createElement(TopicDashboard, {
        api: createClient('https://hub.example'),
        platform: 'linux/amd64',
        nodeNoticeCount: 0,
        focus: undefined,
        view: {
          nodeId: 'node_1',
          nodeName: 'node',
          topic: {
            id: 'tpc_1',
            name: 'topic',
            repo: 'acme/project',
            dir: '/project',
            createdAt: '2026-09-08T00:00:00Z',
          },
          archived: fields.archived ?? false,
          stopped: fields.stopped ?? false,
          lifecycle: { state: fields.state ?? 'ready', generation: 1, revision: 2 },
        },
        actions: null,
        links: { project: () => {}, nodes: () => {} },
        onChange: async () => {},
      }),
    )

  it('is Restart on a running topic', () => {
    const markup = screen({})
    expect(markup).toContain('Restart</button>')
    expect(markup).not.toContain('Start</button>')
  })

  it('is Start on a topic the operator stopped', () => {
    const markup = screen({ stopped: true, state: 'stopped' })
    expect(markup).toContain('Start</button>')
    expect(markup).not.toContain('Restart</button>')
  })

  it('is the same Start on a topic stopped by idling', () => {
    const markup = screen({ state: 'stopped' })
    expect(markup).toContain('Start</button>')
    expect(markup).not.toContain('Restart</button>')
  })

  it('is neither Restart nor Start on an archived topic, whose suspend has settled or not', () => {
    for (const state of ['ready', 'stopped'] as const) {
      const markup = screen({ archived: true, state })
      expect(markup).not.toContain('Restart</button>')
      expect(markup).not.toContain('Start</button>')
    }
  })
})
