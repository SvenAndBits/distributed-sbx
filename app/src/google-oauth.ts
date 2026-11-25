import { createHash } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'

const callbackPort = 43917
const callbackPath = '/oauth/google/callback'
const loginLifetime = 5 * 60 * 1000

const callbackHTML = readFileSync(new URL('./google-callback.html', import.meta.url), 'utf8')
const declinedCallbackHTML = readFileSync(
  new URL('./google-callback-declined.html', import.meta.url),
  'utf8',
)
function assetHash(tag: 'script' | 'style'): string {
  const content = callbackHTML.match(new RegExp(`<${tag}>([\\s\\S]*?)</${tag}>`))?.[1]
  // The packaged asset must contain its self-contained script and stylesheet.
  if (content === undefined) throw new Error(`Google callback asset is missing ${tag}`)
  return `'sha256-${createHash('sha256').update(content).digest('base64')}'`
}
const callbackCSP = `default-src 'none'; script-src ${assetHash('script')}; style-src ${assetHash('style')}; font-src data:; img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`

export const googleRedirectURI = `http://127.0.0.1:${callbackPort}${callbackPath}`

export interface GoogleOAuthResult {
  state: string
  code?: string
  error?: string
}

/** Main-process lifecycle metadata; never sent through the renderer bridge. */
interface GoogleOAuthCompletion extends GoogleOAuthResult {
  receivedCallback: boolean
}

export interface GoogleAuthorization {
  url: string
  state: string
}

/** Only Google's authorization page may receive this local callback capability. */
export function validateGoogleAuthorization(value: GoogleAuthorization, redirectURI: string): URL {
  if (
    typeof value?.url !== 'string' ||
    typeof value?.state !== 'string' ||
    value.state.length < 32 ||
    value.state.length > 256 ||
    value.url.length > 16_384
  ) {
    throw new Error('Invalid Google authorization request')
  }
  const url = new URL(value.url)
  if (
    url.origin !== 'https://accounts.google.com' ||
    url.pathname !== '/o/oauth2/v2/auth' ||
    url.username !== '' ||
    url.password !== '' ||
    url.hash !== '' ||
    url.searchParams.get('response_type') !== 'code' ||
    url.searchParams.get('code_challenge_method') !== 'S256' ||
    !url.searchParams.get('code_challenge') ||
    url.searchParams.get('redirect_uri') !== redirectURI ||
    url.searchParams.get('state') !== value.state
  ) {
    throw new Error('Google authorization did not match its callback')
  }
  return url
}

/**
 * The system browser returns a code or provider denial here. The original renderer
 * handles it through its authenticated hub connection; this listener never sees tokens.
 * Port zero is used by real-loopback tests, with the authorization built after bind.
 */
export async function receiveGoogleAuthorization(
  authorization: (redirectURI: string) => GoogleAuthorization,
  openExternal: (url: string) => Promise<void>,
  signal: AbortSignal,
  port = callbackPort,
): Promise<GoogleOAuthCompletion> {
  let state = ''
  let settled = false
  const { promise: result, resolve: resolveResult } = Promise.withResolvers<GoogleOAuthCompletion>()
  const finish = (value: GoogleOAuthResult, receivedCallback = false) => {
    if (settled) return
    settled = true
    resolveResult({ ...value, receivedCallback })
  }
  const server = createServer((request, response) => {
    response.setHeader('Cache-Control', 'no-store')
    response.setHeader('Content-Type', 'text/plain; charset=utf-8')
    response.setHeader('Content-Security-Policy', callbackCSP)
    response.setHeader('Referrer-Policy', 'no-referrer')
    response.setHeader('X-Content-Type-Options', 'nosniff')
    let url: URL
    try {
      url = new URL(request.url ?? '/', 'http://127.0.0.1')
    } catch {
      // The local HTTP caller can submit malformed request targets.
      response.writeHead(400).end('Invalid callback URL')
      return
    }
    if (request.method !== 'GET' || url.pathname !== callbackPath) {
      response.writeHead(404).end('Not found')
      return
    }
    if (state === '' || settled || url.searchParams.get('state') !== state) {
      response.writeHead(400).end('Invalid or completed Google login')
      return
    }
    const code = url.searchParams.get('code')
    const error = url.searchParams.get('error')
    let outcome: GoogleOAuthResult
    if (error) outcome = { state, error: 'Google authorization was declined' }
    else if (code) outcome = { state, code }
    else {
      response.writeHead(400).end('Missing Google authorization result')
      return
    }
    response.once('finish', () => finish(outcome, true))
    response.setHeader('Content-Type', 'text/html; charset=utf-8')
    response.end(error ? declinedCallbackHTML : callbackHTML)
  })
  server.headersTimeout = 10_000
  server.requestTimeout = 10_000
  server.on('error', (error) => finish({ state, error: error.message }))
  const abort = () => finish({ state, error: 'Google authorization cancelled' })
  let timer: ReturnType<typeof setTimeout> | undefined
  try {
    await new Promise<void>((resolve, reject) => {
      server.once('error', reject)
      server.listen(port, '127.0.0.1', () => resolve())
    })
    const address = server.address() as AddressInfo
    const redirectURI = `http://127.0.0.1:${address.port}${callbackPath}`
    const requested = authorization(redirectURI)
    state = requested.state
    const url = validateGoogleAuthorization(requested, redirectURI)
    signal.addEventListener('abort', abort, { once: true })
    timer = setTimeout(
      () => finish({ state, error: 'Google authorization timed out' }),
      loginLifetime,
    )
    if (signal.aborted) abort()
    else {
      // The OS launcher may still be pending when the originating document goes away.
      void openExternal(url.href).catch((error: unknown) =>
        finish({ state, error: error instanceof Error ? error.message : String(error) }),
      )
    }
    return await result
  } catch (error) {
    return {
      state,
      error: error instanceof Error ? error.message : String(error),
      receivedCallback: false,
    }
  } finally {
    if (timer !== undefined) clearTimeout(timer)
    signal.removeEventListener('abort', abort)
    await new Promise<void>((resolve, reject) => {
      server.close((error) => {
        if (error && (!('code' in error) || error.code !== 'ERR_SERVER_NOT_RUNNING')) reject(error)
        else resolve()
      })
      server.closeAllConnections()
    })
  }
}
