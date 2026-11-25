import type { StreamTransport } from './output.ts'

/**
 * How requests are made when the app is running in the desktop shell.
 *
 * In a browser the app and its hub are two origins and the login is a cookie,
 * which works because the two are the same site: `app.distributed.example` and
 * `hub.distributed.example` differ by a label a cookie does not care about.
 *
 * The desktop shell has no such luck. Its page is served from `app://` — a
 * scheme with no registrable domain at all — so every request to the hub is
 * third-party by construction. The session would be at the mercy of the
 * renderer's cookie policy.
 *
 * So in the shell the request is not the page's. It is handed to Electron, which
 * makes it with a cookie jar belonging to the process and kept on disk, and
 * hands back the response. Same URL, same method, same body, same client code —
 * the app does not know which of the two it is using, and neither does the hub.
 *
 * Everything else stays in the webview. The terminal's WebSocket in particular:
 * it carries a single-use ticket in its URL rather than a cookie, which is why
 * it needed no jar in a browser either.
 */

interface DesktopRequest {
  url: string
  method: string
  headers: [string, string][]
  body?: ArrayBuffer
  /**
   * The profile whose cookies the request carries, when it is made on behalf
   * of a profile other than the page's own: adding a hub and removing one.
   */
  profile?: string
}

interface DesktopResponse {
  status: number
  statusText: string
  headers: [string, string][]
  body: ArrayBuffer
}

interface DesktopStreamSink {
  status(code: number, body: string): void
  chunk(text: string): void
  end(): void
  fail(message: string): void
}

export interface DesktopBrowserState {
  id: string
  title: string
  url: string
  loading: boolean
  /** The current document completed a successful main-frame load. */
  loaded: boolean
  canGoBack: boolean
  canGoForward: boolean
  error?: string
  closed?: boolean
}

export type ProfileColor = 'blue' | 'violet' | 'rose' | 'sand'

/** One hub the desktop app knows: its own origin, `app://<host>`, bound to one hub for life. */
export interface Profile {
  host: string
  url: string
  alias: string
  color: ProfileColor
}

export interface ProfileState {
  active: string | null
  profiles: Profile[]
}

/** The profile store, kept by the main process in `profiles.json`. */
export interface DesktopProfiles {
  list(): Promise<ProfileState>
  /**
   * Validates the input and mints a host; a duplicate origin or alias is
   * refused. Nothing is stored until `commit`; `remove` abandons a reservation,
   * and so does the page leaving. A reservation whose login never settles
   * holds its origin until then, so the same hub is refused meanwhile.
   */
  reserve(input: { url: string; alias: string; color: ProfileColor }): Promise<Profile>
  /**
   * Writes the reserved profile and navigates the window to it. A navigation
   * the page refuses resolves too, without switching: `onChange` is the truth.
   */
  commit(host: string): Promise<Profile>
  /** Takes over an address stored before profiles existed. Refused once any profile exists. */
  adopt(input: { url: string; alias: string; color: ProfileColor }): Promise<Profile>
  switch(host: string): Promise<void>
  update(change: { host: string; alias?: string; color?: ProfileColor }): Promise<void>
  /**
   * Deletes the profile's storage and cookies. The hub logout comes first and
   * is the caller's. Removing the sole profile moves the window to the Add hub
   * screen first; a page that refuses to leave makes this reject, with the
   * logout already done.
   */
  remove(host: string): Promise<void>
  onChange(listener: (state: ProfileState) => void): () => void
}

export type DesktopBrowserAction = 'back' | 'forward' | 'reload' | 'stop' | 'focus' | 'devtools'
export interface DesktopBrowserNewWindow {
  openerId: string
  url: string
}
export interface DesktopBrowser {
  create(input: {
    /** Direct site URL; main inherits policy/cookies from the live opener, without bootstrap reuse. */
    openerId?: string
    kind?: 'relay' | 'public'
    id: string
    url: string
    title: string
  }): Promise<DesktopBrowserState>
  /** Renderer CSS pixels. The owner converts these to native DIPs using its zoom factor. */
  show(
    view: { id: string; bounds: { x: number; y: number; width: number; height: number } } | null,
  ): Promise<void>
  /** PNG bytes of the shown tab; rejects for a tab that is not on screen. */
  capture(id: string): Promise<Uint8Array<ArrayBuffer>>
  command(id: string, action: DesktopBrowserAction): Promise<void>
  close(id: string): Promise<boolean>
  /** Owner teardown (logout or topic deletion), after the hub has accepted the action. */
  dispose(id: string): Promise<void>
  onState(listener: (state: DesktopBrowserState) => void): () => void
  onNewWindow(listener: (request: DesktopBrowserNewWindow) => void): () => void
}

