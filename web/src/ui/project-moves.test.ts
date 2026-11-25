import { describe, expect, it } from 'vitest'

import type { NodeView, ProjectMove, Repository } from '../api/types.ts'
import { moveNotice, moveOf, moveVerdict, underHubNames } from './project-moves.ts'

const FROM = 'Oldco/build-runners'
const TO = 'newco/build-runners'

function node(id: string, name: string, connected: boolean): NodeView {
  return {
    id,
    name,
    displayName: '',
    platform: 'linux/amd64',
    version: 'v7.13.0',
    projectDir: '/srv/projects',
    home: '/home/op',
    sandboxLogRoot: '',
    sandboxDiagnosticsRoot: '',
    canCheckout: true,
    enrolledAt: '2026-09-01T12:00:00Z',
    lastSeenAt: '2026-09-23T12:00:00Z',
    connected,
  }
}

const nodes = [
  node('nod_a', 'mac-1', true),
  node('nod_m', 'mbp-m3', false),
  node('nod_h', 'hetzner-1', true),
]

function move(overrides: Partial<ProjectMove> = {}): ProjectMove {
  return {
    id: 1,
    projectId: 774120331,
    provider: 'github',
    instance: 'https://github.com',
    from: FROM,
    to: TO,
    upstreamId: 774120331,
    refused: false,
    detectedAt: '2026-09-23T12:00:00Z',
    nodes: [],
    ...overrides,
  }
}

const repository = (namespace: string, id: number): Repository => ({
  projectId: id,
  namespace,
  provider: 'github',
  instance: 'https://github.com',
  upstreamId: id,
  source: null,
  webUrl: `https://github.com/${namespace}`,
  defaultBranch: 'main',
  description: 'runners',
  activityAt: '2026-09-23T09:00:00Z',
  private: true,
})

describe('underHubNames', () => {
  it('lists a moved repository under the old name until the hub has moved it', () => {
    const listed = [repository(TO, 774120331), repository('Oldco/pix', 1)]

    expect(underHubNames(listed, [move()]).map((one) => one.namespace)).toEqual([FROM, 'Oldco/pix'])
    expect(underHubNames(listed, [move({ movedAt: '2026-09-23T12:01:00Z' })])).toBe(listed)
  })

  it('keeps a refused move beside the other repository under the new name', () => {
    const listed = [repository(TO, 774120331)]

    expect(underHubNames(listed, [move({ refused: true })]).map((one) => one.namespace)).toEqual([
      FROM,
    ])
  })
})

describe('moveOf', () => {
  it('finds a move by its local project ID, never its namespace', () => {
    const found = move()
    expect(moveOf([found], String(found.projectId))).toBe(found)
    expect(moveOf([found], TO)).toBeUndefined()
    expect(moveOf([found], 'Oldco/pix')).toBeUndefined()
  })
})

