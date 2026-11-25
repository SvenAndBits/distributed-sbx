import { randomBytes } from 'node:crypto'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

import {
  app,
  BrowserWindow,
  clipboard,
  dialog,
  type IpcMainEvent,
  type IpcMainInvokeEvent,
  ipcMain,
  Menu,
  nativeTheme,
  net,
  protocol,
  type Session,
  session,
  shell,
} from 'electron'

import { activationLaunch, isActivationURL, type LaunchIntent } from './activation.js'
import { DesktopBrowser } from './browser.js'
import { answerUnsavedClose, developerMenu, type Theme, titleBar, unsavedPrompt } from './chrome.js'
import { fileDownloadURL, saveDownloadResponse } from './file-downloads.js'
import {
  type GoogleAuthorization,
  type GoogleOAuthResult,
  googleRedirectURI,
  receiveGoogleAuthorization,
} from './google-oauth.js'
import {
  adoptedCookies,
  cookieHeader,
  isProfileHub,
  profileJarDomain,
  profileJarUrl,
  storedCookies,
} from './jar.js'
import { ProfileStore } from './profile-store.js'
import {
  activateProfile,
  addProfile,
  adoptProfile,
  bootstrapHost,
  type Profile,
  type ProfileChange,
  type ProfileInput,
  type ProfileState,
  removeProfile,
  reserveProfile,
  updateProfile,
} from './profiles.js'
import { assertAppSender, assetPath, externalUrl, isAppUrl } from './security.js'

interface DesktopRequest {
  url: string
  method: string
  headers: [string, string][]
  body?: ArrayBuffer
  profile?: string
}

protocol.registerSchemesAsPrivileged([
  {
    scheme: 'app',
    privileges: {
      standard: true,
      secure: true,
      supportFetchAPI: true,
      corsEnabled: true,
      stream: true,
    },
  },
])

// Chromium's Linux default is ANGLE over Mesa's OpenGL, and on some AMD
// hardware radeonsi takes a shader page fault (SQC data, usually address 0)
// that resets the GPU and kills every WebGL context in the window. RADV is the
// other driver for the same hardware, and Vulkan is the one code path on every
// Linux install rather than only AMD's. Left alone when the operator set it on
// the command line, so withdrawing this needs no rebuild.
if (process.platform === 'linux' && !app.commandLine.hasSwitch('use-angle')) {
  app.commandLine.appendSwitch('use-angle', 'vulkan')
}

// Where no Vulkan driver is present — a Linux install without one, the CI
// runner's container — ANGLE cannot start, and Chromium no longer falls back to
// software WebGL on its own. Software rendering is accepted there, so allow it
// on every Linux launch: a working GPU still wins. The switch is process-wide,
// so relay pages in the embedded browser get the software renderer too when the
// GPU path fails, which is the trade Chromium marks unsafe.
if (process.platform === 'linux') {
  app.commandLine.appendSwitch('enable-unsafe-swiftshader')
}

// After a guilty context reset Chromium blocks 3D APIs for the origin until the
// app restarts, which is why `webglcontextrestored` sometimes never arrives.
// The hub in a plain browser keeps the browser's block; this is the app's own.
// A guilty reset cannot be staged in a suite, so nothing tests this call.
app.disableDomainBlockingFor3DAPIs()

const gotLock = app.requestSingleInstanceLock()
if (!gotLock) app.quit()

let mainWindow: BrowserWindow | undefined
let mainBrowser: DesktopBrowser | undefined
let browserShutdownStarted = false

app.on('will-quit', (event) => {
  // Windows have accepted closing by now; a cancelled hub beforeunload must retain its tabs.
  if (!mainBrowser) return
  event.preventDefault()
  // Repeated quit requests cannot outrun the in-flight ephemeral session cleanup.
  if (browserShutdownStarted) return
  browserShutdownStarted = true
  void mainBrowser
    .shutdown()
    .catch(() => {
      // Teardown errors must be visible without exposing embedded page URLs or credentials.
      console.error('The embedded browser could not finish shutting down.')
    })
    .then(() => {
      mainBrowser = undefined
      // Close decisions have already run; finish the suspended quit without re-entering it.
      app.exit(0)
    })
})

