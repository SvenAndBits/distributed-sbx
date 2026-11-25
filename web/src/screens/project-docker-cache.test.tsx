// @vitest-environment jsdom
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { setImmediate } from 'node:timers'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it } from 'vitest'
import { createClient } from '../api/client.ts'
import type { DockerCacheReport } from '../api/protocol.ts'
import type { NodeView } from '../api/types.ts'
import { ProjectDockerCache } from './project-docker-cache.tsx'
import { MIB } from './storage-controls.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
})
const current: DockerCacheReport = {
  project: 42,
  node: 'linux',
  goldenId: 'golden-1',
  refs: ['postgres:16', 'redis:7'],
  builtAt: '2026-11-04T09:42:00Z',
  sizeBytes: 896 * MIB,
  allocatedBytes: 624 * MIB,
  state: 'current',
  skipped: [],
  failure: '',
}

const node = (id: string, connected = true): NodeView => ({
  id,
  name: id,
  displayName: '',
  connected,
  platform: 'linux/amd64',
  version: 'test',
  projectDir: '/projects',
  home: '/home/operator',
  sandboxLogRoot: '',
  sandboxDiagnosticsRoot: '',
  canCheckout: true,
  enrolledAt: '',
  lastSeenAt: '',
})

function gate() {
  let release = () => {}
  const promise = new Promise<void>((resolve) => {
    release = resolve
  })
  cleanup.push(async () => release())
  return { promise, release }
}

async function until(check: () => void) {
  const deadline = Date.now() + 5000
  for (;;) {
    await act(async () => {
      await new Promise<void>((resolve) => setImmediate(resolve))
    })
    try {
      check()
      return
    } catch (error) {
      if (Date.now() >= deadline) throw error
    }
  }
}
function button(name: string, within: ParentNode = document) {
  const found = [...within.querySelectorAll<HTMLButtonElement>('button')].find(
    (one) => one.getAttribute('aria-label') === name || one.textContent?.trim() === name,
  )
  if (!found) throw new Error(`Button ${name} is required`)
  return found
}
async function click(name: string, within: ParentNode = document) {
  await act(async () => button(name, within).click())
}

