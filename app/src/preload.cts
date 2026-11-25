import { contextBridge, ipcRenderer } from 'electron'
import type {
  DesktopBrowserAction,
  DesktopBrowserCreate,
  DesktopBrowserNewWindow,
  DesktopBrowserState,
  DesktopBrowserView,
} from './browser-types.js'
import type { Profile, ProfileChange, ProfileInput, ProfileState } from './profiles.js'

if (!process.sandboxed) throw new Error('the desktop preload is not sandboxed')

if (process.platform === 'darwin') {
  window.addEventListener('DOMContentLoaded', () => {
    document.documentElement.dataset.desktopPlatform = 'macos'
  })
}

window.addEventListener('contextmenu', (event) => {
  const path = event.composedPath().filter((part): part is Element => part instanceof Element)
  const inTitleBar = path.some((part) => part.classList.contains('desktop-title-bar'))
  const inDraggableRegion =
    inTitleBar &&
    !path.some((part) => getComputedStyle(part).getPropertyValue('app-region') === 'no-drag')
  if (event.defaultPrevented || inDraggableRegion) return

  event.preventDefault()
  ipcRenderer.send('desktop:context-menu', {
    x: event.clientX,
    y: event.clientY,
  })
})

/**
 * `profile` names the profile whose cookies the request carries when it is not
 * the page's own: a reserved hub being logged in to, or another profile's hub
 * being logged out of before its removal.
 */
interface DesktopRequest {
  url: string
  method: string
  headers: [string, string][]
  body?: ArrayBuffer
  profile?: string
}

interface DesktopStreamSink {
  status(code: number, body: string): void
  chunk(text: string): void
  end(): void
  fail(message: string): void
}

interface StreamFrame {
  kind: 'chunk' | 'end' | 'fail'
  text?: string
  message?: string
}

let nextStream = 0

/**
 * A live stream the main process reads for the page: the request bridge below
 * buffers complete responses, and a watched stream never completes. The sink
 * hears text, an end or a failure — never headers, never the jar.
 */
async function openStream(
  request: { url: string; headers: [string, string][]; profile?: string },
  sink: DesktopStreamSink,
): Promise<{ close(): void }> {
  nextStream += 1
  const id = `stm_${nextStream}_${Date.now()}`
  const channel = `desktop:stream:${id}`
  const deliver = (_event: unknown, frame: StreamFrame) => {
    if (frame.kind === 'chunk') sink.chunk(frame.text ?? '')
    else if (frame.kind === 'end') {
      ipcRenderer.removeListener(channel, deliver)
      sink.end()
    } else {
      ipcRenderer.removeListener(channel, deliver)
      sink.fail(frame.message ?? 'the stream failed')
    }
  }
  // Subscribed before the open call returns, so no frame can land unheard.
  ipcRenderer.on(channel, deliver)
  try {
    const answer: { status: number; body?: string } = await ipcRenderer.invoke(
      'desktop:stream-open',
      { id, ...request },
    )
    sink.status(answer.status, answer.body ?? '')
    if (answer.status !== 200) ipcRenderer.removeListener(channel, deliver)
  } catch (error) {
    ipcRenderer.removeListener(channel, deliver)
    throw error
  }

  return {
    close: () => {
      ipcRenderer.removeListener(channel, deliver)
      ipcRenderer.send('desktop:stream-close', id)
    },
  }
}

contextBridge.exposeInMainWorld(
  'distributedDesktop',
  Object.freeze({
    request: (request: DesktopRequest) => ipcRenderer.invoke('desktop:request', request),
    openStream,
    download: (url: string, filename?: string) =>
      ipcRenderer.invoke('desktop:download', url, filename),
    writeText: (text: string) => ipcRenderer.invoke('desktop:write-text', text),
    readClipboardImage: () => ipcRenderer.invoke('desktop:read-clipboard-image'),
    openExternal: (url: string) => ipcRenderer.invoke('desktop:open-external', url),
    googleOAuthRedirectURI: () => ipcRenderer.invoke('desktop:google-oauth-redirect'),
    googleOAuth: (authorization: { url: string; state: string }) =>
      ipcRenderer.invoke('desktop:google-oauth', authorization),
    cancelGoogleOAuth: () => ipcRenderer.invoke('desktop:google-oauth-cancel'),
    setTitleBarTheme: (theme: 'light' | 'dark') =>
      ipcRenderer.invoke('desktop:title-bar-theme', theme),
    browser: Object.freeze({
      create: (input: DesktopBrowserCreate): Promise<DesktopBrowserState> =>
        ipcRenderer.invoke('desktop:browser-create', input),
      show: (view: DesktopBrowserView | null): Promise<void> =>
        ipcRenderer.invoke('desktop:browser-show', view),
      capture: (id: string): Promise<Uint8Array<ArrayBuffer>> =>
        ipcRenderer.invoke('desktop:browser-capture', id),
      command: (id: string, action: DesktopBrowserAction): Promise<void> =>
        ipcRenderer.invoke('desktop:browser-command', id, action),
      close: (id: string): Promise<boolean> => ipcRenderer.invoke('desktop:browser-close', id),
      dispose: (id: string): Promise<void> => ipcRenderer.invoke('desktop:browser-dispose', id),
      onState: (listener: (state: DesktopBrowserState) => void): (() => void) => {
        const receive = (_event: unknown, state: DesktopBrowserState) => listener(state)
        ipcRenderer.on('desktop:browser-state', receive)
        return () => ipcRenderer.removeListener('desktop:browser-state', receive)
      },
      onNewWindow: (listener: (request: DesktopBrowserNewWindow) => void): (() => void) => {
        const receive = (_event: unknown, request: DesktopBrowserNewWindow) => listener(request)
        ipcRenderer.on('desktop:browser-new-window', receive)
        return () => ipcRenderer.removeListener('desktop:browser-new-window', receive)
      },
    }),
    profiles: Object.freeze({
      list: (): Promise<ProfileState> => ipcRenderer.invoke('desktop:profiles-list'),
      reserve: (input: ProfileInput): Promise<Profile> =>
        ipcRenderer.invoke('desktop:profiles-reserve', input),
      commit: (host: string): Promise<Profile> =>
        ipcRenderer.invoke('desktop:profiles-commit', host),
      adopt: (input: ProfileInput): Promise<Profile> =>
        ipcRenderer.invoke('desktop:profiles-adopt', input),
      switch: (host: string): Promise<void> => ipcRenderer.invoke('desktop:profiles-switch', host),
      update: (change: ProfileChange): Promise<void> =>
        ipcRenderer.invoke('desktop:profiles-update', change),
      remove: (host: string): Promise<void> => ipcRenderer.invoke('desktop:profiles-remove', host),
      onChange: (listener: (state: ProfileState) => void): (() => void) => {
        const receive = (_event: unknown, state: ProfileState) => listener(state)
        ipcRenderer.on('desktop:profiles', receive)
        return () => ipcRenderer.removeListener('desktop:profiles', receive)
      },
    }),
  }),
)
