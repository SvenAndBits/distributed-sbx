import { describe, expect, it } from 'vitest'

import type {
  NodeView,
  Overview,
  ProjectCredentialStatus,
  ProjectFavorite,
  Repository,
  TopicView,
} from '../api/types.ts'
import {
  favoriteGroups,
  knownRepositories,
  projectOrigin,
  projectsForTopic,
  projectVerdict,
  sandboxAvailable,
  withFavorite,
  withoutFavorite,
} from './projects.ts'

const projectId = (namespace: string) =>
  [...namespace].reduce((id, char) => id * 31 + char.charCodeAt(0), 0) % 1_000_000_007
const repository = (namespace: string, id = projectId(namespace)): Repository => ({
  projectId: id,
  namespace,
  provider: 'github',
  instance: 'https://github.com',
  upstreamId: id,
  source: null,
  webUrl: `https://github.com/${namespace}`,
  defaultBranch: 'main',
  description: '',
  activityAt: null,
  private: false,
})

const starred = (...repos: string[]): ProjectFavorite[] =>
  repos.map((repo) => ({ projectId: projectId(repo), createdAt: '2026-05-01T00:00:00Z' }))

/** Topics as the overview carries them: a repository, and whether it wants you. */
const overview = (...topics: { repo: string; archived?: boolean }[]): Overview =>
  ({
    unreachable: [],
    browserRequests: [],
    ending: [],
    nodeNotices: {},
    topics: topics.map(
      (topic, index) =>
        ({
          projectId: projectId(topic.repo),
          topic: { id: String(index), repo: topic.repo },
          archived: topic.archived ?? false,
        }) as TopicView,
    ),
  }) as Overview

const node = (
  id: string,
  {
    connected = true,
    canCheckout = true,
    sandbox,
  }: {
    connected?: boolean
    canCheckout?: boolean
    sandbox?: { supported: boolean; healthy: boolean; reason: string }
  } = {},
): NodeView =>
  ({
    id,
    connected,
    canCheckout,
    health: sandbox === undefined ? undefined : { sandbox },
  }) as NodeView

const token = (fields: Partial<ProjectCredentialStatus>): ProjectCredentialStatus =>
  ({
    present: true,
    repo: 'a/one',
    login: 'the-operator',
    last4: 'abcd',
    kind: 'fine-grained',
    read: true,
    write: true,
    pr: true,
    expiry: '',
    valid: true,
    updatedAt: '',
    ...fields,
  }) as ProjectCredentialStatus