async function fixture(
  reports = [current],
  blockedRead?: Promise<void>,
  nodes: NodeView[] = [node('linux'), node('mac')],
) {
  const state = {
    reports,
    readFailure: '',
    writeFailure: '',
    readGate: blockedRead,
    writeGate: undefined as Promise<void> | undefined,
  }
  const writes: { path: string; body: { projectId: number; nodeId: string } }[] = []
  const reads: string[] = []
  const server = createServer(async (request, response) => {
    response.setHeader('content-type', 'application/json')
    if (request.method === 'GET') {
      reads.push(request.url ?? '')
      const snapshot = state.reports
      await state.readGate
      const failure = state.readFailure
      response
        .writeHead(failure ? 503 : 200)
        .end(JSON.stringify(failure ? { error: failure } : snapshot))
      return
    }
    const chunks: Buffer[] = []
    for await (const chunk of request) chunks.push(Buffer.from(chunk))
    writes.push({ path: request.url ?? '', body: JSON.parse(Buffer.concat(chunks).toString()) })
    await state.writeGate
    response
      .writeHead(state.writeFailure ? 502 : 202)
      .end(JSON.stringify(state.writeFailure ? { error: state.writeFailure } : { accepted: true }))
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  cleanup.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`)
  const completedReads: string[] = []
  const readCache = api.dockerCache
  api.dockerCache = async (repo) => {
    try {
      return await readCache(repo)
    } finally {
      completedReads.push(repo)
    }
  }
  const render = async (repo: string, nextNodes = nodes) => {
    await act(async () =>
      root.render(
        <ProjectDockerCache repo={repo} projectName="acme/payments" api={api} nodes={nextNodes} />,
      ),
    )
  }
  await render('42')
  return { state, host, writes, reads, completedReads, render }
}

it.each(['current', 'stale', 'building', 'deferred', 'failed'] as const)(
  'renders the %s report and its operational facts',
  async (state) => {
    const { host } = await fixture([
      {
        ...current,
        state,
        failure:
          state === 'deferred' || state === 'failed' ? 'Working capacity 32 GiB exceeded' : '',
      },
    ])
    await until(() => expect(host.textContent).toContain('896 MiB'))
    expect(host.textContent).toContain(state)
    expect(host.textContent).toContain('624 MiB')
    expect(host.textContent).toContain('Built')
    expect(host.textContent).toContain('2 refs')
    expect(host.querySelector('table')).toBeNull()
    expect(button('Rebuild').disabled).toBe(state === 'building')
    if (state === 'deferred' || state === 'failed')
      expect(host.textContent).toContain('Working capacity 32 GiB exceeded')
  },
)

it('keeps ref counts visible and expands skipped refs without duplicating node rows', async () => {
  const { host } = await fixture([{ ...current, skipped: ['ghcr.io/acme/api:dev'] }])
  await until(() => expect(host.textContent).toContain('1 skipped'))
  expect(host.textContent).not.toContain('ghcr.io/acme/api:dev')
  await click('Image refs for linux')
  expect(button('Image refs for linux').getAttribute('aria-expanded')).toBe('true')
  expect(host.textContent).toContain('postgres:16')
  expect(host.textContent).toContain('ghcr.io/acme/api:dev')
  expect(host.querySelectorAll('[aria-label="Docker cache on linux"]')).toHaveLength(1)
})

it('shows loading, then an empty section without an empty-state sentence', async () => {
  const first = gate()
  const { host } = await fixture([], first.promise)
  expect(host.querySelector('[aria-label="Loading Docker cache"]')).not.toBeNull()
  await act(async () => first.release())
  await until(() => expect(host.querySelector('[aria-label="Loading Docker cache"]')).toBeNull())
  expect(host.textContent).toBe('Docker cache')
})

it('does not render an absent disk as measured zero bytes on a first build or after deletion', async () => {
  const { host } = await fixture([
    { ...current, state: 'building', goldenId: '', builtAt: null, sizeBytes: 0, allocatedBytes: 0 },
  ])
  await until(() => expect(host.textContent).toContain('building'))
  expect(host.textContent).not.toContain('0 B')
  expect(host.textContent).toContain('Built—Size—Allocated—')
})

it('shows refresh failures and recovers through the existing poll', async () => {
  const { host, state } = await fixture()
  await until(() => expect(host.textContent).toContain('896 MiB'))
  state.readFailure = 'could not read Docker cache reports'
  await click('Rebuild')
  await until(() =>
    expect(host.querySelector('[role="alert"]')?.textContent).toBe(state.readFailure),
  )
  expect(host.textContent).toContain('896 MiB')
  state.readFailure = ''
  state.reports = [{ ...current, state: 'stale' }]
  await until(() => expect(host.textContent).toContain('stale'))
  expect(host.querySelector('[role="alert"]')).toBeNull()
})

it('shows an initial read failure without inventing an empty cache', async () => {
  const first = gate()
  const { host, state, reads } = await fixture([], first.promise)
  await until(() => expect(reads).toHaveLength(1))
  state.readFailure = 'could not read Docker cache reports'
  await act(async () => first.release())
  await until(() =>
    expect(host.querySelector('[role="alert"]')?.textContent).toBe(state.readFailure),
  )
  expect(host.querySelector('[aria-label="Loading Docker cache"]')).toBeNull()
  expect(host.querySelector('[aria-label^="Docker cache on "]')).toBeNull()
})

it('rebuilds only the chosen node, holds its controls, and displays the next report', async () => {
  const waiting = gate()
  const { host, state, writes } = await fixture([current, { ...current, node: 'mac' }])
  await until(() => expect(host.textContent).toContain('mac'))
  const rows = host.querySelectorAll('[aria-label^="Docker cache on "]')
  const linux = rows[0]
  const mac = rows[1]
  if (!linux || !mac) throw new Error('Both node rows are required')
  state.writeGate = waiting.promise
  await click('Rebuild', mac)
  await until(() => expect(writes).toHaveLength(1))
  expect(writes[0]).toEqual({
    path: '/api/docker-cache-rebuild',
    body: { projectId: 42, nodeId: 'mac' },
  })
  expect(button('Rebuild', mac).disabled).toBe(true)
  expect(button('Delete…', mac).disabled).toBe(true)
  expect(button('Rebuild', linux).disabled).toBe(false)
  expect(host.textContent).toContain('Rebuild pending…')
  state.reports = [current, { ...current, node: 'mac', state: 'building' }]
  await act(async () => waiting.release())
  await until(() => expect(host.textContent).toContain('building'))
  expect(host.textContent).not.toContain('Rebuild pending…')
})

it('shows rebuild rejection without changing the reported disk', async () => {
  const { host, state } = await fixture()
  await until(() => expect(host.textContent).toContain('896 MiB'))
  state.writeFailure = 'node is not connected'
  await click('Rebuild')
  await until(() =>
    expect(host.querySelector('[role="alert"]')?.textContent).toBe('node is not connected'),
  )
  expect(host.textContent).toContain('current')
  expect(host.textContent).toContain('896 MiB')
  expect(button('Rebuild').disabled).toBe(false)
})

it('requires confirmation, supports cancel, and keeps a failed deletion retryable', async () => {
  const { host, state, writes } = await fixture()
  await until(() => expect(host.textContent).toContain('896 MiB'))
  await click('Delete…')
  expect(document.querySelector('[role="alertdialog"]')?.textContent).toContain(
    'Topic disksRetained',
  )
  expect(writes).toHaveLength(0)
  await click('Cancel')
  expect(document.querySelector('[role="alertdialog"]')).toBeNull()
  await click('Delete…')
  state.writeFailure = 'node is not connected'
  await click('Delete cache')
  await until(() =>
    expect(document.querySelector('[role="alertdialog"] [role="alert"]')?.textContent).toBe(
      'node is not connected',
    ),
  )
  expect(writes[0]).toEqual({
    path: '/api/docker-cache-delete',
    body: { projectId: 42, nodeId: 'linux' },
  })
  expect(button('Delete cache').disabled).toBe(false)
  expect(host.textContent).toContain('896 MiB')
  state.writeFailure = ''
  state.reports = [
    { ...current, goldenId: '', refs: null, builtAt: null, sizeBytes: 0, allocatedBytes: 0 },
  ]
  await click('Delete cache')
  await until(() => expect(document.querySelector('[role="alertdialog"]')).toBeNull())
  await until(() => expect(host.textContent).toContain('empty'))
  expect(host.textContent).not.toContain('896 MiB')
})

it('seals confirmation while deletion is pending and does not optimistically remove the cache', async () => {
  const waiting = gate()
  const { host, state, writes } = await fixture()
  await until(() => expect(host.textContent).toContain('896 MiB'))
  state.writeGate = waiting.promise
  await click('Delete…')
  await click('Delete cache')
  await until(() => expect(writes).toHaveLength(1))
  expect(button('Deleting…').disabled).toBe(true)
  expect(button('Cancel').disabled).toBe(true)
  expect(host.textContent).toContain('896 MiB')
  await act(async () => waiting.release())
  await until(() => expect(document.querySelector('[role="alertdialog"]')).toBeNull())
  expect(host.textContent).toContain('896 MiB')
})

it('does not let a previous project read replace the selected project', async () => {
  const first = gate()
  const { host, state, reads, completedReads, render } = await fixture([current], first.promise)
  await until(() => expect(reads).toHaveLength(1))
  state.readGate = undefined
  state.reports = [{ ...current, project: 43, node: 'other-project-node' }]
  await render('43')
  await until(() => expect(host.textContent).toContain('other-project-node'))
  await act(async () => first.release())
  await until(() => expect(completedReads).toEqual(['43', '42']))
  expect(host.textContent).not.toContain('linux')
})

it('ignores a poll started before a rebuild instead of replacing the newer report', async () => {
  const late = gate()
  const { host, state, reads, completedReads } = await fixture()
  await until(() => expect(host.textContent).toContain('896 MiB'))
  state.readGate = late.promise
  await until(() => expect(reads).toHaveLength(2))
  state.readGate = undefined
  state.reports = [{ ...current, state: 'building' }]
  await click('Rebuild')
  await until(() => expect(host.textContent).toContain('building'))
  expect(completedReads).toHaveLength(2)
  await act(async () => late.release())
  await until(() => expect(completedReads).toHaveLength(3))
  expect(host.textContent).toContain('building')
  expect(host.textContent).not.toContain('current')
})

it('uses the operator node name without requiring sandbox capability', async () => {
  const displayName = 'production-eu-central-arm64-docker-builder-02.acme.internal'
  const node: NodeView = {
    id: 'linux',
    name: 'machine-hostname',
    displayName,
    platform: 'linux/amd64',
    version: 'test',
    projectDir: '/projects',
    home: '/home/operator',
    sandboxLogRoot: '',
    sandboxDiagnosticsRoot: '',
    canCheckout: true,
    enrolledAt: '',
    lastSeenAt: '',
    connected: true,
  }
  const { host } = await fixture([current], undefined, [node])
  await until(() => expect(host.textContent).toContain(displayName))
  expect(button(`Image refs for ${displayName}`)).toBeDefined()
  expect(button('Rebuild').disabled).toBe(false)
  expect(button('Delete…').disabled).toBe(false)
})

it('retains offline reports with disabled controls, then reenables them on reconnect', async () => {
  const { host, writes, render } = await fixture([current], undefined, [node('linux', false)])
  await until(() => expect(host.textContent).toContain('896 MiB'))
  expect(host.textContent).toContain('disconnected')
  expect(host.querySelector('.text-running')).toBeNull()
  expect(button('Rebuild').disabled).toBe(true)
  expect(button('Delete…').disabled).toBe(true)
  await click('Rebuild')
  await click('Delete…')
  expect(writes).toHaveLength(0)
  expect(document.querySelector('[role="alertdialog"]')).toBeNull()
  await render('42', [node('linux')])
  expect(host.textContent).not.toContain('disconnected')
  expect(button('Rebuild').disabled).toBe(false)
  expect(button('Delete…').disabled).toBe(false)
  await click('Rebuild')
  await until(() => expect(writes).toHaveLength(1))
})

it.each([false, true])(
  'blocks an open confirmation when its node disconnects or disappears (missing=%s)',
  async (missing) => {
    const { host, writes, render } = await fixture()
    await until(() => expect(host.textContent).toContain('896 MiB'))
    await click('Delete…')
    expect(button('Delete cache').disabled).toBe(false)
    await render('42', missing ? [] : [node('linux', false)])
    expect(document.querySelector('[role="alertdialog"]')?.textContent).toContain('disconnected')
    expect(button('Delete cache').disabled).toBe(true)
    await click('Delete cache')
    expect(writes).toHaveLength(0)
    await render('42', [node('linux')])
    expect(button('Delete cache').disabled).toBe(false)
    await click('Delete cache')
    await until(() => expect(writes).toHaveLength(1))
    expect(writes[0]?.body.nodeId).toBe('linux')
  },
)

it('keeps an accepted request pending through disconnection and restores controls after reconnect', async () => {
  const waiting = gate()
  const { host, state, writes, render } = await fixture()
  await until(() => expect(host.textContent).toContain('896 MiB'))
  state.writeGate = waiting.promise
  await click('Rebuild')
  await until(() => expect(writes).toHaveLength(1))
  await render('42', [node('linux', false)])
  expect(host.textContent).toContain('Rebuild pending…')
  expect(host.textContent).toContain('disconnected')
  await act(async () => waiting.release())
  await until(() => expect(host.textContent).not.toContain('Rebuild pending…'))
  expect(button('Rebuild').disabled).toBe(true)
  expect(button('Delete…').disabled).toBe(true)
  await render('42', [node('linux')])
  expect(button('Rebuild').disabled).toBe(false)
  expect(button('Delete…').disabled).toBe(false)
  expect(writes).toHaveLength(1)
})

it('names repeated actions and confirmation for their target node', async () => {
  const { host } = await fixture([current, { ...current, node: 'mac' }])
  await until(() => expect(host.textContent).toContain('mac'))
  for (const target of ['linux', 'mac']) {
    expect(button(`Rebuild Docker cache on ${target}`).textContent).toBe('Rebuild')
    expect(button(`Delete Docker cache on ${target}`).textContent).toBe('Delete…')
  }
  await click('Delete Docker cache on mac')
  expect(button('Confirm deletion of Docker cache on mac').textContent).toBe('Delete cache')
})
