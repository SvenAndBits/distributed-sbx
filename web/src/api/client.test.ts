import { createServer, type IncomingMessage, type Server } from 'node:http'
import type { AddressInfo } from 'node:net'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { BrowserRequests } from '../screens/browser-requests.ts'
import { openPageExternally } from '../ui/topic-pages.tsx'
import {
  ApiError,
  createClient,
  type HubClient,
  lifecycleFromConflict,
  memoryTokens,
  type TokenStore,
} from './client.ts'
import type { ShellList } from './protocol.ts'
import { emptySSHStatus, sshIdentity } from './ssh-fixture.test-support.ts'
import type { Catalog, GithubState } from './types.ts'

it('preserves typed GitHub resource and fallback retry facts on existing reads', async () => {
  const rateLimit = {
    resource: 'unknown',
    kind: 'unknown',
    retryAt: '2026-10-22T16:30:00Z',
    deadlineKnown: false,
  } as const
  const github: GithubState = {
    linked: true,
    deviceFlow: false,
    connections: [
      {
        id: 1,
        name: 'Work',
        login: 'octo',
        kind: 'pat',
        revision: 1,
        present: true,
        linkedAt: '',
        pauses: [rateLimit],
      },
    ],
  }
  const catalog: Catalog = {
    state: 'failed',
    repositories: [],
    errors: [
      {
        provider: 'github',
        instance: 'https://github.com',
        connectionId: 1,
        name: 'Work',
        message: 'rate limited',
        rateLimit,
      },
    ],
  }
  answer = (request) => ({ status: 200, body: request.url === '/api/github' ? github : catalog })
  expect(await client.github()).toEqual(github)
  expect(await client.repositories()).toEqual(catalog)
  expect(asked.map(({ method, url }) => ({ method, url }))).toEqual([
    { method: 'GET', url: '/api/github' },
    { method: 'GET', url: '/api/repositories' },
  ])
})

/**
 * The client against a real HTTP server on a real port.
 *
 * The server here is not the hub — the hub is Go, and its own tests are what
 * say it answers correctly. What is under test is the browser's half of the
 * round trip: the URL asked for, the method, the body sent, the credential
 * attached, and what the client makes of the answer. All of that is decided
 * here and nowhere else, so it is pinned here.
 */

let hub: Server
let client: HubClient

it('mints a node media link against the hub origin', async () => {
  const expiresAt = '2026-11-09T15:00:00Z'
  const request = {
    nodeId: 'node',
    topic: 'topic',
    root: '/workspace',
    path: 'movie.webm',
    disposition: 'inline' as const,
  }
  answer = () => ({ status: 201, body: { url: '/media/bearer', expiresAt } })
  expect(await client.mediaLink(request)).toEqual({
    url: `${client.origin}/media/bearer`,
    expiresAt,
  })
  expect(asked.at(-1)).toMatchObject({
    method: 'POST',
    url: '/api/media-links',
    body: JSON.stringify(request),
  })
})

it('manages the YAML-only ad-hoc sandbox configuration over HTTP', async () => {
  const cfg = { yaml: 'network: {}\n', generation: 7, present: true }
  answer = () => ({ status: 200, body: cfg })
  expect(await client.adhocSandboxConfig()).toEqual(cfg)
  expect(await client.putAdhocSandboxConfig(cfg.yaml, 0)).toEqual(cfg)
  expect(await client.appendAdhocSandboxAllow(['example.com'])).toEqual(cfg)
  const deleted = { yaml: '', generation: 8, present: false }
  answer = () => ({ status: 200, body: deleted })
  expect(await client.deleteAdhocSandboxConfig(7)).toEqual(deleted)
  expect(asked.map(({ method, url, body }) => ({ method, url, body }))).toEqual([
    { method: 'GET', url: '/api/adhoc-sandbox-config', body: '' },
    {
      method: 'PUT',
      url: '/api/adhoc-sandbox-config',
      body: JSON.stringify({ yaml: cfg.yaml, generation: 0 }),
    },
    {
      method: 'PUT',
      url: '/api/adhoc-sandbox-config/allow',
      body: '{"hosts":["example.com"]}',
    },
    { method: 'DELETE', url: '/api/adhoc-sandbox-config', body: '{"generation":7}' },
  ])
  expect(asked.slice(1).map(({ contentType }) => contentType)).toEqual([
    'application/json',
    'application/json',
    'application/json',
  ])
})

let tokens: TokenStore
let asked: {
  method: string
  url: string
  body: string
  authorization: string
  contentType: string
}[]

/** answer is what the hub replies with, decided per test. */
let answer: (request: IncomingMessage) => {
  status: number
  body?: unknown
  /** What the answer carries beside its body — the ETag a file read names its version with. */
  headers?: Record<string, string>
}

it('returns the surviving Move identity even when no completed move records remain', async () => {
  answer = () => ({ status: 200, body: { projectId: 2, moves: [] } })
  expect(await client.moveProject('1')).toEqual({ projectId: 2, moves: [] })
  expect(asked.at(-1)).toMatchObject({ method: 'POST', url: '/api/project-moves/1', body: '' })
})

it('uses the GitLab connection routes without sending tokens on reads or checks', async () => {
  const state = { linked: false, connections: [] }
  answer = () => ({ status: 200, body: state })
  expect(await client.gitlab()).toEqual(state)
  await client.linkGitlab('https://code.example/gitlab', 'write-only', 'Work')
  await client.renameGitlab(12, 'Office')
  await client.replaceGitlab(12, 'replacement')
  answer = () => ({ status: 200, body: { id: 184, username: 'morgan' } })
  expect(await client.checkGitlab(12)).toEqual({ id: 184, username: 'morgan' })
  answer = () => ({ status: 204 })
  await client.unlinkGitlab(12)
  expect(asked.map(({ method, url, body }) => ({ method, url, body }))).toEqual([
    { method: 'GET', url: '/api/gitlab', body: '' },
    {
      method: 'PUT',
      url: '/api/gitlab',
      body: JSON.stringify({
        instance: 'https://code.example/gitlab',
        token: 'write-only',
        name: 'Work',
      }),
    },
    { method: 'PATCH', url: '/api/gitlab/12', body: '{"name":"Office"}' },
    { method: 'PUT', url: '/api/gitlab/12', body: '{"token":"replacement"}' },
    { method: 'POST', url: '/api/gitlab/12/check', body: '{}' },
    { method: 'DELETE', url: '/api/gitlab/12', body: '' },
  ])
})