function launchIntent(argv: readonly string[]): LaunchIntent {
  const args = argv.slice(1)
  // Electron's development launcher includes the app entrypoint as an argument.
  if (process.defaultApp) {
    const entry = args.findIndex((arg) => arg === '.' || arg === app.getAppPath())
    if (entry !== -1) args.splice(entry, 1)
  }
  return activationLaunch(args)
}

let initialLaunch = launchIntent(process.argv)
// macOS delivers cold-start URLs before ready; invalid input must not create a window.
app.on('open-url', (event, raw) => {
  event.preventDefault()
  if (!isActivationURL(raw)) {
    if (!app.isReady()) initialLaunch = 'invalid'
    return
  }
  if (!app.isReady()) initialLaunch = 'activate'
  else if (gotLock) focusMainWindow()
})

/** The profile hosts whose origins the shell serves and answers: the store's and the bootstrap's. */
function appHosts(store: ProfileStore): ReadonlySet<string> {
  return new Set([bootstrapHost, ...store.state.profiles.map((profile) => profile.host)])
}

/**
 * Hosts minted by `reserve` whose login has not been committed yet. They hold
 * no record; the shell clears their jar domain when the form gives up on one
 * (`remove`) or the hub window leaves the page that reserved them.
 */
const reservations = new Map<string, Profile>()

/** Vets a hub-window request and returns the host of the profile it came from. */
function sender(store: ProfileStore, event: IpcMainEvent | IpcMainInvokeEvent): string {
  const window = BrowserWindow.fromWebContents(event.sender)
  // Defend the hub bridge from embedded views and subframes, even at an app:// URL.
  if (window?.webContents !== event.sender || event.senderFrame !== event.sender.mainFrame) {
    throw new Error('the desktop request requires a hub window main frame')
  }
  const raw = event.senderFrame?.url ?? ''
  return assertAppSender(raw, appHosts(store))
}

/** The profile a shell request is made for: its host, the page's origin, and its hub. */
interface RequestProfile {
  /** The Origin header: the sender page's own origin, whichever profile the request is for. */
  origin: string
  /** The profile whose jar domain the request reads and writes. */
  host: string
  /** The origin of the profile's hub; undefined for the bootstrap page with no profile. */
  hub: string | undefined
}

/** The origin of a stored or reserved profile's hub. */
function profileHub(store: ProfileStore, host: string): string | undefined {
  const url =
    store.state.profiles.find((profile) => profile.host === host)?.url ??
    reservations.get(host)?.url
  return url === undefined ? undefined : new URL(url).origin
}

/**
 * The profile whose cookies a shell request carries: the sender's own, or the
 * one the hub page names when it logs in to a reserved hub or out of another
 * profile's hub. `sender` already holds this to the hub main frame. The named
 * host must be a stored profile or a live reservation, so a request never
 * reads a jar domain no profile owns, and the request must go to that
 * profile's hub, so the bridge never sends one profile's login elsewhere.
 */
function requestProfile(
  store: ProfileStore,
  event: IpcMainInvokeEvent,
  profile: unknown,
  url: string,
): RequestProfile {
  const own = sender(store, event)
  const origin = `app://${own}`
  if (profile === undefined) return { origin, host: own, hub: profileHub(store, own) }
  const hub = typeof profile === 'string' ? profileHub(store, profile) : undefined
  // Caller validation: the named host is a profile or a reservation.
  if (typeof profile !== 'string' || hub === undefined) {
    throw new Error(`no profile ${String(profile)}`)
  }
  // Caller validation: a request on a profile's behalf goes to its hub only.
  const target = new URL(externalUrl(url))
  if (!isProfileHub(target, hub)) {
    throw new Error(`profile ${profile} is for ${hub}, not ${target.origin}`)
  }
  return { origin, host: profile, hub }
}

const fileTransfers = new Map<AbortController, Promise<string>>()
app.on('before-quit', (event) => {
  // Defend selected files and private staging: quitting waits for cancellation
  // cleanup rather than terminating the process in the middle of a download.
  if (fileTransfers.size === 0) return
  event.preventDefault()
  for (const controller of fileTransfers.keys()) controller.abort()
  void Promise.allSettled(fileTransfers.values()).then(() => app.quit())
})