describe('moveNotice', () => {
  it('offers Move on a move the hub found', () => {
    expect(moveNotice(move(), nodes, false)).toEqual({
      severity: 'warning',
      title: `${FROM} moved to ${TO}`,
      steps: [],
      action: 'move',
    })
  })

  it('shows each part while Move runs, and no node that has no checkout', () => {
    const notice = moveNotice(
      move({
        movedAt: '2026-09-23T12:01:00Z',
        nodes: [
          { nodeId: 'nod_a', outcome: 'moved' },
          { nodeId: 'nod_m', outcome: '' },
          { nodeId: 'nod_h', outcome: 'absent' },
        ],
      }),
      [
        node('nod_a', 'mac-1', true),
        node('nod_m', 'mbp-m3', true),
        node('nod_h', 'hetzner-1', true),
      ],
      true,
    )

    expect(notice.action).toBe('moving')
    expect(notice.steps.map((step) => [step.who, step.what, step.state])).toEqual([
      ['hubd', 'rename', 'done'],
      ['mac-1', 'origin', 'done'],
      ['mbp-m3', 'origin', 'running'],
    ])
  })

  it('names the away node whose checkout still says the old name, and offers nothing', () => {
    const notice = moveNotice(
      move({
        movedAt: '2026-09-23T12:01:00Z',
        nodes: [
          { nodeId: 'nod_a', outcome: 'moved' },
          { nodeId: 'nod_m', outcome: '' },
        ],
      }),
      nodes,
      false,
    )

    expect(notice.title).toBe(`mbp-m3 origin still ${FROM}`)
    expect(notice.action).toBeUndefined()
    expect(notice.steps.map((step) => step.state)).toEqual(['done', 'done', 'offline'])
  })

  it('offers Move again when a connected node still owes its part', () => {
    const notice = moveNotice(
      move({ movedAt: '2026-09-23T12:01:00Z', nodes: [{ nodeId: 'nod_a', outcome: '' }] }),
      nodes,
      false,
    )

    expect(notice.action).toBe('move')
  })

  it('says a refused move is refused, with both ids, and offers asking again', () => {
    expect(moveNotice(move({ refused: true, targetUpstreamId: 902118554 }), nodes, false)).toEqual({
      severity: 'error',
      title: `Move refused: ${TO} is a different repository`,
      detail: 'github id 774120331 ≠ 902118554',
      steps: [],
      action: 'retry',
    })
  })
})

describe('kept and held moves', () => {
  it('names a node that left its checkout alone, and offers Move while it is connected', () => {
    const kept = move({
      movedAt: '2026-09-23T12:01:00Z',
      nodes: [
        { nodeId: 'nod_a', outcome: 'kept' },
        { nodeId: 'nod_h', outcome: 'moved' },
      ],
    })
    const notice = moveNotice(kept, nodes, false)

    expect(notice.title).toBe(`mac-1 origin still ${FROM}`)
    expect(notice.action).toBe('move')
    expect(notice.steps.map((step) => [step.who, step.state])).toEqual([
      ['hubd', 'done'],
      ['mac-1', 'kept'],
      ['hetzner-1', 'done'],
    ])
    expect(moveVerdict(kept, nodes, false)).toEqual({
      words: 'origin kept on mac-1',
      tone: 'waiting',
    })
  })

  it('offers nothing while the only node left to answer is away', () => {
    const notice = moveNotice(
      move({ movedAt: '2026-09-23T12:01:00Z', nodes: [{ nodeId: 'nod_m', outcome: 'kept' }] }),
      nodes,
      false,
    )

    expect(notice.title).toBe(`mbp-m3 origin still ${FROM}`)
    expect(notice.action).toBeUndefined()
  })

  it('refuses a move whose id a third project holds, and offers asking again', () => {
    expect(moveNotice(move({ refused: true, heldBy: 9 }), nodes, false)).toEqual({
      severity: 'error',
      title: 'Move refused: project 9 is the same repository',
      detail: 'github id 774120331',
      steps: [],
      action: 'retry',
    })
  })
})

describe('moveVerdict', () => {
  it('reads each state on the card', () => {
    expect(moveVerdict(move(), nodes, false)).toEqual({
      words: 'moved to newco',
      tone: 'waiting',
    })
    expect(moveVerdict(move(), nodes, true)).toEqual({
      words: 'moving to newco',
      tone: 'waiting',
    })
    expect(
      moveVerdict(
        move({ movedAt: '2026-09-23T12:01:00Z', nodes: [{ nodeId: 'nod_m', outcome: '' }] }),
        nodes,
        false,
      ),
    ).toEqual({ words: 'origin pending on mbp-m3', tone: 'waiting' })
    expect(moveVerdict(move({ refused: true, targetUpstreamId: 1 }), nodes, false)).toEqual({
      words: 'move refused',
      tone: 'bad',
    })
  })

  it('names the whole new name when the repository was renamed too', () => {
    expect(moveVerdict(move({ to: 'newco/runners' }), nodes, false).words).toBe(
      'moved to newco/runners',
    )
  })
})
