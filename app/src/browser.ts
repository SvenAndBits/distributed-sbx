import { randomUUID } from 'node:crypto'

import {
  type BrowserWindow,
  type DownloadItem,
  dialog,
  type IpcMainInvokeEvent,
  ipcMain,
  session,
  type WebContents,
  WebContentsView,
} from 'electron'

import {
  browserAddress,
  browserBounds,
  browserChildDestination,
  browserDestination,
  browserError,
  browserID,
  browserNavigation,
  browserPublicNavigation,
  browserPublicURL,
  browserRedact,
  localhostNavigationError,
} from './browser-security.js'
import type {
  DesktopBrowserAction,
  DesktopBrowserCreate,
  DesktopBrowserState,
  DesktopBrowserView,
} from './browser-types.js'
import { assertAppSender } from './security.js'

interface Tab {
  view: WebContentsView
  contents: WebContents
  state: DesktopBrowserState
  ticket: string
  target: string
  origin: string
  public: boolean
  document: number
  stopped: boolean
  response?: { status: number; refusal: string | undefined }
  closing?: { promise: Promise<boolean>; resolve: (closed: boolean) => void }
  dispose: () => Promise<void>
  released: () => void
}

const navigationError =
  'This tab can only navigate within its relay origin. Open the destination externally from the hub.'

/** Native children belong to one hub document, never to its replacement after a reload. */
export class DesktopBrowser {
  private readonly tabs = new Map<string, Tab>()
  private selected: DesktopBrowserView | null = null
  private readonly disposal = new Set<Promise<void>>()
  private document = 0

  constructor(
    private readonly owner: BrowserWindow,
    private readonly hosts: () => ReadonlySet<string>,
  ) {
    const authorize = (event: IpcMainInvokeEvent) => {
      // Defend the owner identity as well as its origin: embedded contents are never the hub.
      if (event.sender !== owner.webContents || event.senderFrame !== owner.webContents.mainFrame) {
        throw new Error('browser operations require the owning hub main frame')
      }
      assertAppSender(event.senderFrame.url, this.hosts())
    }
    ipcMain.handle('desktop:browser-create', (event, input: DesktopBrowserCreate) => {
      authorize(event)
      return this.create(input)
    })
    ipcMain.handle('desktop:browser-show', (event, view: DesktopBrowserView | null) => {
      authorize(event)
      this.show(view)
    })
    ipcMain.handle('desktop:browser-capture', (event, id: string) => {
      authorize(event)
      return this.capture(id)
    })
    ipcMain.handle('desktop:browser-command', (event, id: string, action: DesktopBrowserAction) => {
      authorize(event)
      this.command(id, action)
    })
    ipcMain.handle('desktop:browser-close', (event, id: string) => {
      authorize(event)
      return this.close(id)
    })
    ipcMain.handle('desktop:browser-dispose', async (event, id: string) => {
      authorize(event)
      await this.close(id, false)
    })

    owner.webContents.on('did-start-navigation', (_event, _url, inPlace, mainFrame) => {
      // Same-document routing retains ownership; replacement documents lose all native children.
      if (mainFrame && !inPlace) this.destroyAll()
    })
    owner.webContents.on('render-process-gone', () => this.destroyAll())
    owner.webContents.once('destroyed', () => this.destroyAll())
    owner.on('resize', () => this.place())
    owner.webContents.on('zoom-changed', () => this.place())
    owner.once('closed', () => {
      this.destroyAll()
      for (const channel of ['create', 'show', 'capture', 'command', 'close', 'dispose']) {
        ipcMain.removeHandler(`desktop:browser-${channel}`)
      }
    })
  }

  private emit(
    tab: Tab,
    channel = 'desktop:browser-state',
    payload: unknown = { ...tab.state },
  ): void {
    // Defend the recipient after navigation, crash, or owner destruction.
    if (this.owner.isDestroyed() || tab.document !== this.document) return
    const contents = this.owner.webContents
    if (contents.isDestroyed()) return
    try {
      assertAppSender(contents.mainFrame.url, this.hosts())
    } catch {
      return
    }
    contents.send(channel, payload)
  }