async function downloadFile(
  desktopSession: Session,
  store: ProfileStore,
  event: IpcMainInvokeEvent,
  raw: string,
  filename?: string,
) {
  const url = fileDownloadURL(raw)
  const profile = requestProfile(store, event, undefined, url)
  const window = BrowserWindow.fromWebContents(event.sender)
  if (!window) throw new Error('the file transfer window is closed')
  const address = new URL(url)
  const suggested =
    filename !== undefined
      ? path.basename(filename)
      : (address.pathname.split('/')[3] ?? 'download')
  const selected = await dialog.showSaveDialog(window, {
    title: 'Download file',
    defaultPath: suggested,
  })
  if (selected.canceled) return null
  const file = selected.filePath
  if (!file) throw new Error('no file was selected')
  const controller = new AbortController()
  const cancel = () => controller.abort()
  event.sender.once('destroyed', cancel)
  // Bound a stalled peer.
  const fileTransferBudgetMs = 5 * 60 * 1000
  const timer = setTimeout(cancel, fileTransferBudgetMs)
  const work = (async () => {
    const { headers } = await shellHeaders(desktopSession, profile, { url, headers: [] })
    const response = await desktopSession.fetch(url, {
      method: 'GET',
      headers,
      credentials: 'omit',
      redirect: 'error',
      signal: controller.signal,
    })
    await saveDownloadResponse(response, file)
    return ''
  })().finally(() => {
    clearTimeout(timer)
    event.sender.off('destroyed', cancel)
    fileTransfers.delete(controller)
  })
  fileTransfers.set(controller, work)
  return await work
}

/**
 * The jar's half of a shell request: the URL vetted, the sender's origin
 * attached, and the profile's cookies when the URL is the profile's hub.
 */
async function shellHeaders(
  desktopSession: Session,
  profile: RequestProfile,
  request: { url: string; headers: [string, string][] },
) {
  const url = externalUrl(request.url)
  const headers = new Headers(request.headers)
  headers.set('origin', profile.origin)
  headers.delete('cookie')
  const cookies = await desktopSession.cookies.get({ domain: profileJarDomain(profile.host) })
  const cookie = cookieHeader(cookies, new URL(url), profile.hub)
  if (cookie !== undefined) headers.set('cookie', cookie)

  return { url, headers }
}

async function requestThroughShell(
  desktopSession: Session,
  store: ProfileStore,
  event: IpcMainInvokeEvent,
  request: DesktopRequest,
) {
  const profile = requestProfile(store, event, request.profile, request.url)
  const { url, headers } = await shellHeaders(desktopSession, profile, request)

  const response = await desktopSession.fetch(url, {
    method: request.method,
    headers,
    ...(request.body === undefined ? {} : { body: request.body }),
    credentials: 'omit',
    // Electron does not expose the final URL after following a redirect, so a
    // Set-Cookie response could not be assigned to its actual origin safely.
    redirect: 'error',
  })

  const setCookies = response.headers.getSetCookie()
  for (const cookie of storedCookies(setCookies, new URL(url), profile.hub, profile.host)) {
    await desktopSession.cookies.set(cookie)
  }
  await desktopSession.cookies.flushStore()

  return {
    status: response.status,
    statusText: response.statusText,
    headers: [...response.headers.entries()].filter(([name]) => name !== 'set-cookie'),
    body: await response.arrayBuffer(),
  }
}

interface DesktopStreamOpen {
  id: string
  url: string
  headers: [string, string][]
  profile?: string
}

// The streams the shell holds open, keyed by window and the renderer-minted
// id, so a close from the page — or the page going away — ends exactly its
// own connection.
const streams = new Map<string, AbortController>()

function streamKey(sender: number, id: string): string {
  // Scoped by window even though the IPC channel is not: frames only ever go
  // to the opening window (`target.send`), and this key is what keeps one
  // window's close from aborting another's stream under a colliding id.
  return `${sender}:${id}`
}

