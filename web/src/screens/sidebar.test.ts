import { describe, expect, it } from 'vitest'
import type { TopicView } from '../api/types.ts'
import {
  deletionConsequence,
  environmentNote,
  showsConfigChanged,
  showsDenials,
} from './sidebar.tsx'

describe('when the config changed badge shows', () => {
  it('stays off for an unprepared topic with no recorded environment or configuration changes', () => {
    expect(
      showsConfigChanged({
        recorded: false,
        changed: false,
        buildKnown: false,
        buildChanged: false,
        runtimeChanged: false,
      }),
    ).toBe(false)
  })
  it('shows unknown historical build state even without runtime changes', () => {
    expect(
      showsConfigChanged({
        recorded: true,
        changed: false,
        buildKnown: false,
        buildChanged: false,
        runtimeChanged: false,
      }),
    ).toBe(true)
  })
  it('shows on recorded drift', () => {
    expect(
      showsConfigChanged({
        recorded: true,
        changed: true,
        buildKnown: true,
        buildChanged: false,
        runtimeChanged: true,
      }),
    ).toBe(true)
  })

  it('stays off while the built config still matches', () => {
    expect(
      showsConfigChanged({
        recorded: true,
        changed: false,
        buildKnown: true,
        buildChanged: false,
        runtimeChanged: false,
      }),
    ).toBe(false)
  })

  it('shows until a topic built before provenance gets a new baseline', () => {
    expect(
      showsConfigChanged({
        recorded: false,
        changed: true,
        buildKnown: false,
        buildChanged: false,
        runtimeChanged: true,
      }),
    ).toBe(true)
  })

  it('stays off while no answer has arrived', () => {
    expect(showsConfigChanged(undefined)).toBe(false)
  })
})

describe('what a fleet row says about its topic’s environment', () => {
  const row = (lifecycle?: TopicView['lifecycle']): TopicView => ({
    nodeId: 'nod_1',
    nodeName: 'the-machine',
    topic: {
      id: 'top_1',
      name: 'sandboxed work',
      repo: 'acme/widgets',
      dir: '/srv/work',
      createdAt: '',
    },
    archived: false,
    stopped: false,
    ...(lifecycle ? { lifecycle } : {}),
  })

  const operating = (
    kind: 'prepare' | 'restart' | 'recreate',
    status: 'accepted' | 'running' | 'succeeded' | 'failed',
  ) => ({
    state: 'preparing' as const,
    generation: 1,
    revision: 3,
    operation: { id: 'opn_1', kind, status },
  })

  it('names a stopped environment', () => {
    // The row asks this only when no operation is running and the environment
    // has not failed: the variant it wears for either says much more than a
    // word could.
    expect(environmentNote(row({ ...operating('restart', 'succeeded'), state: 'stopped' }))).toBe(
      'stopped',
    )
  })

  it('says nothing about a ready environment, or about a topic with no record', () => {
    // Ready is the ordinary case: a row that announced it would say it about
    // almost every topic on the page.
    expect(
      environmentNote(row({ ...operating('prepare', 'succeeded'), state: 'ready' })),
    ).toBeUndefined()
    // Absence is not a state — an ad-hoc topic, or one from before durable
    // lifecycle, and a row does not invent one.
    expect(environmentNote(row())).toBeUndefined()
  })
})

describe('what Delete says it is about to do', () => {
  function topic(over: Partial<TopicView> = {}): TopicView {
    return {
      nodeId: 'nod_1',
      nodeName: 'the-machine',
      topic: {
        id: 'top_1',
        name: 'sandboxed work',
        repo: 'acme/widgets',
        dir: '/srv/work',
        createdAt: '',
      },
      archived: false,
      stopped: false,
      ...over,
    }
  }

  it('names the sandbox and snapshot consequence briefly (SBX-16.8)', () => {
    const said = deletionConsequence(topic())
    expect(said).toBe('Deletes the sandbox, its snapshots and all Docker data, including volumes.')
  })

  it('says how away cleanup retries', () => {
    const said = deletionConsequence(topic({ nodeAway: true }))

    expect(said).toContain('Node offline; cleanup retries for one week.')
  })
})

describe('when the denials badge shows', () => {
  function denied(over: Partial<TopicView> = {}): TopicView {
    return {
      nodeId: 'nod_1',
      nodeName: 'the-machine',
      topic: {
        id: 'top_1',
        name: 'sandboxed work',
        repo: 'acme/widgets',
        dir: '/srv/work',
        createdAt: '',
      },
      archived: false,
      stopped: false,
      ...over,
    }
  }

  it('shows for a topic with any stored denials at all', () => {
    expect(showsDenials(denied({ denials: 2 }))).toBe(true)
  })

  it('stays off with none stored', () => {
    expect(showsDenials(denied())).toBe(false)
  })

  it('shows while the node is away — the hub stores the denials, not the node', () => {
    expect(showsDenials(denied({ denials: 1, nodeAway: true }))).toBe(true)
  })
})