  private update(tab: Tab): void {
    const contents = tab.contents
    // Late load callbacks cannot resurrect a closed tab.
    if (contents.isDestroyed() || tab.state.closed) return
    tab.state.url = browserAddress(contents.getURL(), tab.target, tab.ticket)
    tab.state.loading = contents.isLoading()
    tab.state.canGoBack = contents.navigationHistory.canGoBack()
    tab.state.canGoForward = contents.navigationHistory.canGoForward()
    this.emit(tab)
  }

  private fail(tab: Tab, error: string): void {
    // Use relay refusals or shell messages, never Chromium errors containing bootstrap URLs.
    if (tab.state.closed) return
    tab.state.error = error
    this.update(tab)
  }

  private async create(input: DesktopBrowserCreate): Promise<DesktopBrowserState> {
    const opener = input.openerId === undefined ? undefined : this.tab(input.openerId)
    const childURL =
      opener && browserChildDestination(input.url, opener.origin, opener.public, opener.ticket)
    const bootstrap = childURL
      ? { url: childURL, target: childURL.href, ticket: opener.ticket }
      : browserDestination(input)
    browserID(input.id)
    // Validate child metadata without accepting renderer-supplied policy overrides.
    if (typeof input.title !== 'string' || input.title.length > 1024)
      throw new Error('the browser tab metadata is invalid')
    // A renderer cannot replace a live page by reusing its id.
    if (this.tabs.has(input.id)) throw new Error('the browser tab already exists')
    const isolated = session.fromPartition(`browser-${randomUUID()}`, {
      cache: false,
    })
    const document = this.document
    if (opener) {
      try {
        const cookies = await opener.contents.session.cookies.get({})
        for (const cookie of cookies) {
          // A stored cookie must identify its host before it can enter the child's separate jar.
          if (!cookie.domain) throw new Error('the browser cookie host is missing')
          await isolated.cookies.set({
            url: `${cookie.secure ? 'https' : 'http'}://${cookie.domain.replace(/^\./, '')}${cookie.path ?? '/'}`,
            name: cookie.name,
            value: cookie.value,
            ...(cookie.hostOnly ? {} : { domain: cookie.domain }),
            ...(cookie.path === undefined ? {} : { path: cookie.path }),
            ...(cookie.secure === undefined ? {} : { secure: cookie.secure }),
            ...(cookie.httpOnly === undefined ? {} : { httpOnly: cookie.httpOnly }),
            ...(cookie.expirationDate === undefined
              ? {}
              : { expirationDate: cookie.expirationDate }),
            sameSite: cookie.sameSite,
          })
        }
        // Async cookie inheritance cannot outlive either owner or reuse a concurrently claimed id.
        if (
          document !== this.document ||
          this.tabs.get(opener.state.id) !== opener ||
          this.tabs.has(input.id)
        )
          throw new Error('the browser tab ownership changed')
      } catch {
        await isolated.clearStorageData()
        throw new Error('the browser child session could not be created')
      }
    }
    isolated.setPermissionRequestHandler((_contents, _permission, answer) => answer(false))
    isolated.setPermissionCheckHandler(() => false)
    const view = new WebContentsView({
      webPreferences: {
        session: isolated,
        nodeIntegration: false,
        contextIsolation: true,
        sandbox: true,
        webSecurity: true,
        navigateOnDragDrop: false,
      },
    })
    view.setVisible(false)
    const downloads = new Set<DownloadItem>()
    isolated.on('will-download', (_event, item) => {
      // Keep Electron's standard save dialog; no automatic path or hub-cookie transfer.
      item.setSaveDialogOptions({ title: 'Download file' })
      downloads.add(item)
      item.once('done', () => downloads.delete(item))
    })
    // Track the lifetime before close() can begin, even when destruction completes asynchronously.
    const disposal = Promise.withResolvers<void>()
    this.disposal.add(disposal.promise)
    const tab: Tab = {
      view,
      contents: view.webContents,
      state: {
        id: input.id,
        title: browserRedact(input.title, bootstrap.ticket),
        url: browserAddress(bootstrap.target, bootstrap.target, bootstrap.ticket),
        loading: true,
        loaded: false,
        canGoBack: false,
        canGoForward: false,
      },
      ticket: bootstrap.ticket,
      target: bootstrap.target,
      origin: bootstrap.url.origin,
      public: opener ? opener.public : input.kind === 'public',
      document: this.document,
      stopped: false,
      released: () => {
        this.disposal.delete(disposal.promise)
        disposal.resolve()
      },
      dispose: async () => {
        for (const item of downloads) item.cancel()
        isolated.removeAllListeners('will-download')
        isolated.webRequest.onBeforeRequest(null)
        isolated.webRequest.onHeadersReceived(null)
        // Attempt and await every cleanup even when Chromium fails one of them.
        const results = await Promise.allSettled([
          isolated.closeAllConnections(),
          isolated.clearStorageData(),
          isolated.clearCache(),
        ])
        if (results.some((result) => result.status === 'rejected')) {
          throw new Error('the embedded browser session could not be cleared completely')
        }
      },
    }
    this.tabs.set(input.id, tab)
    const contents = view.webContents
    const allowed = (url: string) =>
      tab.public ? browserPublicNavigation(url) : browserNavigation(url, tab.origin)
    const blocked = (url: string) => {
      if (tab.public) {
        try {
          browserPublicURL(url)
        } catch (error) {
          this.fail(
            tab,
            error instanceof Error && error.message === localhostNavigationError
              ? localhostNavigationError
              : 'This tab can only navigate to HTTP(S) pages without credentials.',
          )
        }
      } else this.fail(tab, navigationError)
    }
    // This also covers programmatic/history loads and frame redirects that do not emit will-navigate.
    isolated.webRequest.onBeforeRequest((details, answer) => {
      // DevTools has its own contents in this session; only the embedded page is origin-confined.
      if (
        details.webContentsId === contents.id &&
        ['mainFrame', 'subFrame'].includes(details.resourceType) &&
        !allowed(details.url)
      ) {
        answer({ cancel: true })
        blocked(details.url)
      } else answer({})
    })
    isolated.webRequest.onHeadersReceived((details, answer) => {
      // DevTools and subframes cannot replace the embedded page's refusal evidence.
      if (details.webContentsId === contents.id && details.resourceType === 'mainFrame') {
        tab.response = {
          status: details.statusCode,
          refusal: Object.entries(details.responseHeaders ?? {}).find(
            ([name]) => name.toLowerCase() === 'distributed-relay-refusal',
          )?.[1][0],
        }
      }
      answer({})
    })
    contents.on('will-frame-navigate', (event) => {
      if (!allowed(event.url)) {
        event.preventDefault()
        blocked(event.url)
      }
    })
    contents.on('will-redirect', (event) => {
      if (!allowed(event.url)) {
        event.preventDefault()
        blocked(event.url)
      }
    })
    contents.setWindowOpenHandler(({ url }) => {
      if (allowed(url)) {
        try {
          const destination = browserChildDestination(url, tab.origin, tab.public, tab.ticket)
          this.emit(tab, 'desktop:browser-new-window', {
            openerId: tab.state.id,
            url: destination.href,
          })
        } catch {
          this.fail(tab, 'The browser child destination is invalid.')
        }
      } else blocked(url)
      return { action: 'deny' }
    })
    contents.on('page-title-updated', (_event, title) => {
      tab.state.title = browserRedact(title, tab.ticket)
      this.update(tab)
    })
    contents.on('did-start-loading', () => {
      tab.stopped = false
      this.update(tab)
    })
    contents.on('did-stop-loading', () => this.update(tab))
    contents.on('did-finish-load', () => {
      // Stopped, failed or closed documents did not finish a successful load.
      tab.state.loaded =
        allowed(contents.getURL()) && !tab.stopped && !tab.state.error && !tab.state.closed
      this.update(tab)
    })
    contents.on('did-start-navigation', (_event, _url, inPlace, mainFrame) => {
      // A new document cannot inherit an earlier response's refusal or error.
      if (mainFrame && !inPlace) {
        delete tab.response
        delete tab.state.error
      }
    })
    contents.on('did-navigate', (_event, _url, status) => {
      tab.state.loaded = false
      if (status >= 400) {
        tab.state.error = browserError(status, tab.public, tab.response?.refusal)
      } else delete tab.state.error
      this.update(tab)
    })
    contents.on('did-navigate-in-page', () => this.update(tab))
    contents.on('did-fail-load', (_event, code, _description, _url, mainFrame) => {
      // ERR_ABORTED is normal for Stop and downloads; subframe failures do not replace the page.
      if (mainFrame && code !== -3) {
        this.fail(
          tab,
          tab.state.error ??
            browserError(
              !tab.public && tab.response?.refusal ? tab.response.status : undefined,
              tab.public,
              tab.response?.refusal,
            ),
        )
      }
    })
    contents.on('render-process-gone', () => {
      tab.state.loading = false
      tab.state.error = 'The browser page crashed. Reload the tab to continue.'
      this.emit(tab)
    })
    contents.on('will-prevent-unload', (event) => {
      const discard =
        dialog.showMessageBoxSync(this.owner, {
          type: 'question',
          buttons: ['Leave', 'Stay'],
          defaultId: 1,
          cancelId: 1,
          message: 'Leave this page?',
          detail: 'Changes you made may not be saved.',
        }) === 0
      if (discard) event.preventDefault()
      else {
        tab.closing?.resolve(false)
        delete tab.closing
      }
    })
    contents.on('before-input-event', (event, input) => {
      if (this.inspector(input)) {
        event.preventDefault()
        this.toggleViewDevTools(contents)
      }
    })
    contents.once('destroyed', () => this.removed(tab))
    this.load(tab, bootstrap.url.href)
    return { ...tab.state }
  }