/** Ends every stream a window's page opened, when that page goes away. */
function abortStreams(sender: number): void {
  for (const [key, controller] of streams) {
    if (key.startsWith(`${sender}:`)) controller.abort()
  }
}

/**
 * The streaming half of the shell's request bridge. `desktop:request` buffers
 * a complete response, which a live stream never becomes — so this reads the
 * body as it arrives and forwards each piece to the renderer as text over the
 * stream's own channel. The renderer sees bytes and status and nothing else:
 * no headers cross, and the cookie stays in the jar.
 *
 * GET only, redirects refused, same jar discipline as the request bridge.
 * A response that is not 200 is answered whole in the open call — refusals
 * are small JSON — and holds no stream open.
 */
async function openStreamThroughShell(
  desktopSession: Session,
  store: ProfileStore,
  event: IpcMainInvokeEvent,
  request: DesktopStreamOpen,
) {
  const profile = requestProfile(store, event, request.profile, request.url)
  if (typeof request.id !== 'string' || request.id === '') {
    throw new Error('the stream needs an id')
  }
  const { url, headers } = await shellHeaders(desktopSession, profile, request)

  const controller = new AbortController()
  const response = await desktopSession.fetch(url, {
    method: 'GET',
    headers,
    credentials: 'omit',
    redirect: 'error',
    signal: controller.signal,
  })
  // Unlike the request bridge, no Set-Cookie handling on either path: the
  // hub does not rotate the session on a GET stream, and a refusal is read
  // for its body alone. If the hub ever set a cookie here it would be
  // dropped, which is the conservative direction to fail in.
  if (response.status !== 200 || response.body === null) {
    return { status: response.status, body: await response.text() }
  }

  const key = streamKey(event.sender.id, request.id)
  streams.set(key, controller)
  const channel = `desktop:stream:${request.id}`
  const target = event.sender
  const onDestroyed = () => controller.abort()
  target.once('destroyed', onDestroyed)

  const body = response.body
  void (async () => {
    const reader = body.getReader()
    const decoder = new TextDecoder()
    try {
      for (;;) {
        const { done, value } = await reader.read()
        if (done) break
        if (target.isDestroyed()) return
        target.send(channel, { kind: 'chunk', text: decoder.decode(value, { stream: true }) })
      }
      if (!target.isDestroyed()) target.send(channel, { kind: 'end' })
    } catch (error) {
      if (controller.signal.aborted || target.isDestroyed()) return
      target.send(channel, {
        kind: 'fail',
        message: error instanceof Error ? error.message : String(error),
      })
    } finally {
      streams.delete(key)
      // Removed on every ending, or a window that watches many operations
      // accumulates one dead listener per stream.
      target.off('destroyed', onDestroyed)
    }
  })()

  return { status: 200 }
}

