// @vitest-environment jsdom
import { File as NodeFile } from 'node:buffer'
import { createServer, type IncomingMessage, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { setImmediate } from 'node:timers'
import { act, type ReactNode, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it } from 'vitest'
import { createClient } from '../api/client.ts'
import type {
  FleetInventory,
  FleetMachine,
  NodeView,
  TopicFleetShares,
  TopicView,
} from '../api/types.ts'
import { Modal } from '../ui/kit.tsx'
import { FleetScreen } from './fleet-screen.tsx'
import { NewTopic } from './new-topic.tsx'
import { NewTopicFleet, TopicFleet } from './topic-fleet.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
  window.history.replaceState(null, '', '/')
})
const credential = {
  id: 'credential',
  label: 'Fleet key',
  algorithm: 'ssh-ed25519',
  fingerprint: 'SHA256:key',
  publicKey: 'ssh-ed25519 AAAA',
  createdAt: '',
}
const machine: FleetMachine = {
  id: 'machine',
  name: 'production-db',
  aliases: ['database', 'primary-db'],
  description: 'Production database',
  endpoint: '::1',
  port: 2222,
  account: 'diagnostics',
  credentialId: credential.id,
  hostKey: 'ssh-ed25519 AAAA',
  nodeIds: ['node'],
  createdAt: '',
}
const node: NodeView = {
  id: 'node',
  name: 'office-node',
  displayName: '',
  connected: true,
  version: '',
  enrolledAt: '',
  lastSeenAt: '',
  platform: 'linux',
  projectDir: '/home/op/projects',
  home: '/home/op',
  sandboxLogRoot: '',
  sandboxDiagnosticsRoot: '',
  canCheckout: true,
}

