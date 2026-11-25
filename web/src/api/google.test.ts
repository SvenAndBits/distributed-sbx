import { randomBytes } from 'node:crypto'
import { once } from 'node:events'
import { createServer, type IncomingMessage, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { describe, expect, it, vi } from 'vitest'
import { createClient } from './client.ts'
import { transport } from './desktop.ts'
import { browserGoogleRedirectURI, connectGoogle } from './google.ts'

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

describe('Google browser callback location', () => {
  it('keeps the deployed static bundle path without session navigation parameters', () => {
    expect(
      browserGoogleRedirectURI('https://app.example/hub/index.html?topic=private#settings'),
    ).toBe('https://app.example/hub/index.html?distributed_oauth=google')
  })

  it('supports a local web hub without requiring a public hubd callback', () => {
    expect(browserGoogleRedirectURI('http://127.0.0.1:5173/')).toBe(
      'http://127.0.0.1:5173/?distributed_oauth=google',
    )
  })
})

for (const interruption of ['document replacement', 'ambiguous native failure'] as const) {
  it(`a new native client retains its own state after ${interruption} and late server arrival`, async () => {
    const delayed = deferred<void>()
    const entered = deferred<void>()
    const authorizing = deferred<string>()
    const approved = deferred<void>()
    const processed: { state: string; redirect: string }[] = []
    const launched: string[] = []
    const completed: { state: string; code: string }[] = []
    type NativeReply = Awaited<
      ReturnType<NonNullable<typeof globalThis.distributedDesktop>['request']>
    >
    const nativeHTTP: Promise<NativeReply>[] = []
    const redirect = 'http://127.0.0.1/oauth/google/callback'
    const status = { connected: true }
    // The frontend contract is observed over real HTTP; the Go tests exercise the
    // real hub's attempt table and durable commit fence. No attempt table is copied here.
    const server = createServer((request, response) => {
      response.setHeader('Content-Type', 'application/json')
      const chunks: Buffer[] = []
      request.on('data', (chunk: Buffer) => chunks.push(chunk))
      request.on('end', () => {
        if (request.url === '/api/google/authorize') {
          const { redirectUri } = JSON.parse(Buffer.concat(chunks).toString()) as {
            redirectUri: string
          }
          const state = randomBytes(32).toString('base64url')
          processed.push({ state, redirect: redirectUri })
          const url = new URL('https://accounts.google.com/o/oauth2/v2/auth')
          url.search = new URLSearchParams({
            response_type: 'code',
            state,
            redirect_uri: redirectUri,
            code_challenge_method: 'S256',
            code_challenge: 'challenge',
          }).toString()
          response.end(JSON.stringify({ url: url.href, state }))
        } else if (request.url === '/api/google/complete') {
          completed.push(
            JSON.parse(Buffer.concat(chunks).toString()) as { state: string; code: string },
          )
          response.end(JSON.stringify(status))
        } else response.writeHead(404).end('{}')
      })
    })
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
    const origin = `http://127.0.0.1:${(server.address() as AddressInfo).port}`
    const unexpected = async (): Promise<never> => {
      throw new Error('Unexpected desktop capability')
    }
    globalThis.distributedDesktop = {
      request: async ({ url, method, headers, body }) => {
        const first = nativeHTTP.length === 0
        const delivery: Promise<NativeReply> = (async () => {
          // A's native HTTP can still arrive after the renderer has lost its IPC reply.
          if (first) await delayed.promise
          const response = await fetch(url, { method, headers, body })
          return {
            status: response.status,
            statusText: response.statusText,
            headers: [...response.headers.entries()],
            body: await response.arrayBuffer(),
          }
        })()
        nativeHTTP.push(delivery)
        if (first) {
          entered.resolve()
          if (interruption === 'ambiguous native failure') throw new Error('Native reply lost')
        }
        return delivery
      },
      googleOAuth: async ({ state }) => {
        launched.push(state)
        authorizing.resolve(state)
        await approved.promise
        return { state, code: 'approved-code' }
      },
      googleOAuthRedirectURI: async () => redirect,
      cancelGoogleOAuth: unexpected,
      openStream: unexpected,
      download: unexpected,
      writeText: unexpected,
      readClipboardImage: unexpected,
      openExternal: unexpected,
      setTitleBarTheme: unexpected,
    }
    const first = new AbortController()
    const second = new AbortController()
    try {
      const a = connectGoogle(
        createClient(origin, { send: transport() }),
        `${redirect}?attempt=A`,
        first.signal,
      )
      await entered.promise
      if (interruption === 'document replacement') {
        first.abort()
        await expect(a).rejects.toMatchObject({ name: 'AbortError' })
      } else await expect(a).rejects.toThrow('Native reply lost')
      // A replacement document has a new module instance as well as a new client.
      vi.resetModules()
      const { connectGoogle: replacementConnect } = await import('./google.ts')
      const b = replacementConnect(
        createClient(`${origin}/`, { send: transport() }),
        `${redirect}?attempt=B`,
        second.signal,
        () => second.abort(),
      )
      const ownState = await authorizing.promise
      expect(processed).toEqual([{ state: ownState, redirect: `${redirect}?attempt=B` }])
      delayed.resolve()
      await nativeHTTP[0]
      expect(processed.map(({ redirect }) => redirect)).toEqual([
        `${redirect}?attempt=B`,
        `${redirect}?attempt=A`,
      ])
      expect(processed[1]?.state).not.toBe(ownState)
      expect(launched).toEqual([ownState])
      approved.resolve()
      await expect(b).resolves.toEqual(status)
      expect(completed).toEqual([{ state: ownState, code: 'approved-code' }])
      expect(second.signal.aborted).toBe(true)
    } finally {
      delayed.resolve()
      approved.resolve()
      await Promise.all(nativeHTTP)
      first.abort()
      second.abort()
      globalThis.distributedDesktop = undefined
      server.closeAllConnections()
      await new Promise<void>((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
    }
  })
}

it('cancels the start request at the real HTTP boundary before an authorization answer', async () => {
  const server = createServer()
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const origin = `http://127.0.0.1:${(server.address() as AddressInfo).port}`
  const controller = new AbortController()
  try {
    const received = new Promise<[IncomingMessage, ServerResponse]>((resolve) => {
      server.once('request', (request, response) => resolve([request, response]))
    })
    const pending = createClient(origin).startGoogle(
      'https://app.example/?distributed_oauth=google',
      controller.signal,
    )
    const [request, response] = await received
    expect(request.method).toBe('POST')
    expect(request.url).toBe('/api/google/authorize')
    const chunks: Buffer[] = []
    for await (const chunk of request) chunks.push(chunk)
    expect(JSON.parse(Buffer.concat(chunks).toString())).toEqual({
      redirectUri: 'https://app.example/?distributed_oauth=google',
    })
    const closed = once(response, 'close')
    controller.abort()
    await expect(pending).rejects.toMatchObject({ name: 'AbortError' })
    await closed
    expect(response.writableEnded).toBe(false)
  } finally {
    controller.abort()
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  }
})
