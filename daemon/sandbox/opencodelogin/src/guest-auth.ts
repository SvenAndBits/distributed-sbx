import type { Stats } from 'node:fs'
import { open, stat } from 'node:fs/promises'
import {
  type AuthorizationResult,
  authorize,
  refreshToken,
} from '@ex-machina/opencode-anthropic-auth/dist/auth.js'
import { readBoundedText } from '@ex-machina/opencode-anthropic-auth/dist/bounded.js'
import {
  CLIENT_ID,
  CODE_CALLBACK_URL,
  TOKEN_URL,
} from '@ex-machina/opencode-anthropic-auth/dist/constants.js'
import { createConnectionLabel } from '@ex-machina/opencode-anthropic-auth/dist/rate-limit.js'
import { Credential, Integration, Plugin } from '@opencode/plugin'
import type { IntegrationOAuthMethodRegistration } from '@opencode/plugin/promise/integration'
import type { Context } from '@opencode/plugin/promise/plugin'
import { z } from 'zod'

export const grantMarkerHeader = 'X-Distributed-OAuth-Grant'
export const guestOAuthMethodLabel = 'Claude Pro/Max (Distributed sandbox)'
const routingFileBytes = 4096
const callbackBytes = 16 * 1024
const tokenBytes = 8 * 1024
const verifierBytes = 1024
const tokenResponseBytes = 64 * 1024
const exchangeTimeoutMs = 30_000
const methodID = Integration.MethodID.make('claude-max')
const routingSchema = z
  .object({ anthropicGrant: z.string().regex(/^DISTRIBUTED_OAUTH_access_[a-f0-9]{64}$/) })
  .strict()

/** Parent preparation writes only the registered opaque access sentinel beside the paired index.js. */
export async function guestOAuthRouting(entry = import.meta.url): Promise<string | undefined> {
  const path = new URL('oauth-routing.json', entry)
  let info: Stats
  try {
    info = await stat(path)
  } catch (error) {
    // Without a generated routing file the guest keeps OpenCode's native authentication methods.
    if (error instanceof Error && 'code' in error && error.code === 'ENOENT') return undefined
    throw new Error('Could not read OpenCode OAuth routing configuration')
  }
  // File integrity: reject non-files and oversized configuration before opening a stream.
  if (!info.isFile() || info.size > routingFileBytes)
    throw new Error('OpenCode OAuth routing configuration is invalid')
  const file = await open(path, 'r')
  try {
    const bytes = Buffer.alloc(routingFileBytes + 1)
    const result = await file.read(bytes, 0, bytes.length, 0)
    if (result.bytesRead > routingFileBytes)
      throw new Error('OpenCode OAuth routing configuration is invalid')
    try {
      return routingSchema.parse(
        JSON.parse(
          new TextDecoder('utf-8', { fatal: true }).decode(bytes.subarray(0, result.bytesRead)),
        ),
      ).anthropicGrant
    } catch {
      throw new Error('OpenCode OAuth routing configuration is invalid')
    }
  } finally {
    await file.close()
  }
}

function bounded(value: string, limit: number): boolean {
  return (
    value.length > 0 &&
    value.length <= limit &&
    Buffer.byteLength(value, 'utf8') <= limit &&
    Buffer.from(value, 'utf8').toString('utf8') === value
  )
}

/** Match the pinned candidate's URL, code#state and URLSearchParams paste formats, including exact state validation. */
export function guestCallback(
  input: string,
  expectedState: string,
): { code: string; state: string } {
  if (!bounded(input, callbackBytes)) throw new Error('Anthropic authorization code is invalid')
  const text = input.trim()
  let parsed: { code: string | null; state: string | null } | undefined
  try {
    const url = new URL(text)
    const code = url.searchParams.get('code')
    const state = url.searchParams.get('state')
    if (code && state) parsed = { code, state }
  } catch {
    /* Manual paste formats are validated below. */
  }
  if (!parsed) {
    const parts = text.split('#')
    if (parts.length === 2 && parts[0] && parts[1]) parsed = { code: parts[0], state: parts[1] }
    else {
      const params = new URLSearchParams(text)
      parsed = { code: params.get('code'), state: params.get('state') }
    }
  }
  // Caller validation: a code from another PKCE authorization cannot be exchanged for this grant.
  if (
    !parsed.code ||
    !parsed.state ||
    parsed.state !== expectedState ||
    !bounded(parsed.code, tokenBytes) ||
    !bounded(parsed.state, tokenBytes)
  )
    throw new Error('Anthropic authorization code or state is invalid')
  return { code: parsed.code, state: parsed.state }
}

const tokenSchema = z.object({
  access_token: z.string().refine((value) => bounded(value, tokenBytes)),
  refresh_token: z.string().refine((value) => bounded(value, tokenBytes)),
  expires_in: z.number().int().positive().max(Number.MAX_SAFE_INTEGER),
})

