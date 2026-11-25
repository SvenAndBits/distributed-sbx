// @vitest-environment jsdom
import { createServer, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { setImmediate } from 'node:timers'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it } from 'vitest'
import { createClient } from '../api/client.ts'
import type { FleetInventory } from '../api/types.ts'
import { FleetScreen } from './fleet-screen.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
})

const key = {
  id: 'key',
  label: 'Login',
  algorithm: 'ssh-ed25519',
  fingerprint: 'SHA256:fixture',
  publicKey: 'ssh-ed25519 AAAA',
  createdAt: '',
}
const machine = {
  id: 'machine',
  name: 'production',
  aliases: [],
  description: '',
  endpoint: 'prod.example.com',
  port: 22,
  account: 'deploy',
  credentialId: key.id,
  hostKey: 'ssh-ed25519 AAAA',
  nodeIds: [],
  createdAt: '',
}
type Violation = 'revision' | 'removed-key' | 'extra-key' | 'label' | 'machines'

async function hub(violation?: Violation) {
  let inventory: FleetInventory = { revision: 1, credentials: [key], machines: [machine] }
  let failRead = false
  let writes = 0
  const json = (response: ServerResponse, value: unknown, status = 200) =>
    response.writeHead(status, { 'content-type': 'application/json' }).end(JSON.stringify(value))
  const server = createServer((request, response) => {
    if (request.url === '/api/fleet/requests') {
      json(response, { requests: [] })
      return
    }
    if (request.method === 'GET') {
      json(response, failRead ? { error: 'Reload unavailable' } : inventory, failRead ? 503 : 200)
      return
    }
    const chunks: Buffer[] = []
    request.on('data', (chunk: Buffer) => chunks.push(chunk))
    request.on('end', () => {
      writes++
      if (violation) {
        const body = JSON.parse(Buffer.concat(chunks).toString()) as { label: string }
        const added = { ...key, id: 'generated', label: body.label }
        const answer: FleetInventory = {
          ...inventory,
          revision: 2,
          credentials: [...inventory.credentials, added],
        }
        if (violation === 'revision') answer.revision = 1
        if (violation === 'removed-key') answer.credentials = [added]
        if (violation === 'extra-key') answer.credentials.push({ ...added, id: 'unexpected' })
        if (violation === 'label') added.label = 'Different key'
        if (violation === 'machines') answer.machines = []
        json(response, answer)
      } else {
        // The mutation commits but its acknowledgement fails, so the screen must reload, not replay.
        inventory = {
          ...inventory,
          revision: 2,
          machines: request.method === 'DELETE' ? [] : [{ ...machine, name: 'updated production' }],
        }
        json(response, { error: 'Acknowledgement unavailable' }, 503)
      }
    })
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  cleanup.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })
  return {
    api: createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`),
    writes: () => writes,
    failRead: (value: boolean) => {
      failRead = value
    },
  }
}

async function mount(server: Awaited<ReturnType<typeof hub>>) {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  await act(async () => root.render(<FleetScreen api={server.api} nodes={[]} />))
  await until(() => expect(document.querySelector('[aria-label="production"]')).not.toBeNull())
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
async function action(name: string, operation: 'Edit' | 'Remove') {
  await click(`Actions for ${name}`)
  const control = document.querySelector<HTMLElement>(
    `[role="menuitem"][aria-label="${operation} ${name}"]`,
  )
  expect(control).not.toBeNull()
  await act(async () => control?.click())
}

it('keeps an uncertain Remove confirmation cancelable and recovers above retained inventory', async () => {
  const server = await hub()
  await mount(server)
  await action('production', 'Remove')
  await click('Remove')
  await until(() =>
    expect(document.body.textContent).toContain('Could not confirm the Fleet change'),
  )
  expect(document.querySelector('[role="alertdialog"]')).not.toBeNull()
  expect(button('Remove').disabled).toBe(true)
  expect(button('Cancel').disabled).toBe(false)
  expect(server.writes()).toBe(1)
  await click('Cancel')
  expect(document.querySelector('[role="alertdialog"]')).toBeNull()
  expect(button('Add machine').disabled).toBe(true)
  expect(document.querySelector('[aria-label="production"]')).not.toBeNull()
  server.failRead(true)
  await click('Retry')
  await until(() => expect(document.body.textContent).toContain('Reload unavailable'))
  expect(
    [...document.querySelectorAll('button')].filter((element) => element.textContent === 'Retry'),
  ).toHaveLength(1)
  expect(document.querySelector('[aria-label="production"]')).not.toBeNull()
  expect(button('Add machine').disabled).toBe(true)
  server.failRead(false)
  await click('Retry')
  await until(() => expect(button('Add machine').disabled).toBe(false))
  expect(document.querySelector('[aria-label="production"]')).toBeNull()
  expect(document.body.textContent).toContain('No machines')
  expect(server.writes()).toBe(1)
})

it('requires closing an uncertain saved editor before reopening from recovered inventory', async () => {
  const server = await hub()
  await mount(server)
  await action('production', 'Edit')
  await click('Save')
  await until(() =>
    expect(document.body.textContent).toContain('Could not confirm the Fleet change'),
  )
  expect(button('Save').disabled).toBe(true)
  expect(button('Close').disabled).toBe(false)
  expect(button('Retry').disabled).toBe(true)
  await click('Close')
  await click('Retry')
  await until(() => expect(button('Add machine').disabled).toBe(false))
  await action('updated production', 'Edit')
  expect(document.querySelector<HTMLInputElement>('[aria-label="Machine name"]')?.value).toBe(
    'updated production',
  )
  expect(document.querySelector('[role="combobox"][aria-label="SSH key"]')?.textContent).toContain(
    'Login',
  )
  expect(server.writes()).toBe(1)
})

for (const violation of ['revision', 'removed-key', 'extra-key', 'label', 'machines'] as const) {
  it(`latches recovery rather than installing a credential response with invalid ${violation}`, async () => {
    const server = await hub(violation)
    await mount(server)
    await click('Add machine')
    const label = document.querySelector<HTMLInputElement>('[aria-label="Key name"]')
    expect(label).not.toBeNull()
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(
        label,
        'Generated login',
      )
      label?.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await click('Create key')
    await until(() =>
      expect(document.body.textContent).toContain('Could not confirm the Fleet change'),
    )
    expect(document.querySelector('[aria-label="Public key"]')).toBeNull()
    expect(button('Create key').disabled).toBe(true)
    expect(button('Close').disabled).toBe(false)
    expect(server.writes()).toBe(1)
    await click('Close')
    expect(button('Add machine').disabled).toBe(true)
    expect(document.querySelector('[aria-label="production"]')).not.toBeNull()
  })
}