  private load(tab: Tab, url: string): void {
    tab.contents.loadURL(url).catch((error: unknown) => {
      // A closed tab or a replaced hub document has no view left to report to.
      if (tab.state.closed || tab.document !== this.document) return
      // Electron's loadURL rejects with ERR_ABORTED for Stop, downloads and superseding
      // navigations; those report their own outcome through the tab's events.
      if (error instanceof Error && 'errno' in error && error.errno === -3) return
      if (!tab.stopped) {
        this.fail(
          tab,
          tab.state.error ??
            browserError(
              !tab.public && tab.response?.refusal ? tab.response.status : undefined,
              tab.public,
              tab.response?.refusal,
            ),
        )
      }
    })
  }

  private tab(id: string): Tab {
    browserID(id)
    const tab = this.tabs.get(id)
    // Defend stale renderer commands after document or view teardown.
    if (!tab) throw new Error('the browser tab is closed')
    return tab
  }

  private detach(): void {
    const tab = this.selected && this.tabs.get(this.selected.id)
    if (tab) {
      tab.view.setVisible(false)
      if (!this.owner.isDestroyed()) this.owner.contentView.removeChildView(tab.view)
    }
    this.selected = null
  }

  private show(selection: DesktopBrowserView | null): void {
    if (selection !== null) {
      this.tab(selection.id)
      const { width, height } = this.owner.getContentBounds()
      browserBounds(selection.bounds, width, height, this.owner.webContents.getZoomFactor())
    }
    this.detach()
    this.selected = selection
    this.place()
  }