interface DesktopBridge {
  browser?: DesktopBrowser
  profiles?: DesktopProfiles
  /** Saves what that URL answers through the main process's own cookie jar. */
  download(url: string, filename?: string): Promise<string | null>
  request(request: DesktopRequest): Promise<DesktopResponse>
  /**
   * Opens a streaming GET in the main process — the request bridge above
   * buffers complete responses, and a stream never completes while it is
   * watched. Frames come back through the sink; the answer is how to close.
   */
  openStream(
    request: { url: string; headers: [string, string][]; profile?: string },
    sink: DesktopStreamSink,
  ): Promise<{ close(): void }>
  writeText(text: string): Promise<void>
  /** Image bytes for an explicit operator paste; terminal OSC requests cannot call this. */
  readClipboardImage(): Promise<ArrayBuffer | null>
  openExternal(url: string): Promise<void>
  googleOAuthRedirectURI(): Promise<string>
  googleOAuth(authorization: {
    url: string
    state: string
  }): Promise<{ state: string; code?: string; error?: string }>
  cancelGoogleOAuth(): Promise<void>
  setTitleBarTheme(theme: 'light' | 'dark'): Promise<void>
}

declare global {
  // Set only by the desktop preload script. A browser has no object by this name.
  var distributedDesktop: DesktopBridge | undefined
}

/** Whether this bundle is running inside the desktop shell. */
export function inDesktopShell(): boolean {
  return globalThis.distributedDesktop !== undefined
}

async function throughTheShell(
  input: RequestInfo | URL,
  init: RequestInit | undefined,
  profile: string | undefined,
): Promise<Response> {
  const bridge = globalThis.distributedDesktop
  if (bridge === undefined) throw new Error('the desktop request bridge is missing')

  const request = new Request(input, init)
  const body =
    request.method === 'GET' || request.method === 'HEAD' ? undefined : await request.arrayBuffer()
  const response = await bridge.request({
    url: request.url,
    method: request.method,
    headers: [...request.headers.entries()],
    body,
    ...(profile === undefined ? {} : { profile }),
  })

  return new Response(response.body.byteLength === 0 ? null : response.body, {
    status: response.status,
    statusText: response.statusText,
    headers: response.headers,
  })
}

/**
 * The fetch to give the client.
 *
 * Bound to the global, because an unbound `fetch` passed around as a value is
 * an illegal invocation in a browser the moment it is called with no receiver.
 *
 * `profile` names the desktop profile whose cookies the requests carry, for a
 * client that talks to a hub other than the page's own. A browser has one jar
 * and ignores it.
 */
export function transport(profile?: string): typeof fetch {
  return inDesktopShell()
    ? (input, init) => throughTheShell(input, init, profile)
    : globalThis.fetch.bind(globalThis)
}

/** The desktop profile store, or nothing in a browser. */
export function desktopProfiles(): DesktopProfiles | undefined {
  return globalThis.distributedDesktop?.profiles
}

/**
 * The streaming transport to give the client in the shell: the main process
 * holds the cookie and the connection; the renderer sees text and nothing
 * else — no headers, no jar.
 */
export function shellStream(): StreamTransport {
  return (request, sink) => {
    const bridge = globalThis.distributedDesktop
    if (bridge === undefined) throw new Error('the desktop stream bridge is missing')
    let closer: { close(): void } | undefined
    let closed = false
    void bridge
      .openStream({ url: request.url, headers: Object.entries(request.headers) }, sink)
      .then((opened) => {
        closer = opened
        if (closed) opened.close()
      })
      .catch((error: unknown) => {
        if (!closed) sink.fail(error instanceof Error ? error.message : String(error))
      })

    return {
      close() {
        closed = true
        closer?.close()
      },
    }
  }
}

export async function writeThroughShell(text: string): Promise<void> {
  const bridge = globalThis.distributedDesktop
  if (bridge === undefined) throw new Error('the desktop clipboard bridge is missing')
  await bridge.writeText(text)
}

export async function openThroughShell(url: string): Promise<void> {
  const bridge = globalThis.distributedDesktop
  if (bridge === undefined) throw new Error('the desktop opener bridge is missing')
  await bridge.openExternal(url)
}

export async function styleDesktopTitleBar(theme: 'light' | 'dark'): Promise<void> {
  await globalThis.distributedDesktop?.setTitleBarTheme(theme)
}