function registerNativeOperations(desktopSession: Session, store: ProfileStore): void {
  ipcMain.on('desktop:context-menu', (event, point: { x: number; y: number }) => {
    sender(store, event)
    const window = BrowserWindow.fromWebContents(event.sender)
    if (window === null) throw new Error('the desktop window is missing')

    Menu.buildFromTemplate(developerMenu(window.webContents, point.x, point.y)).popup({ window })
  })
  ipcMain.handle('desktop:request', (event, request: DesktopRequest) =>
    requestThroughShell(desktopSession, store, event, request),
  )
  ipcMain.handle('desktop:download', (event, url: string, filename?: string) =>
    downloadFile(desktopSession, store, event, url, filename),
  )
  ipcMain.handle('desktop:stream-open', (event, request: DesktopStreamOpen) =>
    openStreamThroughShell(desktopSession, store, event, request),
  )
  ipcMain.on('desktop:stream-close', (event, id: string) => {
    sender(store, event)
    if (typeof id !== 'string') return
    streams.get(streamKey(event.sender.id, id))?.abort()
  })
  ipcMain.handle('desktop:write-text', (event, text: string) => {
    sender(store, event)
    return clipboard.writeText(text)
  })
  ipcMain.handle('desktop:read-clipboard-image', async (event) => {
    sender(store, event)
    // An image-only bridge leaves ordinary text paste with Chromium and xterm.
    const items = await clipboard.read()
    const image = items.find((item) => item.types.includes('image/png'))
    return image === undefined ? null : (await image.getType('image/png')).arrayBuffer()
  })
  ipcMain.handle('desktop:open-external', async (event, raw: string) => {
    sender(store, event)
    await shell.openExternal(externalUrl(raw))
  })
  let googleLogin:
    | {
        owner: IpcMainInvokeEvent['senderFrame']
        controller: AbortController
        task: Promise<GoogleOAuthResult>
      }
    | undefined
  ipcMain.handle('desktop:google-oauth-redirect', (event) => {
    sender(store, event)
    return googleRedirectURI
  })
  ipcMain.handle('desktop:google-oauth', async (event, authorization: GoogleAuthorization) => {
    sender(store, event)
    // Only the app's main document may own the fixed loopback callback port.
    if (event.senderFrame !== event.sender.mainFrame)
      throw new Error('Google login requires the main frame')
    const controller = new AbortController()
    let pending: typeof googleLogin
    const closed = () => controller.abort()
    const navigated = (
      _event: Electron.Event,
      _url: string,
      isInPlace: boolean,
      isMainFrame: boolean,
    ) => {
      // Same-document routing keeps its JS context; a reload or replacement does not.
      if (isMainFrame && !isInPlace) closed()
    }
    event.sender.once('destroyed', closed)
    event.sender.once('render-process-gone', closed)
    event.sender.on('did-start-navigation', navigated)
    try {
      // A replacement document may arrive while the old listener is closing.
      if (googleLogin?.controller.signal.aborted) await googleLogin.task
      // This caller's document may itself have left while waiting for that port.
      if (controller.signal.aborted)
        return { state: authorization.state, error: 'Google authorization cancelled' }
      if (googleLogin) throw new Error('A Google login is already in progress')
      const task = receiveGoogleAuthorization(
        () => authorization,
        (url) => shell.openExternal(url),
        controller.signal,
      )
      pending = { owner: event.senderFrame, controller, task }
      googleLogin = pending
      const { receivedCallback, ...result } = await task
      // A validated code or provider denial returns to its still-live owner.
      // Cancellation, timeout, launcher failure, reload and crash cannot steal focus.
      if (receivedCallback && !controller.signal.aborted && !event.sender.isDestroyed()) {
        const window = BrowserWindow.fromWebContents(event.sender)
        if (window !== null && !window.isDestroyed()) focusWindow(window)
      }
      return result
    } finally {
      event.sender.removeListener('destroyed', closed)
      event.sender.removeListener('render-process-gone', closed)
      event.sender.removeListener('did-start-navigation', navigated)
      if (googleLogin === pending) googleLogin = undefined
    }
  })
  ipcMain.handle('desktop:google-oauth-cancel', async (event) => {
    sender(store, event)
    const pending = googleLogin
    if (pending?.owner === event.senderFrame) {
      pending.controller.abort()
      await pending.task
    }
  })
  ipcMain.handle('desktop:title-bar-theme', (event, theme: Theme) => {
    sender(store, event)
    if (theme !== 'light' && theme !== 'dark') throw new Error('the title bar theme is invalid')

    // macOS owns and themes its traffic lights; Window Controls Overlay is Linux/Windows-only.
    if (process.platform === 'darwin') return

    const window = BrowserWindow.fromWebContents(event.sender)
    if (window === null) throw new Error('the desktop window is missing')
    window.setTitleBarOverlay(titleBar[theme])
  })
}

/** Renderer storage a profile's origin may hold; removing the profile deletes all of it. */
const profileStorages: NonNullable<Electron.ClearStorageDataOptions['storages']> = [
  'filesystem',
  'indexdb',
  'localstorage',
  'shadercache',
  'serviceworkers',
  'cachestorage',
]

/** Removes every cookie stored under a profile's synthetic domain. */
async function clearProfileJar(desktopSession: Session, host: string): Promise<void> {
  for (const cookie of await desktopSession.cookies.get({ domain: profileJarDomain(host) })) {
    await desktopSession.cookies.remove(
      new URL(cookie.path ?? '/', profileJarUrl(host)).href,
      cookie.name,
    )
  }
  await desktopSession.cookies.flushStore()
}