  private place(): void {
    if (!this.selected) return
    const tab = this.tab(this.selected.id)
    const { width, height } = this.owner.getContentBounds()
    const bounds = browserBounds(
      this.selected.bounds,
      width,
      height,
      this.owner.webContents.getZoomFactor(),
    )
    tab.view.setBounds(bounds)
    // A zero-area/clipped rectangle is hidden, not a native overlay at an unrelated default size.
    if (bounds.width === 0 || bounds.height === 0) {
      tab.view.setVisible(false)
      this.owner.contentView.removeChildView(tab.view)
    } else {
      this.owner.contentView.addChildView(tab.view)
      tab.view.setVisible(true)
    }
  }

  /** A PNG of the shown tab, taken before the hub hides the view under an overlay. */
  private async capture(id: string): Promise<Buffer> {
    const tab = this.tab(id)
    // Only a view on screen has pixels to copy; a hidden view answers an empty image.
    if (this.selected?.id !== id || !tab.view.getVisible())
      throw new Error('the browser tab is not shown')
    const image = await tab.contents.capturePage()
    if (image.isEmpty()) throw new Error('the browser tab could not be captured')
    return image.toPNG()
  }

  private command(id: string, action: DesktopBrowserAction): void {
    const tab = this.tab(id)
    const contents = tab.contents
    switch (action) {
      case 'back':
        if (contents.navigationHistory.canGoBack()) contents.navigationHistory.goBack()
        break
      case 'forward':
        if (contents.navigationHistory.canGoForward()) contents.navigationHistory.goForward()
        break
      case 'reload':
        delete tab.state.error
        contents.reload()
        break
      case 'stop':
        tab.stopped = true
        contents.stop()
        break
      case 'focus':
        if (this.selected?.id === id && tab.view.getVisible()) contents.focus()
        break
      case 'devtools':
        this.toggleViewDevTools(contents)
        break
      default:
        throw new Error('the browser command is invalid')
    }
    this.update(tab)
  }

