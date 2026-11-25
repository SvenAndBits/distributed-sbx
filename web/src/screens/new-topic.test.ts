import { describe, expect, it } from 'vitest'

import type { NodeView } from '../api/types.ts'
import {
  ADHOC,
  imageOptions,
  nodeAbsence,
  nodeUnusable,
  type Probe,
  sandboxOffer,
} from './new-topic.tsx'

/** A reachable node that can take a project, unless a test says otherwise. */
function node(over: Partial<NodeView> = {}): NodeView {
  return {
    id: 'nod_1',
    name: 'MS-A1',
    displayName: '',
    connected: true,
    home: '/home/op',
    projectDir: '/home/op/projects',
    canCheckout: true,
    ...over,
  } as NodeView
}

/** A probe that answered, with everything in order unless a test says otherwise. */
function answered(over: Partial<Extract<Probe, { state: 'answered' }>> = {}): Probe {
  return {
    state: 'answered',
    dir: '/work/project',
    capable: true,
    eligible: true,
    reason: '',
    dockerfile: '',
    build: { available: true },
    integrations: { profiles: null, registries: null, secrets: null },
    registryHosts: null,
    registryDiscovery: { mode: 'image', diagnostics: [] },
    ...over,
  }
}

describe('whether Sandbox is on offer, and why not', () => {
  it('offers ad-hoc Sandbox only on connected healthy sandbox-capable nodes, without a probe', () => {
    for (const connected of [false, true]) {
      for (const supported of [false, true]) {
        for (const healthy of [false, true]) {
          const candidate = node({
            connected,
            health: { sandbox: { supported, healthy, reason: '' } } as NodeView['health'],
          })
          expect(sandboxOffer(ADHOC, candidate, undefined).available).toBe(
            connected && supported && healthy,
          )
        }
      }
    }
  })

  it('offers it when the node can and the project opts in, with nothing to say', () => {
    expect(sandboxOffer('acme/widgets', node(), answered())).toEqual({ available: true })
  })

  it('says why not in two words, and only a real reason gets details', () => {
    // No capability report, no node, still asking.
    expect(sandboxOffer(ADHOC, node(), undefined)).toEqual({
      available: false,
      note: 'not on this node',
    })
    expect(sandboxOffer('acme/widgets', undefined, undefined)).toEqual({
      available: false,
      note: 'needs a node',
    })
    expect(sandboxOffer('acme/widgets', node(), { state: 'probing' })).toEqual({
      available: false,
      note: 'checking…',
    })
  })

  it('reports a project that is not set up', () => {
    const offer = sandboxOffer('acme/widgets', node(), answered({ eligible: false }))
    expect(offer.available).toBe(false)
    expect(offer.note).toBe('not set up')
    expect(offer.wrong).toBeUndefined()
    expect(offer.details).toBeUndefined()
  })

  it('shows the parser’s own message for a config it could not read', () => {
    const offer = sandboxOffer('acme/widgets', node(), {
      state: 'failed',
      stage: 'config read or parse',
      error:
        'sandbox config: .distributed/sandbox.yaml: harnesses[0]: "codex" is not a harness this release ships',
    })
    expect(offer).toMatchObject({ available: false, note: 'config error', wrong: true })
    expect(offer.details?.code).toContain('"codex" is not a harness')
    expect(offer.details?.title).toBe('Sandbox configuration error')
  })

  it('names the node and its own reason when the node cannot sandbox', () => {
    const offer = sandboxOffer(
      'acme/widgets',
      node(),
      answered({ capable: false, reason: 'this build has no sandbox support' }),
    )
    expect(offer).toMatchObject({ available: false, note: 'not on this node' })
    expect(offer.details?.title).toBe('MS-A1 cannot run sandboxes')
    expect(offer.details?.code).toBe('this build has no sandbox support')
  })

  it('withholds Sandbox from a node that cannot build the project’s Dockerfile', () => {
    const offer = sandboxOffer(
      'acme/widgets',
      node(),
      answered({
        dockerfile: 'Dockerfile',
        build: { available: false, reason: 'docker is not on this node’s PATH' },
      }),
    )
    expect(offer).toMatchObject({ available: false, note: 'not on this node' })
    expect(offer.details?.code).toBe('docker is not on this node’s PATH')
    // Not building: this node's builder is not what the topic needs.
    expect(sandboxOffer('acme/widgets', node(), answered({ build: { available: false } }))).toEqual(
      { available: true },
    )
  })

  it('leaves a failed clone to the dialog: the card only says it was not checked', () => {
    expect(
      sandboxOffer('acme/widgets', node(), {
        state: 'failed',
        stage: 'checkout clone',
        error: 'gh: repository not found',
      }),
    ).toEqual({ available: false, note: 'not checked', wrong: true })
  })
})

describe('which nodes can take the topic', () => {
  it('lists every machine and says which cannot, in two words', () => {
    expect(nodeAbsence(node(), 'acme/widgets')).toBeUndefined()
    expect(nodeAbsence(node({ connected: false }), 'acme/widgets')).toBe('unreachable')
    expect(nodeAbsence(node({ canCheckout: false }), 'acme/widgets')).toBe('no gh')
    expect(nodeAbsence(node({ projectDir: '' }), 'acme/widgets')).toBe('no project dir')
    expect(
      nodeAbsence(node({ canCheckout: false, canCheckoutGitlab: true }), '7', 'gitlab'),
    ).toBeUndefined()
    expect(nodeAbsence(node({ canCheckout: true, canCheckoutGitlab: false }), '7', 'gitlab')).toBe(
      'no glab',
    )
  })

  it('asks nothing of a node for a topic about nothing', () => {
    expect(nodeAbsence(node({ canCheckout: false, projectDir: '' }), ADHOC)).toBeUndefined()
    expect(nodeAbsence(node({ connected: false }), ADHOC)).toBe('unreachable')
  })

  it('calls a node that cannot run sandboxes unusable for every topic', () => {
    const incapable = node({
      health: { sandbox: { supported: false, healthy: false, reason: 'no sandbox support' } },
    } as Partial<NodeView>)
    expect(nodeUnusable(incapable)).toBe('no sandbox')
    expect(nodeAbsence(incapable, 'acme/widgets')).toBe('no sandbox')
    expect(nodeAbsence(incapable, ADHOC)).toBe('no sandbox')
    expect(nodeUnusable(node({ connected: false }))).toBe('unreachable')
    // No health answer yet is not evidence of a fault.
    expect(nodeUnusable(node())).toBeUndefined()
  })
})

describe('the image versions a new sandboxed topic can be pinned to', () => {
  it('offers the current version first, by the version it resolves to', () => {
    expect(imageOptions({ current: '2.1.0', versions: ['2.2.0', '2.1.0', '2.0.0'] })).toEqual([
      { value: '2.1.0', label: 'Current (2.1.0)' },
      { value: '2.2.0', label: '2.2.0' },
      { value: '2.0.0', label: '2.0.0' },
    ])
  })
})