it('reads and edits Fleet inventory and topic shares with revisions', async () => {
  const inventory = { revision: 3, credentials: [], machines: [] }
  answer = () => ({ status: 200, body: inventory })
  expect(await client.fleet()).toEqual(inventory)
  expect(asked.at(-1)?.url).toBe('/api/fleet')
  const machine = {
    name: 'production',
    aliases: [],
    description: '',
    endpoint: '10.20.30.40',
    port: 22,
    account: 'diagnostics',
    credentialId: 'credential',
    hostKey: 'public host key',
    nodeIds: ['owner'],
  }
  await client.saveFleetMachine(undefined, 3, machine)
  expect(asked.at(-1)).toMatchObject({
    method: 'POST',
    url: '/api/fleet/machines',
    body: JSON.stringify({ revision: 3, machine }),
  })
  await client.saveFleetMachine('machine/id', 3, machine)
  expect(asked.at(-1)?.url).toBe('/api/fleet/machines/machine%2Fid')
  await client.importFleetCredential({
    revision: 3,
    label: 'Fleet key',
    privateKey: 'write-only',
    passphrase: '',
  })
  expect(asked.at(-1)?.url).toBe('/api/fleet/credentials')
  await client.deleteFleetCredential('credential', 3)
  expect(asked.at(-1)).toMatchObject({
    method: 'DELETE',
    url: '/api/fleet/credentials/credential',
    body: '{"revision":3}',
  })
  await client.renameFleetCredential('credential/id', { revision: 3, label: 'Renamed' })
  expect(asked.at(-1)).toMatchObject({
    method: 'PATCH',
    url: '/api/fleet/credentials/credential%2Fid',
    body: JSON.stringify({ revision: 3, label: 'Renamed' }),
  })
  answer = () => ({
    status: 200,
    body: { revision: 4, shares: [{ machineId: 'machine', policy: 'approval' }] },
  })
  expect(await client.topicFleet('topic')).toEqual({
    revision: 4,
    shares: [{ machineId: 'machine', policy: 'approval' }],
  })
  await client.shareFleetMachine('topic', 'machine', 4, 'allow')
  expect(asked.at(-1)).toMatchObject({
    method: 'PUT',
    url: '/api/topics/topic/fleet/machine',
    body: '{"revision":4,"policy":"allow"}',
  })
  await client.deleteFleetMachine('machine', 4)
  expect(asked.at(-1)).toMatchObject({
    method: 'DELETE',
    url: '/api/fleet/machines/machine',
    body: '{"revision":4}',
  })
})

it('reads live Fleet requests and sends fixed connection decisions', async () => {
  const requests = {
    requests: [
      {
        requestId: 'request/id',
        topicId: 'topic',
        machineId: 'machine',
        nodeId: 'node',
        machine: 'production',
        account: 'diagnostics',
        address: '::1',
        port: 2222,
        deadline: '2026-10-14T20:00:00Z',
      },
    ],
  }
  answer = () => ({ status: 200, body: requests })
  expect(await client.fleetRequests()).toEqual(requests)
  expect(asked.at(-1)?.url).toBe('/api/fleet/requests')
  answer = () => ({ status: 204 })
  for (const decision of ['once', 'timed', 'topic', 'deny'] as const) {
    expect(await client.decideFleetRequest('request/id', decision)).toBeUndefined()
    expect(asked.at(-1)).toMatchObject({
      method: 'POST',
      url: '/api/fleet/requests/request%2Fid/decision',
      body: JSON.stringify({ decision }),
    })
  }
})

beforeEach(async () => {
  asked = []
  answer = () => ({ status: 200, body: [] })

  hub = createServer((request, response) => {
    const chunks: Buffer[] = []
    request.on('data', (chunk: Buffer) => chunks.push(chunk))
    request.on('end', () => {
      asked.push({
        method: request.method ?? '',
        url: request.url ?? '',
        body: Buffer.concat(chunks).toString('utf8'),
        authorization: request.headers.authorization ?? '',
        contentType: request.headers['content-type'] ?? '',
      })

      const { status, body, headers = {} } = answer(request)
      if (body === undefined) {
        response.writeHead(status, headers).end()

        return
      }

      response
        .writeHead(status, { 'content-type': 'application/json', ...headers })
        .end(JSON.stringify(body))
    })
  })

  await new Promise<void>((resolve) => hub.listen(0, '127.0.0.1', resolve))
  const { port } = hub.address() as AddressInfo

  tokens = memoryTokens()
  tokens.write('the-operators-token')
  client = createClient(`http://127.0.0.1:${port}`, { tokens })
})

afterEach(async () => {
  vi.unstubAllGlobals()
  await new Promise<void>((resolve) => hub.close(() => resolve()))
})

it('reads repository defaults', async () => {
  const repository = {
    projectId: 17,
    namespace: 'acme/mobile-app',
    provider: 'github',
    instance: 'https://github.com',
    upstreamId: 900,
    source: null,
    webUrl: 'https://github.com/acme/mobile-app',
    defaultBranch: 'develop',
    description: '',
    activityAt: null,
    private: true,
  }
  answer = () => ({ status: 200, body: { state: 'ready', repositories: [repository], errors: [] } })
  expect(await client.repositories()).toEqual({
    state: 'ready',
    repositories: [repository],
    errors: [],
  })
  expect(asked.at(-1)?.url).toBe('/api/repositories')
})

it.each(['no-connections', 'ready', 'partial', 'failed'] as const)(
  'preserves the %s catalog state returned with HTTP 200',
  async (state) => {
    const catalog = {
      state,
      repositories: [],
      errors:
        state === 'failed' || state === 'partial'
          ? [
              {
                provider: 'gitlab',
                instance: 'https://gitlab.example/root',
                connectionId: 2,
                name: 'Work',
                message: 'Token expired',
              },
            ]
          : [],
    }
    answer = () => ({ status: 200, body: catalog })
    expect(await client.repositories()).toEqual(catalog)
    expect(asked.at(-1)?.url).toBe('/api/repositories')
  },
)

it('reads retained project descriptors independently of discovery and credentials', async () => {
  const projects = [
    {
      projectId: 12,
      provider: 'gitlab',
      instance: 'https://gitlab.example/root',
      namespace: 'group/nested/repo',
      upstreamId: null,
    },
  ]
  answer = () => ({ status: 200, body: { projects } })
  expect(await client.projects()).toEqual({ projects })
  expect(asked.at(-1)?.url).toBe('/api/projects')
})