describe('favoriteGroups', () => {
  it('retains projects with only saved config, node settings or credentials and excludes bare discovery rows', () => {
    const projects = ['icons', 'config', 'nodes', 'credentials'].map((owner, index) => ({
      ...repository(`saved/${owner}`, index + 1),
      saved: true,
    }))
    const known = knownRepositories(
      [],
      [...projects, repository('discovery/only', 9), repository('ledger/only', 10)],
      [],
      overview(),
      [],
    )
    expect(known.map((one) => one.projectId)).toEqual([1, 2, 3, 4])
    expect(known.every((one) => one.webUrl === '' && one.source === null)).toBe(true)
    expect(
      knownRepositories(projects.slice(0, 1), projects, [], overview(), []).map(
        (one) => one.projectId,
      ),
    ).toEqual([1, 2, 3, 4])
  })
  it('retains saved descriptors for favorites and topics, not unrelated review ledger rows', () => {
    const gitlab = {
      ...repository('acme/infra', 7),
      provider: 'gitlab' as const,
      instance: 'https://gitlab.example/deployment',
    }
    const ledgerOnly = repository('review/target', 8)
    const known = knownRepositories(
      [],
      [gitlab, ledgerOnly],
      [{ projectId: 7, createdAt: '' }],
      overview(),
      [],
    )
    expect(known).toHaveLength(1)
    expect(known[0]).toMatchObject({
      projectId: 7,
      provider: 'gitlab',
      instance: gitlab.instance,
      namespace: gitlab.namespace,
      webUrl: '',
      source: null,
    })
    expect(
      knownRepositories([gitlab], [gitlab], [{ projectId: 7, createdAt: '' }], overview(), []),
    ).toEqual([gitlab])
  })
  it('keeps equal namespaces and upstream IDs separate across providers and instances', () => {
    const github = repository('acme/infra', 1)
    const gitlab = {
      ...repository('acme/infra', 2),
      provider: 'gitlab' as const,
      instance: 'https://gitlab.example/team',
    }
    const second = { ...gitlab, projectId: 3, instance: 'https://gitlab.example/other' }
    const catalog = [github, gitlab, second]
    const groups = favoriteGroups(catalog, [{ projectId: 2, createdAt: '' }], overview())
    expect(groups.favorites.map((one) => one.repository.projectId)).toEqual([2])
    expect(groups.rest.map((one) => one.repository.projectId)).toEqual([1, 3])
    expect(projectOrigin(github, catalog)).toBe('GitHub')
    expect(projectOrigin(gitlab, catalog)).toBe('GitLab · https://gitlab.example/team')
    expect(projectOrigin(second, catalog)).toBe('GitLab · https://gitlab.example/other')
    expect(projectOrigin(repository('unique/name'), catalog)).toBeUndefined()
    // Search results do not determine clashes: callers retain the complete catalog.
    expect(projectOrigin(gitlab, catalog)).toBe('GitLab · https://gitlab.example/team')
  })
  it('splits on the star and alphabetizes both sides', () => {
    const repositories = [
      repository('z/starred'),
      repository('b/plain'),
      repository('a/starred'),
      repository('a/plain'),
    ]

    const groups = favoriteGroups(repositories, starred('a/starred', 'z/starred'), overview())

    expect(groups.favorites.map((project) => project.repository.namespace)).toEqual([
      'a/starred',
      'z/starred',
    ])
    expect(groups.rest.map((project) => project.repository.namespace)).toEqual([
      'a/plain',
      'b/plain',
    ])
  })

  it('counts live topics, excluding archived work', () => {
    const groups = favoriteGroups(
      [repository('a/one'), repository('b/two')],
      starred('a/one'),
      overview(
        { repo: 'a/one' },
        { repo: 'a/one' },
        { repo: 'a/one', archived: true },
        { repo: 'b/two' },
      ),
    )

    expect(groups.favorites[0]).toMatchObject({ topics: 2 })
    expect(groups.rest[0]).toMatchObject({ topics: 1 })
  })

  it('ignores a favorite for a repository the account no longer offers', () => {
    const groups = favoriteGroups([repository('a/one')], starred('a/one', 'gone/away'), overview())

    expect(groups.favorites.map((project) => project.repository.namespace)).toEqual(['a/one'])
  })
})

describe('projectsForTopic', () => {
  it('offers the starred projects first, then the busiest of the rest', () => {
    const repositories = [
      repository('a/idle'),
      repository('z/busy'),
      repository('b/some'),
      repository('z/starred'),
      repository('a/starred'),
    ]

    const ranked = projectsForTopic(
      repositories,
      starred('a/starred', 'z/starred'),
      overview({ repo: 'z/busy' }, { repo: 'z/busy' }, { repo: 'b/some' }),
    )

    expect(ranked.map((project) => project.repository.namespace)).toEqual([
      'a/starred',
      'z/starred',
      'z/busy',
      'b/some',
      'a/idle',
    ])
  })
})

describe('withFavorite and withoutFavorite', () => {
  it('folds one star into whatever is held now, so two in a row both survive', () => {
    // What a screen that closed over its own render's array would lose: the
    // second press starts from the first press's result, not from before it.
    const first = withFavorite([], { projectId: 1, createdAt: '1' })
    const second = withFavorite(first, { projectId: 2, createdAt: '2' })

    expect(second.map((one) => one.projectId).sort()).toEqual([1, 2])
  })

  it('replaces a star rather than doubling it', () => {
    const twice = withFavorite(starred('a/one'), { projectId: projectId('a/one'), createdAt: '9' })

    expect(twice).toEqual([{ projectId: projectId('a/one'), createdAt: '9' }])
  })

  it('removes one star and leaves the rest', () => {
    expect(
      withoutFavorite(starred('a/one', 'b/two'), String(projectId('a/one'))).map(
        (one) => one.projectId,
      ),
    ).toEqual([projectId('b/two')])
  })

  it('is unbothered by unstarring something that is not starred', () => {
    expect(
      withoutFavorite(starred('a/one'), String(projectId('z/none'))).map((one) => one.projectId),
    ).toEqual([projectId('a/one')])
  })
})