async function releaseReservation(desktopSession: Session, host: string): Promise<void> {
  reservations.delete(host)
  await clearProfileJar(desktopSession, host)
}

/** Deletes what a profile's origin and jar domain hold; the record is the caller's. */
async function deleteProfileData(desktopSession: Session, host: string): Promise<void> {
  await desktopSession.clearStorageData({ origin: `app://${host}`, storages: profileStorages })
  await clearProfileJar(desktopSession, host)
}

/**
 * Shows a profile's origin in the window. False when the page's `beforeunload`
 * kept it (`will-prevent-unload`, `answerUnsavedClose`): the operator stayed,
 * so the profile the window shows is still the active one and nothing is
 * written.
 */
async function showProfile(window: BrowserWindow, host: string): Promise<boolean> {
  try {
    await window.loadURL(`app://${host}/`)
  } catch (error) {
    if (error instanceof Error && 'code' in error && error.code === 'ERR_ABORTED') return false
    throw error
  }
  // Back and forward would load the previous profile's origin without the
  // main process, which `will-navigate` does not see; the window's history
  // starts over at every profile.
  window.webContents.navigationHistory.clear()
  return true
}

function hubWindow(event: IpcMainInvokeEvent): BrowserWindow {
  const window = BrowserWindow.fromWebContents(event.sender)
  if (window === null) throw new Error('the desktop window is missing')
  return window
}

/**
 * The profile bridge. The main process is the only thing that moves the
 * window between profile origins: `will-navigate` keeps a page on its own.
 * Profiles are not a boundary between each other — every one runs the same
 * bundle — so a page may manage any profile.
 */
