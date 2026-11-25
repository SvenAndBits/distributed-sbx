import type { HubClient } from './client.ts'
import { requireGoogleCallbackWorker } from './google-worker.ts'
import type { GoogleAuthorization, GoogleStatus } from './types.ts'

const callbackParameter = 'distributed_oauth'
const channelPrefix = 'distributed-google-oauth:'
const loginLifetime = 5 * 60 * 1000

/** Cancellation stops observation; hubd isolates every state even if HTTP continues. */
async function startGoogle(
  api: HubClient,
  redirectURI: string,
  signal: AbortSignal,
): Promise<GoogleAuthorization> {
  return new Promise<GoogleAuthorization>((resolve, reject) => {
    const abort = () => reject(new DOMException('Google login cancelled', 'AbortError'))
    signal.addEventListener('abort', abort, { once: true })
    void api
      .startGoogle(redirectURI, signal)
      .then(resolve, reject)
      .finally(() => signal.removeEventListener('abort', abort))
  })
}

interface GoogleReturn {
  state: string
  code?: string
  error?: string
}

export function browserGoogleRedirectURI(href: string): string {
  const url = new URL(href)
  url.search = ''
  url.hash = ''
  url.searchParams.set(callbackParameter, 'google')
  return url.href
}

export async function googleRedirectURI(): Promise<string> {
  const desktop = globalThis.distributedDesktop
  return desktop ? desktop.googleOAuthRedirectURI() : browserGoogleRedirectURI(window.location.href)
}

function isReturn(value: unknown): value is GoogleReturn {
  return (
    typeof value === 'object' &&
    value !== null &&
    'state' in value &&
    typeof value.state === 'string' &&
    (('code' in value && typeof value.code === 'string') ||
      ('error' in value && typeof value.error === 'string'))
  )
}

/**
 * The callback page uses a same-origin channel rather than window.opener, which
 * Google's browsing-context isolation can sever. No Google tokens enter this page.
 */
export function returnGoogleAuthorization(): boolean {
  const url = new URL(window.location.href)
  if (url.searchParams.get(callbackParameter) !== 'google') return false
  const state = url.searchParams.get('state')
  const code = url.searchParams.get('code')
  const error = url.searchParams.get('error')
  if (state && (code || error)) {
    const channel = new BroadcastChannel(channelPrefix + state)
    channel.postMessage(
      error ? { state, error: 'Google authorization was declined' } : { state, code },
    )
    channel.close()
  }
  window.history.replaceState(null, '', browserGoogleRedirectURI(window.location.href))
  window.close()
  return true
}

/**
 * Complete through the original hub client, retaining its authenticated cookie
 * jar. onFinalizing marks the commit boundary: the signal no longer cancels the
 * flow after that notification, even if the caller unmounts or changes hubs.
 */
export async function connectGoogle(
  api: HubClient,
  redirectURI: string,
  signal: AbortSignal,
  onFinalizing?: () => void,
): Promise<GoogleStatus> {
  signal.throwIfAborted()
  const desktop = globalThis.distributedDesktop
  // Open synchronously in the click gesture, before awaiting the hub.
  let surface:
    | { kind: 'desktop'; bridge: NonNullable<typeof desktop> }
    | { kind: 'browser'; popup: Window }
  if (desktop) surface = { kind: 'desktop', bridge: desktop }
  else {
    const popup = window.open('about:blank', '_blank', 'popup,width=520,height=720')
    if (!popup) throw new Error('Allow the Google login popup, then try again')
    surface = { kind: 'browser', popup }
  }
  const closePopup = () => {
    if (surface.kind === 'browser') surface.popup.close()
  }
  signal.addEventListener('abort', closePopup, { once: true })
  try {
    if (surface.kind === 'browser') await requireGoogleCallbackWorker(redirectURI, signal)
    signal.throwIfAborted()
    const authorization = await startGoogle(api, redirectURI, signal)
    signal.throwIfAborted()
    const authorizationURL = new URL(authorization.url)
    if (
      authorizationURL.origin !== 'https://accounts.google.com' ||
      authorizationURL.pathname !== '/o/oauth2/v2/auth' ||
      authorizationURL.username !== '' ||
      authorizationURL.password !== '' ||
      authorizationURL.hash !== '' ||
      authorizationURL.searchParams.get('response_type') !== 'code' ||
      authorizationURL.searchParams.get('state') !== authorization.state ||
      authorizationURL.searchParams.get('redirect_uri') !== redirectURI ||
      authorizationURL.searchParams.get('code_challenge_method') !== 'S256' ||
      !authorizationURL.searchParams.get('code_challenge')
    ) {
      throw new Error('Google authorization did not match its callback')
    }
    let returned: GoogleReturn
    if (surface.kind === 'desktop') {
      const desktop = surface.bridge
      const abort = () => {
        void desktop
          .cancelGoogleOAuth()
          .catch((error: unknown) => console.error('cancel Google login', error))
      }
      signal.addEventListener('abort', abort, { once: true })
      try {
        returned = await desktop.googleOAuth(authorization)
      } finally {
        signal.removeEventListener('abort', abort)
      }
    } else {
      const popup = surface.popup
      returned = await new Promise<GoogleReturn>((resolve, reject) => {
        const channel = new BroadcastChannel(channelPrefix + authorization.state)
        let settled = false
        const done = (value?: GoogleReturn, error?: Error) => {
          if (settled) return
          settled = true
          clearTimeout(timeout)
          signal.removeEventListener('abort', abort)
          channel.close()
          if (error) reject(error)
          else if (value) resolve(value)
        }
        const abort = () =>
          done(undefined, new DOMException('Google login cancelled', 'AbortError'))
        const timeout = setTimeout(
          () => done(undefined, new Error('Google authorization timed out')),
          loginLifetime,
        )
        signal.addEventListener('abort', abort, { once: true })
        channel.onmessage = (event: MessageEvent<unknown>) => {
          if (isReturn(event.data) && event.data.state === authorization.state) done(event.data)
        }
        popup.location.href = authorization.url
      })
    }
    if (signal.aborted) throw new DOMException('Google login cancelled', 'AbortError')
    if (returned.error) throw new Error(returned.error)
    if (returned.state !== authorization.state || !returned.code)
      throw new Error('Google returned an invalid authorization result')
    // Completion commits credentials at the hub. Cancellation ends here: an
    // unmount may stop observing the answer, but cannot undo that commit.
    signal.removeEventListener('abort', closePopup)
    if (surface.kind === 'browser') surface.popup.close()
    onFinalizing?.()
    return await api.completeGoogle(returned.state, returned.code)
  } finally {
    signal.removeEventListener('abort', closePopup)
    if (surface.kind === 'browser') surface.popup.close()
  }
}
