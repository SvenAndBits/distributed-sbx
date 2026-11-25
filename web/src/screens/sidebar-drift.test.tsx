// @vitest-environment jsdom
import { createServer, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { createClient } from '../api/client.ts'
import type { TopicConfigDrift } from '../api/types.ts'
import { useTopicConfigDrift } from './sidebar.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
  vi.useRealTimers()
})

async function hub() {
  const requests: ReturnType<typeof deferred<ServerResponse>>[] = []
  const deliveries: ReturnType<typeof deferred<void>>[] = []
  const requested = (index: number) => (requests[index] ??= deferred<ServerResponse>())
  const delivered = (index: number) => (deliveries[index] ??= deferred<void>())
  let received = 0
  let sent = 0
  const server = createServer((request, response) => {
    if (request.url?.endsWith('/config-drift')) requested(received++).resolve(response)
    else response.writeHead(204).end()
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  cleanup.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, {
    send: async (input, init) => {
      const index = String(input).endsWith('/config-drift') ? sent++ : undefined
      const response = await fetch(input, init)
      const body = await response.arrayBuffer()
      if (index !== undefined) delivered(index).resolve()
      return new Response(response.status === 204 ? null : body, {
        status: response.status,
        headers: response.headers,
      })
    },
  })
  return {
    api,
    requested,
    comparisons: () => received,
    answer: async (index: number, changed: boolean, status = 200) => {
      const response = await requested(index).promise
      response.writeHead(status, { 'content-type': 'application/json' }).end(
        JSON.stringify(
          status === 200
            ? {
                recorded: true,
                changed,
                buildKnown: true,
                buildChanged: false,
                runtimeChanged: changed,
              }
            : { error: 'node offline' },
        ),
      )
      await delivered(index).promise
    },
  }
}

it('refetches on its own client SSH mutation without a lifecycle change and fences the old read', async () => {
  const server = await hub()
  const view = await observer(server.api)
  await view.render('1/prepare/succeeded')
  await server.requested(0).promise
  const settings = {
    authenticationKeyId: '',
    signingKeyId: '',
    committerName: '',
    committerEmail: '',
    additionalKnownHosts: '',
  }
  await act(async () => server.api.setSSHSettings(1, settings))
  await server.requested(1).promise
  await act(async () => server.answer(1, true))
  await act(async () => server.answer(0, false))
  expect(view.value()?.changed).toBe(true)
  const anotherClient = createClient(server.api.origin)
  await act(async () => anotherClient.setSSHSettings(2, settings))
  expect(server.comparisons()).toBe(2)
  const replacement = await hub()
  await view.render('1/prepare/succeeded', 'other', replacement.api)
  await replacement.requested(0).promise
  await act(async () => replacement.answer(0, false))
  await act(async () => server.api.setSSHSettings(3, settings))
  expect(server.comparisons()).toBe(2)
})

async function observer(api: ReturnType<typeof createClient>) {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  let drift: TopicConfigDrift | undefined
  function Observer({
    client,
    topic,
    observation,
  }: {
    client: typeof api
    topic: string
    observation: string
  }) {
    drift = useTopicConfigDrift(client, topic, observation)
    return null
  }
  return {
    value: () => drift,
    render: (observation: string, topic = 'topic', client = api) =>
      act(async () => root.render(<Observer {...{ client, topic, observation }} />)),
  }
}

for (const lateStatus of [200, 503]) {
  it(`refreshes on observed lifecycle completion and fences a late ${lateStatus} response`, async () => {
    const server = await hub()
    const view = await observer(server.api)
    await view.render('1/prepare/succeeded')
    await act(async () => server.answer(0, true))
    expect(view.value()?.changed).toBe(true)
    await view.render('2/restart/accepted')
    await server.requested(1).promise
    expect(view.value()?.changed).toBe(true)
    await view.render('3/restart/succeeded')
    await server.requested(2).promise
    expect(view.value()?.changed).toBe(true)
    await act(async () => server.answer(2, false))
    expect(view.value()?.changed).toBe(false)
    await act(async () => server.answer(1, true, lateStatus))
    expect(view.value()?.changed).toBe(false)
  })
}

it('keeps normal polling and rejects an older overlapping poll after a newer comparison', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  const server = await hub()
  const view = await observer(server.api)
  await view.render('1')
  await act(async () => server.answer(0, true))
  await act(async () => vi.advanceTimersByTime(60_000))
  await server.requested(1).promise
  await act(async () => vi.advanceTimersByTime(60_000))
  await server.requested(2).promise
  await act(async () => server.answer(2, false))
  await act(async () => server.answer(1, true))
  expect(view.value()?.changed).toBe(false)
})

it('keeps drift after a failed restart and hides an unavailable comparison until a fresh answer', async () => {
  const server = await hub()
  const view = await observer(server.api)
  await view.render('1/restart/running')
  await act(async () => server.answer(0, true))
  await view.render('2/restart/failed')
  await act(async () => server.answer(1, true))
  expect(view.value()?.changed).toBe(true)
  await view.render('3')
  await act(async () => server.answer(2, false, 503))
  expect(view.value()).toBeUndefined()
  await view.render('4')
  await act(async () => server.answer(3, true))
  expect(view.value()?.changed).toBe(true)
})

for (const replacement of ['hub', 'topic']) {
  it(`discards the old ${replacement}'s visible comparison and pending request`, async () => {
    const first = await hub()
    const next = replacement === 'hub' ? await hub() : first
    const view = await observer(first.api)
    await view.render('1')
    await act(async () => first.answer(0, true))
    await view.render('2')
    await first.requested(1).promise
    await view.render('2', replacement === 'topic' ? 'other' : 'topic', next.api)
    expect(view.value()).toBeUndefined()
    await act(async () => next.answer(replacement === 'hub' ? 0 : 2, false))
    await act(async () => first.answer(1, true))
    expect(view.value()?.changed).toBe(false)
  })
}