function registerProfiles(desktopSession: Session, store: ProfileStore): void {
  // Reserve, commit, adopt, switch, update and remove read the store,
  // navigate and write it again; run one after another, a remove cannot
  // delete a profile a switch is navigating to, nor a switch land on one a
  // remove deleted, nor a commit's undo discard an alias typed meanwhile.
  let queue: Promise<unknown> = Promise.resolve()
  const serial = <T>(work: () => T | Promise<T>): Promise<T> => {
    const next = queue.then(work)
    // The caller gets `next` and its failure; the queue only waits for it.
    queue = next.catch(() => undefined)
    return next
  }

  ipcMain.handle('desktop:profiles-list', (event): ProfileState => {
    sender(store, event)
    return store.state
  })
  ipcMain.handle('desktop:profiles-reserve', (event, input: ProfileInput) =>
    serial((): Profile => {
      sender(store, event)
      const profile = reserveProfile(store.state, [...reservations.values()], input, randomBytes)
      reservations.set(profile.host, profile)
      return profile
    }),
  )
  ipcMain.handle('desktop:profiles-commit', (event, host: string) =>
    serial(async (): Promise<Profile> => {
      sender(store, event)
      const profile = reservations.get(host)
      if (profile === undefined) throw new Error(`no reserved profile ${String(host)}`)
      reservations.delete(host)
      const window = hubWindow(event)
      const previous = store.state
      let moved = false
      try {
        await store.write(addProfile(store.state, profile))
        moved = await showProfile(window, host)
        if (moved) await store.write(activateProfile(store.state, host))
      } catch (error) {
        // A failed commit leaves no profile and no login. The window goes
        // back first: on the new origin, which no profile owns once the
        // record is gone, every bridge call would be refused and the page
        // could show nothing. Then the store returns to what it was — the
        // store keeps a write in memory before it reaches the disk, so a
        // flag cannot say whether the record is there — and the origin's
        // storage and jar domain go last.
        // Each step runs whatever became of the one before it: a window
        // that could not move back is no reason to keep the record.
        const undone = (
          await Promise.allSettled([
            moved ? showProfile(window, previous.active ?? bootstrapHost) : Promise.resolve(true),
            store.state.profiles.some((candidate) => candidate.host === host)
              ? store.write(previous)
              : Promise.resolve(),
            deleteProfileData(desktopSession, host),
          ])
        ).flatMap((result) => (result.status === 'rejected' ? [result.reason] : []))
        if (undone.length > 0) {
          throw new AggregateError(
            [error, ...undone],
            `the hub was not added (${String(error)}), and undoing it failed (${undone.map(String).join('; ')})`,
          )
        }
        throw error
      }
      return profile
    }),
  )
  ipcMain.handle('desktop:profiles-adopt', (event, input: ProfileInput) =>
    serial(async (): Promise<Profile> => {
      sender(store, event)
      const next = adoptProfile(store.state, input)
      const hubUrl = new URL(input.url)
      const cookies = await desktopSession.cookies.get({ domain: hubUrl.hostname })
      for (const move of adoptedCookies(cookies, hubUrl, bootstrapHost)) {
        await desktopSession.cookies.set(move.set)
        await desktopSession.cookies.remove(move.remove.url, move.remove.name)
      }
      await desktopSession.cookies.flushStore()
      await store.write(next)
      const [profile] = next.profiles
      if (profile === undefined) throw new Error('the adopted profile is missing')
      return profile
    }),
  )
  ipcMain.handle('desktop:profiles-switch', (event, host: string) =>
    serial(async (): Promise<void> => {
      sender(store, event)
      if (!store.state.profiles.some((profile) => profile.host === host)) {
        throw new Error(`no profile ${String(host)}`)
      }
      if (await showProfile(hubWindow(event), host)) {
        await store.write(activateProfile(store.state, host))
      }
    }),
  )
  ipcMain.handle('desktop:profiles-update', (event, change: ProfileChange) =>
    serial(async (): Promise<void> => {
      sender(store, event)
      await store.write(updateProfile(store.state, change))
    }),
  )
  ipcMain.handle('desktop:profiles-remove', (event, host: string) =>
    serial(async (): Promise<void> => {
      sender(store, event)
      // The Add hub form gives up on a reservation whose login failed.
      if (reservations.has(host)) {
        await releaseReservation(desktopSession, host)
        return
      }
      // Refuses the active profile while others remain, before anything is deleted.
      removeProfile(store.state, host)
      const sole = host === store.state.active
      // The sole profile's page leaves first, for the Add hub screen at the
      // bootstrap origin; the adopted profile already lives there and reloads
      // once its data is gone.
      if (sole && host !== bootstrapHost && !(await showProfile(hubWindow(event), bootstrapHost))) {
        // The hub logout has already happened by now; the popover has to say so.
        throw new Error(
          'the page kept its unsaved edits, so the profile stays; its hub login has ended',
        )
      }
      await deleteProfileData(desktopSession, host)
      await store.write(removeProfile(store.state, host))
      if (sole && host === bootstrapHost) await showProfile(hubWindow(event), bootstrapHost)
    }),
  )
}

function rendererRoot(): string {
  if (app.isPackaged) return path.join(process.resourcesPath, 'dist')
  return path.resolve(app.getAppPath(), '../web/dist')
}

function registerAppProtocol(desktopSession: Session, store: ProfileStore): void {
  const root = rendererRoot()
  // Every profile's origin serves the same bundle; an origin no profile owns has no files.
  desktopSession.protocol.handle('app', async (request) => {
    try {
      return await net.fetch(pathToFileURL(assetPath(root, request.url, appHosts(store))).href)
    } catch {
      return new Response('not found', { status: 404 })
    }
  })
}

function focusMainWindow(): void {
  // A second launch can arrive after the lock is taken but before ready creates the window.
  if (mainWindow === undefined) return
  focusWindow(mainWindow)
}

function focusWindow(window: BrowserWindow): void {
  if (window.isMinimized()) window.restore()
  window.show()
  window.focus()
}