it('addresses named GitHub credentials and targeted device flows', async () => {
  const state = { linked: false, deviceFlow: true, connections: [] }
  answer = () => ({ status: 200, body: state })
  await client.linkGithub('secret', 'Work')
  expect(asked.at(-1)).toMatchObject({
    method: 'PUT',
    url: '/api/github',
    body: JSON.stringify({ token: 'secret', name: 'Work' }),
  })
  await client.renameGithub(7, 'Office')
  expect(asked.at(-1)).toMatchObject({
    method: 'PATCH',
    url: '/api/github/7',
    contentType: 'application/json',
    body: JSON.stringify({ name: 'Office' }),
  })
  await client.replaceGithub(7, 'replacement')
  expect(asked.at(-1)).toMatchObject({
    method: 'PUT',
    url: '/api/github/7',
    body: JSON.stringify({ token: 'replacement' }),
  })
  answer = () => ({ status: 200, body: { login: 'operator' } })
  expect(await client.checkGithub(7)).toEqual({ login: 'operator' })
  expect(asked.at(-1)).toMatchObject({ method: 'POST', url: '/api/github/7/check' })
  await client.startDeviceFlow({ id: 8 })
  expect(asked.at(-1)).toMatchObject({
    method: 'POST',
    url: '/api/github/device',
    body: JSON.stringify({ id: 8 }),
  })
  answer = () => ({ status: 204 })
  await client.cancelDeviceFlow()
  expect(asked.at(-1)).toMatchObject({ method: 'DELETE', url: '/api/github/device' })
  await client.unlinkGithub(7)
  expect(asked.at(-1)).toMatchObject({ method: 'DELETE', url: '/api/github/7' })
})

it('reads global and project silence and notifies readers only after accepted writes', async () => {
  let changes = 0
  const unsubscribe = client.onNetworkSilenceChanged(() => changes++)
  answer = () => ({ status: 200, body: { rules: ['.example.com:443'] } })
  expect(await client.networkSilence()).toEqual({ rules: ['.example.com:443'] })
  expect(asked.at(-1)?.url).toBe('/api/network-silence')
  await client.addNetworkSilence('.example.com:443')
  expect(asked.at(-1)).toMatchObject({
    method: 'PUT',
    url: '/api/network-silence',
    body: '{"rule":".example.com:443"}',
  })
  expect(changes).toBe(1)
  await client.removeNetworkSilence('.example.com:443')
  expect(asked.at(-1)).toMatchObject({
    method: 'DELETE',
    url: '/api/network-silence',
    body: '{"rule":".example.com:443"}',
    contentType: 'application/json',
  })
  expect(changes).toBe(2)
  answer = () => ({ status: 400, body: { error: 'invalid destination' } })
  await expect(client.addNetworkSilence('invalid')).rejects.toThrow('invalid destination')
  expect(changes).toBe(2)
  answer = () => ({
    status: 200,
    body: {
      global: [],
      projects: [
        {
          topicId: 'topic',
          nodeId: 'node',
          rules: [],
          error: 'checkout unavailable',
        },
      ],
    },
  })
  expect((await client.projectNetworkSilence('17')).projects[0]?.error).toBe('checkout unavailable')
  expect(asked.at(-1)?.url).toBe('/api/project-network-silence/17')
  unsubscribe()
  await client.removeNetworkSilence('.example.com:443')
  expect(changes).toBe(2)
})

it('reads pending browser requests and acknowledges escaped identities with an idempotent empty POST', async () => {
  const requests = [
    {
      id: 'request/id',
      topicId: 'topic',
      url: 'https://example.com/?secret=value',
      createdAt: '2026-10-01T00:00:00Z',
    },
  ]
  answer = () => ({ status: 200, body: requests })
  expect(await client.browserRequests()).toEqual(requests)
  expect(asked.at(-1)?.url).toBe('/api/browser-requests')
  answer = () => ({ status: 204 })
  await client.handleBrowserRequest('request/id')
  await client.handleBrowserRequest('request/id')
  expect(asked.slice(-2)).toEqual([
    expect.objectContaining({
      method: 'POST',
      url: '/api/browser-requests/request%2Fid/handled',
      body: '',
    }),
    expect.objectContaining({
      method: 'POST',
      url: '/api/browser-requests/request%2Fid/handled',
      body: '',
    }),
  ])
})

it('shares pending browser acknowledgements between independent processors over HTTP', async () => {
  const pending = {
    id: 'browser-event',
    topicId: 'topic',
    url: 'http://localhost:5173/authorize?secret=private',
    createdAt: '2026-10-01T00:00:00Z',
  }
  let handled = false
  answer = (request) => {
    if (request.url === '/api/browser-requests')
      return { status: 200, body: handled ? [] : [pending] }
    if (request.url === '/api/topics/topic/relay-leases')
      return {
        status: 200,
        body: {
          leaseId: 'lease',
          url: 'https://relay.example',
          bootstrapUrl: 'https://relay.example/init?ticket=private',
        },
      }
    if (request.url === '/api/browser-requests/browser-event/handled') {
      handled = true
      return { status: 204 }
    }
    throw new Error(`Unexpected processor route ${request.url}`)
  }
  const locations: string[] = []
  vi.stubGlobal('distributedDesktop', {
    openExternal: async (href: string) => {
      locations.push(href)
    },
  })
  const processor = () => {
    const storage = new Map<string, string>()
    return new BrowserRequests(
      client,
      {
        getItem: (key) => storage.get(key) ?? null,
        setItem: (key, value) => {
          storage.set(key, value)
        },
      },
      ({ source }) => openPageExternally(client, source),
      () => {},
    )
  }
  const first = processor()
  const second = processor()
  const snapshot = await client.browserRequests()
  await Promise.all([first.process(snapshot), second.process(snapshot)])
  expect(locations).toHaveLength(2)
  expect(
    locations.every((href) => new URL(href).searchParams.get('to') === '/authorize?secret=private'),
  ).toBe(true)
  expect(await client.browserRequests()).toEqual([])
  await Promise.all([first.process(snapshot), second.process(snapshot)])
  expect(locations).toHaveLength(2)
  expect(asked.filter((request) => request.url.endsWith('/handled'))).toHaveLength(2)
})

/** The one request a test made, which is all most of them make. */
function only(): {
  method: string
  url: string
  body: string
  authorization: string
  contentType: string
} {
  const request = asked[0]
  if (request === undefined) throw new Error('nothing was asked')

  return request
}

