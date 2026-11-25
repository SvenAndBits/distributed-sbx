import { createHash } from 'node:crypto'
import { mkdtemp, rm, writeFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { afterEach, expect, test } from 'vitest'
import {
  CLIENT_ID,
  CODE_CALLBACK_URL,
  TOKEN_URL,
} from '../../daemon/sandbox/opencodelogin/node_modules/@ex-machina/opencode-anthropic-auth/dist/constants.js'
import {
  grantMarkerHeader,
  guestCallback,
  guestClaudeMaxMethod,
  guestCodeExchange,
  guestOAuthRouting,
} from '../../daemon/sandbox/opencodelogin/src/guest-auth.js'

const grant = `DISTRIBUTED_OAUTH_access_${'a'.repeat(64)}`
const cleanups: Array<() => Promise<void>> = []
afterEach(async () => {
  for (const cleanup of cleanups.splice(0).reverse()) await cleanup()
})

async function provider(
  body = JSON.stringify({
    access_token: 'fixture-access',
    refresh_token: 'fixture-refresh',
    expires_in: 3600,
  }),
  status = 200,
) {
  const calls: Array<{ headers: Headers; body: string; url: string }> = []
  const server = createServer(async (request, response) => {
    const parts: Buffer[] = []
    for await (const part of request) parts.push(Buffer.from(part))
    calls.push({
      headers: new Headers(
        Object.entries(request.headers).flatMap(([key, value]): [string, string][] =>
          value === undefined ? [] : [[key, Array.isArray(value) ? value.join(',') : value]],
        ),
      ),
      body: Buffer.concat(parts).toString('utf8'),
      url: request.url ?? '',
    })
    response.writeHead(status, { 'Content-Type': 'application/json' })
    response.end(body)
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  cleanups.push(
    () =>
      new Promise<void>((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      ),
  )
  const address = server.address()
  if (!address || typeof address === 'string') throw new Error('Provider fixture has no address')
  const transport: typeof fetch = async (input, init) => {
    expect(String(input)).toBe(TOKEN_URL)
    return fetch(`http://127.0.0.1:${address.port}/token`, init)
  }
  return { calls, transport }
}

test('routing is guest-only, package-relative and accepts only an opaque access sentinel', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'distributed-guest-auth-'))
  cleanups.push(() => rm(directory, { recursive: true, force: true }))
  const entry = pathToFileURL(join(directory, 'index.js')).href
  expect(await guestOAuthRouting(entry)).toBeUndefined()
  await writeFile(join(directory, 'oauth-routing.json'), JSON.stringify({ anthropicGrant: grant }))
  expect(await guestOAuthRouting(entry)).toBe(grant)
  for (const body of [
    '{',
    '{"anthropicGrant":"real-provider-token"}',
    JSON.stringify({ anthropicGrant: grant, token: 'not-allowed' }),
    'x'.repeat(4097),
  ]) {
    await writeFile(join(directory, 'oauth-routing.json'), body)
    await expect(guestOAuthRouting(entry)).rejects.toThrow('configuration is invalid')
  }
})

test('candidate PKCE and all supported paste formats perform one marked native-compatible exchange', async () => {
  for (const format of ['url', 'hash', 'params']) {
    const fixture = await provider()
    const method = guestClaudeMaxMethod(grant, new AbortController().signal, fixture.transport)
    const authorization = await method.authorize({})
    if (authorization.mode !== 'code') throw new Error('Expected a code authorization')
    const url = new URL(authorization.url)
    expect(url.origin).toBe('https://claude.ai')
    expect(url.searchParams.get('client_id')).toBe(CLIENT_ID)
    expect(url.searchParams.get('redirect_uri')).toBe(CODE_CALLBACK_URL)
    const state = url.searchParams.get('state')
    if (!state) throw new Error('Candidate authorization has no state')
    const code = 'fixture-code'
    const input =
      format === 'hash'
        ? `${code}#${state}`
        : format === 'params'
          ? `code=${code}&state=${state}`
          : `${CODE_CALLBACK_URL}?code=${code}&state=${state}`
    const credential = await authorization.callback(input)
    expect(credential).toMatchObject({
      type: 'oauth',
      methodID: 'claude-max',
      access: 'fixture-access',
      refresh: 'fixture-refresh',
    })
    expect(fixture.calls).toHaveLength(1)
    const call = fixture.calls[0]
    expect(call?.headers.get(grantMarkerHeader)).toBe(grant)
    const request = JSON.parse(call?.body ?? '{}')
    expect(request).toMatchObject({
      grant_type: 'authorization_code',
      client_id: CLIENT_ID,
      redirect_uri: CODE_CALLBACK_URL,
      code,
      state,
    })
    expect(createHash('sha256').update(request.code_verifier).digest('base64url')).toBe(
      url.searchParams.get('code_challenge'),
    )
  }
})

test('invalid state, Unicode, oversized input and malformed responses fail safely without retries', async () => {
  const fixture = await provider()
  const method = guestClaudeMaxMethod(grant, new AbortController().signal, fixture.transport)
  const authorization = await method.authorize({})
  if (authorization.mode !== 'code') throw new Error('Expected a code authorization')
  const state = new URL(authorization.url).searchParams.get('state') ?? ''
  for (const input of ['code#wrong-state', '\ud800', 'x'.repeat(16385), 'code', `#${state}`])
    await expect(authorization.callback(input)).rejects.toThrow('invalid')
  expect(fixture.calls).toHaveLength(0)
  const details = {
    url: authorization.url,
    verifier: 'fixture-verifier',
    redirectUri: CODE_CALLBACK_URL,
    state,
  }
  for (const [body, status] of [
    ['{', 200],
    ['{"access_token":"secret-value"}', 200],
    ['x'.repeat(65537), 200],
    ['secret-provider-error', 503],
  ] as const) {
    const providerFailure = await provider(body, status)
    await expect(
      guestCodeExchange(grant, details, `code#${state}`, providerFailure.transport),
    ).rejects.toThrow(/exchange/)
    expect(providerFailure.calls).toHaveLength(1)
  }
  expect(() => guestCallback(`code#${state}`, state)).not.toThrow()
})