/** One paid-provider exchange. The transport parameter lets the HTTP fixture exercise the exact request without altering global fetch. */
export async function guestCodeExchange(
  grant: string,
  authorization: AuthorizationResult,
  input: string,
  transport: typeof fetch = fetch,
  signal?: AbortSignal,
): Promise<Credential.OAuth> {
  if (!routingSchema.safeParse({ anthropicGrant: grant }).success)
    throw new Error('Anthropic OAuth grant marker is invalid')
  const callback = guestCallback(input, authorization.state)
  if (
    authorization.redirectUri !== CODE_CALLBACK_URL ||
    !bounded(authorization.verifier, verifierBytes)
  )
    throw new Error('Anthropic PKCE authorization is invalid')
  const requestSignal = AbortSignal.timeout(exchangeTimeoutMs)
  let response: Response
  try {
    response = await transport(TOKEN_URL, {
      method: 'POST',
      redirect: 'error',
      signal: signal ? AbortSignal.any([signal, requestSignal]) : requestSignal,
      headers: {
        'Content-Type': 'application/json',
        Accept: 'application/json, text/plain, */*',
        'User-Agent': 'axios/1.13.6',
        [grantMarkerHeader]: grant,
      },
      body: JSON.stringify({
        code: callback.code,
        state: callback.state,
        grant_type: 'authorization_code',
        client_id: CLIENT_ID,
        redirect_uri: CODE_CALLBACK_URL,
        code_verifier: authorization.verifier,
      }),
    })
  } catch {
    throw new Error('Anthropic authorization-code exchange failed')
  }
  // Provider response validation: failures never include token bodies or pasted codes in diagnostics.
  if (!response.ok) {
    try {
      await response.body?.cancel()
    } catch {
      throw new Error(
        `Anthropic authorization-code exchange failed: HTTP ${response.status}; could not discard the response`,
      )
    }
    throw new Error(`Anthropic authorization-code exchange failed: HTTP ${response.status}`)
  }
  try {
    const value = tokenSchema.parse(
      JSON.parse(
        await readBoundedText(response.body, tokenResponseBytes, 'Anthropic token response'),
      ),
    )
    const expires = Date.now() + value.expires_in * 1000
    if (!Number.isSafeInteger(expires)) throw new Error('Anthropic token expiry is invalid')
    return Credential.OAuth.make({
      type: 'oauth',
      methodID,
      access: value.access_token,
      refresh: value.refresh_token,
      expires,
    })
  } catch {
    throw new Error('Anthropic authorization-code exchange returned an invalid token response')
  }
}

export function guestClaudeMaxMethod(
  grant: string,
  signal: AbortSignal,
  transport: typeof fetch = fetch,
): IntegrationOAuthMethodRegistration {
  return {
    integrationID: 'anthropic',
    method: { id: 'claude-max', type: 'oauth', label: guestOAuthMethodLabel },
    authorize: async () => {
      const authorization = await authorize('max')
      return {
        url: authorization.url,
        mode: 'code',
        instructions: 'Paste the authorization code here:',
        callback: (input) => guestCodeExchange(grant, authorization, input, transport, signal),
      }
    },
    refresh: async (credential) => {
      try {
        const refreshed = await refreshToken(credential.refresh)
        if (refreshed.type !== 'success') throw new Error('Anthropic token refresh failed')
        return Credential.OAuth.make({
          ...credential,
          type: 'oauth',
          methodID,
          access: refreshed.access,
          refresh: refreshed.refresh,
          expires: refreshed.expires,
        })
      } catch {
        throw new Error('Anthropic token refresh failed')
      }
    },
    label: () => createConnectionLabel(),
  }
}

export async function installGuestAuth(ctx: Context, signal: AbortSignal) {
  const grant = await guestOAuthRouting()
  if (grant === undefined) return undefined
  return ctx.integration.transform((editor) => {
    // Installation validation: the native provider plugin must register first; distributed-sbx only replaces its guest auth method.
    if (
      !editor.method
        .list('anthropic')
        .some((method) => method.type === 'oauth' && method.id === 'claude-max')
    )
      throw new Error(
        'Load the Anthropic authentication plugin before the distributed-sbx guest plugin',
      )
    editor.method.update(guestClaudeMaxMethod(grant, signal))
  })
}

/**
 * The guest's whole OpenCode plugin: the brokered Anthropic login, and nothing
 * of sessions, reporting, artifacts or mounts.
 */
export default Plugin.define({
  id: 'distributed-login',
  async setup(ctx) {
    const controller = new AbortController()
    const registration = await installGuestAuth(ctx, controller.signal)
    return async () => {
      controller.abort()
      await registration?.dispose()
    }
  },
})
