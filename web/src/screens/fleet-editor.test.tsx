// @vitest-environment jsdom
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { setImmediate } from 'node:timers'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it } from 'vitest'
import { createClient } from '../api/client.ts'
import type { FleetInventory, FleetMachineSettings } from '../api/types.ts'
import { FleetScreen } from './fleet-screen.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
})

async function editor() {
  let inventory: FleetInventory = {
    revision: 1,
    credentials: [
      {
        id: 'key',
        label: 'Login',
        publicKey: 'ssh-ed25519 PUBLIC',
        algorithm: 'ssh-ed25519',
        fingerprint: 'SHA256:key',
        createdAt: '',
      },
    ],
    machines: [
      {
        id: 'machine',
        name: 'builder',
        aliases: ['release', 'apple-silicon'],
        description: 'Release builds',
        endpoint: 'builder.example.com',
        port: 22,
        account: 'build',
        credentialId: 'key',
        hostKey: 'ssh-ed25519 HOST',
        nodeIds: [],
        createdAt: '',
      },
    ],
  }
  let failure = ''
  const writes: FleetMachineSettings[] = []
  const server = createServer(async (request, response) => {
    response.setHeader('content-type', 'application/json')
    if (request.method === 'GET') {
      response.end(
        JSON.stringify(request.url === '/api/fleet/requests' ? { requests: [] } : inventory),
      )
      return
    }
    const chunks: Buffer[] = []
    for await (const chunk of request) chunks.push(Buffer.from(chunk))
    const body = JSON.parse(Buffer.concat(chunks).toString()) as {
      revision: number
      machine: FleetMachineSettings
    }
    writes.push(body.machine)
    if (failure) {
      response.writeHead(409).end(JSON.stringify({ error: failure }))
      return
    }
    inventory = {
      ...inventory,
      revision: inventory.revision + 1,
      machines: [{ ...body.machine, id: 'machine', createdAt: '' }],
    }
    response.end(JSON.stringify(inventory))
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  cleanup.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    container.remove()
  })
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`)
  await act(async () => root.render(<FleetScreen api={api} nodes={[]} />))
  await until(() => expect(button('Actions for builder')).toBeDefined())
  await editBuilder()
  return {
    writes,
    refuse: (message: string) => {
      failure = message
    },
  }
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
function button(name: string) {
  const found = [...document.querySelectorAll<HTMLButtonElement>('button')].find(
    (element) => (element.getAttribute('aria-label') ?? element.textContent) === name,
  )
  if (!found) throw new Error(`Button ${name} is required`)
  return found
}
async function click(name: string) {
  await act(async () => button(name).click())
}
async function editBuilder() {
  await click('Actions for builder')
  const control = document.querySelector<HTMLElement>(
    '[role="menuitem"][aria-label="Edit builder"]',
  )
  expect(control).not.toBeNull()
  await act(async () => control?.click())
}
function field(name: string) {
  const found = document.querySelector<HTMLInputElement>(`input[aria-label="${name}"]`)
  if (!found) throw new Error(`Field ${name} is required`)
  return found
}
async function fill(name: string, value: string) {
  const input = field(name)
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

it.each([
  {
    input: '  arm-builder , release host  ',
    expected: ['arm-builder', 'release host'],
    shown: 'arm-builder, release host',
  },
  { input: '   ', expected: [], shown: '' },
  { input: 'first, ,last', expected: ['first', '', 'last'], shown: 'first, , last' },
  {
    input: '"east, staging", "the ""builder"""',
    expected: ['east, staging', 'the "builder"'],
    shown: '"east, staging", "the ""builder"""',
  },
])(
  'parses aliases $input on save and round-trips the description',
  async ({ input, expected, shown }) => {
    const server = await editor()
    expect(field('Aliases').value).toBe('release, apple-silicon')
    expect(field('Description').value).toBe('Release builds')
    await fill('Aliases', input)
    await fill('Description', 'Updated release builds')
    await click('Save')
    await until(() => expect(document.querySelector('[role="dialog"]')).toBeNull())
    expect(server.writes).toHaveLength(1)
    expect(server.writes[0]).toMatchObject({
      aliases: expected,
      description: 'Updated release builds',
    })
    await editBuilder()
    expect(field('Aliases').value).toBe(shown)
    expect(field('Description').value).toBe('Updated release builds')
  },
)

it('refuses incomplete quoted aliases before starting an inventory write', async () => {
  const server = await editor()
  await fill('Aliases', '"east, staging')
  await click('Save')
  expect(server.writes).toHaveLength(0)
  expect(field('Aliases').getAttribute('aria-invalid')).toBe('true')
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain('closing quote')
  expect(document.body.textContent).not.toContain('Could not confirm the Fleet change')
  await fill('Aliases', '"east, staging"')
  await click('Save')
  await until(() => expect(document.querySelector('[role="dialog"]')).toBeNull())
  expect(server.writes.at(-1)?.aliases).toEqual(['east, staging'])
})

it('associates the server collision message with aliases and permits a corrected save', async () => {
  const server = await editor()
  const message = 'fleet machine label collision: alias "DATABASE" matches machine "database"'
  server.refuse(message)
  await fill('Aliases', 'DATABASE')
  await click('Save')
  await until(() => expect(field('Aliases').getAttribute('aria-invalid')).toBe('true'))
  const description = field('Aliases')
    .getAttribute('aria-describedby')
    ?.split(' ')
    .map((id) => document.getElementById(id)?.textContent)
    .join(' ')
  expect(description).toContain(message)
  expect(document.querySelector('[role="dialog"]')?.textContent).not.toContain('Close and reopen')
  expect(button('Save').disabled).toBe(false)
  server.refuse('')
  await fill('Aliases', ' unique-builder ')
  expect(field('Aliases').getAttribute('aria-invalid')).not.toBe('true')
  await click('Save')
  await until(() => expect(document.querySelector('[role="dialog"]')).toBeNull())
  expect(server.writes.at(-1)?.aliases).toEqual(['unique-builder'])
})
