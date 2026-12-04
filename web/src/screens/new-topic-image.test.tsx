// @vitest-environment jsdom
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'

import { createClient } from '../api/client.ts'
import type { NodeView, Overview, Repository } from '../api/types.ts'
import { NewTopic } from './new-topic.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

/**
 * Waits for the dialog to reflect an answer that is on its way — the probe, the
 * image listing, the create. A condition rather than a duration: the hub here
 * is a real server on loopback and its answers land when they land.
 */
async function settle(done: () => boolean) {
  for (let attempt = 0; attempt < 200; attempt += 1) {
    if (done()) return
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 10))
    })
  }
  throw new Error('the dialog never settled')
}

const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
})

const node: NodeView = {
  id: 'nod_1',
  name: 'MS-A1',
  displayName: '',
  connected: true,
  home: '/home/op',
  projectDir: '/home/op/projects',
  canCheckout: true,
  health: { sandbox: { supported: true, healthy: true, reason: '' } },
} as NodeView

const repositories: Repository[] = [
  {
    projectId: 1,
    namespace: 'oldco/distributed',
    provider: 'github',
    instance: 'https://github.com',
    upstreamId: 51,
    source: null,
    webUrl: 'https://github.com/oldco/distributed',
    defaultBranch: 'main',
    description: '',
    activityAt: null,
    private: false,
  },
]
const overview: Overview = {
  browserRequests: [],
  topics: [],
  unreachable: [],
  ending: [],
  nodeNotices: {},
}

/**
 * The hub this dialog talks to: a real server on loopback, answering the four
 * routes the dialog reaches for. `images` decides what `GET /sandbox/images`
 * does — the listing, or the refusal an unusable ghcr.io credential gives.
 */
type HubAnswers = {
  versions?: string[]
  refusal?: string
  storageRefusal?: () => string | undefined
  probeFailure?: { stage: string; error: string }
  probe?: Record<string, unknown>
  createRefusal?: { status: number; error: string }
  loseCreateResponse?: boolean
}

