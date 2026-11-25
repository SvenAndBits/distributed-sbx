// @vitest-environment jsdom
import { File as NodeFile } from 'node:buffer'
import { createServer, type IncomingMessage, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { setImmediate } from 'node:timers'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { createClient } from '../api/client.ts'
import type { FleetInventory, SSHKey } from '../api/types.ts'
import { when } from '../ui/format.ts'
import { FleetKeySettings } from './fleet-key-settings.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})
const key: SSHKey = {
  id: 'rsa-key',
  label: 'Imported RSA',
  algorithm: 'ssh-rsa',
  fingerprint: 'SHA256:real-metadata',
  publicKey: 'ssh-rsa PUBLIC',
  createdAt: '2026-10-20T12:00:00Z',
}
const inventory: FleetInventory = {
  revision: 5,
  credentials: [key, { ...key, id: 'unused', label: 'Unused key', algorithm: 'ssh-ed25519' }],
  machines: ['offline-unshared', 'shared-machine'].map((name) => ({
    id: name,
    name,
    aliases: [],
    description: '',
    endpoint: '127.0.0.1',
    port: 22,
    account: 'operator',
    credentialId: key.id,
    hostKey: 'ssh-ed25519 HOST',
    nodeIds: [],
    createdAt: key.createdAt,
  })),
}
async function mount(answer: (response: ServerResponse, request: IncomingMessage) => void) {
  const paths: string[] = []
  const server = createServer((request, response) => {
    paths.push(`${request.method} ${request.url}`)
    answer(response, request)
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  cleanup.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`)
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    container.remove()
  })
  await act(async () => root.render(<FleetKeySettings api={api} />))
  return { container, paths }
}
function json(response: ServerResponse, value: unknown, status = 200) {
  response.writeHead(status, { 'content-type': 'application/json' }).end(JSON.stringify(value))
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
function control(name: string) {
  const element = [...document.querySelectorAll<HTMLElement>('button, [role="menuitem"]')].find(
    (element) => (element.getAttribute('aria-label') ?? element.textContent) === name,
  )
  if (!element) throw new Error(`Missing control ${name}`)
  return element
}
async function click(name: string) {
  await act(async () => control(name).click())
}

for (const runtime of ['browser', 'desktop'] as const) {
  it(`shows metadata and references, views and copies public material in ${runtime}`, async () => {
    const writeText = vi.fn<(value: string) => Promise<void>>().mockResolvedValue(undefined)
    const browserWrite =
      runtime === 'browser'
        ? writeText
        : vi.fn().mockRejectedValue(new Error('Browser clipboard denied'))
    vi.stubGlobal(
      'navigator',
      Object.create(navigator, { clipboard: { value: { writeText: browserWrite } } }),
    )
    vi.stubGlobal('distributedDesktop', runtime === 'desktop' ? { writeText } : undefined)
    const { container, paths } = await mount((response) => json(response, inventory))
    await until(() => expect(container.textContent).toContain('Imported RSA'))
    expect(container.textContent).toContain('ssh-rsa · In use')
    expect(container.textContent).toContain('ssh-ed25519 · Unused')
    expect(container.textContent).toContain('SHA256:real-metadata')
    for (const machine of inventory.machines) expect(container.textContent).toContain(machine.name)
    expect(container.querySelector('textarea')).toBeNull()
    expect(container.textContent).not.toMatch(/Rename|Delete key/)
    await click('Actions for Imported RSA')
    await until(() => expect(control('View public key')).toBeDefined())
    await click('View public key')
    await until(() => expect(document.querySelector('[role="dialog"]')).not.toBeNull())
    const dialog = document.querySelector('[role="dialog"]')
    expect(dialog?.textContent).toContain('ssh-rsa')
    expect(dialog?.textContent).toContain(when(key.createdAt))
    for (const machine of inventory.machines) expect(dialog?.textContent).toContain(machine.name)
    expect(dialog?.querySelector('textarea')?.value).toBe(key.publicKey)
    expect(dialog?.querySelector('textarea')?.getAttribute('aria-label')).toBe('Public key')
    expect(dialog?.querySelector('textarea')?.readOnly).toBe(true)
    await click('Copy public key')
    expect(writeText).toHaveBeenCalledWith(key.publicKey)
    writeText.mockRejectedValueOnce(new Error('Permission denied'))
    await click('Copy public key')
    await until(() =>
      expect(dialog?.textContent).toContain('Could not copy public key: Permission denied'),
    )
    await click('Close')
    await until(() => expect(document.activeElement).toBe(control('Actions for Imported RSA')))
    await click('Actions for Unused key')
    await until(() => expect(control('Copy public key')).toBeDefined())
    await click('Copy public key')
    expect(writeText).toHaveBeenCalledTimes(3)
    expect(writeText).toHaveBeenLastCalledWith(key.publicKey)
    if (runtime === 'desktop') expect(browserWrite).not.toHaveBeenCalled()
    expect(paths.every((path) => path === 'GET /api/fleet')).toBe(true)
  })
}

it('distinguishes pending reads, failed reads and empty inventory, with explicit retry', async () => {
  let held: ServerResponse | undefined
  let fail = true
  const { container } = await mount((response) => {
    if (fail) held = response
    else json(response, { revision: 0, credentials: [], machines: [] })
  })
  await until(() => expect(held).toBeDefined())
  expect(container.querySelector('[aria-busy="true"]')).not.toBeNull()
  expect(container.textContent).not.toContain('0 keys')
  await act(async () => {
    if (held) json(held, { error: 'Inventory unavailable' }, 503)
  })
  await until(() => expect(container.textContent).toContain('Inventory unavailable'))
  expect(container.querySelector('[aria-busy="true"]')).toBeNull()
  expect(container.textContent).not.toContain('0 keys')
  fail = false
  await click('Retry')
  await until(() => expect(container.textContent).toContain('0 keys'))
  expect(container.textContent).not.toContain('Inventory unavailable')
  expect(container.querySelector('[aria-busy="true"]')).toBeNull()
})

async function fill(name: string, value: string) {
  const input = document.querySelector<HTMLInputElement | HTMLTextAreaElement>(
    `[aria-label="${name}"]`,
  )
  if (!input) throw new Error(`Missing field ${name}`)
  const prototype =
    input instanceof HTMLTextAreaElement
      ? HTMLTextAreaElement.prototype
      : HTMLInputElement.prototype
  await act(async () => {
    Object.getOwnPropertyDescriptor(prototype, 'value')?.set?.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
  return input
}

async function mutationHub() {
  let current = structuredClone(inventory)
  let failure = ''
  let status = 400
  let revisionConflict = false
  let failRead = false
  let malformed = false
  let held: (() => void) | undefined
  let hold = false
  const bodies: { path: string; body: Record<string, unknown> }[] = []
  const screen = await mount((response, request) => {
    if (request.method === 'GET') {
      json(response, failRead ? { error: 'Reload unavailable' } : current, failRead ? 503 : 200)
      return
    }
    const chunks: Buffer[] = []
    request.on('data', (chunk: Buffer) => chunks.push(chunk))
    request.on('end', () => {
      const body = JSON.parse(Buffer.concat(chunks).toString()) as Record<string, unknown>
      bodies.push({ path: request.url ?? '', body })
      const respond = () => {
        if (failure) {
          json(
            response,
            { error: failure, conflict: revisionConflict ? 'revision' : undefined },
            status,
          )
          return
        }
        current =
          request.method === 'DELETE'
            ? {
                ...current,
                revision: current.revision + 1,
                credentials: current.credentials.filter(
                  (credential) => request.url !== `/api/fleet/credentials/${credential.id}`,
                ),
              }
            : request.method === 'PATCH'
              ? {
                  ...current,
                  revision: current.revision + 1,
                  credentials: current.credentials.map((credential) =>
                    request.url === `/api/fleet/credentials/${credential.id}`
                      ? { ...credential, label: String(body.label) }
                      : credential,
                  ),
                }
              : {
                  ...current,
                  revision: current.revision + 1,
                  credentials: [
                    ...current.credentials,
                    { ...key, id: `added-${current.revision}`, label: String(body.label) },
                  ],
                }
        json(response, malformed ? { ...current, machines: [] } : current)
      }
      if (hold) held = respond
      else respond()
    })
  })
  await until(() => expect(screen.container.textContent).toContain(key.label))
  return {
    ...screen,
    bodies,
    hold: () => {
      hold = true
    },
    release: () => {
      if (!held) throw new Error('Write must be pending')
      held()
    },
    fail: (message: string, code = 400, stale = code === 409) => {
      failure = message
      status = code
      revisionConflict = stale
    },
    failRead: (value: boolean) => {
      failRead = value
    },
    malformed: () => {
      malformed = true
    },
    advance: () => {
      current = { ...current, revision: current.revision + 1 }
    },
    assign: () => {
      current = {
        ...current,
        revision: current.revision + 1,
        machines: [
          ...current.machines,
          {
            id: 'concurrent',
            name: 'Concurrent unshared',
            aliases: [],
            description: '',
            credentialId: 'unused',
            endpoint: '127.0.0.1',
            port: 22,
            account: 'operator',
            hostKey: 'ssh-ed25519 HOST',
            nodeIds: [],
            createdAt: key.createdAt,
          },
        ],
      }
    },
  }
}

it('blocks deletion for offline and unshared references and cancels unused deletion without writing', async () => {
  const server = await mutationHub()
  for (const machine of inventory.machines)
    expect(server.container.textContent).toContain(machine.name)
  await click('Actions for Imported RSA')
  await until(() => expect(control('Delete key')).toBeDefined())
  expect(control('Delete key').getAttribute('aria-disabled')).toBe('true')
  await act(async () =>
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })),
  )
  await click('Actions for Unused key')
  await until(() => expect(control('Delete key')).toBeDefined())
  await click('Delete key')
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain('Unused key')
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain('0 machines')
  await click('Cancel')
  await until(() => expect(document.activeElement).toBe(control('Actions for Unused key')))
  expect(server.bodies).toHaveLength(0)
  expect(server.container.textContent).toContain('Unused key')
})

it('confirms deletion once with a pinned revision and focuses the surviving create control', async () => {
  const server = await mutationHub()
  server.hold()
  await click('Actions for Unused key')
  await until(() => expect(control('Delete key')).toBeDefined())
  await click('Delete key')
  await click('Delete key')
  await until(() => expect(server.bodies).toHaveLength(1))
  expect(control('Deleting…')).toHaveProperty('disabled', true)
  expect(control('Cancel')).toHaveProperty('disabled', true)
  expect(server.bodies[0]).toEqual({ path: '/api/fleet/credentials/unused', body: { revision: 5 } })
  await act(async () => server.release())
  await until(() => expect(document.querySelector('[role="dialog"]')).toBeNull())
  expect(server.container.textContent).not.toContain('Unused key')
  expect(server.container.textContent).toContain(key.label)
  await until(() => expect(document.activeElement).toBe(control('Create SSH key')))
})

for (const cause of ['refused', 'stale', 'uncertain', 'malformed'] as const) {
  it(`retains deletion recovery after ${cause} without replay`, async () => {
    const server = await mutationHub()
    await click('Actions for Unused key')
    await until(() => expect(control('Delete key')).toBeDefined())
    await click('Delete key')
    if (cause === 'stale') {
      server.assign()
      server.fail('Fleet changed', 409)
    } else if (cause === 'refused') server.fail('Credential is in use', 409, false)
    else if (cause === 'uncertain') server.fail('Acknowledgement unavailable', 503)
    else server.malformed()
    await click('Delete key')
    await until(() => expect(server.bodies).toHaveLength(1))
    expect(server.bodies[0]?.body).toEqual({ revision: 5 })
    if (cause === 'refused') {
      await until(() => expect(document.body.textContent).toContain('Credential is in use'))
      expect(control('Delete key')).toHaveProperty('disabled', false)
      await click('Cancel')
      expect(server.container.textContent).toContain('Unused key')
    } else if (cause === 'stale') {
      await until(() => expect(document.body.textContent).toContain('Close and reopen'))
      expect(control('Delete key')).toHaveProperty('disabled', true)
      await until(() => expect(server.container.textContent).toContain('Concurrent unshared'))
      await click('Cancel')
      await click('Actions for Unused key')
      await until(() => expect(control('Delete key')).toBeDefined())
      expect(control('Delete key').getAttribute('aria-disabled')).toBe('true')
    } else {
      await until(() =>
        expect(document.body.textContent).toContain('Could not confirm the Fleet change'),
      )
      expect(control('Delete key')).toHaveProperty('disabled', true)
      expect(control('Reload Fleet')).toHaveProperty('disabled', true)
      await click('Close')
      expect(control('Create SSH key')).toHaveProperty('disabled', true)
      server.failRead(true)
      await click('Reload Fleet')
      await until(() => expect(document.body.textContent).toContain('Reload unavailable'))
      expect(control('Create SSH key')).toHaveProperty('disabled', true)
      server.failRead(false)
      await click('Reload Fleet')
      await until(() => expect(control('Create SSH key')).toHaveProperty('disabled', false))
      if (cause === 'malformed') expect(server.container.textContent).not.toContain('Unused key')
      else expect(server.container.textContent).toContain('Unused key')
    }
    expect(server.bodies).toHaveLength(1)
  })
}

for (const label of ['Imported RSA', 'Unused key']) {
  it(`renames ${label} with a pinned revision and trimmed label without machine writes`, async () => {
    const server = await mutationHub()
    server.hold()
    await click(`Actions for ${label}`)
    await until(() => expect(control('Rename')).toBeDefined())
    await click('Rename')
    expect(document.querySelector<HTMLInputElement>('[aria-label="Key name"]')?.value).toBe(label)
    await fill('Key name', '  Renamed key  ')
    await click('Save')
    await until(() => expect(server.bodies).toHaveLength(1))
    expect(control('Saving…')).toHaveProperty('disabled', true)
    expect(control('Cancel')).toHaveProperty('disabled', true)
    expect(server.bodies[0]).toEqual({
      path: `/api/fleet/credentials/${label === 'Imported RSA' ? key.id : 'unused'}`,
      body: { revision: 5, label: 'Renamed key' },
    })
    await act(async () => server.release())
    await until(() => expect(document.querySelector('[role="dialog"]')).toBeNull())
    expect(server.container.textContent).toContain('Renamed key')
    for (const machine of inventory.machines)
      expect(server.container.textContent).toContain(machine.name)
    expect(server.bodies).toHaveLength(1)
    await until(() => expect(document.activeElement).toBe(control('Actions for Renamed key')))
  })
}

for (const cause of ['validation', 'stale', 'uncertain', 'malformed'] as const) {
  it(`retains rename recovery behavior after ${cause}`, async () => {
    const server = await mutationHub()
    await click('Actions for Imported RSA')
    await until(() => expect(control('Rename')).toBeDefined())
    await click('Rename')
    await fill('Key name', 'Renamed key')
    if (cause === 'stale') {
      server.advance()
      server.fail('Fleet changed', 409)
    } else if (cause === 'validation') server.fail('Duplicate label')
    else if (cause === 'uncertain') server.fail('Acknowledgement unavailable', 503)
    else server.malformed()
    await click('Save')
    if (cause === 'validation') {
      await until(() => expect(document.body.textContent).toContain('Duplicate label'))
      expect(control('Save')).toHaveProperty('disabled', false)
      await click('Cancel')
    } else if (cause === 'stale') {
      await until(() => expect(document.body.textContent).toContain('Close and reopen'))
      expect(control('Save')).toHaveProperty('disabled', true)
      expect(server.bodies[0]?.body.revision).toBe(5)
      await click('Cancel')
      server.fail('')
      await click('Actions for Imported RSA')
      await until(() => expect(control('Rename')).toBeDefined())
      await click('Rename')
      await click('Save')
      await until(() => expect(document.querySelector('[role="dialog"]')).toBeNull())
      expect(server.bodies[1]?.body.revision).toBe(6)
    } else {
      await until(() =>
        expect(document.body.textContent).toContain('Could not confirm the Fleet change'),
      )
      expect(control('Save')).toHaveProperty('disabled', true)
      expect(control('Reload Fleet')).toHaveProperty('disabled', true)
      await click('Close')
      expect(control('Create SSH key')).toHaveProperty('disabled', true)
      await click('Reload Fleet')
      await until(() => expect(control('Create SSH key')).toHaveProperty('disabled', false))
    }
    expect(server.bodies).toHaveLength(cause === 'stale' ? 2 : 1)
  })
}

for (const mode of ['create', 'paste', 'file'] as const) {
  it(`commits a ${mode} credential without a machine, serializes submission and clears secret inputs`, async () => {
    const server = await mutationHub()
    server.hold()
    await click(mode === 'create' ? 'Create SSH key' : 'Import SSH key')
    await fill('Key name', '  New key  ')
    let secret: HTMLInputElement | HTMLTextAreaElement | undefined
    let password: HTMLInputElement | HTMLTextAreaElement | undefined
    if (mode !== 'create') {
      secret = await fill('SSH private key', mode === 'paste' ? 'PRIVATE fixture' : '')
      password = await fill('Passphrase', 'test passphrase')
      if (mode === 'file') {
        const input = document.querySelector<HTMLInputElement>('[aria-label="Key file"]')
        if (!input) throw new Error('Key file input required')
        Object.defineProperty(input, 'files', {
          value: [new NodeFile(['PRIVATE fixture'], 'id_ed25519')],
        })
        await act(async () => input.dispatchEvent(new Event('change', { bubbles: true })))
        await until(() => expect(secret?.value).toBe('PRIVATE fixture'))
      }
    }
    await click(mode === 'create' ? 'Create key' : 'Import key')
    await until(() => expect(server.bodies).toHaveLength(1))
    expect(control('Cancel')).toHaveProperty('disabled', true)
    expect(control(mode === 'create' ? 'Creating…' : 'Importing…')).toHaveProperty('disabled', true)
    expect(server.bodies[0]).toEqual({
      path: mode === 'create' ? '/api/fleet/credentials/generate' : '/api/fleet/credentials',
      body: {
        revision: 5,
        label: 'New key',
        ...(mode !== 'create'
          ? { privateKey: 'PRIVATE fixture', passphrase: 'test passphrase' }
          : {}),
      },
    })
    await act(async () => server.release())
    await until(() => expect(document.querySelector('[role="dialog"]')).toBeNull())
    expect(server.container.textContent).toContain('New key')
    expect(server.bodies).toHaveLength(1)
    if (secret) expect(secret.value).toBe('')
    if (password) expect(password.value).toBe('')
  })
}

it('keeps refused imports editable and clears secrets on dismissal', async () => {
  const server = await mutationHub()
  server.fail('Key already imported')
  await click('Import SSH key')
  await fill('Key name', 'Duplicate')
  const secret = await fill('SSH private key', 'PRIVATE fixture')
  const password = await fill('Passphrase', 'wrong')
  await click('Import key')
  await until(() => expect(document.body.textContent).toContain('Key already imported'))
  expect(control('Import key')).toHaveProperty('disabled', false)
  expect(secret.value).toBe('PRIVATE fixture')
  expect(password.value).toBe('wrong')
  expect(server.container.textContent).not.toContain('PRIVATE fixture')
  await click('Cancel')
  expect(secret.value).toBe('')
  expect(password.value).toBe('')
  await click('Import SSH key')
  expect(document.querySelector<HTMLTextAreaElement>('[aria-label="SSH private key"]')?.value).toBe(
    '',
  )
  expect(document.querySelector<HTMLInputElement>('[aria-label="Passphrase"]')?.value).toBe('')
})

it('pins a stale draft revision and requires reopening after the refusal', async () => {
  const server = await mutationHub()
  await click('Create SSH key')
  await fill('Key name', 'Stale key')
  server.advance()
  server.fail('Fleet changed', 409)
  await click('Create key')
  await until(() => expect(document.body.textContent).toContain('Close and reopen'))
  expect(server.bodies[0]?.body.revision).toBe(5)
  expect(control('Create key')).toHaveProperty('disabled', true)
  await click('Cancel')
  server.fail('')
  await click('Create SSH key')
  await fill('Key name', 'Fresh key')
  await click('Create key')
  await until(() => expect(document.querySelector('[role="dialog"]')).toBeNull())
  expect(server.bodies[1]?.body.revision).toBe(6)
})

for (const cause of ['server error', 'malformed success', 'uncertain import'] as const) {
  it(`blocks mutations after ${cause} across dialog dismissal and requires a successful explicit reload`, async () => {
    const server = await mutationHub()
    if (cause !== 'malformed success') server.fail('Acknowledgement unavailable', 503)
    else server.malformed()
    const importing = cause === 'uncertain import'
    await click(importing ? 'Import SSH key' : 'Create SSH key')
    await fill('Key name', 'Uncertain key')
    const secret = importing ? await fill('SSH private key', 'PRIVATE fixture') : undefined
    await click(importing ? 'Import key' : 'Create key')
    await until(() =>
      expect(document.body.textContent).toContain('Could not confirm the Fleet change'),
    )
    expect(control('Reload Fleet')).toHaveProperty('disabled', true)
    expect(control(importing ? 'Import key' : 'Create key')).toHaveProperty('disabled', true)
    expect(control('Close')).toHaveProperty('disabled', false)
    await click('Close')
    if (secret) expect(secret.value).toBe('')
    expect(control('Create SSH key')).toHaveProperty('disabled', true)
    expect(control('Import SSH key')).toHaveProperty('disabled', true)
    server.failRead(true)
    await click('Reload Fleet')
    await until(() => expect(document.body.textContent).toContain('Reload unavailable'))
    expect(control('Create SSH key')).toHaveProperty('disabled', true)
    server.failRead(false)
    await click('Reload Fleet')
    await until(() => expect(control('Create SSH key')).toHaveProperty('disabled', false))
    expect(document.body.textContent).not.toContain('Could not confirm the Fleet change')
    expect(server.bodies).toHaveLength(1)
  })
}

it('rejects oversized files, reports read failures and keeps the existing import draft', async () => {
  await mutationHub()
  await click('Import SSH key')
  await fill('Key name', 'File errors')
  const secret = await fill('SSH private key', 'existing private draft')
  const input = document.querySelector<HTMLInputElement>('[aria-label="Key file"]')
  if (!input) throw new Error('Key file input required')
  const oversized = new NodeFile(['x'.repeat(64 * 1024 + 1)], 'too-big')
  const read = vi.spyOn(oversized, 'text')
  Object.defineProperty(input, 'files', { configurable: true, value: [oversized] })
  await act(async () => input.dispatchEvent(new Event('change', { bubbles: true })))
  expect(document.body.textContent).toContain('Key file must be 64 KiB or smaller')
  expect(read).not.toHaveBeenCalled()
  expect(secret.value).toBe('existing private draft')
  const unreadable = new NodeFile(['key'], 'unreadable')
  vi.spyOn(unreadable, 'text').mockRejectedValue(new Error('Permission denied'))
  Object.defineProperty(input, 'files', { value: [unreadable] })
  await act(async () => input.dispatchEvent(new Event('change', { bubbles: true })))
  await until(() =>
    expect(document.body.textContent).toContain('Could not read key file: Permission denied'),
  )
  expect(secret.value).toBe('existing private draft')
  expect(control('Import key')).toHaveProperty('disabled', false)
})