  private close(id: string, waitForBeforeUnload = true): Promise<boolean> {
    browserID(id)
    const tab = this.tabs.get(id)
    if (!tab) return Promise.resolve(true)
    if (tab.closing) {
      // Logout and topic deletion revoke ownership even during an explicit close decision.
      if (!waitForBeforeUnload) tab.contents.close({ waitForBeforeUnload: false })
      return tab.closing.promise
    }
    const { promise, resolve } = Promise.withResolvers<boolean>()
    tab.closing = { promise, resolve }
    tab.contents.close({ waitForBeforeUnload })
    return promise
  }

  private removed(tab: Tab): void {
    // A replacement document may already have reused this renderer-minted id.
    if (this.tabs.get(tab.state.id) === tab) {
      if (this.selected?.id === tab.state.id) this.detach()
      this.tabs.delete(tab.state.id)
    }
    tab.state.closed = true
    tab.state.loading = false
    this.emit(tab)
    tab.closing?.resolve(true)
    void tab
      .dispose()
      .catch(() => {
        // Report cleanup failure without logging cookies, tickets, or Chromium URLs.
        console.error('The embedded browser session could not be cleared completely.')
      })
      .finally(tab.released)
  }

  private destroyAll(): void {
    this.document += 1
    this.detach()
    const tabs = [...this.tabs.values()]
    this.tabs.clear()
    for (const tab of tabs) {
      // Owner teardown is final even if an earlier explicit close was declined.
      tab.contents.close({ waitForBeforeUnload: false })
    }
  }

  async shutdown(): Promise<void> {
    this.destroyAll()
    await Promise.all(this.disposal)
  }

  inspector(input: Electron.Input): boolean {
    return (
      input.type === 'keyDown' &&
      (input.key === 'F12' ||
        ((input.control || input.meta) && input.shift && input.key.toLowerCase() === 'i'))
    )
  }

  toggleDevTools(): void {
    if (this.selected) this.toggleViewDevTools(this.tab(this.selected.id).contents)
    else this.owner.webContents.toggleDevTools()
  }

  private toggleViewDevTools(contents: WebContents): void {
    // Native child views have no dockable renderer area of their own.
    if (contents.isDevToolsOpened()) contents.closeDevTools()
    else contents.openDevTools({ mode: 'detach' })
  }
}