async function hub(images: HubAnswers) {
  const created: Record<string, unknown>[] = []
  const requests: string[] = []
  const server = createServer((request, response) => {
    const url = request.url ?? ''
    requests.push(url)
    const json = (status: number, body: unknown) =>
      response.writeHead(status, { 'content-type': 'application/json' }).end(JSON.stringify(body))
    if (url.endsWith('/fleet')) return json(200, { revision: 0, credentials: [], machines: [] })
    if (url.endsWith('/mcp/catalog')) return json(200, { tools: [], overrides: {} })
    if (url.endsWith('/settings/sandbox-storage')) {
      const refusal = images.storageRefusal?.()
      if (refusal !== undefined) return json(503, { error: refusal })
      return json(200, { enabled: true })
    }
    if (url.endsWith('/sandbox/images')) {
      if (images.refusal !== undefined) return json(502, { error: images.refusal })

      const versions = images.versions ?? ['3.1.0', '3.0.0']
      return json(200, { current: '3.1.0', versions })
    }
    if (url.includes('/sandbox-probes')) {
      if (images.probeFailure) return json(200, { failure: images.probeFailure })
      return json(200, {
        integrations: { profiles: null, registries: null, secrets: null },
        registryHosts: null,
        registryDiscovery: null,
        capable: true,
        eligible: true,
        dir: '/home/op/projects/distributed',
        ...images.probe,
      })
    }
    if (url.endsWith('/topics') && request.method === 'POST') {
      const chunks: Buffer[] = []
      request.on('data', (chunk: Buffer) => chunks.push(chunk))
      request.on('end', () => {
        created.push(JSON.parse(Buffer.concat(chunks).toString()))
        if (images.loseCreateResponse) {
          response.destroy()
          return
        }
        if (images.createRefusal)
          return json(images.createRefusal.status, { error: images.createRefusal.error })
        json(202, { topic: { id: 'tpc_1', name: 'distributed' } })
      })

      return
    }
    if (url.includes('/project-nodes')) return json(200, {})

    // Google status and anything else this dialog reads on the way.
    return json(200, { configured: false, connected: false, secretsAvailable: false })
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`)
  cleanup.push(async () => {
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })

  return { api, created, requests }
}

async function open(images: HubAnswers, available = repositories) {
  const { api, created, requests } = await hub(images)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () =>
    root.render(
      <NewTopic
        nodes={[node]}
        api={api}
        overview={overview}
        repositories={available}
        icons={[]}
        favorites={[]}
        projectNodes={[]}
        onProjectNode={() => undefined}
        onCancel={() => undefined}
        onStarted={() => undefined}
      />,
    ),
  )
  const named = (label: string) => document.querySelector<HTMLElement>(`[aria-label="${label}"]`)
  const button = (text: string) =>
    [...document.querySelectorAll('button')].find((candidate) => candidate.textContent === text)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })

  return { api, created, requests, named, button }
}

// Flush React updates while waiting for an observed rendered condition, not a fixed delay.
async function rendered(assertion: () => void) {
  await vi.waitFor(async () => {
    await act(async () => {})
    assertion()
  })
}

it('shows a probe failure with only the diagnostic in Details', async () => {
  const error =
    'check project configuration: Get "http://127.0.0.1:44639/sandbox/probe": context deadline exceeded'
  const page = await open({ probeFailure: { stage: 'Sandbox probe', error } })
  await rendered(() =>
    expect(document.querySelector('[role="alert"]')?.textContent).toBe(
      'Could not check oldco/distributed on MS-A1',
    ),
  )
  expect(page.button('Create')?.disabled).toBe(true)
  expect(document.body.textContent).not.toContain('could not be asked')
  const details = page.named('Details on oldco/distributed')
  if (!details) throw new Error('Missing probe Details control')
  await act(async () => details.click())
  await rendered(() => expect(document.body.textContent).toContain('Could not reach MS-A1'))
  const diagnostic = [...document.querySelectorAll('pre')].find((pre) => pre.textContent === error)
  expect(diagnostic).toBeDefined()
  expect(diagnostic?.closest('[role="dialog"]')?.textContent).toBe(`Could not reach MS-A1${error}`)
  expect(document.body.textContent).not.toContain('The node did not answer the hub')
  expect(document.body.textContent).not.toContain('Nothing can start there until it does.')
})

it.each(['github', 'gitlab'] as const)(
  'preserves the %s checkout-clone failure and authentication details',
  async (provider) => {
    const error = 'repository access denied'
    const page = await open(
      { probeFailure: { stage: 'checkout clone', error } },
      repositories.map((repository) => ({ ...repository, provider })),
    )
    await rendered(() =>
      expect(document.querySelector('[role="alert"]')?.textContent).toBe(
        'MS-A1 could not clone oldco/distributed',
      ),
    )
    expect(page.button('Create')?.disabled).toBe(true)
    const details = page.named('Details on oldco/distributed')
    if (!details) throw new Error('Missing clone Details control')
    await act(async () => details.click())
    await rendered(() => expect(document.body.textContent).toContain('Clone failed on MS-A1'))
    expect(document.body.textContent).toContain(error)
    expect(document.body.textContent).toContain(
      `The ${provider === 'gitlab' ? 'glab' : 'gh'} authentication on MS-A1 cannot access this repository.`,
    )
    expect(document.body.textContent).not.toContain('Could not reach MS-A1')
  },
)

it('shows a missing create response and retries the same request', async () => {
  const page = await open({ loseCreateResponse: true })
  await rendered(() => expect(page.button('Create')?.disabled).toBe(false))
  await act(async () => page.button('Create')?.click())
  await rendered(() =>
    expect(document.querySelector('[role="alert"]')?.textContent).toBe(
      'No response from the hub. Retry resends this request.',
    ),
  )
  expect(page.created).toHaveLength(1)
  expect(page.created[0]).not.toHaveProperty('sandboxed')
  expect(page.created[0]?.requestId).toEqual(expect.any(String))
  expect(document.body.textContent).not.toContain('the hub did not answer')
  expect(page.button('Cancel')?.disabled).toBe(true)
  expect(page.button('Retry')?.disabled).toBe(false)
  await act(async () => page.button('Retry')?.click())
  await rendered(() => expect(page.created).toHaveLength(2))
  expect(page.created[1]).toEqual(page.created[0])
  await rendered(() =>
    expect(document.querySelector('[role="alert"]')?.textContent).toBe(
      'No response from the hub. Retry resends this request.',
    ),
  )
})

it('preserves a definite create refusal without showing the lost-response message', async () => {
  const page = await open({ createRefusal: { status: 400, error: 'Invalid topic name' } })
  await rendered(() => expect(page.button('Create')?.disabled).toBe(false))
  await act(async () => page.button('Create')?.click())
  await rendered(() =>
    expect(document.querySelector('[role="alert"]')?.textContent).toBe('Invalid topic name'),
  )
  expect(page.created).toHaveLength(1)
  expect(page.button('Cancel')?.disabled).toBe(false)
  expect(page.button('Create')?.disabled).toBe(false)
  expect(document.body.textContent).not.toContain('No response from the hub')
})

it('shows an ambiguous server create failure as retryable', async () => {
  const page = await open({ createRefusal: { status: 503, error: 'Service unavailable' } })
  await rendered(() => expect(page.button('Create')?.disabled).toBe(false))
  await act(async () => page.button('Create')?.click())
  await rendered(() =>
    expect(document.querySelector('[role="alert"]')?.textContent).toBe(
      'No response from the hub. Retry resends this request.',
    ),
  )
  expect(page.created).toHaveLength(1)
  expect(page.button('Cancel')?.disabled).toBe(true)
  expect(page.button('Retry')?.disabled).toBe(false)
})

it('uses Request failed for a non-Error failure before topic creation', async () => {
  const page = await open({})
  await rendered(() => expect(page.button('Create')?.disabled).toBe(false))
  // A non-Error rejection cannot be produced by HTTP; inject that value at the API boundary.
  const remember = vi.spyOn(page.api, 'rememberProjectNode').mockRejectedValue('untyped rejection')
  try {
    await act(async () => page.button('Create')?.click())
    await rendered(() =>
      expect(document.querySelector('[role="alert"]')?.textContent).toBe('Request failed'),
    )
    expect(page.created).toEqual([])
    expect(document.body.textContent).not.toContain('that did not work')
    expect(page.button('Create')?.disabled).toBe(false)
  } finally {
    remember.mockRestore()
  }
})

it.each([false, true])(
  'creates an ad-hoc topic with no directory and sends Docker choice %s',
  async (docker) => {
    const page = await open({}, [])
    await settle(() => page.button('Create')?.disabled === false)
    expect(page.named('Directory')).toBeNull()
    const label = [...document.querySelectorAll('label')].find(
      (one) => one.textContent === 'Docker',
    )
    const toggle = label && document.getElementById(label.htmlFor)
    if (!toggle) throw new Error('Missing Docker switch')
    expect((toggle as HTMLInputElement).checked).toBe(false)
    if (docker) await act(async () => toggle.click())
    expect(page.requests.some((url) => url.includes('sandbox-probes'))).toBe(false)
    expect(page.requests.some((url) => url.includes('vault/probe'))).toBe(false)
    expect(page.requests.some((url) => url.endsWith('/adhoc-sandbox-config'))).toBe(false)
    await act(async () => page.button('Create')?.click())
    await settle(() => page.created.length === 1)
    expect(page.created[0]).toMatchObject({ projectId: 0 })
    expect(page.created[0]).not.toHaveProperty('dir')
    expect(page.created[0]?.docker).toBe(docker ? true : undefined)
  },
)

it('rechecks a failed project Docker default read and restores its switch', async () => {
  let refuse = true
  const page = await open({
    storageRefusal: () => (refuse ? 'the storage settings are unavailable' : undefined),
  })
  const docker = () => document.querySelector<HTMLInputElement>('input[name="docker"]')
  const storageReads = () =>
    page.requests.filter((url) => url.endsWith('/settings/sandbox-storage')).length
  await settle(
    () =>
      document
        .querySelector('[role="alert"]')
        ?.textContent?.includes('the storage settings are unavailable') === true,
  )
  await settle(() => page.button('Create')?.disabled === false)
  expect(docker()).toBeNull()
  expect(storageReads()).toBe(1)
  expect(page.button('Retry')).toBeUndefined()
  refuse = false
  const recheck = page.button('Recheck configuration')
  if (!recheck) throw new Error('Missing Recheck configuration control')
  await act(async () => recheck.click())
  await settle(() => docker() !== null)
  expect(storageReads()).toBe(2)
  expect(docker()?.checked).toBe(true)
  expect(document.querySelector('[role="alert"]')).toBeNull()
  await settle(() => page.button('Create')?.disabled === false)
})

it('offers the image versions on a sandboxed topic and pins the one chosen', async () => {
  const page = await open({})
  // Both answers the dialog waits for — the probe and the listing — are in
  // flight, and Create is what says they both landed.
  await settle(() => page.button('Create')?.disabled === false)
  const trigger = page.named('Image')
  if (!trigger) throw new Error('no image picker')
  expect(trigger.textContent).toContain('Current (3.1.0)')
  // A version number, not the repository path the field is sized for. jsdom
  // measures nothing, so the width is asserted as the rule that sets it.
  expect(trigger.className).toContain('w-1/2')

  await act(async () => trigger.click())
  const older = [...document.querySelectorAll('[role="option"]')].find(
    (option) => option.textContent === '3.0.0',
  )
  if (!(older instanceof HTMLElement)) throw new Error('no 3.0.0 option')
  await act(async () => older.click())

  const create = page.button('Create')
  if (!create) throw new Error('no create button')
  await act(async () => create.click())
  await settle(() => page.created.length === 1)
  expect(page.created[0]).toMatchObject({ imageTag: '3.0.0' })
  expect(page.created[0]).toMatchObject({ mcp: false, mcpOverrides: {} })
})

it('asks for no provider and creates the topic with Create', async () => {
  const page = await open({})
  await settle(() => page.button('Create')?.disabled === false)
  expect(document.body.textContent).not.toContain('Provider')
  expect(page.named('Provider & harness')).toBeNull()
  const primaries = [...document.querySelectorAll<HTMLButtonElement>('button.btn-primary')]
  expect(primaries.map((button) => button.textContent)).toEqual(['Create'])
  expect(page.button('Create & spawn')).toBeUndefined()
  await act(async () => primaries[0]?.click())
  await settle(() => page.created.length === 1)
  expect(page.created[0]).not.toHaveProperty('harness')
})

it('creates a GitLab-only project topic using its local ID', async () => {
  const repository: Repository = {
    projectId: 71,
    provider: 'gitlab',
    instance: 'https://gitlab.example/deployment',
    namespace: 'acme/platform/infra',
    upstreamId: 9001,
    description: '',
    defaultBranch: 'main',
    activityAt: null,
    private: true,
    webUrl: 'https://gitlab.example/deployment/acme/platform/infra',
    source: null,
  }
  const page = await open({}, [repository])
  await settle(() => page.button('Create')?.disabled === false)
  expect(document.body.textContent).toContain(repository.namespace)
  const create = page.button('Create')
  if (!create) throw new Error('Missing create control')
  await act(async () => create.click())
  await settle(() => page.created.length === 1)
  expect(page.created[0]).toMatchObject({ projectId: 71 })
  expect(page.created[0]).not.toHaveProperty('repo')
})

it('has no Placement field: every topic runs in a sandbox', async () => {
  const page = await open({})
  await settle(() => page.button('Create')?.disabled === false)
  expect(page.named('Placement')).toBeNull()
  expect(document.querySelector('[value="host"], [value="sandbox"]')).toBeNull()
  expect(
    [...document.querySelectorAll('label, legend')].map((label) => label.textContent),
  ).not.toContain('Placement')
  expect(page.named('Image')).not.toBeNull()

  await act(async () => page.button('Create')?.click())
  await settle(() => page.created.length === 1)
  expect(page.created[0]).not.toHaveProperty('sandboxed')
  expect(page.created[0]).toMatchObject({ imageTag: '3.1.0', dir: '/home/op/projects/distributed' })
})

it.each([
  [{ eligible: false }, 'Sandbox not set up'],
  [{ capable: false, reason: 'no hypervisor' }, 'Sandbox not on this node'],
])('says in the footer why a project cannot start a sandbox here (%o)', async (probe, said) => {
  const page = await open({ probe })
  await settle(() => document.querySelector('[role="alert"]')?.textContent?.includes(said) === true)
  expect(page.button('Create')?.disabled).toBe(true)
  expect(page.named('Placement')).toBeNull()
})

it('lists a node that cannot run sandboxes as unusable and creates nothing on it', async () => {
  const { api, created } = await hub({})
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const incapable = {
    ...node,
    health: { sandbox: { supported: false, healthy: false, reason: 'no sandbox support' } },
  } as NodeView
  await act(async () =>
    root.render(
      <NewTopic
        nodes={[incapable]}
        api={api}
        overview={overview}
        repositories={repositories}
        icons={[]}
        favorites={[]}
        projectNodes={[]}
        onProjectNode={() => undefined}
        onCancel={() => undefined}
        onStarted={() => undefined}
      />,
    ),
  )
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  const radio = await vi.waitFor(() => {
    const found = document.querySelector<HTMLElement>(
      '[role="radiogroup"][aria-label="Node"] [role="radio"]',
    )
    if (!found) throw new Error('no node option')
    return found
  })
  expect(radio.textContent).toContain('no sandbox')
  expect(radio.getAttribute('aria-disabled')).toBe('true')
  const create = [...document.querySelectorAll('button')].find(
    (one) => one.textContent === 'Create',
  )
  expect(create?.disabled).toBe(true)
  expect(created).toEqual([])
})

it('sends the sandbox MCP selection with topic creation', async () => {
  const page = await open({})
  await settle(() => page.button('Create')?.disabled === false)
  const label = [...document.querySelectorAll('label')].find(
    (label) => label.textContent === 'Distributed MCP server',
  )
  const toggle = label && document.getElementById(label.htmlFor)
  if (!toggle) throw new Error('Missing MCP switch')
  await act(async () => toggle.click())
  const create = page.button('Create')
  if (!create) throw new Error('Missing create button')
  await act(async () => create.click())
  await settle(() => page.created.length === 1)
  expect(page.created[0]).toMatchObject({ mcp: true, mcpOverrides: {} })
})

it.each([
  { turnOff: false, want: true },
  { turnOff: true, want: false },
])(
  'creates with the Claude Desktop switch on by default (turned off: $turnOff)',
  async ({ turnOff, want }) => {
    const page = await open({})
    await settle(() => page.button('Create')?.disabled === false)
    const toggle = document.querySelector<HTMLElement>(
      '[role="switch"][aria-labelledby="switch-claude-desktop-label"]',
    )
    if (!toggle) throw new Error('Missing Claude Desktop switch')
    expect(toggle.getAttribute('aria-checked')).toBe('true')
    if (turnOff) await act(async () => toggle.click())
    const create = page.button('Create')
    if (!create) throw new Error('Missing create button')
    await act(async () => create.click())
    await settle(() => page.created.length === 1)
    expect(page.created[0]).toMatchObject({ claudeDesktop: want })
  },
)

it('says why the versions could not be read and creates nothing', async () => {
  const page = await open({ refusal: 'ghcr.io refused to list the published versions' })
  // The probe answering is the precondition: Create being disabled then means
  // the listing and not an unfinished probe.
  await settle(() => page.requests.some((url) => url.includes('/sandbox-probes')))
  await settle(() => page.named('Image') !== null)
  await settle(
    () =>
      document.body.textContent?.includes('ghcr.io refused to list the published versions') ===
      true,
  )
  expect(page.button('Create')?.disabled).toBe(true)
})