async function hub(initial: FleetMachine[] = [machine], credentials = [credential]) {
  let inventory: FleetInventory = {
    revision: 3,
    credentials: structuredClone(credentials),
    machines: structuredClone(initial),
  }
  let shares: TopicFleetShares = { revision: 1, shares: [] }
  let readError = false
  let refuse = false
  let duplicate = false
  let hold = false
  let credentialResponse: ((inventory: FleetInventory) => FleetInventory) | undefined
  const writes: { path: string; method: string; body: Record<string, unknown> }[] = []
  const held: (() => void)[] = []
  const answer = (response: ServerResponse, body: unknown, status = 200) =>
    response.writeHead(status, { 'content-type': 'application/json' }).end(JSON.stringify(body))
  const handler = async (request: IncomingMessage, response: ServerResponse) => {
    const path = request.url ?? ''
    if (path.endsWith('/mcp/catalog')) {
      answer(response, { tools: [], overrides: {} })
      return
    }
    if (path.endsWith('/fleet/requests')) {
      answer(response, { requests: [] })
      return
    }
    if (path.includes('/sandbox-probes')) {
      answer(response, {
        integrations: { profiles: null, registries: null, secrets: null },
        registryHosts: null,
        registryDiscovery: null,
        capable: true,
        eligible: true,
        dir: '/home/op/projects/distributed',
      })
      return
    }
    if (path.endsWith('/sandbox/images')) {
      answer(response, {
        current: '2.1.0',
        versions: ['2.1.0'],
        harnesses: { '2.1.0': ['claude-code', 'opencode'] },
      })
      return
    }
    if (path.endsWith('/google')) {
      answer(response, { configured: false, connected: false, secretsAvailable: false })
      return
    }
    if (path.endsWith('/settings/sandbox-storage')) {
      answer(response, { enabled: true })
      return
    }
    if (path.includes('/project-nodes')) {
      answer(response, {})
      return
    }
    if (request.method === 'GET') {
      answer(
        response,
        readError ? { error: 'Fleet unavailable' } : path.includes('/topics/') ? shares : inventory,
        readError ? 503 : 200,
      )
      return
    }
    const chunks: Buffer[] = []
    for await (const chunk of request) chunks.push(Buffer.from(chunk))
    const body: Record<string, unknown> = JSON.parse(Buffer.concat(chunks).toString())
    writes.push({ path, method: request.method ?? '', body })
    if (path.endsWith('/topics')) {
      answer(response, { topic: { id: 'topic', name: 'distributed' } }, 202)
      return
    }
    const finish = () => {
      if (duplicate) {
        answer(response, { error: 'fleet name or SSH identity already exists' }, 409)
        return
      }
      if (refuse) {
        inventory = {
          ...inventory,
          revision: 9,
          machines: inventory.machines.map((entry) => ({ ...entry, name: 'renamed elsewhere' })),
        }
        answer(response, { error: 'Fleet changed', conflict: 'revision' }, 409)
        return
      }
      if (path.includes('/credentials'))
        inventory = {
          ...inventory,
          revision: inventory.revision + 1,
          credentials: [
            ...inventory.credentials,
            {
              ...credential,
              id: `credential-${inventory.revision + 1}`,
              label: String(body.label),
              publicKey: `ssh-ed25519 PUBLIC-${inventory.revision + 1}`,
            },
          ],
        }
      else if (path.includes('/topics/')) {
        shares = {
          revision: inventory.revision + 1,
          shares: [{ machineId: machine.id, policy: body.policy as 'deny' | 'approval' | 'allow' }],
        }
        inventory = { ...inventory, revision: shares.revision }
        answer(response, shares)
        return
      } else if (request.method === 'DELETE')
        inventory = { ...inventory, revision: inventory.revision + 1, machines: [] }
      else
        inventory = {
          ...inventory,
          revision: inventory.revision + 1,
          machines: [{ ...(body.machine as FleetMachine), id: machine.id, createdAt: '' }],
        }
      answer(
        response,
        path.includes('/credentials') && credentialResponse
          ? credentialResponse(structuredClone(inventory))
          : inventory,
      )
    }
    if (hold) held.push(finish)
    else finish()
  }
  const server = createServer((request, response) => {
    void handler(request, response)
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  cleanup.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`)
  return {
    api,
    writes,
    credentialResponse: (change: (inventory: FleetInventory) => FleetInventory) => {
      credentialResponse = change
    },
    error: (value: boolean) => {
      readError = value
    },
    conflict: () => {
      refuse = true
    },
    duplicate: (value: boolean) => {
      duplicate = value
    },
    hold: () => {
      hold = true
    },
    release: () => {
      hold = false
      for (const finish of held.splice(0)) finish()
    },
  }
}

async function mount(content: ReactNode) {
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    container.remove()
  })
  await act(async () => root.render(content))
  return {
    render: async (next: ReactNode) => {
      await act(async () => root.render(next))
    },
  }
}
async function until(check: () => void) {
  const deadline = Date.now() + 5000
  for (;;) {
    // Yield one event-loop turn inside act so real HTTP and Base UI commits are flushed.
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
function button(name: string) {
  // Portaled editor controls follow their background-screen namesakes in the DOM.
  const found = [...document.querySelectorAll<HTMLButtonElement>('button')]
    .filter((element) => (element.getAttribute('aria-label') ?? element.textContent) === name)
    .at(-1)
  if (!found) throw new Error(`Button ${name} is required`)
  return found
}
async function click(name: string) {
  await act(async () => button(name).click())
}
async function action(name: string, operation: 'Edit' | 'Remove') {
  await click(`Actions for ${name}`)
  const control = document.querySelector<HTMLElement>(
    `[role="menuitem"][aria-label="${operation} ${name}"]`,
  )
  expect(control).not.toBeNull()
  await act(async () => control?.click())
}
async function tab(name: 'Create' | 'Import' | 'Existing') {
  const control = [...document.querySelectorAll<HTMLElement>('[role="tab"]')].find(
    (element) => element.textContent === name,
  )
  if (!control) throw new Error(`Tab ${name} is required`)
  await act(async () => control.click())
  expect(control.getAttribute('aria-selected')).toBe('true')
}
function field(name: string) {
  const input = document.querySelector<HTMLInputElement | HTMLTextAreaElement>(
    `[aria-label="${name}"]`,
  )
  if (!input) throw new Error(`Field ${name} is required`)
  return input
}
async function openNew(server: Awaited<ReturnType<typeof hub>>) {
  await mount(<FleetScreen api={server.api} nodes={[node]} />)
  await until(() => expect(button('Add machine').disabled).toBe(false))
  await click('Add machine')
}
async function selectFile(file: NodeFile) {
  const input = document.querySelector<HTMLInputElement>('input[type="file"]')
  if (!input) throw new Error('Key file input is required')
  Object.defineProperty(input, 'files', { configurable: true, value: [file] })
  await act(async () => input.dispatchEvent(new Event('change', { bubbles: true })))
  return input
}
async function choose(name: string, value: string) {
  const trigger = document.querySelector<HTMLElement>(`[role="combobox"][aria-label="${name}"]`)
  if (!trigger) throw new Error(`Select ${name} is required`)
  await act(async () => trigger.click())
  let option: HTMLElement | undefined
  await until(() => {
    option = [...document.querySelectorAll<HTMLElement>('[role="option"]')].find((element) =>
      element.textContent?.includes(value),
    )
    expect(option).toBeDefined()
  })
  await act(async () => option?.click())
}
async function fill(name: string, value: string) {
  const input = document.querySelector<HTMLInputElement | HTMLTextAreaElement>(
    `[aria-label="${name}"]`,
  )
  if (!input) throw new Error(`Field ${name} is required`)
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
async function submit() {
  const form = document.querySelector('form')
  if (!form) throw new Error('Editor form is required')
  await act(async () =>
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })),
  )
}

it('shows loading, read failure, retry and an empty inventory without hints', async () => {
  const server = await hub([])
  server.error(true)
  await mount(<FleetScreen api={server.api} nodes={[node]} />)
  expect(document.querySelector('[aria-busy="true"]')).not.toBeNull()
  await until(() =>
    expect(document.querySelector('[role="alert"]')?.textContent).toContain('Fleet unavailable'),
  )
  expect(button('Add machine').disabled).toBe(true)
  server.error(false)
  await click('Retry')
  await until(() => expect(document.body.textContent).toContain('No machines'))
  expect(button('Add machine').disabled).toBe(false)
  expect(document.querySelector('h1')).toBeNull()
  expect(document.querySelector('[aria-label="Fleet machines"]')).toBeNull()
})

it('shows compact machine cards with independent menus and linked node states', async () => {
  const second = {
    ...machine,
    id: 'other',
    name: 'backup',
    aliases: [],
    description: '',
    nodeIds: [],
  }
  const server = await hub([machine, second])
  await mount(<FleetScreen api={server.api} nodes={[node]} />)
  await until(() =>
    expect(document.querySelectorAll('[aria-label="Fleet machines"] > li')).toHaveLength(2),
  )
  const card = document.querySelector('[aria-label="production-db"]')
  expect(card?.textContent).toContain('database')
  expect(card?.textContent).toContain(machine.description)
  expect(card?.textContent).toContain('diagnostics@[::1]:2222')
  expect(card?.textContent).toContain(node.name)
  expect(card?.querySelector('.dot')?.getAttribute('data-connected')).toBe('true')
  expect(card?.textContent).not.toContain(machine.hostKey)
  expect(card?.textContent).not.toContain(credential.label)
  expect(document.querySelector('[aria-label="backup"]')?.textContent).toContain('no node')
  expect(document.querySelector('button button')).toBeNull()
  await action('backup', 'Edit')
  expect(field('Machine name').value).toBe('backup')
  expect(document.querySelector('[role="menuitem"][aria-label="Edit production-db"]')).toBeNull()
  await click('Cancel')
  await action(machine.name, 'Edit')
  expect(field('SSH host key').value).toBe(machine.hostKey)
})

it('addresses a machine page, restores it on remount and follows browser back and forward', async () => {
  const server = await hub()
  window.history.replaceState(null, '', '#fleet')
  const page = await mount(<FleetScreen api={server.api} nodes={[node]} />)
  await until(() => expect(document.body.textContent).toContain(machine.name))
  await click(`Open ${machine.name}`)
  expect(window.location.hash).toBe('#fleet?machineId=machine')
  expect(document.activeElement?.textContent).toBe(machine.name)
  expect(document.querySelector('[aria-label="Connection"]')?.textContent).toContain(
    machine.hostKey,
  )
  expect(document.querySelector('[aria-label="Connection"]')?.textContent).toContain(
    credential.label,
  )
  expect(document.querySelector('[aria-label="Linked nodes"]')?.textContent).toContain('Connected')
  await page.render(null)
  await page.render(<FleetScreen api={server.api} nodes={[node]} />)
  await until(() => expect(document.querySelector('[aria-label="Connection"]')).not.toBeNull())
  await act(async () => window.history.back())
  await until(() => expect(document.querySelector('[aria-label="Fleet machines"]')).not.toBeNull())
  expect(document.activeElement).toBe(button(`Open ${machine.name}`))
  await act(async () => window.history.forward())
  await until(() => expect(document.querySelector('[aria-label="Connection"]')).not.toBeNull())
  await click('← Fleet')
  expect(window.location.hash).toBe('#fleet')
  expect(document.activeElement).toBe(button(`Open ${machine.name}`))
})

it('removes a machine from its page and returns to the grid', async () => {
  const server = await hub()
  window.history.replaceState(null, '', '#fleet?machineId=machine')
  await mount(<FleetScreen api={server.api} nodes={[]} />)
  await until(() => expect(document.querySelector('[aria-label="Connection"]')).not.toBeNull())
  expect(document.querySelector('[aria-label="Linked nodes"]')?.textContent).toContain(
    'Disconnected',
  )
  await click(`Remove ${machine.name}`)
  await click('Remove')
  await until(() => expect(document.body.textContent).toContain('No machines'))
  expect(window.location.hash).toBe('#fleet')
})

it('imports a private draft, clears it at commit and saves the target with the new global revision', async () => {
  const server = await hub([])
  await mount(<FleetScreen api={server.api} nodes={[node]} />)
  await until(() => expect(button('Add machine').disabled).toBe(false))
  await click('Add machine')
  await fill('Machine name', 'backup')
  await fill('SSH host', '2001:db8::10')
  await fill('Port', '2222')
  await fill('SSH account', 'backup')
  await fill('SSH host key', machine.hostKey)
  await tab('Import')
  await fill('Key name', 'Dedicated key')
  const file = document.querySelector<HTMLInputElement>('[aria-label="Key file"]')
  expect(file).not.toBeNull()
  Object.defineProperty(file, 'files', { value: [new NodeFile(['file key bytes'], 'fleet-key')] })
  await act(async () => file?.dispatchEvent(new Event('change', { bubbles: true })))
  await until(() =>
    expect(
      document.querySelector<HTMLTextAreaElement>('[aria-label="SSH private key"]')?.value,
    ).toBe('file key bytes'),
  )
  const secret = await fill('SSH private key', 'private bytes')
  const password = await fill('Passphrase', 'secret phrase')
  const check = document.querySelector<HTMLElement>('[role="checkbox"][aria-label="office-node"]')
  expect(check).not.toBeNull()
  await act(async () => check?.click())
  server.hold()
  await click('Import key')
  await until(() => expect(server.writes).toHaveLength(1))
  expect(server.writes[0]?.body).toEqual({
    revision: 3,
    label: 'Dedicated key',
    privateKey: 'private bytes',
    passphrase: 'secret phrase',
  })
  expect(button('Cancel').disabled).toBe(true)
  expect(button('Importing…').disabled).toBe(true)
  await click('Importing…')
  expect(server.writes).toHaveLength(1)
  await act(async () => server.release())
  await until(() => expect(secret.value).toBe(''))
  expect(secret.value).toBe('')
  expect(password.value).toBe('')
  expect(server.writes).toHaveLength(1)
  await submit()
  await until(() => expect(document.querySelector('[role="dialog"]')).toBeNull())
  expect(server.writes[1]?.body).toEqual({
    revision: 4,
    machine: {
      name: 'backup',
      aliases: [],
      description: '',
      endpoint: '2001:db8::10',
      port: 2222,
      account: 'backup',
      credentialId: 'credential-4',
      hostKey: machine.hostKey,
      nodeIds: ['node'],
    },
  })
  expect(localStorage.length).toBe(0)
})

it('preserves edit input on conflict but requires reopening fresh inventory', async () => {
  const server = await hub()
  await mount(<FleetScreen api={server.api} nodes={[node]} />)
  await until(() => expect(document.body.textContent).toContain(machine.name))
  await action(machine.name, 'Edit')
  await fill('Machine name', 'changed draft')
  server.conflict()
  await submit()
  await until(() =>
    expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toContain(
      'Close and reopen',
    ),
  )
  expect(button('Save').disabled).toBe(true)
  expect(document.querySelector<HTMLInputElement>('[aria-label="Machine name"]')?.value).toBe(
    'changed draft',
  )
  await click('Cancel')
  await action('renamed elsewhere', 'Edit')
  expect(document.querySelector<HTMLInputElement>('[aria-label="Machine name"]')?.value).toBe(
    'renamed elsewhere',
  )
  expect(server.writes).toHaveLength(1)
  expect(server.writes[0]?.body.machine).toEqual({
    name: 'changed draft',
    aliases: machine.aliases,
    description: machine.description,
    endpoint: machine.endpoint,
    port: machine.port,
    account: machine.account,
    credentialId: machine.credentialId,
    hostKey: machine.hostKey,
    nodeIds: machine.nodeIds,
  })
})

it('creates a public credential independently of machine validation and reuses it after cancel', async () => {
  const server = await hub([], [])
  await openNew(server)
  expect(document.querySelector('[role="tab"][aria-selected="true"]')?.textContent).toBe('Create')
  await tab('Existing')
  expect(document.querySelector('[role="combobox"][aria-label="SSH key"]')?.textContent).toContain(
    'No keys',
  )
  expect(button('Add machine').disabled).toBe(true)
  await tab('Create')
  await fill('Key name', '  Generated login  ')
  expect(button('Create key').type).toBe('button')
  await submit()
  expect(server.writes).toHaveLength(0)
  server.hold()
  await click('Create key')
  await until(() => expect(server.writes).toHaveLength(1))
  expect(server.writes[0]).toEqual({
    path: '/api/fleet/credentials/generate',
    method: 'POST',
    body: { revision: 3, label: 'Generated login' },
  })
  expect(button('Cancel').disabled).toBe(true)
  await act(async () => server.release())
  await until(() => expect(field('Public key').value).toBe('ssh-ed25519 PUBLIC-4'))
  expect(field('Public key').readOnly).toBe(true)
  expect(field('Key name').value).toBe('Generated login')
  expect(field('Key name').readOnly || field('Key name').disabled).toBe(true)
  await fill('Machine name', 'later machine name')
  expect(field('Key name').value).toBe('Generated login')
  expect(server.writes).toHaveLength(1)
  await click('Cancel')
  await click('Add machine')
  await tab('Existing')
  expect(button('Add machine').disabled).toBe(true)
  await choose('SSH key', 'Generated login')
  expect(field('Public key').value).toBe('ssh-ed25519 PUBLIC-4')
  await fill('Machine name', 'generated target')
  await fill('SSH host', '10.40.2.18')
  await fill('SSH account', 'diagnostics')
  await fill('SSH host key', machine.hostKey)
  await submit()
  await until(() => expect(document.querySelector('[role="dialog"]')).toBeNull())
  expect(server.writes).toHaveLength(2)
  expect(server.writes[1]?.body).toMatchObject({
    revision: 4,
    machine: { credentialId: 'credential-4' },
  })
})

it('keeps independent live label defaults, first edits and explicit empty labels across tabs', async () => {
  const server = await hub([])
  await openNew(server)
  expect(button('Create key').disabled).toBe(true)
  await fill('Machine name', 'first name')
  expect(field('Key name').value).toBe('first name')
  await tab('Import')
  expect(field('Key name').value).toBe('first name')
  await fill('Machine name', 'second name')
  expect(field('Key name').value).toBe('second name')
  await fill('Key name', 'import label')
  await tab('Create')
  expect(field('Key name').value).toBe('second name')
  await fill('Key name', '')
  await fill('Machine name', 'third name')
  expect(field('Key name').value).toBe('')
  expect(button('Create key').disabled).toBe(true)
  await fill('Key name', '   ')
  expect(button('Create key').disabled).toBe(true)
  await tab('Import')
  expect(field('Key name').value).toBe('import label')
  await fill('SSH private key', 'private draft')
  await fill('Key name', '  ')
  expect(button('Import key').disabled).toBe(true)
  await tab('Create')
  expect(field('Key name').value).toBe('   ')
  expect(server.writes).toHaveLength(0)
})

it('uses only the active tab credential and retains a committed key after a definitive machine-save failure', async () => {
  const server = await hub([])
  await openNew(server)
  await fill('Machine name', 'retry target')
  await fill('SSH host', '10.40.2.18')
  await fill('SSH account', 'diagnostics')
  await fill('SSH host key', machine.hostKey)
  await click('Create key')
  await until(() => expect(field('Public key').value).toBe('ssh-ed25519 PUBLIC-4'))
  await tab('Import')
  expect(button('Add machine').disabled).toBe(true)
  await submit()
  expect(server.writes).toHaveLength(1)
  await tab('Existing')
  expect(button('Add machine').disabled).toBe(true)
  await tab('Create')
  server.duplicate(true)
  await submit()
  await until(() =>
    expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toContain(
      'already exists',
    ),
  )
  expect(field('Public key').value).toBe('ssh-ed25519 PUBLIC-4')
  server.duplicate(false)
  await submit()
  await until(() => expect(document.querySelector('[role="dialog"]')).toBeNull())
  expect(server.writes.map((write) => write.path)).toEqual([
    '/api/fleet/credentials/generate',
    '/api/fleet/machines',
    '/api/fleet/machines',
  ])
  for (const write of server.writes.slice(1))
    expect(write.body).toMatchObject({ revision: 4, machine: { credentialId: 'credential-4' } })
})

it('preselects the edited machine actual key rather than a generated or unrelated credential', async () => {
  const actual = {
    ...credential,
    id: 'actual',
    label: 'Actual login',
    publicKey: 'ssh-ed25519 ACTUAL',
  }
  const server = await hub([{ ...machine, credentialId: actual.id }], [credential, actual])
  await mount(<FleetScreen api={server.api} nodes={[node]} />)
  await until(() => expect(document.body.textContent).toContain(machine.name))
  await action(machine.name, 'Edit')
  expect(document.querySelector('[role="tab"][aria-selected="true"]')?.textContent).toBe('Existing')
  expect(document.querySelector('[role="combobox"][aria-label="SSH key"]')?.textContent).toContain(
    'Actual login',
  )
  expect(field('Public key').value).toBe(actual.publicKey)
  await submit()
  await until(() => expect(server.writes).toHaveLength(1))
  expect(server.writes[0]?.body).toMatchObject({
    revision: 3,
    machine: { credentialId: actual.id },
  })
})

it('imports with blank machine fields, clears secrets at commit and leaves the machine unsaved', async () => {
  const server = await hub([])
  await openNew(server)
  await tab('Import')
  await fill('Key name', '  Imported login  ')
  const secret = await fill('SSH private key', 'private draft')
  const password = await fill('Passphrase', 'private passphrase')
  expect(button('Import key').type).toBe('button')
  await submit()
  expect(server.writes).toHaveLength(0)
  await click('Import key')
  await until(() => expect(secret.value).toBe(''))
  expect(password.value).toBe('')
  expect(server.writes).toHaveLength(1)
  expect(server.writes[0]?.body).toEqual({
    revision: 3,
    label: 'Imported login',
    privateKey: 'private draft',
    passphrase: 'private passphrase',
  })
  expect(field('Public key').value).toBe('ssh-ed25519 PUBLIC-4')
  expect(document.querySelector('[role="dialog"]')).not.toBeNull()
})

it('replaces file contents with pasted text and clears private drafts when leaving Import', async () => {
  const server = await hub([])
  await openNew(server)
  await tab('Import')
  const input = await selectFile(new NodeFile(['file bytes'], 'id_ed25519'))
  await until(() => expect(field('SSH private key').value).toBe('file bytes'))
  expect(document.body.textContent).toContain('id_ed25519')
  expect(button('Replace')).toBeDefined()
  const secret = await fill('SSH private key', 'pasted bytes')
  expect(document.body.textContent).not.toContain('id_ed25519')
  const password = await fill('Passphrase', 'private passphrase')
  await tab('Create')
  expect(secret.value).toBe('')
  expect(password.value).toBe('')
  expect(input.value).toBe('')
  await tab('Import')
  expect(field('SSH private key').value).toBe('')
  expect(field('Passphrase').value).toBe('')
  expect(button('Choose file')).toBeDefined()
})

it('enforces the 64 KiB key-file boundary before reading, preserves valid drafts on read failure and accepts reselection', async () => {
  const server = await hub([])
  await openNew(server)
  await tab('Import')
  // Mirrors sshkeys.MaxPrivateKeyBytes: oversized files must never reach File.text().
  const maximumPrivateKeyBytes = 64 * 1024
  const boundary = new NodeFile(['k'.repeat(maximumPrivateKeyBytes)], 'id_ed25519')
  await selectFile(boundary)
  await until(() => expect(field('SSH private key').value).toHaveLength(maximumPrivateKeyBytes))
  let oversizedRead = false
  const oversized = new NodeFile(['k'.repeat(maximumPrivateKeyBytes + 1)], 'oversized')
  oversized.text = async () => {
    oversizedRead = true
    return 'must not read'
  }
  await selectFile(oversized)
  await until(() => expect(document.querySelector('[role="dialog"] [role="alert"]')).not.toBeNull())
  expect(oversizedRead).toBe(false)
  expect(field('SSH private key').value).toHaveLength(maximumPrivateKeyBytes)
  const broken = new NodeFile(['unreadable'], 'broken')
  broken.text = async () => {
    throw new Error('File read failed')
  }
  await selectFile(broken)
  await until(() =>
    expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toContain(
      'File read failed',
    ),
  )
  expect(field('SSH private key').value).toHaveLength(maximumPrivateKeyBytes)
  const same = new NodeFile(['reselected bytes'], 'id_ed25519')
  const input = await selectFile(same)
  await until(() => expect(field('SSH private key').value).toBe('reselected bytes'))
  expect(input.value).toBe('')
  await fill('SSH private key', 'edited bytes')
  await selectFile(same)
  await until(() => expect(field('SSH private key').value).toBe('reselected bytes'))
  expect(server.writes).toHaveLength(0)
})

it('copies only public material, resets copy feedback on key changes and reports clipboard errors', async () => {
  const descriptor = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
  cleanup.push(async () => {
    if (descriptor) Object.defineProperty(navigator, 'clipboard', descriptor)
    else Reflect.deleteProperty(navigator, 'clipboard')
  })
  const copied: string[] = []
  let reject = false
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: {
      writeText: async (text: string) => {
        if (reject) throw new Error('Clipboard denied')
        copied.push(text)
      },
    },
  })
  const other = { ...credential, id: 'other', label: 'Other key', publicKey: 'ssh-ed25519 OTHER' }
  const server = await hub([], [credential, other])
  await openNew(server)
  await tab('Existing')
  await choose('SSH key', credential.label)
  await click('Copy public key')
  expect(copied).toEqual([credential.publicKey])
  expect(button('Copied')).toBeDefined()
  await choose('SSH key', other.label)
  expect(button('Copy public key')).toBeDefined()
  expect(field('Public key').value).toBe(other.publicKey)
  reject = true
  await click('Copy public key')
  await until(() =>
    expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toContain(
      'Clipboard denied',
    ),
  )
  expect(field('Public key').readOnly).toBe(true)
  expect(copied).toEqual([credential.publicKey])
})

it('shows key and host-identity help without nesting another editor dialog', async () => {
  const server = await hub([])
  await openNew(server)
  await tab('Import')
  await click('Details on Key file')
  await until(() => expect(document.body.textContent).toContain('not its .pub'))
  expect(document.querySelectorAll('[role="dialog"][aria-label="Add machine"]')).toHaveLength(1)
  await click('Details on Key file')
  await click('Details on SSH private key')
  await until(() => expect(document.body.textContent).toContain('BEGIN and END'))
  expect(document.body.textContent).toContain('passphrase')
  await click('Details on SSH private key')
  await click('Details on SSH host key')
  await until(() =>
    expect(document.body.textContent).toContain('cat /etc/ssh/ssh_host_ed25519_key.pub'),
  )
  expect(document.body.textContent).toContain(
    `ssh-keyscan -p 22 -t ed25519 example.com | awk '{print $2 " " $3}'`,
  )
  expect(document.body.textContent).toContain('does not authenticate')
  expect(document.querySelectorAll('[role="dialog"][aria-label="Add machine"]')).toHaveLength(1)
  expect(server.writes).toHaveLength(0)
})

for (const [name, corrupt] of [
  ['wrong revision', (value: FleetInventory) => ({ ...value, revision: value.revision + 1 })],
  [
    'missing old ID',
    (value: FleetInventory) => ({ ...value, credentials: value.credentials.slice(1) }),
  ],
  ['no new ID', (value: FleetInventory) => ({ ...value, credentials: [credential] })],
  [
    'multiple new IDs',
    (value: FleetInventory) => ({
      ...value,
      credentials: [...value.credentials, { ...credential, id: 'extra' }],
    }),
  ],
  [
    'wrong label',
    (value: FleetInventory) => ({
      ...value,
      credentials: value.credentials.map((key) =>
        key.id === credential.id ? key : { ...key, label: 'wrong label' },
      ),
    }),
  ],
  ['changed machines', (value: FleetInventory) => ({ ...value, machines: [machine] })],
] as const) {
  it(`blocks further writes when credential success has ${name}`, async () => {
    const server = await hub([])
    server.credentialResponse(corrupt)
    await openNew(server)
    await fill('Key name', 'new login')
    await click('Create key')
    await until(() =>
      expect(document.querySelector('[role="dialog"]')?.textContent).toContain(
        'Could not confirm the Fleet change',
      ),
    )
    expect(button('Create key').disabled).toBe(true)
    await submit()
    expect(server.writes).toHaveLength(1)
    await click('Close')
    expect(button('Add machine').disabled).toBe(true)
    expect(button('Retry').disabled).toBe(false)
    server.error(true)
    await click('Retry')
    await until(() => expect(document.body.textContent).toContain('Fleet unavailable'))
    expect(button('Add machine').disabled).toBe(true)
    expect(server.writes).toHaveLength(1)
    server.error(false)
    await click('Retry')
    await until(() => expect(button('Add machine').disabled).toBe(false))
    await click('Add machine')
    await tab('Existing')
    await choose('SSH key', 'new login')
    expect(field('Public key').value).toBe('ssh-ed25519 PUBLIC-4')
  })
}

it('removes a machine only after confirmation', async () => {
  const server = await hub()
  await mount(<FleetScreen api={server.api} nodes={[node]} />)
  await until(() => expect(document.body.textContent).toContain(machine.name))
  await action(machine.name, 'Remove')
  expect(server.writes).toHaveLength(0)
  await click('Cancel')
  expect(server.writes).toHaveLength(0)
  await action(machine.name, 'Remove')
  await click('Remove')
  await until(() => expect(document.body.textContent).toContain('No machines'))
  expect(server.writes[0]).toEqual({
    path: '/api/fleet/machines/machine',
    method: 'DELETE',
    body: { revision: 3 },
  })
})

it('refreshes inventory after another operator removes a machine', async () => {
  const server = await hub()
  await mount(<FleetScreen api={server.api} nodes={[node]} />)
  await until(() => expect(document.body.textContent).toContain(machine.name))
  await act(async () => {
    await server.api.deleteFleetMachine(machine.id, 3)
  })
  await until(() => expect(document.body.textContent).toContain('No machines'))
  expect(document.body.textContent).not.toContain(machine.name)
})

it('discards the previous authenticated client editor while its write finishes', async () => {
  const old = await hub()
  const replacement = await hub([])
  const page = await mount(<FleetScreen api={old.api} nodes={[node]} />)
  await until(() => expect(document.body.textContent).toContain(machine.name))
  await action(machine.name, 'Edit')
  await fill('Machine name', 'pending old edit')
  old.hold()
  await submit()
  await until(() => expect(old.writes).toHaveLength(1))
  await page.render(<FleetScreen api={replacement.api} nodes={[node]} />)
  await until(() => expect(document.body.textContent).toContain('No machines'))
  await act(async () => old.release())
  await until(() => expect(button('Add machine').disabled).toBe(false))
  expect(document.querySelector('[role="dialog"]')).toBeNull()
  expect(document.body.textContent).not.toContain('pending old edit')
  expect(replacement.writes).toHaveLength(0)
})

it('does not create a machine after an imported credential completes on a detached client', async () => {
  const old = await hub([])
  const replacement = await hub([])
  const originalImport = old.api.importFleetCredential
  const imported = new Promise<void>((resolve) => {
    old.api.importFleetCredential = async (fields) => {
      try {
        return await originalImport(fields)
      } finally {
        resolve()
      }
    }
  })
  let saves = 0
  const originalSave = old.api.saveFleetMachine
  old.api.saveFleetMachine = (...args) => {
    saves++
    return originalSave(...args)
  }
  const page = await mount(<FleetScreen api={old.api} nodes={[node]} />)
  await until(() => expect(button('Add machine').disabled).toBe(false))
  await click('Add machine')
  await fill('Machine name', 'detached import')
  await fill('SSH host', '10.40.2.18')
  await fill('SSH account', 'diagnostics')
  await fill('SSH host key', machine.hostKey)
  await tab('Import')
  await fill('Key name', 'detached key')
  await fill('SSH private key', 'private draft')
  old.hold()
  await click('Import key')
  await until(() => expect(old.writes).toHaveLength(1))
  await page.render(<FleetScreen api={replacement.api} nodes={[node]} />)
  await until(() => expect(document.body.textContent).toContain('No machines'))
  await act(async () => {
    old.release()
    await imported
  })
  expect(saves).toBe(0)
  expect(old.writes).toHaveLength(1)
  expect(replacement.writes).toHaveLength(0)
})

it('keeps duplicate input editable without reopening the machine draft', async () => {
  const server = await hub()
  await mount(<FleetScreen api={server.api} nodes={[node]} />)
  await until(() => expect(document.body.textContent).toContain(machine.name))
  await action(machine.name, 'Edit')
  server.duplicate(true)
  await submit()
  await until(() =>
    expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toContain(
      'already exists',
    ),
  )
  expect(button('Save').disabled).toBe(false)
  const field = document.querySelector<HTMLInputElement>('[aria-label="Machine name"]')
  expect(field?.disabled).toBe(false)
  await fill('Machine name', 'corrected name')
  server.duplicate(false)
  await submit()
  await until(() => expect(document.querySelector('[role="dialog"]')).toBeNull())
  expect(server.writes).toHaveLength(2)
  expect(document.body.textContent).toContain('corrected name')
})

it('selects only eligible machine names for a new topic', async () => {
  const server = await hub([
    machine,
    { ...machine, id: 'other', name: 'ineligible', nodeIds: ['other-node'] },
  ])
  let selected: string[] = []
  function Screen() {
    const [ids, setIds] = useState<string[]>([])
    return (
      <Modal title="New topic" footer={null} onCancel={() => {}}>
        <NewTopicFleet
          api={server.api}
          nodeId={node.id}
          selected={ids}
          onChange={(next) => {
            selected = next
            setIds(next)
          }}
          disabled={false}
        />
      </Modal>
    )
  }
  const picker = await mount(<Screen />)
  const toggle = document.querySelector<HTMLElement>('[role="switch"]')
  expect(toggle).not.toBeNull()
  await act(async () => toggle?.click())
  await until(() => expect(button('Select machines').disabled).toBe(false))
  await click('Select machines')
  expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(2)
  expect(document.body.textContent).toContain('Fleet machines')
  expect(document.body.textContent).not.toContain('ineligible')
  expect(document.body.textContent).not.toContain('Always allow')
  for (const alias of machine.aliases) expect(document.body.textContent).toContain(alias)
  const check = document.querySelector<HTMLElement>(
    `[role="checkbox"][aria-label="${machine.name}"]`,
  )
  expect(check).not.toBeNull()
  await act(async () => check?.click())
  await click('Apply')
  expect(selected).toEqual(['machine'])
  await act(async () => toggle?.click())
  expect(selected).toEqual([])
  await picker.render(null)

  // The selection is sent by the actual NewTopic dialog, not by the picker.
  await mount(
    <NewTopic
      nodes={[node]}
      api={server.api}
      overview={{
        browserRequests: [],
        topics: [],
        unreachable: [],
        ending: [],
        nodeNotices: {},
      }}
      repositories={[
        {
          projectId: 1,
          namespace: 'oldco/distributed',
          provider: 'github',
          instance: 'https://github.com',
          upstreamId: 51,
          source: null,
          webUrl: 'https://github.com/oldco/distributed',
          description: '',
          activityAt: null,
          private: false,
          defaultBranch: 'main',
        },
      ]}
      icons={[]}
      favorites={[]}
      projectNodes={[]}
      onProjectNode={() => {}}
      onCancel={() => {}}
      onStarted={() => {}}
    />,
  )
  await until(() => expect(button('Create').disabled).toBe(false))
  const integration = document.querySelector<HTMLElement>('#switch-new-fleet')
  expect(integration).not.toBeNull()
  await act(async () => integration?.click())
  await until(() => expect(button('Select machines').disabled).toBe(false))
  await click('Select machines')
  const target = document.querySelector<HTMLElement>(
    `[role="checkbox"][aria-label="${machine.name}"]`,
  )
  expect(target).not.toBeNull()
  await act(async () => target?.click())
  await click('Apply')
  await click('Create')
  await until(() => expect(server.writes).toHaveLength(1))
  expect(server.writes[0]?.body).toMatchObject({ fleet: [machine.id] })
})

it('saves topic policies using inventory revision, not an older shares observation, and refreshes conflicts', async () => {
  const server = await hub()
  const view = { nodeId: node.id, topic: { id: 'topic' } } as TopicView
  await mount(<TopicFleet api={server.api} view={view} />)
  await until(() => expect(button('Grant access').disabled).toBe(false))
  await click('Grant access')
  expect(document.querySelector('[role="combobox"]')?.getAttribute('aria-label')).toBe(
    `${machine.name} topic access`,
  )
  for (const alias of machine.aliases)
    expect(document.querySelector('[role="dialog"]')?.textContent).not.toContain(alias)
  await choose(`${machine.name} topic access`, 'Require approval')
  await until(() => expect(server.writes).toHaveLength(1))
  expect(server.writes[0]?.body).toEqual({ revision: 3, policy: 'approval' })
  await until(() => {
    const card = document.querySelector('.topic-dashboard-fleet')
    for (const alias of machine.aliases) expect(card?.textContent).toContain(alias)
  })
  await until(() =>
    expect(document.querySelector('[role="combobox"]')?.getAttribute('aria-disabled')).not.toBe(
      'true',
    ),
  )
  await choose(`${machine.name} topic access`, 'Always allow')
  await until(() => expect(server.writes).toHaveLength(2))
  expect(server.writes[1]?.body).toEqual({ revision: 4, policy: 'allow' })
  await until(() =>
    expect(document.querySelector('[role="combobox"]')?.getAttribute('aria-disabled')).not.toBe(
      'true',
    ),
  )
  server.conflict()
  await choose(`${machine.name} topic access`, 'Deny')
  await until(() =>
    expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toContain(
      'Close and reopen',
    ),
  )
  await click('Close')
  await until(() => expect(document.body.textContent).toContain('renamed elsewhere'))
})

it('shows that a restart applies the grant only while network changes are pending', async () => {
  const server = await hub()
  const view = { nodeId: node.id, topic: { id: 'topic' } } as TopicView
  const screen = await mount(<TopicFleet api={server.api} view={view} restartPending={false} />)
  await until(() => expect(button('Grant access').disabled).toBe(false))
  expect(document.body.textContent).not.toContain('restart to apply')
  await screen.render(<TopicFleet api={server.api} view={view} restartPending />)
  await until(() => expect(button('Grant access').disabled).toBe(false))
  expect(document.querySelector('.topic-dashboard-fleet')?.textContent).toContain(
    'Network changes pending · restart to apply',
  )
  await click('Grant access')
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain(
    'Network changes pending · restart to apply',
  )
})

it('forwards selected Fleet IDs during topic creation without policies', async () => {
  const server = await hub([])
  await server.api.createTopic({
    nodeId: node.id,
    name: '',
    projectId: 0,
    fleet: [machine.id],
  })
  expect(server.writes.at(-1)?.body.fleet).toEqual([machine.id])
  await server.api.createTopic({
    nodeId: node.id,
    name: '',
    projectId: 0,
    fleet: [],
  })
  expect(server.writes.at(-1)?.body.fleet).toEqual([])
})