async function createWindow(desktopSession: Session, store: ProfileStore): Promise<void> {
  const window = new BrowserWindow({
    title: 'Distributed',
    width: 1280,
    height: 840,
    minWidth: 880,
    minHeight: 560,
    titleBarStyle: 'hidden',
    ...(process.platform === 'darwin'
      ? { trafficLightPosition: { x: 16, y: 20 } }
      : { titleBarOverlay: titleBar[nativeTheme.shouldUseDarkColors ? 'dark' : 'light'] }),
    webPreferences: {
      preload: path.join(path.dirname(fileURLToPath(import.meta.url)), 'preload.cjs'),
      partition: 'persist:distributed',
      nodeIntegration: false,
      contextIsolation: true,
      sandbox: true,
      webSecurity: true,
    },
  })
  mainWindow = window
  const browser = new DesktopBrowser(window, () => appHosts(store))
  mainBrowser = browser
  const pushProfiles = (state: ProfileState) => {
    // Profiles go to the hub page only, never to a page that is not the app.
    if (window.isDestroyed() || !isAppUrl(window.webContents.mainFrame.url, appHosts(store))) return
    window.webContents.send('desktop:profiles', state)
  }
  const stopProfiles = store.onChange(pushProfiles)
  window.webContents.on('did-start-navigation', (_event, _url, isInPlace, isMainFrame) => {
    // Same-document routing keeps its page; a reload or a profile switch ends
    // the old page's streams and the hosts it reserved.
    if (!isMainFrame || isInPlace) return
    abortStreams(window.webContents.id)
    for (const host of [...reservations.keys()]) {
      void releaseReservation(desktopSession, host).catch((error: unknown) =>
        console.error('the desktop shell could not clear a reserved profile:', error),
      )
    }
  })

  window.webContents.on('will-navigate', (event, url) => {
    // A page stays on its own origin; only the main process switches profiles.
    const current = window.webContents.mainFrame.url
    if (!isAppUrl(url, appHosts(store)) || new URL(url).host !== new URL(current).host) {
      event.preventDefault()
    }
  })
  window.webContents.setWindowOpenHandler(({ url }) => {
    try {
      void shell
        .openExternal(externalUrl(url))
        .catch((error: unknown) => console.error('the desktop shell could not open a link:', error))
    } catch (error) {
      console.error('the desktop shell refused a link:', error)
    }
    return { action: 'deny' }
  })
  window.webContents.on('before-input-event', (event, input) => {
    if (!browser.inspector(input)) return
    event.preventDefault()
    browser.toggleDevTools()
  })
  // The renderer's own `beforeunload` reaches the main process as this event
  // and stops nothing by itself — see `answerUnsavedClose`, which owns the
  // decision and is tested without a window server.
  window.webContents.on('will-prevent-unload', (event) => {
    answerUnsavedClose(() => dialog.showMessageBoxSync(window, unsavedPrompt()), event)
  })
  window.on('closed', () => {
    stopProfiles()
    mainWindow = undefined
  })
  await window.loadURL(`app://${store.state.active ?? bootstrapHost}/`)
}

if (gotLock) {
  app.on('second-instance', (_event, argv) => {
    // Untrusted protocol launches never become ordinary second-launch focus.
    if (launchIntent(argv) !== 'invalid') focusMainWindow()
  })
  app.on('window-all-closed', () => app.quit())

  void app
    .whenReady()
    .then(async () => {
      // An invalid cold OS launch must not initialize auth, navigation or a window.
      if (initialLaunch === 'invalid') {
        app.quit()
        return
      }
      Menu.setApplicationMenu(null)
      const desktopSession = session.fromPartition('persist:distributed')
      desktopSession.setPermissionRequestHandler((_contents, _permission, answer) => answer(false))
      desktopSession.setPermissionCheckHandler(() => false)
      const profilesFile = path.join(app.getPath('userData'), 'profiles.json')
      let store: ProfileStore
      try {
        store = await ProfileStore.load(profilesFile)
      } catch (error) {
        // The file holds the operator's hubs; an unreadable one stops startup
        // rather than starting over with none.
        dialog.showErrorBox(
          'Distributed could not start',
          `Could not read the hub profiles in ${profilesFile}: ${error instanceof Error ? error.message : String(error)}`,
        )
        app.exit(1)
        return
      }
      registerNativeOperations(desktopSession, store)
      registerProfiles(desktopSession, store)
      registerAppProtocol(desktopSession, store)
      await createWindow(desktopSession, store)
    })
    .catch((error: unknown) => {
      console.error('the desktop shell could not start:', error)
      app.exit(1)
    })
}
