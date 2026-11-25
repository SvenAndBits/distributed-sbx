// @vitest-environment jsdom
import { createServer, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it } from 'vitest'

import { createClient, type HubClient } from '../api/client.ts'
import type { GoogleStatus } from '../api/types.ts'
import { useTopicGoogleAccess } from './topic-vault.tsx'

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
  globalThis.distributedDesktop = undefined
})

function google(revision: number, connected = false): GoogleStatus {
  return {
    clientId: 'test-client',
    configured: true,
    connected,
    reconnectRequired: !connected,
    secretsAvailable: true,
    subject: 'operator',
    email: 'operator@example.test',
    revision,
    updatedAt: '',
  }
}

function googleSurface() {
  const unexpected = async (): Promise<never> => {
    throw new Error('Unexpected desktop capability')
  }
  globalThis.distributedDesktop = {
    request: unexpected,
    openStream: unexpected,
    download: unexpected,
    writeText: unexpected,
    readClipboardImage: unexpected,
    openExternal: unexpected,
    setTitleBarTheme: unexpected,
    cancelGoogleOAuth: unexpected,
    googleOAuthRedirectURI: async () => 'http://127.0.0.1/oauth-return',
    googleOAuth: async ({ state }) => ({ state, code: 'approved-code' }),
  }
}

/** Real HTTP and the real OAuth helper. Only the external Google login surface is simulated. */
async function hub(initial: GoogleStatus) {
  const firstStatus = deferred<ServerResponse>()
  const statusDelivered = deferred<void>()
  const completing = deferred<ServerResponse>()
  const completeDelivered = deferred<void>()
  let status = initial
  let first = true
  const server = createServer((request, response) => {
    if (request.url === '/api/google') {
      if (first) {
        first = false
        firstStatus.resolve(response)
      } else
        response.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(status))
    } else if (request.url === '/api/google/authorize') {
      const chunks: Buffer[] = []
      request.on('data', (chunk: Buffer) => chunks.push(chunk))
      request.on('end', () => {
        const { redirectUri } = JSON.parse(Buffer.concat(chunks).toString()) as {
          redirectUri: string
        }
        const url = new URL('https://accounts.google.com/o/oauth2/v2/auth')
        url.search = new URLSearchParams({
          response_type: 'code',
          state: 'held-login',
          redirect_uri: redirectUri,
          code_challenge_method: 'S256',
          code_challenge: 'challenge',
        }).toString()
        response.writeHead(200, { 'content-type': 'application/json' }).end(
          JSON.stringify({
            url: url.href,
            state: 'held-login',
            expiresAt: '2099-01-01T00:00:00Z',
          }),
        )
      })
    } else if (request.url === '/api/google/complete') completing.resolve(response)
    else response.writeHead(404).end(`Unexpected request: ${request.url}`)
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const origin = `http://127.0.0.1:${(server.address() as AddressInfo).port}`
  const api = createClient(origin, {
    // Buffer the real response so each act waits for delivery, not a timer or repeated assertion.
    send: async (input, init) => {
      const response = await fetch(input, init)
      const body = await response.arrayBuffer()
      const buffered = new Response(body, { status: response.status, headers: response.headers })
      const path = new URL(String(input)).pathname
      if (path === '/api/google') statusDelivered.resolve()
      if (path === '/api/google/complete') completeDelivered.resolve()
      return buffered
    },
  })
  cleanup.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })
  return {
    api,
    completing: completing.promise,
    answerStatus: async () => {
      const response = await firstStatus.promise
      response.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(status))
      await statusDelivered.promise
    },
    finish: async (next: GoogleStatus, code = 200) => {
      const response = await completing.promise
      status = next
      response
        .writeHead(code, { 'content-type': 'application/json' })
        .end(JSON.stringify(code === 200 ? next : { error: 'Old hub refused completion' }))
      await completeDelivered.promise
    },
  }
}

async function mount(api: HubClient) {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  let access: ReturnType<typeof useTopicGoogleAccess> | undefined
  function View({ client }: { client: HubClient }) {
    access = useTopicGoogleAccess(client)
    return null
  }
  const aim = async (client: HubClient) => {
    await act(async () => {
      root.render(<View client={client} />)
    })
  }
  await aim(api)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  return {
    aim,
    access: () => {
      if (!access) throw new Error('The hook must be mounted')
      return access
    },
  }
}

for (const outcome of ['success', 'failure'] as const) {
  it(`a hub change resets login state and ignores the old commit's ${outcome} and finalizer`, async () => {
    googleSurface()
    const oldHub = await hub(google(100))
    const newHub = await hub(google(1))
    const view = await mount(oldHub.api)
    await act(async () => oldHub.answerStatus())
    expect(view.access().status?.revision).toBe(100)
    expect(view.access().canConnect).toBe(true)
    await act(async () => {
      view.access().reconnect()
      await oldHub.completing
    })
    expect(view.access().finalizing).toBe(true)
    expect(view.access().cancel()).toBe(false)

    await view.aim(newHub.api)
    expect(view.access().status).toBeUndefined()
    expect(view.access().failure).toBe('')
    expect(view.access().busy).toBe(false)
    expect(view.access().finalizing).toBe(false)
    expect(view.access().canConnect).toBe(false)
    await act(async () => newHub.answerStatus())
    expect(view.access().status?.revision).toBe(1)
    await act(async () => {
      view.access().reconnect()
      await newHub.completing
    })
    expect(view.access().finalizing).toBe(true)
    await act(async () => oldHub.finish(google(101, true), outcome === 'success' ? 200 : 503))
    expect(view.access().status?.revision).toBe(1)
    expect(view.access().failure).toBe('')
    expect(view.access().busy).toBe(true)
    expect(view.access().finalizing).toBe(true)
    expect(view.access().canConnect).toBe(false)
    expect(view.access().cancel()).toBe(false)
    await act(async () => newHub.finish(google(2, true)))
    expect(view.access().status).toEqual(google(2, true))
    expect(view.access().busy).toBe(false)
    expect(view.access().finalizing).toBe(false)
  })
}

it('clears a reported login failure when the same view is aimed at another hub', async () => {
  googleSurface()
  const oldHub = await hub(google(100))
  const newHub = await hub(google(1))
  const view = await mount(oldHub.api)
  await act(async () => oldHub.answerStatus())
  await act(async () => {
    view.access().reconnect()
    await oldHub.completing
  })
  await act(async () => oldHub.finish(google(100), 503))
  expect(view.access().failure).toBe('Old hub refused completion')
  await view.aim(newHub.api)
  expect(view.access().status).toBeUndefined()
  expect(view.access().failure).toBe('')
  expect(view.access().busy).toBe(false)
  expect(view.access().finalizing).toBe(false)
  await act(async () => newHub.answerStatus())
  expect(view.access().status?.revision).toBe(1)
  expect(view.access().canConnect).toBe(true)
})
