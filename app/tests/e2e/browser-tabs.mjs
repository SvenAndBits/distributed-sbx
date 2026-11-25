import { once } from 'node:events'
import { readFile } from 'node:fs/promises'
import { createServer } from 'node:http'

import { _electron as electron, expect, test } from '@playwright/test'
import electronPath from 'electron'

const zip = Buffer.from('504b0506000000000000000000000000000000000000', 'hex')

async function fixture() {
  const requests = []
  const server = createServer((request, response) => {
    response.setHeader('Access-Control-Allow-Origin', 'app://distributed')
    response.setHeader('Access-Control-Allow-Credentials', 'true')
    requests.push({ url: request.url, cookie: request.headers.cookie ?? '' })
    const url = new URL(request.url, 'http://fixture')
    if (url.pathname === '/hub-login') {
      response.setHeader('Set-Cookie', 'hub-secret=hub-only; HttpOnly; Path=/')
      response.end('logged in')
    } else if (url.pathname === '/__distributed/bootstrap') {
      response.writeHead(303, {
        'Set-Cookie': '__Host-distributed_relay=tab-only; Secure; HttpOnly; SameSite=Lax; Path=/',
        Location: url.searchParams.get('to'),
        'Referrer-Policy': 'no-referrer',
      })
      response.end()
    } else if (url.pathname === '/cross-redirect') {
      response.writeHead(302, { Location: 'https://outside.invalid/' })
      response.end()
    } else if (url.pathname === '/broken') {
      request.socket.destroy()
    } else if (url.pathname === '/denied') {
      response.writeHead(401)
      response.end('Relay authentication required')
    } else if (url.pathname === '/download') {
      response.writeHead(200, {
        'Content-Type': 'application/zip',
        'Content-Disposition': 'attachment; filename="download.zip"',
      })
      response.end(zip)
    } else if (url.pathname === '/slow') {
      response.writeHead(200, { 'Content-Type': 'text/html' })
      response.write('<!doctype html><title>Slow page</title>')
    } else if (url.pathname === '/waiting') {
      // Keep the real HTTP navigation pending before headers commit a replacement document.
    } else {
      response.setHeader('Content-Type', 'text/html')
      response.end(`<!doctype html><title>${url.pathname}</title>
        <input aria-label="Preserved input"><a href="/next">Next</a>
        <a href="/popup" target="_blank">Same-origin popup</a>
        <a href="https://outside.invalid/" target="_blank">Foreign popup</a>
        <a href="/cross-redirect">Foreign redirect</a>
        <a href="app://distributed/">Privileged URL</a>
        <a href="/broken">Broken page</a>
        <a href="/download">Download ZIP</a>
        <button onclick="onbeforeunload = () => false">Unsaved</button>`)
    }
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  const origin = `http://localhost:${server.address().port}`
  return {
    origin,
    requests,
    bootstrap: (target = '/page') =>
      `${origin}/__distributed/bootstrap?t=private-bootstrap-ticket&to=${encodeURIComponent(target)}`,
    close: async () => {
      server.closeAllConnections()
      await new Promise((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
    },
  }
}

async function observe(window) {
  await window.evaluate(() => {
    globalThis.browserStates = []
    globalThis.browserNewWindows = []
    globalThis.unsubscribeNewWindow = globalThis.distributedDesktop.browser.onNewWindow(
      (request) => {
        globalThis.browserNewWindows.push(request)
      },
    )
    globalThis.unsubscribeBrowser = globalThis.distributedDesktop.browser.onState((state) => {
      globalThis.browserStates.push(state)
    })
  })
}

async function loaded(window, id, url) {
  await expect
    .poll(() =>
      window.evaluate((id) => globalThis.browserStates.findLast((state) => state.id === id), id),
    )
    .toMatchObject({ id, url, loading: false })
}

async function errorState(window, message) {
  await expect
    .poll(() => window.evaluate(() => globalThis.browserStates.at(-1)?.error))
    .toMatch(message)
}

// Imported by shell.spec so the same bridge/controller test runs in the packaged test entrypoint.
export function browserTabTests(launchPackaged) {
  test('embedded browser preload owns isolated ephemeral tabs in the real shell', async ({
    browserName: _browserName,
  }, testInfo) => {
    const fixtureServer = await fixture()
    const executable = process.env.DISTRIBUTED_APP_EXECUTABLE
    const userData = testInfo.outputPath('browser-user-data')
    const app = executable
      ? await launchPackaged(executable, userData)
      : await electron.launch({
          executablePath: electronPath,
          args: [`--user-data-dir=${userData}`, '.'],
        })
    try {
      const owner = await app.firstWindow()
      await owner.waitForURL('app://distributed/')
      await observe(owner)
      await owner.evaluate(
        (url) => globalThis.distributedDesktop.request({ url, method: 'GET', headers: [] }),
        `${fixtureServer.origin}/hub-login`,
      )
      const create = (id) =>
        owner.evaluate((input) => globalThis.distributedDesktop.browser.create(input), {
          id,
          title: 'Preview',
          url: fixtureServer.bootstrap(),
        })
      const initial = await create('first')
      expect(initial).toMatchObject({
        id: 'first',
        url: `${fixtureServer.origin}/page`,
        title: 'Preview',
      })
      expect(JSON.stringify(initial)).not.toContain('private-bootstrap-ticket')
      await loaded(owner, 'first', `${fixtureServer.origin}/page`)
      const pages = await app.windows()
      const page = pages.find((page) => page.url() === `${fixtureServer.origin}/page`)
      expect(page).toBeDefined()
      expect(
        await page.evaluate(() => ({
          process: typeof process,
          require: typeof require,
          bridge: typeof globalThis.distributedDesktop,
          cookies: document.cookie,
        })),
      ).toEqual({ process: 'undefined', require: 'undefined', bridge: 'undefined', cookies: '' })
      expect(
        fixtureServer.requests.find((request) => request.url.startsWith('/__distributed/bootstrap'))
          .cookie,
      ).toBe('')
      expect(fixtureServer.requests.find((request) => request.url === '/page').cookie).toBe(
        '__Host-distributed_relay=tab-only',
      )
      const show = (view) =>
        owner.evaluate((view) => globalThis.distributedDesktop.browser.show(view), view)
      await show({ id: 'first', bounds: { x: 20, y: 80, width: 500, height: 500 } })
      await page.getByRole('textbox').fill('kept while hidden')
      await show(null)
      expect(page.isClosed()).toBe(false)
      await create('second')
      await loaded(owner, 'second', `${fixtureServer.origin}/page`)
      expect(
        fixtureServer.requests
          .filter((request) => request.url.startsWith('/__distributed/bootstrap'))
          .map((request) => request.cookie),
      ).toEqual(['', ''])
      await show({ id: 'first', bounds: { x: 20, y: 80, width: 500, height: 500 } })
      expect(await page.getByRole('textbox').inputValue()).toBe('kept while hidden')
      await page.getByRole('link', { name: 'Next', exact: true }).click()
      await loaded(owner, 'first', `${fixtureServer.origin}/next`)
      expect(await owner.evaluate(() => globalThis.browserStates.at(-1).canGoBack)).toBe(true)
      await owner.evaluate(() => globalThis.distributedDesktop.browser.command('first', 'back'))
      await loaded(owner, 'first', `${fixtureServer.origin}/page`)
      expect(await owner.evaluate(() => globalThis.browserStates.at(-1).canGoForward)).toBe(true)
      await owner.evaluate(() => globalThis.distributedDesktop.browser.command('first', 'forward'))
      await loaded(owner, 'first', `${fixtureServer.origin}/next`)
      await page.getByRole('link', { name: 'Same-origin popup', exact: true }).click()
      await expect
        .poll(() => owner.evaluate(() => globalThis.browserNewWindows))
        .toEqual([{ openerId: 'first', url: `${fixtureServer.origin}/popup` }])
      expect(page.url()).toBe(`${fixtureServer.origin}/next`)
      await owner.evaluate(
        (url) =>
          globalThis.distributedDesktop.browser.create({
            id: 'website-child',
            openerId: 'first',
            kind: 'public',
            title: 'Child',
            url,
          }),
        `${fixtureServer.origin}/popup`,
      )
      await loaded(owner, 'website-child', `${fixtureServer.origin}/popup`)
      const child = (await app.windows()).find(
        (candidate) => candidate.url() === `${fixtureServer.origin}/popup`,
      )
      expect(child).toBeDefined()
      expect(
        fixtureServer.requests.filter((request) =>
          request.url.startsWith('/__distributed/bootstrap'),
        ),
      ).toHaveLength(2)
      expect(fixtureServer.requests.find((request) => request.url === '/popup').cookie).toBe(
        '__Host-distributed_relay=tab-only',
      )
      await owner.evaluate(() =>
        globalThis.distributedDesktop.browser.show({
          id: 'website-child',
          bounds: { x: 20, y: 80, width: 500, height: 500 },
        }),
      )
      await child.getByRole('link', { name: 'Foreign popup', exact: true }).click()
      await errorState(owner, /only navigate within its relay origin/)
      expect(child.url()).toBe(`${fixtureServer.origin}/popup`)
      expect(await child.evaluate(() => Notification.requestPermission())).toBe('denied')
      await owner.evaluate(() => globalThis.distributedDesktop.browser.close('website-child'))
      await owner.evaluate(() =>
        globalThis.distributedDesktop.browser.show({
          id: 'first',
          bounds: { x: 20, y: 80, width: 500, height: 500 },
        }),
      )
      await page.evaluate(() => window.open('/popup?programmatic=1#top'))
      await expect
        .poll(() => owner.evaluate(() => globalThis.browserNewWindows.at(-1)))
        .toEqual({ openerId: 'first', url: `${fixtureServer.origin}/popup?programmatic=1#top` })
      await owner.evaluate(() => globalThis.unsubscribeNewWindow())
      await page.evaluate(() => window.open('/popup?unsubscribed=1'))
      expect(await owner.evaluate(() => globalThis.browserNewWindows)).toHaveLength(2)
      await expect(
        owner.evaluate(
          (url) =>
            globalThis.distributedDesktop.browser.create({
              id: 'replay',
              openerId: 'first',
              title: 'Replay',
              url,
            }),
          fixtureServer.bootstrap(),
        ),
      ).rejects.toThrow(/child destination is invalid/)
      await page.getByRole('link', { name: 'Next', exact: true }).click()
      await loaded(owner, 'first', `${fixtureServer.origin}/next`)
      expect(
        fixtureServer.requests.filter((request) => request.url === '/next').at(-1).cookie,
      ).toBe('__Host-distributed_relay=tab-only')
      await page.getByRole('link', { name: 'Foreign popup', exact: true }).click()
      await errorState(owner, /only navigate within its relay origin/)
      expect(page.url()).toBe(`${fixtureServer.origin}/next`)
      expect(await app.windows()).toHaveLength(3)
      await page.getByRole('link', { name: 'Foreign redirect', exact: true }).click()
      await errorState(owner, /only navigate within its relay origin/)
      await owner.evaluate(() => globalThis.distributedDesktop.browser.command('first', 'reload'))
      await loaded(owner, 'first', `${fixtureServer.origin}/next`)
      await page.evaluate(() => {
        const frame = document.createElement('iframe')
        frame.src = 'https://outside.invalid/embedded'
        document.body.append(frame)
      })
      await errorState(owner, /only navigate within its relay origin/)
      expect(
        page.frames().every((frame) => !frame.url().startsWith('https://outside.invalid')),
      ).toBe(true)
      await page
        .getByRole('link', { name: 'Privileged URL', exact: true })
        .click({ noWaitAfter: true })
      await errorState(owner, /only navigate within its relay origin/)
      expect(page.url()).not.toContain('app:')
      // Electron cancels this privileged navigation before CDP receives a navigation-finished event.
      // A real toolbar reload restores the same document and clears that pending CDP navigation.
      await owner.evaluate(() => globalThis.distributedDesktop.browser.command('first', 'reload'))
      await loaded(owner, 'first', `${fixtureServer.origin}/next`)
      await expect(
        owner.evaluate(() =>
          globalThis.distributedDesktop.browser.create({
            id: 'bad',
            title: 'Bad',
            url: 'https://private-bootstrap-ticket@outside.invalid/',
          }),
        ),
      ).rejects.toThrow(/needs an HTTP/)
      await expect(
        owner.evaluate(() =>
          globalThis.distributedDesktop.browser.show({
            id: 'first',
            bounds: { x: 0, y: 0, width: -1, height: 3 },
          }),
        ),
      ).rejects.toThrow(/rectangle is invalid/)
      await expect(create('first')).rejects.toThrow(/already exists/)
      await page.getByRole('link', { name: 'Broken page', exact: true }).click()
      await errorState(owner, /could not load/)
      expect(await owner.evaluate(() => JSON.stringify(globalThis.browserStates))).not.toContain(
        'private-bootstrap-ticket',
      )
      const closed = page.waitForEvent('close')
      expect(await owner.evaluate(() => globalThis.distributedDesktop.browser.close('first'))).toBe(
        true,
      )
      await closed
      expect(
        await owner.evaluate(
          () => globalThis.browserStates.findLast((state) => state.id === 'first').closed,
        ),
      ).toBe(true)
      await owner.evaluate(() => {
        globalThis.unsubscribeBrowser()
        globalThis.stateCount = globalThis.browserStates.length
      })
      await owner.evaluate(() => globalThis.distributedDesktop.browser.close('second'))
      expect(
        await owner.evaluate(() => globalThis.browserStates.length === globalThis.stateCount),
      ).toBe(true)
      await observe(owner)
      await owner.evaluate(
        (url) =>
          globalThis.distributedDesktop.browser.create({ id: 'denied', title: 'Denied', url }),
        fixtureServer.bootstrap('/denied'),
      )
      await errorState(owner, /HTTP 401/)
      await owner.evaluate(() => globalThis.distributedDesktop.browser.close('denied'))
      await create('reload-owned')
      await loaded(owner, 'reload-owned', `${fixtureServer.origin}/page`)
      const children = (await app.windows()).filter((page) => page !== owner)
      expect(children).toHaveLength(1)
      const gone = children[0].waitForEvent('close')
      await owner.reload()
      await gone
      expect(await app.windows()).toHaveLength(1)
      await expect(
        owner.evaluate(() =>
          globalThis.distributedDesktop.browser.command('reload-owned', 'reload'),
        ),
      ).rejects.toThrow(/tab is closed/)
    } catch (error) {
      // Packaged CDP artifacts must be exported before finally shuts down Electron.
      if (executable) await app.captureFailure(error)
      throw error
    } finally {
      await app.close()
      await fixtureServer.close()
    }
  })

  test('native browser views clamp visibility, honor close veto, and clear sessions on owner teardown', async ({
    browserName: _browserName,
  }, testInfo) => {
    const fixtureServer = await fixture()
    const app = await electron.launch({
      executablePath: electronPath,
      args: [`--user-data-dir=${testInfo.outputPath('native-browser-user-data')}`, '.'],
    })
    try {
      const owner = await app.firstWindow()
      await owner.waitForURL('app://distributed/')
      await observe(owner)
      await owner.evaluate(
        (url) =>
          globalThis.distributedDesktop.browser.create({ id: 'native', title: 'Native', url }),
        fixtureServer.bootstrap(),
      )
      await loaded(owner, 'native', `${fixtureServer.origin}/page`)
      await owner.evaluate(() =>
        globalThis.distributedDesktop.browser.show({
          id: 'native',
          bounds: { x: -5.5, y: 80.2, width: 600.7, height: 2000 },
        }),
      )
      const inspected = await app.evaluate(({ BrowserWindow }) => {
        const window = BrowserWindow.getAllWindows()[0]
        const view = window.contentView.children.find(
          (child) => child.webContents !== window.webContents && child.webContents,
        )
        globalThis.browserNativeView = view
        globalThis.browserNativeContents = view.webContents
        globalThis.browserNativeSession = view.webContents.session
        const prefs = view.webContents.getLastWebPreferences()
        return {
          bounds: view.getBounds(),
          visible: view.getVisible(),
          size: window.getContentBounds(),
          prefs: {
            sandbox: prefs.sandbox,
            contextIsolation: prefs.contextIsolation,
            nodeIntegration: prefs.nodeIntegration,
            webSecurity: prefs.webSecurity,
            preload: prefs.preload ?? '',
          },
          sameSession: view.webContents.session === window.webContents.session,
        }
      })
      expect(inspected.bounds).toEqual({
        x: 0,
        y: 81,
        width: 595,
        height: inspected.size.height - 81,
      })
      expect(inspected.visible).toBe(true)
      expect(inspected.prefs).toEqual({
        sandbox: true,
        contextIsolation: true,
        nodeIntegration: false,
        webSecurity: true,
        preload: '',
      })
      expect(inspected.sameSession).toBe(false)
      await app.evaluate(({ BrowserWindow }) => {
        BrowserWindow.getAllWindows()[0].webContents.setZoomFactor(1.5)
      })
      await owner.evaluate(() =>
        globalThis.distributedDesktop.browser.show({
          id: 'native',
          bounds: { x: 20, y: 80, width: 400, height: 300 },
        }),
      )
      const zoomed = await app.evaluate(({ BrowserWindow }) => ({
        bounds: globalThis.browserNativeView.getBounds(),
        size: BrowserWindow.getAllWindows()[0].getContentBounds(),
      }))
      // Zoomed native bounds still clip to the actual owner, including smaller X displays.
      expect(zoomed.bounds).toEqual({
        x: 30,
        y: 120,
        width: Math.min(600, zoomed.size.width - 30),
        height: Math.min(450, zoomed.size.height - 120),
      })
      await app.evaluate(({ BrowserWindow }) => {
        BrowserWindow.getAllWindows()[0].webContents.setZoomFactor(1)
      })
      const page = (await app.windows()).find(
        (page) => page.url() === `${fixtureServer.origin}/page`,
      )
      expect(await page.evaluate(() => Notification.requestPermission())).toBe('denied')
      await owner.evaluate(() => globalThis.distributedDesktop.browser.command('native', 'focus'))
      expect(await app.evaluate(() => globalThis.browserNativeContents.isFocused())).toBe(true)
      await app.evaluate(({ BrowserWindow }) => {
        const contents = BrowserWindow.getAllWindows()[0].webContents
        contents.focus()
        contents.once('before-input-event', (_event, input) => {
          globalThis.browserKeyboardInput = input
        })
        contents.sendInputEvent({ type: 'keyDown', keyCode: 'F12' })
        contents.sendInputEvent({ type: 'keyUp', keyCode: 'F12' })
      })
      expect(await app.evaluate(() => globalThis.browserKeyboardInput)).toMatchObject({
        type: 'keyDown',
        key: 'F12',
      })
      await expect
        .poll(() =>
          app.evaluate(({ BrowserWindow }) => ({
            view: globalThis.browserNativeContents.isDevToolsOpened(),
            hub: BrowserWindow.getAllWindows()[0].webContents.isDevToolsOpened(),
          })),
        )
        .toEqual({ view: true, hub: false })
      await owner.evaluate(() =>
        globalThis.distributedDesktop.browser.command('native', 'devtools'),
      )
      await app.evaluate(() => {
        globalThis.browserNativeContents.sendInputEvent({ type: 'keyDown', keyCode: 'F12' })
        globalThis.browserNativeContents.sendInputEvent({ type: 'keyUp', keyCode: 'F12' })
      })
      await expect
        .poll(() => app.evaluate(() => globalThis.browserNativeContents.isDevToolsOpened()))
        .toBe(true)
      await owner.evaluate(() =>
        globalThis.distributedDesktop.browser.command('native', 'devtools'),
      )

      const destination = testInfo.outputPath('download.zip')
      await app.evaluate((_electron, destination) => {
        globalThis.browserDownload = new Promise((resolve, reject) => {
          globalThis.browserNativeSession.once('will-download', (_event, item) => {
            const options = item.getSaveDialogOptions()
            const initialPath = item.getSavePath()
            // Supply the human's destination after the production handler leaves the standard dialog enabled.
            item.setSavePath(destination)
            item.once('done', (_event, state) =>
              state === 'completed'
                ? resolve({ options, initialPath })
                : reject(new Error(`download ${state}`)),
            )
          })
        })
      }, destination)
      await page.getByRole('link', { name: 'Download ZIP' }).click()
      expect(await app.evaluate(() => globalThis.browserDownload)).toMatchObject({
        options: { title: 'Download file', defaultPath: '' },
        initialPath: '',
      })
      expect(await readFile(destination)).toEqual(zip)
      await owner.evaluate(() => globalThis.distributedDesktop.browser.show(null))
      expect(
        await app.evaluate(({ BrowserWindow }) => ({
          attached: BrowserWindow.getAllWindows()[0].contentView.children.includes(
            globalThis.browserNativeView,
          ),
          visible: globalThis.browserNativeView.getVisible(),
          alive: !globalThis.browserNativeView.webContents.isDestroyed(),
        })),
      ).toEqual({ attached: false, visible: false, alive: true })
      await owner.evaluate(() =>
        globalThis.distributedDesktop.browser.show({
          id: 'native',
          bounds: { x: 0, y: 80, width: 600, height: 500 },
        }),
      )
      const dialogs = []
      // Native will-prevent-unload answers these; disable Playwright's automatic dismissal.
      page.on('dialog', (dialog) => dialogs.push(dialog.type()))
      const ownerDialogs = []
      owner.on('dialog', (dialog) => ownerDialogs.push(dialog.type()))
      await owner.evaluate(() => {
        globalThis.onbeforeunload = () => false
      })
      await app.evaluate(({ app, dialog }) => {
        dialog.showMessageBoxSync = () => 1
        app.quit()
      })
      await expect.poll(() => ownerDialogs).toEqual(['beforeunload'])
      expect(await app.evaluate(() => globalThis.browserNativeContents.isDestroyed())).toBe(false)
      expect(
        await app.evaluate(() => globalThis.browserNativeSession.cookies.get({})),
      ).toHaveLength(1)
      await owner.evaluate(() => {
        globalThis.onbeforeunload = null
      })
      await page.getByRole('button', { name: 'Unsaved' }).click()
      // The real beforeunload event runs; only the OS modal's human answer is supplied by the test.
      await app.evaluate(({ dialog }) => {
        globalThis.browserPromptCount = 0
        dialog.showMessageBoxSync = () => {
          globalThis.browserPromptCount += 1
          return 1
        }
      })
      await page.getByRole('link', { name: 'Same-origin popup', exact: true }).click()
      await expect
        .poll(() => owner.evaluate(() => globalThis.browserNewWindows.at(-1)))
        .toEqual({ openerId: 'native', url: `${fixtureServer.origin}/popup` })
      expect(await app.evaluate(() => globalThis.browserPromptCount)).toBe(0)
      expect(page.url()).toBe(`${fixtureServer.origin}/page`)
      expect(
        await owner.evaluate(() => globalThis.distributedDesktop.browser.close('native')),
      ).toBe(false)
      expect(await app.evaluate(() => globalThis.browserPromptCount)).toBe(1)
      expect(dialogs).toEqual(['beforeunload'])
      expect(page.isClosed()).toBe(false)
      await app.evaluate(({ dialog }) => {
        dialog.showMessageBoxSync = () => 0
      })
      expect(
        await owner.evaluate(() => globalThis.distributedDesktop.browser.close('native')),
      ).toBe(true)
      await expect
        .poll(() => app.evaluate(() => globalThis.browserNativeSession.cookies.get({})))
        .toEqual([])

      await owner.evaluate(
        (url) =>
          globalThis.distributedDesktop.browser.create({ id: 'revoked', title: 'Revoked', url }),
        fixtureServer.bootstrap(),
      )
      await loaded(owner, 'revoked', `${fixtureServer.origin}/page`)
      await owner.evaluate(() =>
        globalThis.distributedDesktop.browser.show({
          id: 'revoked',
          bounds: { x: 0, y: 80, width: 600, height: 500 },
        }),
      )
      const revoked = (await app.windows()).find(
        (candidate) => candidate.url() === `${fixtureServer.origin}/page`,
      )
      revoked.on('dialog', (dialog) => dialogs.push(dialog.type()))
      await revoked.getByRole('button', { name: 'Unsaved' }).click()
      await app.evaluate(({ dialog }) => {
        dialog.showMessageBoxSync = () => {
          throw new Error('Ownership revocation must not ask the page for permission')
        }
      })
      const revokedClosed = revoked.waitForEvent('close')
      await owner.evaluate(() => globalThis.distributedDesktop.browser.dispose('revoked'))
      await revokedClosed

      await owner.evaluate(() => {
        globalThis.browserStates = []
      })
      await owner.evaluate(
        (url) => globalThis.distributedDesktop.browser.create({ id: 'slow', title: 'Slow', url }),
        fixtureServer.bootstrap('/slow'),
      )
      await expect
        .poll(() =>
          owner.evaluate(() => globalThis.browserStates.findLast((state) => state.id === 'slow')),
        )
        .toMatchObject({ loading: true, url: `${fixtureServer.origin}/slow` })
      await owner.evaluate(() => globalThis.distributedDesktop.browser.command('slow', 'stop'))
      await loaded(owner, 'slow', `${fixtureServer.origin}/slow`)
      expect(await owner.evaluate(() => globalThis.browserStates.at(-1).error)).toBeUndefined()

      await owner.evaluate(
        (url) =>
          globalThis.distributedDesktop.browser.create({ id: 'native', title: 'Replacement', url }),
        fixtureServer.bootstrap(),
      )
      await loaded(owner, 'native', `${fixtureServer.origin}/page`)
      await owner.evaluate(() =>
        globalThis.distributedDesktop.browser.show({
          id: 'native',
          bounds: { x: 0, y: 80, width: 600, height: 500 },
        }),
      )
      await app.evaluate(({ BrowserWindow }) => {
        const window = BrowserWindow.getAllWindows()[0]
        const view = window.contentView.children.find(
          (child) => child.webContents && child.webContents !== window.webContents,
        )
        globalThis.browserNativeView = view
        globalThis.browserNativeContents = view.webContents
        globalThis.browserNativeSession = view.webContents.session
      })
      await owner.evaluate(() => {
        location.hash = 'same-document'
      })
      expect(await app.evaluate(() => globalThis.browserNativeContents.isDestroyed())).toBe(false)
      const replacement = (await app.windows()).find(
        (page) => page.url() === `${fixtureServer.origin}/page`,
      )
      replacement.on('dialog', (dialog) => dialogs.push(dialog.type()))
      await replacement.getByRole('button', { name: 'Unsaved' }).click()
      await app.evaluate(({ dialog }) => {
        dialog.showMessageBoxSync = () => 1
      })
      expect(
        await owner.evaluate(() => globalThis.distributedDesktop.browser.close('native')),
      ).toBe(false)
      expect(
        await owner.evaluate(() => globalThis.distributedDesktop.browser.close('native')),
      ).toBe(false)
      await app.evaluate(({ dialog }) => {
        dialog.showMessageBoxSync = () => {
          throw new Error('owner teardown must not ask the child to close')
        }
      })
      await owner.reload()
      expect(await app.evaluate(() => globalThis.browserNativeContents.isDestroyed())).toBe(true)
      await expect
        .poll(() => app.evaluate(() => globalThis.browserNativeSession.cookies.get({})))
        .toEqual([])
    } finally {
      await app.evaluate(({ dialog }) => {
        dialog.showMessageBoxSync = () => 0
      })
      await app.close()
      await fixtureServer.close()
    }
  })

  test('browser IPC rejects non-owner contents and crash cleanup releases every view', async ({
    browserName: _browserName,
  }, testInfo) => {
    const fixtureServer = await fixture()
    const app = await electron.launch({
      executablePath: electronPath,
      args: [`--user-data-dir=${testInfo.outputPath('browser-security-user-data')}`, '.'],
    })
    try {
      const owner = await app.firstWindow()
      await owner.waitForURL('app://distributed/')
      await observe(owner)
      const url = fixtureServer.bootstrap()
      await owner.evaluate(
        (url) => globalThis.distributedDesktop.browser.create({ id: 'crash', title: 'Crash', url }),
        url,
      )
      await loaded(owner, 'crash', `${fixtureServer.origin}/page`)
      await app.evaluate(async ({ app, BrowserWindow, WebContentsView }, url) => {
        const owner = BrowserWindow.getAllWindows()[0]
        const preferences = {
          ...owner.webContents.getLastWebPreferences(),
          preload: `${app.getAppPath()}/build/preload.cjs`,
        }
        // Deliberately stronger than production: even a view with the hub preload and app origin has no authority.
        const rogue = new WebContentsView({
          webPreferences: { ...preferences, session: owner.webContents.session },
        })
        await rogue.webContents.loadURL('app://distributed/')
        // Hold the view, not only its contents: a collected WebContentsView destroys its webContents.
        globalThis.rogueView = rogue
        const secondary = new BrowserWindow({
          show: false,
          webPreferences: { ...preferences, session: owner.webContents.session },
        })
        await secondary.loadURL('app://distributed/')
        globalThis.secondaryBrowserWindow = secondary
        globalThis.browserUnauthorizedInput = { id: 'rogue', title: 'Rogue', url }
      }, url)
      expect(
        await app.evaluate(() =>
          globalThis.rogueView.webContents.executeJavaScript(
            `globalThis.distributedDesktop.request({url: ${JSON.stringify(globalThis.browserUnauthorizedInput.url)}, method: 'GET', headers: []}).then(() => 'allowed', error => error.message)`,
          ),
        ),
      ).toMatch(/hub window main frame/)
      expect(
        await app.evaluate(() =>
          globalThis.rogueView.webContents.executeJavaScript(
            `globalThis.distributedDesktop.browser.create(${JSON.stringify(globalThis.browserUnauthorizedInput)}).then(() => 'allowed', error => error.message)`,
          ),
        ),
      ).toMatch(/owning hub main frame/)
      expect(
        await app.evaluate(() =>
          globalThis.secondaryBrowserWindow.webContents.executeJavaScript(
            `globalThis.distributedDesktop.browser.create(${JSON.stringify(globalThis.browserUnauthorizedInput)}).then(() => 'allowed', error => error.message)`,
          ),
        ),
      ).toMatch(/owning hub main frame/)
      await app.evaluate(() => {
        globalThis.rogueView.webContents.close()
        globalThis.secondaryBrowserWindow.destroy()
      })
      const viewPage = (await app.windows()).find(
        (page) => page.url() === `${fixtureServer.origin}/page`,
      )
      await Promise.all([
        viewPage.waitForEvent('crash'),
        app.evaluate(
          ({ webContents }, origin) =>
            webContents
              .getAllWebContents()
              .find((contents) => contents.getURL() === `${origin}/page`)
              .forcefullyCrashRenderer(),
          fixtureServer.origin,
        ),
      ])
      await errorState(owner, /page crashed/)
      await owner.evaluate(() => globalThis.distributedDesktop.browser.command('crash', 'reload'))
      await loaded(owner, 'crash', `${fixtureServer.origin}/page`)
      await app.evaluate(({ webContents }, origin) => {
        globalThis.crashOwnedContents = webContents
          .getAllWebContents()
          .find((contents) => contents.getURL() === `${origin}/page`)
        globalThis.crashOwnedSession = globalThis.crashOwnedContents.session
      }, fixtureServer.origin)
      await Promise.all([
        owner.waitForEvent('crash'),
        app.evaluate(({ BrowserWindow }) =>
          BrowserWindow.getAllWindows()[0].webContents.forcefullyCrashRenderer(),
        ),
      ])
      // Main destroys the views on its own render-process-gone, which the page's
      // crash event does not wait for.
      await expect
        .poll(() => app.evaluate(() => globalThis.crashOwnedContents.isDestroyed()))
        .toBe(true)
      await expect
        .poll(() => app.evaluate(() => globalThis.crashOwnedSession.cookies.get({})))
        .toEqual([])
    } finally {
      await app.close()
      await fixtureServer.close()
    }
  })
}