describe('projectVerdict', () => {
  const healthy = { supported: true, healthy: true, reason: '' }

  it('says why a supported sandbox is unhealthy, before anything else', () => {
    const verdict = projectVerdict(
      [node('one', { sandbox: { supported: true, healthy: false, reason: 'no kvm' } })],
      token({ valid: false }),
    )

    expect(verdict).toEqual({ words: 'no kvm', tone: 'bad' })
  })

  it('names the fact when an unhealthy node gave no reason', () => {
    const verdict = projectVerdict(
      [node('one', { sandbox: { supported: true, healthy: false, reason: '' } })],
      undefined,
    )

    expect(verdict).toEqual({ words: 'the sandbox is unhealthy', tone: 'bad' })
  })

  it('ignores a machine the hub is not talking to', () => {
    const verdict = projectVerdict(
      [
        node('gone', {
          connected: false,
          sandbox: { supported: true, healthy: false, reason: 'no kvm' },
        }),
        node('here', { sandbox: healthy }),
      ],
      undefined,
    )

    expect(verdict).toBeUndefined()
  })

  it('calls a stored token GitHub rejected invalid', () => {
    expect(projectVerdict([node('one')], token({ valid: false }))).toEqual({
      words: 'token invalid',
      tone: 'bad',
    })
  })

  it('says a token has expired rather than that it expires', () => {
    // A date in the past rendered as "expires on <then>" reads as time left.
    const verdict = projectVerdict(
      [node('one')],
      token({ expiry: '2026-08-01T00:00:00Z' }),
      Date.parse('2026-09-01T00:00:00Z'),
    )

    expect(verdict).toEqual({ words: 'token expired', tone: 'bad' })
  })

  it('admits a token status it could not read, under the news that is worse', () => {
    // A failed read must stay visible.
    expect(projectVerdict([node('one')], 'unreadable')).toEqual({
      words: 'token status unknown',
      tone: 'idle',
    })
    // But a fleet that cannot check out is a fact, and it outranks a gap.
    expect(projectVerdict([node('one', { canCheckout: false })], 'unreadable')).toEqual({
      words: 'no node can check out',
      tone: 'bad',
    })
  })

  it('warns about a token inside the fortnight, and not one outside it', () => {
    const now = Date.parse('2026-09-01T00:00:00Z')
    const soon = projectVerdict([node('one')], token({ expiry: '2026-09-08T00:00:00Z' }), now)
    expect(soon?.tone).toBe('waiting')
    expect(soon?.words).toContain('token expires')

    const later = projectVerdict([node('one')], token({ expiry: '2026-12-01T00:00:00Z' }), now)
    expect(later).toBeUndefined()
  })

  it('says nothing at all about a fleet that has not answered', () => {
    // Not "no node can check out": nobody has asked. The two are one `?? []`
    // apart and one of them is a red card about a machine that is fine.
    expect(projectVerdict(undefined, undefined)).toBeUndefined()
  })

  it('says nothing can check out when no connected node can', () => {
    expect(
      projectVerdict(
        [node('one', { canCheckout: false }), node('gone', { connected: false })],
        undefined,
      ),
    ).toEqual({ words: 'no node can check out', tone: 'bad' })
  })

  it('needs no prose when machines can sandbox this project', () => {
    expect(
      projectVerdict(
        [node('one', { sandbox: healthy }), node('two', { sandbox: healthy })],
        token({}),
      ),
    ).toBeUndefined()
  })

  it('needs no prose when no machine can sandbox, which the missing sandbox mark says', () => {
    expect(
      projectVerdict(
        [node('one', { sandbox: { supported: false, healthy: false, reason: 'no hypervisor' } })],
        undefined,
      ),
    ).toBeUndefined()
  })
})

describe('sandboxAvailable', () => {
  const healthy = { supported: true, healthy: true, reason: '' }
  it('needs one connected, supported, healthy node', () => {
    expect(sandboxAvailable([node('host'), node('ready', { sandbox: healthy })])).toBe(true)
    expect(
      sandboxAvailable([
        node('broken', { sandbox: { ...healthy, healthy: false } }),
        node('ready', { sandbox: healthy }),
      ]),
    ).toBe(true)
  })
  it('hides the mark for unknown, offline, unsupported, and unhealthy nodes', () => {
    expect(sandboxAvailable(undefined)).toBe(false)
    expect(sandboxAvailable([])).toBe(false)
    expect(
      sandboxAvailable([
        node('unknown'),
        node('offline', { connected: false, sandbox: healthy }),
        node('unsupported', { sandbox: { ...healthy, supported: false } }),
        node('unhealthy', { sandbox: { ...healthy, healthy: false } }),
      ]),
    ).toBe(false)
  })
})