describe('the hub client', () => {
  it('reads project cache reports and dispatches cache actions on one node', async () => {
    await client.dockerCache('42')
    await client.rebuildDockerCache('42', 'node/cache')
    await client.deleteDockerCache('42', 'node/cache')
    expect(
      asked.map(({ method, url, body }) => [method, url, body ? JSON.parse(body) : null]),
    ).toEqual([
      ['GET', '/api/docker-cache/42', null],
      ['POST', '/api/docker-cache-rebuild', { projectId: 42, nodeId: 'node/cache' }],
      ['POST', '/api/docker-cache-delete', { projectId: 42, nodeId: 'node/cache' }],
    ])
  })
  it('sends storage intent, revisions and explicit destructive confirmations only to operator routes', async () => {
    const capacities = {
      rootBytes: 8 * 1024 ** 3,
      workingBytes: 48 * 1024 ** 3,
      volumeBytes: 8 * 1024 ** 3,
    }
    const settings = { enabled: false, capacities }
    await client.topicSandboxStorage('tpc/storage')
    await client.setTopicSandboxStorage('tpc/storage', { expectedRevision: 9, ...settings })
    await client.sandboxStorageDefaults()
    await client.setSandboxStorageDefaults(settings)
    await client.nodeStorageReserve('node/storage')
    await client.setNodeStorageReserve('node/storage', 0)
    await client.deleteDockerData('tpc/storage', 10)
    await client.forceStopSandbox('tpc/storage', 11)
    await client.suspendSandbox('tpc/storage', 12)
    expect(
      asked.map(({ method, url, body }) => [method, url, body ? JSON.parse(body) : null]),
    ).toEqual([
      ['GET', '/api/topics/tpc%2Fstorage/sandbox-storage', null],
      ['PATCH', '/api/topics/tpc%2Fstorage/sandbox-storage', { expectedRevision: 9, ...settings }],
      ['GET', '/api/settings/sandbox-storage', null],
      ['PATCH', '/api/settings/sandbox-storage', settings],
      ['GET', '/api/nodes/node%2Fstorage/sandbox-storage', null],
      ['PATCH', '/api/nodes/node%2Fstorage/sandbox-storage', { hostReserveBytes: 0 }],
      [
        'POST',
        '/api/topics/tpc%2Fstorage/delete-docker-data',
        { expectedRevision: 10, confirmVolumeLoss: true, confirmInterruption: true },
      ],
      [
        'POST',
        '/api/topics/tpc%2Fstorage/force-stop',
        { expectedRevision: 11, confirmUncleanShutdown: true },
      ],
      ['POST', '/api/topics/tpc%2Fstorage/suspend', { expectedRevision: 12 }],
    ])
    expect(asked.every((request) => request.authorization === 'Bearer the-operators-token')).toBe(
      true,
    )
  })
  it('invalidates SSH observers only after successful writes on their own client', async () => {
    let changes = 0
    let otherChanges = 0
    const unsubscribe = client.onSSHSettingsChanged(() => changes++)
    const other = createClient(client.origin)
    other.onSSHSettingsChanged(() => otherChanges++)
    const settings = {
      authenticationKeyId: '',
      signingKeyId: '',
      committerName: '',
      committerEmail: '',
      additionalKnownHosts: '',
    }
    answer = () => ({ status: 409, body: { error: 'stale SSH revision' } })
    await expect(client.setSSHSettings(1, settings)).rejects.toMatchObject({ status: 409 })
    expect(changes).toBe(0)
    answer = () => ({ status: 204 })
    await client.importSSHKey({
      revision: 1,
      label: 'Test',
      privateKey: sshIdentity().privateKey,
      passphrase: '',
    })
    await client.setSSHSettings(2, settings)
    await client.deleteSSHKey('test', 3)
    expect(changes).toBe(3)
    expect(otherChanges).toBe(0)
    unsubscribe()
    await client.setSSHSettings(4, settings)
    expect(changes).toBe(3)
  })

  it('invalidates on newer observed SSH revisions without replaying old read observations', async () => {
    let changes = 0
    client.onSSHSettingsChanged(() => changes++)
    for (const revision of [2, 3, 2, 3]) {
      answer = () => ({ status: 200, body: { ssh: { ...emptySSHStatus(), revision } } })
      await client.settings()
    }
    expect(changes).toBe(1)
    answer = () => ({
      status: 200,
      body: {
        recorded: true,
        changed: true,
        buildKnown: true,
        buildChanged: false,
        runtimeChanged: true,
        sshRevision: 4,
        appliedSSHRevision: 2,
      },
    })
    expect(await client.topicConfigDrift('topic')).toEqual({
      recorded: true,
      changed: true,
      buildKnown: true,
      buildChanged: false,
      runtimeChanged: true,
      sshRevision: 4,
      appliedSSHRevision: 2,
    })
    expect(changes).toBe(2)
    await client.topicConfigDrift('topic')
    expect(changes).toBe(2)
  })

  it('submits SSH imports, defaults and revisioned deletion as JSON without reading secrets back', async () => {
    const identity = sshIdentity()
    const fields = {
      revision: 4,
      label: 'GitHub',
      privateKey: identity.privateKey,
      passphrase: 'ephemeral-input',
    }
    const settings = {
      authenticationKeyId: '',
      signingKeyId: 'key/id',
      committerName: 'Operator',
      committerEmail: 'operator@example.test',
      additionalKnownHosts: '',
    }
    answer = () => ({ status: 204 })
    expect(await client.importSSHKey(fields)).toBeUndefined()
    expect(await client.setSSHSettings(5, settings)).toBeUndefined()
    expect(await client.deleteSSHKey('key/id', 6)).toBeUndefined()
    expect(
      asked.map(({ method, url, body, contentType }) => ({
        method,
        url,
        body: JSON.parse(body),
        contentType,
      })),
    ).toEqual([
      {
        method: 'POST',
        url: '/api/settings/ssh/keys',
        body: fields,
        contentType: 'application/json',
      },
      {
        method: 'PUT',
        url: '/api/settings/ssh',
        body: { revision: 5, settings },
        contentType: 'application/json',
      },
      {
        method: 'DELETE',
        url: '/api/settings/ssh/keys/key%2Fid',
        body: { revision: 6 },
        contentType: 'application/json',
      },
    ])
    const ssh = {
      ...emptySSHStatus(),
      revision: 7,
      keys: [
        {
          id: 'key',
          label: 'GitHub',
          algorithm: 'ssh-ed25519',
          fingerprint: identity.fingerprint,
          publicKey: identity.publicKey,
          createdAt: '2026-09-13T12:00:00Z',
        },
      ],
      registration: { key: { authentication: 'registered', signing: 'unknown' } },
    }
    answer = () => ({ status: 200, body: { ssh } })
    expect((await client.settings()).ssh).toEqual(ssh)
    expect(JSON.stringify(ssh)).not.toContain(identity.privateKey)
    expect(JSON.stringify(ssh)).not.toContain(fields.passphrase)
  })

  it('surfaces stale SSH mutations without retrying any write', async () => {
    answer = () => ({ status: 409, body: { error: 'SSH settings changed elsewhere' } })
    for (const write of [
      () =>
        client.importSSHKey({
          revision: 0,
          label: 'test',
          privateKey: sshIdentity().privateKey,
          passphrase: '',
        }),
      () =>
        client.setSSHSettings(0, {
          authenticationKeyId: '',
          signingKeyId: '',
          committerName: '',
          committerEmail: '',
          additionalKnownHosts: '',
        }),
      () => client.deleteSSHKey('test', 0),
    ]) {
      await expect(write()).rejects.toMatchObject({
        status: 409,
        message: 'SSH settings changed elsewhere',
      })
    }
    expect(asked).toHaveLength(3)
  })

  it('carries the login token on every request', async () => {
    await client.nodes()

    expect(only().authorization).toBe('Bearer the-operators-token')
  })

  it('asks without a token when there is none to send', async () => {
    tokens.write(undefined)

    await client.nodes()

    expect(only().authorization).toBe('')
  })

  it('keeps the token a login hands back', async () => {
    tokens.write(undefined)
    answer = () => ({ status: 200, body: { token: 'fresh', expiresIn: 3600 } })

    await client.logIn('hunter2')

    expect(only().body).toBe(JSON.stringify({ password: 'hunter2' }))
    expect(tokens.read()).toBe('fresh')
    expect(client.loggedIn()).toBe(true)
  })

  // A token the hub will not take is worse than no token: every later call
  // fails the same way while the app still believes it is logged in.
  it('forgets a token the hub refuses', async () => {
    answer = () => ({ status: 401, body: { error: 'that token is no good' } })

    await expect(client.nodes()).rejects.toThrow('that token is no good')
    expect(tokens.read()).toBeUndefined()
  })

  it('forgets the token when logging out, even if the hub never hears', async () => {
    answer = () => ({ status: 500, body: { error: 'could not log out' } })

    await expect(client.logOut()).rejects.toThrow('could not log out')
    expect(tokens.read()).toBeUndefined()
  })

  it('sets a registry credential bound to its exact host', async () => {
    answer = () => ({
      status: 200,
      body: { host: 'dhi.io', username: 'docker-user' },
    })

    const status = await client.setRegistryCredential('dhi.io', 'docker-user', 'dckr_pat_secret')

    expect(only().method).toBe('PUT')
    expect(only().url).toBe('/api/settings/registries/dhi.io')
    expect(only().body).toBe(JSON.stringify({ username: 'docker-user', token: 'dckr_pat_secret' }))
    expect(status).toEqual({ host: 'dhi.io', username: 'docker-user' })
  })

  it("removes one host's registry credential", async () => {
    answer = () => ({ status: 204 })

    await expect(client.clearRegistryCredential('dhi.io')).resolves.toBeUndefined()

    expect(only().method).toBe('DELETE')
    expect(only().url).toBe('/api/settings/registries/dhi.io')
    expect(only().body).toBe('')
  })

  // The repository in the path is the whole request, so the PUT carries no
  // body at all — there is nothing about a favourite to send.
  it('marks a project as a favourite with nothing in the body', async () => {
    answer = () => ({
      status: 200,
      body: { projectId: 17, createdAt: '2026-09-06T10:00:00Z' },
    })

    const favorite = await client.setProjectFavorite('17')

    expect(only().method).toBe('PUT')
    expect(only().url).toBe('/api/project-favorites/17')
    expect(only().body).toBe('')
    expect(favorite).toEqual({ projectId: 17, createdAt: '2026-09-06T10:00:00Z' })
  })

  it('unmarks a project as a favourite', async () => {
    answer = () => ({ status: 204 })

    await expect(client.clearProjectFavorite('17')).resolves.toBeUndefined()

    expect(only().method).toBe('DELETE')
    expect(only().url).toBe('/api/project-favorites/17')
  })

  // The hub's, not the node's: a topic is a piece of work an operator is paying
  // attention to. A project-backed one is accepted (202) with its durable
  // lifecycle beside the topic, and the caller gets the topic either way.
  it('creates a project topic on the hub and unwraps the acceptance', async () => {
    answer = () => ({
      status: 202,
      body: {
        topic: {
          id: 'tpc_2',
          name: 'reverse tunnel',
          repo: 'acme/payments-api',
          dir: '/srv/projects/payments-api',
          createdAt: '2026-08-24T10:00:00.000Z',
        },
        lifecycle: {
          topicId: 'tpc_2',
          state: 'preparing',
          generation: 1,
          revision: 1,
          profile: {},
          operation: { id: 'opn_1', kind: 'prepare', status: 'accepted', generation: 1 },
        },
      },
    })

    const topic = await client.createTopic({
      nodeId: 'nod_1',
      name: 'reverse tunnel',
      projectId: 17,
      dir: '/srv/projects/payments-api',
      requestId: 'req_project',
      docker: false,
    })

    expect(topic.id).toBe('tpc_2')
    expect(only().method).toBe('POST')
    expect(only().url).toBe('/api/topics')
    expect(only().body).toBe(
      JSON.stringify({
        requestId: 'req_project',
        nodeId: 'nod_1',
        name: 'reverse tunnel',
        projectId: 17,
        dir: '/srv/projects/payments-api',
        docker: false,
      }),
    )
  })

  it('fences a reset with the lifecycle revision the caller observed', async () => {
    answer = () => ({ status: 204 })

    await client.resetTopic('tpc_2', 'hard', 7)

    expect(only().method).toBe('POST')
    expect(only().url).toBe('/api/topics/tpc_2/reset')
    expect(only().body).toBe(JSON.stringify({ mode: 'hard', expectedRevision: 7 }))
  })

  it('preserves the current lifecycle from a stale reset refusal', async () => {
    const lifecycle = {
      topicId: 'tpc_2',
      state: 'failed',
      generation: 1,
      revision: 9,
      profile: {},
    }
    const current = { ...lifecycle, error: 'stale revision' }
    answer = () => ({ status: 409, body: current })

    const failure = await client.resetTopic('tpc_2', 'soft', 7).catch((error: unknown) => error)

    expect(failure).toBeInstanceOf(ApiError)
    expect((failure as ApiError).detail).toEqual(current)
    expect(lifecycleFromConflict(failure)).toEqual(lifecycle)
    expect(lifecycleFromConflict(new ApiError(500, 'not a conflict', current))).toBeUndefined()
  })

  // The probe the create dialog runs before Create is pressable: proxied to
  // the node, fresh every time, never cached on any side.
  it('probes a node for Sandbox through the proxy, repo in the body', async () => {
    answer = () => ({ status: 200, body: { capable: true, eligible: true, dir: '/srv/p' } })

    const probed = await client.probeSandbox('nod_1', '17', true)

    expect(only().method).toBe('POST')
    expect(only().url).toBe('/api/nodes/nod_1/sandbox-probes')
    expect(only().body).toBe(JSON.stringify({ projectId: 17, clone: true }))
    expect(probed).toEqual({ capable: true, eligible: true, dir: '/srv/p' })
  })

  // The same question asked by a screen that is only reporting: no clone, and
  // an empty dir back for a project the node does not have checked out.
  it('can ask a node about a project without cloning it there', async () => {
    answer = () => ({ status: 200, body: { capable: true, eligible: false, dir: '' } })

    const probed = await client.probeSandbox('nod_1', '17', false)

    expect(only().body).toBe(JSON.stringify({ projectId: 17, clone: false }))
    expect(probed).toEqual({ capable: true, eligible: false, dir: '' })
  })

  it('appends allowed hosts to the hub project config', async () => {
    answer = () => ({
      status: 200,
      body: {
        yaml: 'network:\n  allow: [api.example.com]\n',
        generation: 5,
        present: true,
        dockerfile: '',
        dockerfileEnabled: false,
      },
    })

    const config = await client.appendProjectAllow('17', [
      'api.example.com',
      '.githubusercontent.com',
    ])

    expect(only().method).toBe('PUT')
    expect(only().url).toBe('/api/project-config/17/allow')
    expect(only().body).toBe(
      JSON.stringify({ hosts: ['api.example.com', '.githubusercontent.com'] }),
    )
    expect(config.generation).toBe(5)
  })

  it("asks the hub for a sandboxed topic's config drift", async () => {
    answer = () => ({
      status: 200,
      body: {
        recorded: true,
        changed: true,
        buildKnown: true,
        buildChanged: false,
        runtimeChanged: true,
      },
    })

    const drift = await client.topicConfigDrift('tpc_2')

    expect(only().method).toBe('GET')
    expect(only().url).toBe('/api/topics/tpc_2/config-drift')
    expect(drift).toEqual({
      recorded: true,
      changed: true,
      buildKnown: true,
      buildChanged: false,
      runtimeChanged: true,
    })
  })

  it("reads the hub's exact denial classifications and policy generations", async () => {
    answer = () => ({
      status: 200,
      body: {
        denials: [
          {
            direction: 'egress',
            protocol: 'tcp',
            peerKind: 'domain',
            peer: 'api.example.com',
            port: '443',
            hostname: 'api.example.com',
            count: 2,
            firstSeen: '2026-08-18T00:00:00Z',
            lastSeen: '2026-08-18T00:01:00Z',
            state: 'pending-restart',
          },
        ],
        policyAvailable: true,
        changesPending: true,
        currentGeneration: 5,
        appliedGeneration: 4,
      },
    })

    const report = await client.topicDenials('tpc_2')

    expect(only().method).toBe('GET')
    expect(only().url).toBe('/api/topics/tpc_2/denials')
    expect(report).toMatchObject({
      denials: [{ state: 'pending-restart' }],
      policyAvailable: true,
      changesPending: true,
      currentGeneration: 5,
      appliedGeneration: 4,
    })
  })

  it('renames a topic on the hub, and the node never hears about it', async () => {
    answer = () => ({ status: 204 })

    await client.renameTopic('tpc_2', 'renamed')

    expect(only().method).toBe('PATCH')
    expect(only().url).toBe('/api/topics/tpc_2')
  })

  it('deletes a topic on the hub, which kills what is under it', async () => {
    answer = () => ({ status: 204 })

    await client.deleteTopic('tpc_2')

    expect(only().method).toBe('DELETE')
    expect(only().url).toBe('/api/topics/tpc_2')
  })

  // The hub's own opinion of a topic, which is why this is not a node path —
  // suspending its sandbox on archive is the hub's errand, not this client's.
  it('archives a topic through the hub, not a node path', async () => {
    answer = () => ({
      status: 200,
      body: { nodeId: 'nod_1', topicId: 'tpc_2', archived: true },
    })

    await client.setTopicView('nod_1', 'tpc_2', { archived: true })

    expect(only().method).toBe('PUT')
    expect(only().url).toBe('/api/topic-views/nod_1/tpc_2')
    expect(only().body).toBe(JSON.stringify({ archived: true }))
  })

  it('stops a topic in the hub', async () => {
    answer = () => ({
      status: 200,
      body: { nodeId: 'nod_1', topicId: 'tpc_2', archived: false, stopped: true },
    })

    await client.setTopicView('nod_1', 'tpc_2', { stopped: true })

    expect(only().method).toBe('PUT')
    expect(only().url).toBe('/api/topic-views/nod_1/tpc_2')
    expect(only().body).toBe(JSON.stringify({ stopped: true }))
  })

  it('opens and closes terminals through Hub routes', async () => {
    answer = () => ({ status: 200, body: { id: 'trm_1' } })

    await client.openTerminal('tpc_2')
    answer = () => ({ status: 204 })
    await client.closeTerminal('tpc_2', 'trm_1', true)

    expect(asked.map(({ method, url }) => ({ method, url }))).toEqual([
      { method: 'POST', url: '/api/topics/tpc_2/terminals' },
      { method: 'DELETE', url: '/api/topics/tpc_2/terminals/trm_1?force=true' },
    ])
  })

  it("raises the hub's own words when it refuses", async () => {
    answer = () => ({ status: 502, body: { error: 'that node is not connected to this hub' } })

    await expect(client.nodes()).rejects.toThrow('that node is not connected to this hub')
  })

  it('raises the status when a failure has nothing to say', async () => {
    answer = () => ({ status: 503 })

    await expect(client.nodes()).rejects.toThrow('request failed with status 503')
  })

  it('says which status a failure was, so a caller can tell them apart', async () => {
    answer = () => ({ status: 404, body: { error: 'no such node' } })

    const failure = await client.nodes().catch((error: unknown) => error)

    expect(failure).toBeInstanceOf(ApiError)
    expect((failure as ApiError).status).toBe(404)
  })

  it('probes a node by asking it something, and says what came back', async () => {
    answer = () => ({ status: 200, body: { projectDir: '/srv' } })

    const probe = await client.probeNode('nod_1')

    expect(probe.ok).toBe(true)
    expect(only().url).toBe('/api/nodes/nod_1/health')
  })

  // A node that will not answer is the answer, not a failure to be thrown at a
  // screen that asked a question about it on purpose.
  it('answers a probe of a node that is not there instead of failing', async () => {
    answer = () => ({ status: 502, body: { error: 'that node is not connected to this hub' } })

    const probe = await client.probeNode('nod_1')

    expect(probe).toMatchObject({ ok: false, detail: 'that node is not connected to this hub' })
  })

  it('buys a node ticket for a terminal socket', async () => {
    answer = () => ({ status: 200, body: { ticket: 'tkt/1', expiresIn: 30 } })

    const url = await client.terminalAttachUrl('nod_1', 'ter_1')

    expect(only().method).toBe('POST')
    expect(only().url).toBe('/api/nodes/nod_1/attach-ticket')
    expect(url).toBe(
      `${client.origin.replace('http', 'ws')}/attach/nod_1/terminals/ter_1?ticket=tkt%2F1`,
    )
  })

  it('persists both relay Host rewrite choices while relay is disabled', async () => {
    for (const rewriteHost of [true, false]) {
      answer = () => ({ status: 200, body: { enabled: false, rewriteHost } })
      expect(await client.setRelaySettings(rewriteHost)).toEqual({ enabled: false, rewriteHost })
    }
    expect(asked.map(({ method, url, body }) => ({ method, url, body: JSON.parse(body) }))).toEqual(
      [
        { method: 'PUT', url: '/api/settings/relay', body: { rewriteHost: true } },
        { method: 'PUT', url: '/api/settings/relay', body: { rewriteHost: false } },
      ],
    )
  })

  it('opens relay leases with an omitted default or explicit false and the exact backend result', async () => {
    const result = {
      leaseId: 'lease',
      url: 'https://lease.proxy.test/',
      bootstrapUrl: 'https://lease.proxy.test/__distributed/bootstrap?t=once&to=%2F',
    }
    answer = () => ({ status: 201, body: result })
    expect(await client.openRelayLease('topic/id', { port: 3000, scheme: 'https' })).toEqual(result)
    expect(await client.openRelayLease('topic/id', { port: 3000, rewriteHost: false })).toEqual(
      result,
    )
    expect(asked.map(({ method, url, body }) => ({ method, url, body: JSON.parse(body) }))).toEqual(
      [
        {
          method: 'POST',
          url: '/api/topics/topic%2Fid/relay-leases',
          body: { port: 3000, scheme: 'https' },
        },
        {
          method: 'POST',
          url: '/api/topics/topic%2Fid/relay-leases',
          body: { port: 3000, rewriteHost: false },
        },
      ],
    )
  })

  it('reads the shell list and replaces it whole', async () => {
    answer = (request) => ({
      status: 200,
      body:
        request.method === 'GET'
          ? {
              github: { connected: false, logins: [] },
              ssh: emptySSHStatus(),
              registries: [],
              launch: { shells: { entries: [{ kind: 'sh', enabled: true }] } },
            }
          : {},
    })

    const settings = await client.settings()
    const shells: ShellList = {
      entries: [
        { kind: 'custom', enabled: true, paths: ['/bin/zsh'], args: ['-l'] },
        { kind: 'sh', enabled: true },
      ],
    }
    await client.setShells(shells)

    expect(settings.launch.shells.entries).toEqual([{ kind: 'sh', enabled: true }])
    expect(asked.map(({ method, url }) => ({ method, url }))).toEqual([
      { method: 'GET', url: '/api/settings' },
      { method: 'PUT', url: '/api/settings/shells' },
    ])
    expect(JSON.parse(asked[1]?.body ?? '')).toEqual(shells)
  })

  // The repository is the last segment of the route and keeps its slash: each
  // half is escaped on its own, so a name a URL would otherwise eat still finds
  // the wildcard route.
  it("reads a project's summed denials, with the repository's slash intact", async () => {
    answer = () => ({
      status: 200,
      body: {
        destinations: [
          {
            direction: 'egress',
            protocol: 'tcp',
            peerKind: 'domain',
            peer: 'registry.npmjs.org',
            port: '443',
            hostname: '',
            packets: 10,
            topics: 2,
            firstSeen: '2026-08-18T09:00:00.000Z',
            lastSeen: '2026-08-18T09:01:00.000Z',
            allow: 'registry.npmjs.org:443',
          },
        ],
      },
    })

    const denials = await client.projectDenials('17')

    expect(only().method).toBe('GET')
    expect(only().url).toBe('/api/project-denials/17')
    expect(denials.destinations[0]?.packets).toBe(10)
  })

  it('asks a node for one directory, with the root and the path encoded', async () => {
    answer = () => ({ status: 200, body: { entries: [], truncated: false } })

    const list = await client.listFiles('nod_1', '/srv/work', '/srv/work/a dir')

    expect(only().method).toBe('GET')
    expect(only().url).toBe('/api/nodes/nod_1/files?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fa+dir')
    expect(list.entries).toEqual([])
  })

  // Bytes rather than a URL to point an anchor at, because the request needs
  // the credential and an href cannot carry one.
  it('reads a file off a node as bytes, with the version they carry', async () => {
    answer = () => ({
      status: 200,
      body: { anything: 'the bytes are the point' },
      headers: { etag: '"1712-40"' },
    })

    const got = await client.readFile('nod_1', '/srv/work', '/srv/work/notes.md')

    expect(only().url).toBe(
      '/api/nodes/nod_1/files/content?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fnotes.md',
    )
    expect(await got.bytes.text()).toBe(JSON.stringify({ anything: 'the bytes are the point' }))
    // Quoted exactly as the header spells it: what goes back on the save is
    // what came off the read, and nothing in the client unwraps it.
    expect(got.etag).toBe('"1712-40"')
  })

  it('writes a file to a node, saying overwrite only when it means it', async () => {
    answer = () => ({ status: 204, headers: { etag: '"uploaded"' } })

    const written = await client.writeFile(
      'nod_1',
      '/srv/work',
      '/srv/work/new.txt',
      new Blob(['hello']),
      { overwrite: false },
    )

    expect(only().method).toBe('PUT')
    // No `overwrite=false` on the wire: absent already means false, and the
    // 409 an existing file answers is what lets a drop ask before replacing.
    expect(only().url).toBe(
      '/api/nodes/nod_1/files?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fnew.txt',
    )
    expect(only().body).toBe('hello')
    expect(written).toEqual({ kind: 'written', etag: '"uploaded"' })
  })

  it('writes over a file once the operator has said so', async () => {
    answer = () => ({ status: 204, headers: { etag: '"uploaded"' } })

    await client.writeFile('nod_1', '/srv/work', '/srv/work/new.txt', new Blob(['again']), {
      overwrite: true,
    })

    expect(only().url).toBe(
      '/api/nodes/nod_1/files?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fnew.txt&overwrite=true',
    )
  })

  // The editor's half of the same route: a version instead of an overwrite,
  // and the version the write made comes back for the save after it.
  it('saves against the version a file was read at', async () => {
    answer = () => ({ status: 204, headers: { etag: '"1999-12"' } })

    const written = await client.writeFile(
      'nod_1',
      '/srv/work',
      '/srv/work/notes.md',
      new Blob(['edited']),
      { etag: '"1712-40"' },
    )

    expect(only().url).toBe(
      '/api/nodes/nod_1/files?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fnotes.md&etag=%221712-40%22',
    )
    expect(written).toEqual({ kind: 'written', etag: '"1999-12"' })
  })

  it.each([undefined, ''])('refuses file responses with a missing validator (%s)', async (etag) => {
    const headers: Record<string, string> = etag === undefined ? {} : { etag }
    answer = () => ({ status: 200, body: {}, headers })
    await expect(client.readFile('nod_1', '/srv/work', '/srv/work/notes.md')).rejects.toThrow(
      'file response is missing its content validator',
    )

    answer = () => ({ status: 204, headers })
    await expect(
      client.writeFile('nod_1', '/srv/work', '/srv/work/notes.md', new Blob(['edit']), {
        etag: '"read"',
      }),
    ).rejects.toThrow('file response is missing its content validator')
  })

  // A precondition the file no longer meets is an answer, not a throw: the
  // caller has a question for the operator and the version it needs to ask it.
  it('answers a refused precondition with the version the file carries now', async () => {
    answer = () => ({
      status: 412,
      body: {
        error: 'write "notes.md": it is now "2000-13": changed since it was read',
        etag: '"2000-13"',
      },
    })

    const written = await client.writeFile(
      'nod_1',
      '/srv/work',
      '/srv/work/notes.md',
      new Blob(['edited']),
      { etag: '"1712-40"' },
    )

    expect(written.kind).toBe('stale')
    expect(written.etag).toBe('"2000-13"')
  })

  // The other 412: nothing is at the path at all, which the node says with an
  // empty version rather than with a 404, because the caller named a version.
  it('says an empty version when the file the save named has gone', async () => {
    answer = () => ({
      status: 412,
      body: {
        error: 'write "notes.md": nothing is there now: changed since it was read',
        etag: '',
      },
    })

    const written = await client.writeFile(
      'nod_1',
      '/srv/work',
      '/srv/work/notes.md',
      new Blob(['edited']),
      { etag: '"1712-40"' },
    )

    expect(written).toEqual({
      kind: 'stale',
      etag: '',
      message: 'write "notes.md": nothing is there now: changed since it was read',
    })
  })

  // Everything else still throws: an upload that found a file in the way is a
  // 409 the caller catches, and turning it into a result would hide it.
  it('throws on a write refused for any other reason', async () => {
    answer = () => ({ status: 409, body: { error: '"new.txt": already exists' } })

    await expect(
      client.writeFile('nod_1', '/srv/work', '/srv/work/new.txt', new Blob(['hi']), {}),
    ).rejects.toThrow('already exists')
  })

  it('deletes a tree only when told the deletion is recursive', async () => {
    answer = () => ({ status: 204 })

    await client.deleteFile('nod_1', '/srv/work', '/srv/work/scratch', true)

    expect(only().method).toBe('DELETE')
    expect(only().url).toBe(
      '/api/nodes/nod_1/files?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fscratch&recursive=true',
    )
  })

  it('renames an entry, saying overwrite only when it means it', async () => {
    answer = () => ({ status: 204 })

    await client.moveFile('nod_1', '/srv/work', '/srv/work/old.txt', '/srv/work/new.txt', false)

    expect(only().method).toBe('POST')
    expect(only().url).toBe(
      '/api/nodes/nod_1/files/move?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fold.txt&to=%2Fsrv%2Fwork%2Fnew.txt',
    )

    asked.length = 0
    await client.moveFile('nod_1', '/srv/work', '/srv/work/old.txt', '/srv/work/new.txt', true)
    expect(only().url).toBe(
      '/api/nodes/nod_1/files/move?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fold.txt&to=%2Fsrv%2Fwork%2Fnew.txt&overwrite=true',
    )
  })

  it('makes one directory', async () => {
    answer = () => ({ status: 204 })

    await client.createEntry('nod_1', '/srv/work', '/srv/work/docs', true)

    expect(only().method).toBe('POST')
    expect(only().url).toBe(
      '/api/nodes/nod_1/files/create?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fdocs&dir=true',
    )
  })

  // The browsed topic rides every file request: a project's checkout is
  // shared by all its topics, so the root alone does not say whose VM to ask.
  it('names the topic being browsed on every file request', async () => {
    const topic = { id: 'tpc_9' }
    answer = () => ({ status: 200, body: { entries: [], truncated: false } })
    await client.listFiles('nod_1', '/srv/work', '/srv/work', topic)
    expect(only().url).toBe(
      '/api/nodes/nod_1/files?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork&topic=tpc_9',
    )

    asked.length = 0
    answer = () => ({ status: 200, body: {}, headers: { etag: '"1-2"' } })
    await client.readFile('nod_1', '/srv/work', '/srv/work/notes.md', topic)
    expect(only().url).toBe(
      '/api/nodes/nod_1/files/content?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fnotes.md&topic=tpc_9',
    )

    asked.length = 0
    answer = () => ({ status: 204, headers: { etag: '"uploaded"' } })
    await client.writeFile(
      'nod_1',
      '/srv/work',
      '/srv/work/new.txt',
      new Blob(['hi']),
      { overwrite: true },
      topic,
    )
    expect(only().url).toBe(
      '/api/nodes/nod_1/files?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fnew.txt&overwrite=true&topic=tpc_9',
    )

    asked.length = 0
    answer = () => ({ status: 204 })
    await client.deleteFile('nod_1', '/srv/work', '/srv/work/old.txt', false, topic)
    expect(only().url).toBe(
      '/api/nodes/nod_1/files?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fold.txt&topic=tpc_9',
    )

    asked.length = 0
    answer = () => ({ status: 204 })
    await client.moveFile(
      'nod_1',
      '/srv/work',
      '/srv/work/old.txt',
      '/srv/work/new.txt',
      false,
      topic,
    )
    expect(only().url).toBe(
      '/api/nodes/nod_1/files/move?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fold.txt&to=%2Fsrv%2Fwork%2Fnew.txt&topic=tpc_9',
    )

    asked.length = 0
    answer = () => ({ status: 204 })
    await client.createEntry('nod_1', '/srv/work', '/srv/work/docs', true, topic)
    expect(only().url).toBe(
      '/api/nodes/nod_1/files/create?root=%2Fsrv%2Fwork&path=%2Fsrv%2Fwork%2Fdocs&dir=true&topic=tpc_9',
    )
  })
})

// A hub behind a proxy answers under a path, and every URL the client builds
// has to start from it — including the socket, which is not built from the
// same string as the rest.
describe('a client pointed at a hub under a path', () => {
  it('puts every request beneath it', async () => {
    const { port } = hub.address() as AddressInfo
    const proxied = createClient(`http://127.0.0.1:${port}/hub/`, { tokens })
    answer = () => ({ status: 200, body: { ticket: 'tkt', expiresIn: 30 } })

    const url = await proxied.terminalAttachUrl('nod_1', 'ter_1')

    expect(only().url).toBe('/hub/api/nodes/nod_1/attach-ticket')
    expect(url).toBe(`ws://127.0.0.1:${port}/hub/attach/nod_1/terminals/ter_1?ticket=tkt`)
  })
})
