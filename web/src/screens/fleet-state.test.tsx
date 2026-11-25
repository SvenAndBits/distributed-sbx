// @vitest-environment jsdom
import { createServer, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { setImmediate } from 'node:timers'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { ApiError, createClient, type HubClient } from '../api/client.ts'
import type { FleetInventory } from '../api/types.ts'
import { FleetUncertainResult, useFleet } from './fleet.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
  vi.useRealTimers()
})

async function hub() {
  let inventory: FleetInventory = { revision: 1, credentials: [], machines: [] }
  let status = 200
  let readFailure = false
  let malformed = false
  let disconnect = false
  let stale = false
  let holdReads = false
  let reads = 0
  let writes = 0
  const held: ServerResponse[] = []
  const json = (response: ServerResponse, value: unknown, code = 200) =>
    response.writeHead(code, { 'content-type': 'application/json' }).end(JSON.stringify(value))
  const server = createServer((request, response) => {
    if (request.method === 'GET') {
      reads++
      if (holdReads) held.push(response)
      else if (readFailure) json(response, { error: 'Reload unavailable' }, 503)
      else json(response, inventory)
      return
    }
    request.resume()
    request.on('end', () => {
      writes++
      if (disconnect) request.socket.destroy()
      else if (malformed) response.writeHead(200).end('{')
      else if (status !== 200)
        json(
          response,
          { error: 'Write refused', ...(stale ? { conflict: 'revision' } : {}) },
          status,
        )
      else {
        inventory = { ...inventory, revision: inventory.revision + 1 }
        json(response, inventory)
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
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`)
  return {
    api,
    reads: () => reads,
    writes: () => writes,
    status: (value: number) => {
      status = value
    },
    readFailure: (value: boolean) => {
      readFailure = value
    },
    malformed: () => {
      malformed = true
    },
    disconnect: () => {
      disconnect = true
    },
    stale: () => {
      status = 409
      stale = true
      inventory = { ...inventory, revision: 7 }
    },
    revision: (value: number) => {
      inventory = { ...inventory, revision: value }
    },
    holdReads: () => {
      holdReads = true
    },
    release: () => {
      holdReads = false
      for (const response of held.splice(0)) json(response, inventory)
    },
  }
}

async function mount(api: HubClient) {
  let state!: ReturnType<typeof useFleet>
  function Probe() {
    state = useFleet(api)
    return null
  }
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  await act(async () => root.render(<Probe />))
  await until(() => expect(state.inventory?.revision).toBe(1))
  return () => state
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

async function refused(operation: () => Promise<unknown>) {
  let caught: unknown
  await act(async () => {
    try {
      await operation()
    } catch (error) {
      caught = error
    }
  })
  expect(caught).toBeDefined()
  return caught
}

for (const mode of ['500', '503', 'malformed', 'disconnect', 'inconsistent', 'abort'] as const) {
  it(`blocks all writes after ${mode} until an explicit successful recovery`, async () => {
    const server = await hub()
    const state = await mount(server.api)
    if (mode === '500' || mode === '503') server.status(Number(mode))
    if (mode === 'malformed') server.malformed()
    if (mode === 'disconnect') server.disconnect()
    await refused(() =>
      state().write(async () => {
        if (mode === 'abort') throw new DOMException('Canceled', 'AbortError')
        const inventory = await server.api.deleteFleetMachine('machine', 1)
        if (mode === 'inconsistent') throw new FleetUncertainResult()
        return inventory
      }),
    )
    expect(state().recovery).toBe(true)
    expect(state().busy).toBe(false)
    expect(state().inventory?.revision).toBe(1)
    let invoked = false
    await act(async () => {
      expect(
        await state().write(async () => {
          invoked = true
          return { revision: 10, credentials: [], machines: [] }
        }),
      ).toBeUndefined()
    })
    expect(invoked).toBe(false)
    const reads = server.reads()
    await act(async () => {
      expect(await state().refresh()).toBeUndefined()
    })
    expect(server.reads()).toBe(reads)
    server.readFailure(true)
    await act(async () => {
      expect(await state().recover()).toBeUndefined()
    })
    expect(state().recoveryFailure).toBe('Reload unavailable')
    expect(state().recovery).toBe(true)
    expect(state().inventory?.revision).toBe(1)
    server.readFailure(false)
    server.revision(9)
    await act(async () => {
      expect((await state().recover())?.revision).toBe(9)
    })
    expect(state().recovery).toBe(false)
    expect(state().recoveryFailure).toBe('')
    expect(state().recovering).toBe(false)
    expect(state().inventory?.revision).toBe(9)
  })
}

for (const status of [400, 401, 403, 404, 409, 413]) {
  it(`keeps an explicit HTTP ${status} refusal editable`, async () => {
    const server = await hub()
    const state = await mount(server.api)
    server.status(status)
    const error = await refused(() =>
      state().write(() => server.api.deleteFleetMachine('machine', 1)),
    )
    expect(error).toBeInstanceOf(ApiError)
    expect(state().recovery).toBe(false)
    expect(server.writes()).toBe(1)
    server.status(200)
    await act(async () => {
      expect(
        (await state().write(() => server.api.deleteFleetMachine('machine', 1)))?.revision,
      ).toBe(2)
    })
  })
}

it('refreshes a stale revision without replaying the mutation', async () => {
  const server = await hub()
  const state = await mount(server.api)
  server.stale()
  await refused(() => state().write(() => server.api.deleteFleetMachine('machine', 1)))
  expect(state().recovery).toBe(false)
  expect(state().inventory?.revision).toBe(7)
  expect(server.writes()).toBe(1)
})

it('pauses automatic polls while recovery is latched', async () => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
  const server = await hub()
  const state = await mount(server.api)
  server.status(503)
  await refused(() => state().write(() => server.api.deleteFleetMachine('machine', 1)))
  const reads = server.reads()
  await act(async () => {
    await vi.advanceTimersByTimeAsync(6000)
  })
  expect(server.reads()).toBe(reads)
  expect(state().recovery).toBe(true)
})

it('discards a pre-failure read and serializes the recovery request', async () => {
  const server = await hub()
  const state = await mount(server.api)
  server.holdReads()
  let earlier!: Promise<FleetInventory | undefined>
  await act(async () => {
    earlier = state().refresh()
  })
  await until(() => expect(server.reads()).toBe(2))
  server.status(503)
  await refused(() => state().write(() => server.api.deleteFleetMachine('machine', 1)))
  server.revision(8)
  await act(async () => {
    server.release()
    expect(await earlier).toBeUndefined()
  })
  expect(state().inventory?.revision).toBe(1)
  server.holdReads()
  let recovery!: Promise<FleetInventory | undefined>
  await act(async () => {
    recovery = state().recover()
  })
  await until(() => expect(server.reads()).toBe(3))
  expect(state().recovering).toBe(true)
  await act(async () => {
    expect(await state().recover()).toBeUndefined()
  })
  expect(server.reads()).toBe(3)
  await act(async () => {
    server.release()
    expect((await recovery)?.revision).toBe(8)
  })
  expect(state().recovery).toBe(false)
  expect(state().inventory?.revision).toBe(8)
})
