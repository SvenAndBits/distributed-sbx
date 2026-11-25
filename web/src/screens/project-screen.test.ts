import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { createClient } from '../api/client.ts'

import type { SandboxCapability } from '../api/protocol.ts'
import type { ProjectCredentialStatus, SandboxProbe } from '../api/types.ts'
import {
  checkoutOf,
  denialKey,
  ProjectScreen,
  sandboxVerdict,
  tokenCan,
  tokenExpiry,
  tokenValidity,
} from './project-screen.tsx'

it('includes the cache section even without sandbox topics or sandbox-capable nodes', () => {
  const markup = renderToStaticMarkup(
    createElement(ProjectScreen, {
      repo: '42',
      repositories: [],
      icons: [],
      api: createClient('https://hub.example'),
      onIcons: () => {},
      nodes: [],
      overview: {
        browserRequests: [],
        topics: [],
        unreachable: [],
        ending: [],
        nodeNotices: {},
      },
      onBack: () => {},
      onTopic: () => {},
      moves: [],
      moving: [],
      onMove: () => {},
      onRetry: () => {},
      onConfiguration: () => {},
    }),
  )
  expect(markup).toContain('aria-label="Docker cache"')
})

const probe = (over: Partial<Exclude<SandboxProbe, { failure: unknown }>> = {}): SandboxProbe => ({
  capable: true,
  eligible: true,
  dir: '/home/op/projects/payments-api',
  integrations: { profiles: {}, registries: [], secrets: [] },
  registryHosts: [],
  // This verdict fixture does not model registry discovery.
  registryDiscovery: null,
  ...over,
})

const health = (over: Partial<SandboxCapability> = {}): SandboxCapability => ({
  supported: true,
  healthy: true,
  reason: '',
  ...over,
})

const token = (over: Partial<ProjectCredentialStatus> = {}): ProjectCredentialStatus => ({
  present: true,
  projectId: 1,
  repo: 'acme/payments-api',
  login: 'the-operator',
  last4: 'this',
  kind: 'fine-grained',
  read: true,
  write: true,
  pr: true,
  expiry: '',
  valid: true,
  updatedAt: '2026-08-12T09:00:00Z',
  ...over,
})

/** A moment `days` from now, on the wire's format. */
const inDays = (days: number) => new Date(Date.now() + days * 86_400_000).toISOString()

describe('sandboxVerdict', () => {
  it('says a node nobody asked was not asked', () => {
    expect(sandboxVerdict(undefined, health())).toEqual({ word: 'not asked', tone: 'plain' })
  })

  it('reports the probe failure ahead of everything else', () => {
    // Every other field is the shape of a ready node; the failure still wins,
    // because nothing behind it was actually looked at.
    expect(
      sandboxVerdict(
        { failure: { stage: 'capability', error: 'the runtime is not installed' } },
        health(),
      ),
    ).toEqual({ word: 'the runtime is not installed', tone: 'bad' })
  })

  it("uses the node's own words for a build that could sandbox and does not", () => {
    expect(
      sandboxVerdict(probe({ capable: false }), health({ reason: 'no sandbox runtime' })),
    ).toEqual({ word: 'no sandbox runtime', tone: 'plain' })
  })

  it('keeps the reason for a build with no sandbox support, which is the fixable one', () => {
    // The commonest answer in the fleet, and the one an operator can act on:
    // installing the sandbox-capable package. Collapsing it to "unsupported"
    // would read as a machine that can never sandbox.
    expect(
      sandboxVerdict(
        probe({ capable: false }),
        health({ supported: false, reason: 'this build has no sandbox support' }),
      ),
    ).toEqual({ word: 'this build has no sandbox support', tone: 'plain' })
  })

  it('says unsupported only when the node gave no reason at all', () => {
    expect(sandboxVerdict(probe({ capable: false }), health({ supported: false }))).toEqual({
      word: 'unsupported',
      tone: 'plain',
    })
    expect(sandboxVerdict(probe({ capable: false }), undefined)).toEqual({
      word: 'unsupported',
      tone: 'plain',
    })
  })

  it('does not infer checkout readiness from hub configuration alone', () => {
    expect(sandboxVerdict(probe({ dir: '', eligible: true }), health())).toEqual({
      word: 'unknown until checked out',
      tone: 'plain',
    })
    expect(sandboxVerdict(probe({ dir: '', eligible: false }), health())).toEqual({
      word: 'unknown until checked out',
      tone: 'plain',
    })
  })

  it('says a project without configuration is not configured', () => {
    expect(sandboxVerdict(probe({ eligible: false }), health())).toEqual({
      word: 'not configured',
      tone: 'plain',
    })
  })

  it('reports an unhealthy machine only once the project would have qualified', () => {
    expect(sandboxVerdict(probe(), health({ healthy: false, reason: 'no space left' }))).toEqual({
      word: 'no space left',
      tone: 'bad',
    })
  })

  it('says ready when the project and the machine both answer yes', () => {
    expect(sandboxVerdict(probe(), health())).toEqual({ word: 'ready', tone: 'good' })
  })

  it('says ready for a node that reported no health at all', () => {
    // Absent health is not unhealthy: the probe is the answer about this
    // project, and there is nothing to contradict it.
    expect(sandboxVerdict(probe(), undefined)).toEqual({ word: 'ready', tone: 'good' })
  })
})

describe('checkoutOf', () => {
  it('names the directory, the absence of one, and the unaskable node', () => {
    expect(checkoutOf(probe())).toBe('/home/op/projects/payments-api')
    expect(checkoutOf(probe({ dir: '' }))).toBe('not checked out')
    expect(checkoutOf(undefined)).toBe('not asked')
    expect(checkoutOf({ failure: { stage: 'clone', error: 'gh is missing' } })).toBe('—')
  })
})

describe('tokenCan', () => {
  it('lists what the token can be spent on', () => {
    expect(tokenCan(token())).toBe('read, write, open pull requests')
    expect(tokenCan(token({ write: false, pr: false }))).toBe('read')
    expect(tokenCan(token({ read: false, write: false, pr: false }))).toBe('nothing')
  })

  it('has nothing to say about a repository with no token', () => {
    expect(tokenCan(token({ present: false }))).toBe('—')
    expect(tokenCan(undefined)).toBe('—')
  })
})

describe('tokenExpiry', () => {
  it('calls a token GitHub gave no expiry for one that never stops', () => {
    expect(tokenExpiry(token())).toEqual({ word: 'never', wrong: false })
  })

  it('is wrong within a fortnight and right beyond it', () => {
    expect(tokenExpiry(token({ expiry: inDays(6) })).wrong).toBe(true)
    expect(tokenExpiry(token({ expiry: inDays(40) })).wrong).toBe(false)
    // Already gone counts as wrong, which is the point of the column.
    expect(tokenExpiry(token({ expiry: inDays(-1) })).wrong).toBe(true)
  })
})

describe('tokenValidity', () => {
  it('says nothing before the hub has answered', () => {
    expect(tokenValidity(undefined)).toBeUndefined()
  })

  it('ranks absence, refusal, nearness and health', () => {
    expect(tokenValidity(token({ present: false }))).toBe('none')
    expect(tokenValidity(token({ valid: false }))).toBe('invalid')
    expect(tokenValidity(token({ expiry: inDays(3) }))).toBe('expiring')
    expect(tokenValidity(token({ expiry: inDays(90) }))).toBe('valid')
  })

  it('calls a rejected token invalid however far off its expiry is', () => {
    expect(tokenValidity(token({ valid: false, expiry: inDays(300) }))).toBe('invalid')
  })
})

describe('denialKey', () => {
  const denial = () => ({
    direction: 'egress',
    protocol: 'tcp',
    peerKind: 'address',
    peer: '203.0.113.4',
    port: '443',
    hostname: 'registry.npmjs.org',
    packets: 12,
    topics: 2,
    firstSeen: '2026-09-01T00:00:00Z',
    lastSeen: '2026-09-01T00:00:00Z',
  })

  it('is keyed by the whole tuple, not by the destination it prints', () => {
    // Two rows can render the same `host:port` and be different denials.
    const one = denial()
    const two = { ...denial(), direction: 'ingress' }
    expect(denialKey(one)).not.toBe(denialKey(two))
    expect(denialKey(one)).toBe('egress:tcp:address:203.0.113.4:443:registry.npmjs.org')
  })
})
