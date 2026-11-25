import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { mkdir, writeFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { join } from 'node:path'

import { _electron as electron, expect, test } from '@playwright/test'
import electronPath from 'electron'
import { browserTabTests } from './browser-tabs.mjs'
import { launchPackaged } from './packaged-app.mjs'

// An unprivileged dpkg-deb extraction cannot preserve the helper's root owner, and GitHub's
// Ubuntu runner blocks unprivileged user namespaces. This affects only the extracted-package test.
const packagedLaunchArguments = process.platform === 'linux' ? ['--no-sandbox'] : []

function rawLaunchArguments(packaged) {
  if (process.platform !== 'linux') return []
  if (packaged) return packagedLaunchArguments

  // Match the no-sandbox argument Playwright gives its unpackaged Electron process.
  return ['--no-sandbox']
}

function listen(server) {
  return new Promise((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', () => resolve(server.address()))
  })
}

async function expectCleanExit(child) {
  const [code, signal] = await once(child, 'exit')
  expect(signal).toBeNull()
  expect(code).toBe(0)
}

/** Writes a `distributed` profile for `url`, so the bootstrap page's requests to it carry its jar. */
async function seedProfile(userData, url) {
  await mkdir(userData, { recursive: true })
  await writeFile(
    join(userData, 'profiles.json'),
    JSON.stringify({
      active: 'distributed',
      profiles: [{ host: 'distributed', url, alias: 'Test hub', color: 'blue' }],
    }),
  )
}

browserTabTests(launchPackaged)

test('the unpackaged desktop bridge reads the real image clipboard', async ({
  browserName: _browserName,
}, testInfo) => {
  const server = createServer((_request, response) => response.end('{}'))
  const address = await listen(server)
  const userData = testInfo.outputPath('clipboard-user-data')
  await seedProfile(userData, `http://127.0.0.1:${address.port}`)
  const application = await electron.launch({
    executablePath: electronPath,
    args: ['.', `--user-data-dir=${userData}`],
  })
  try {
    const window = await application.firstWindow()
    await window.waitForFunction(() => globalThis.distributedDesktop !== undefined)
    await application.evaluate(({ clipboard }) => clipboard.clear())
    expect(
      await window.evaluate(() => globalThis.distributedDesktop.readClipboardImage()),
    ).toBeNull()
    await window.evaluate(() => globalThis.distributedDesktop.writeText('clipboard text'))
    expect(await application.evaluate(({ clipboard }) => clipboard.readText())).toBe(
      'clipboard text',
    )
    expect(
      await window.evaluate(() => globalThis.distributedDesktop.readClipboardImage()),
    ).toBeNull()
    const expected = await application.evaluate(
      async ({ clipboard, ClipboardItem, nativeImage }) => {
        const image = nativeImage.createFromBitmap(Buffer.from([0, 0, 255, 255]), {
          width: 1,
          height: 1,
        })
        const png = image.toPNG()
        await clipboard.write([
          new ClipboardItem({ 'image/png': new Blob([png], { type: 'image/png' }) }),
        ])
        const items = await clipboard.read()
        if (!items.some((item) => item.types.includes('image/png'))) {
          throw new Error('The native clipboard does not contain the PNG fixture')
        }
        return { size: image.getSize(), pixels: [...image.toBitmap()] }
      },
    )
    const actual = await window.evaluate(async () => {
      const bytes = await globalThis.distributedDesktop.readClipboardImage()
      if (!bytes) throw new Error('The desktop clipboard image is missing')
      return [...new Uint8Array(bytes)]
    })
    expect(actual.slice(0, 8)).toEqual([137, 80, 78, 71, 13, 10, 26, 10])
    expect(
      await application.evaluate(({ nativeImage }, bytes) => {
        const image = nativeImage.createFromBuffer(Buffer.from(bytes))
        return { size: image.getSize(), pixels: [...image.toBitmap()] }
      }, actual),
    ).toEqual(expected)
  } finally {
    await application.close()
    await new Promise((resolve) => server.close(resolve))
  }
})

// xterm's WebGL renderer sets this value for every glyph that is not italic.
// Electron 45's Chromium keeps the canvas default font instead, which draws
// regular and bold terminal text in a proportional face.
test('a canvas in the shell accepts the font value xterm sets for regular text', async ({
  browserName: _browserName,
}, testInfo) => {
  const server = createServer((_request, response) => response.end('{}'))
  const address = await listen(server)
  const userData = testInfo.outputPath('canvas-font-user-data')
  await seedProfile(userData, `http://127.0.0.1:${address.port}`)
  const application = await electron.launch({
    executablePath: electronPath,
    args: ['.', `--user-data-dir=${userData}`],
  })
  try {
    const window = await application.firstWindow()
    await expect
      .poll(() =>
        window.evaluate(() => {
          const context = document.createElement('canvas').getContext('2d')
          context.font = ' normal 13px monospace'
          return context.font
        }),
      )
      .toBe('13px monospace')
  } finally {
    await application.close()
    await new Promise((resolve) => server.close(resolve))
  }
})

// Not covered here, deliberately: closing the window on a page with unsaved
// edits. This tier can prove the renderer's `beforeunload` reaches the main
// process — the window would not vanish — but the very next thing that happens
// is a native message box, which is the operating system's window and not the
// page's, so Playwright cannot read it or answer it and the run would sit on
// the modal until it timed out. The decision itself is a pure function tested
// in tests/chrome.test.mjs; what is left unproven by any suite is that Electron
// really raises `will-prevent-unload` for this window, which the shell's own
// `close` below would deadlock on if it ever regressed into always asking.
test('the real shell is isolated and keeps its cookie jar', async ({
  browserName: _browserName,
}, testInfo) => {
  const origins = []
  const server = createServer((request, response) => {
    // The shell sends the requesting profile's origin; with no profile that is
    // the bootstrap origin, `app://distributed`, asserted below.
    const origin = request.headers.origin ?? ''
    origins.push(origin)
    if (origin !== '') response.setHeader('Access-Control-Allow-Origin', origin)
    response.setHeader('Access-Control-Allow-Credentials', 'true')
    if (request.url === '/api/auth/state') {
      response.setHeader('Content-Type', 'application/json')
      response.end(JSON.stringify({ authenticated: false }))
      return
    }
    if (request.url === '/redirect-login') {
      response.statusCode = 302
      response.setHeader('Location', '/login')
      response.end()
      return
    }
    if (request.url === '/login') {
      response.setHeader(
        'Set-Cookie',
        '__Host-distributed_session=kept; Secure; HttpOnly; SameSite=Lax; Path=/; Max-Age=3600',
      )
      response.end('logged in')
      return
    }
    if (request.url === '/logout') {
      response.setHeader(
        'Set-Cookie',
        '__Host-distributed_session=; Secure; HttpOnly; SameSite=Lax; Path=/; Max-Age=-1',
      )
      response.end('logged out')
      return
    }
    if (request.url === '/stream') {
      response.setHeader('Content-Type', 'text/event-stream')
      response.write(`data: first ${request.headers.cookie ?? 'no cookie'}\n\n`)
      setTimeout(() => {
        response.write('data: second\n\n')
        response.end()
      }, 250)
      return
    }
    response.end(request.headers.cookie ?? '')
  })
  const address = await listen(server)
  const endpoint = `http://localhost:${address.port}`
  const userData = testInfo.outputPath('user-data')
  const executable = process.env.DISTRIBUTED_APP_EXECUTABLE ?? electronPath
  const packaged = process.env.DISTRIBUTED_APP_EXECUTABLE !== undefined
  const appArguments = packaged ? [] : ['.']
  // The bootstrap page holds a profile for the test hub, as an adopted install
  // does: the shell sends a profile's cookies to its own hub only.
  await seedProfile(userData, endpoint)

  const launch = () =>
    packaged
      ? launchPackaged(executable, userData)
      : electron.launch({
          executablePath: executable,
          args: [`--user-data-dir=${userData}`, ...appArguments],
        })
  let electronApp = await launch()
  let window = await electronApp.firstWindow()

  try {
    await window.waitForURL('app://distributed/')
    await expect(window).toHaveTitle('Distributed')
    expect(await window.evaluate(() => typeof process)).toBe('undefined')
    expect(await window.evaluate(() => Object.keys(globalThis.distributedDesktop))).toEqual([
      'request',
      'openStream',
      'download',
      'writeText',
      'readClipboardImage',
      'openExternal',
      'googleOAuthRedirectURI',
      'googleOAuth',
      'cancelGoogleOAuth',
      'setTitleBarTheme',
      'browser',
      'profiles',
    ])
    expect(
      await window.evaluate(() => globalThis.distributedDesktop.googleOAuthRedirectURI()),
    ).toBe('http://127.0.0.1:43917/oauth/google/callback')
    expect(
      await window.evaluate(() =>
        globalThis.distributedDesktop.googleOAuth({
          url: 'https://attacker.example/',
          state: 'invalid-issuer-state-0123456789abcdef',
        }),
      ),
    ).toMatchObject({ error: 'Google authorization did not match its callback' })
    await window.evaluate(() => globalThis.distributedDesktop.cancelGoogleOAuth())
    const titleBar = window.getByRole('banner')
    await expect(titleBar).toBeVisible()
    expect((await titleBar.boundingBox()).height).toBe(52)
    expect(
      await titleBar.evaluate((element) =>
        getComputedStyle(element).getPropertyValue('app-region'),
      ),
    ).toBe('drag')
    expect(await window.evaluate(() => navigator.windowControlsOverlay?.visible ?? false)).toBe(
      process.platform !== 'darwin',
    )
    if (process.platform === 'darwin') {
      const title = titleBar.getByText('Distributed')
      expect((await title.boundingBox()).x).toBeGreaterThanOrEqual(80)
    }

    // Linux keeps the production ANGLE Vulkan selection. The Xvfb test launcher
    // selects the bundled SwiftShader Vulkan ICD; macOS keeps ANGLE Metal.
    // Unpackaged only: the packaged launch goes through CDP, whose shim has no
    // `evaluate`, and the bundle runs the same main.ts this checks.
    if (process.platform === 'linux' && !packaged) {
      expect(
        await electronApp.evaluate(({ app }) => app.commandLine.getSwitchValue('use-angle')),
      ).toBe('vulkan')
    }
    // The packaged bundle is never launched on macOS, so this is its unpackaged
    // launch alone.
    if (process.platform === 'darwin' && !packaged) {
      const gpu = await electronApp.evaluate(({ app }) => app.getGPUInfo('complete'))
      expect(gpu.auxAttributes?.glImplementationParts).toContain('angle=metal')
    }
    // Both launches can make the real WebGL2 context the terminal renderer needs.
    expect(
      await window.evaluate(() => document.createElement('canvas').getContext('webgl2') !== null),
    ).toBe(true)
    if (process.platform === 'linux') {
      expect(
        await window.evaluate(() => {
          const gl = document.createElement('canvas').getContext('webgl2')
          if (!gl) throw new Error('The shell did not create a WebGL2 context')
          const info = gl.getExtension('WEBGL_debug_renderer_info')
          if (!info) throw new Error('The shell did not report its WebGL renderer')
          return gl.getParameter(info.UNMASKED_RENDERER_WEBGL)
        }),
      ).toContain('SwiftShader')
    }

    await expect(
      window.evaluate(() => globalThis.distributedDesktop.setTitleBarTheme('not-a-theme')),
    ).rejects.toThrow(/title bar theme is invalid/)

    if (!packaged) {
      expect(await electronApp.evaluate(({ Menu }) => Menu.getApplicationMenu())).toBeNull()

      await electronApp.evaluate(({ BrowserWindow, Menu }) => {
        const calls = { menus: [], overlays: [] }
        globalThis.distributedChromeCalls = calls

        Menu.prototype.popup = function () {
          calls.menus.push(this.items.map((item) => item.label))
        }
        const setTitleBarOverlay = BrowserWindow.prototype.setTitleBarOverlay
        BrowserWindow.prototype.setTitleBarOverlay = function (options) {
          calls.overlays.push(options)
          return setTitleBarOverlay.call(this, options)
        }
      })

      await expect(window.getByRole('main')).toBeVisible()
      const routing = await window.evaluate(async () => {
        const dispatch = (target) => {
          const event = new MouseEvent('contextmenu', {
            bubbles: true,
            cancelable: true,
            clientX: 17,
            clientY: 29,
          })
          target.dispatchEvent(event)
          return event.defaultPrevented
        }
        const main = document.querySelector('main')
        const titleBar = document.querySelector('.desktop-title-bar')
        if (!(main instanceof HTMLElement) || !(titleBar instanceof HTMLElement)) {
          throw new Error('the desktop chrome is missing')
        }

        const rendererOwned = document.createElement('div')
        rendererOwned.addEventListener('contextmenu', (event) => event.preventDefault())
        main.append(rendererOwned)
        const titleBarButton = document.createElement('button')
        titleBar.append(titleBarButton)

        const result = {
          content: dispatch(main),
          draggable: dispatch(titleBar),
          rendererOwned: dispatch(rendererOwned),
          titleBarControl: dispatch(titleBarButton),
        }
        await globalThis.distributedDesktop.setTitleBarTheme('dark')
        rendererOwned.remove()
        titleBarButton.remove()
        return result
      })
      expect(routing).toEqual({
        content: true,
        draggable: false,
        rendererOwned: true,
        titleBarControl: true,
      })

      const chromeCalls = await electronApp.evaluate(() => globalThis.distributedChromeCalls)
      expect(chromeCalls.menus).toEqual([
        ['Inspect element', '', 'Toggle developer tools'],
        ['Inspect element', '', 'Toggle developer tools'],
      ])
      expect(chromeCalls.overlays).toEqual(
        process.platform === 'darwin'
          ? []
          : [{ color: '#151413', symbolColor: '#ece9e2', height: 52 }],
      )
    }

    const pasteClipboard = async () => {
      await window.evaluate(() => {
        const probe = document.createElement('textarea')
        probe.setAttribute('aria-label', 'Clipboard probe')
        document.body.append(probe)
        probe.focus()
      })
      await window.keyboard.press(process.platform === 'darwin' ? 'Meta+V' : 'Control+V')
      const probe = window.getByRole('textbox', { name: 'Clipboard probe' })
      const text = await probe.inputValue()
      await probe.evaluate((element) => element.remove())
      return text
    }

    await window.evaluate(
      (text) => globalThis.distributedDesktop.writeText(text),
      'clipboard sentinel',
    )
    expect(await pasteClipboard()).toBe('clipboard sentinel')

    const clipboardText = 'Grüße · 日本語 · ✳ →'
    await window.evaluate((text) => globalThis.distributedDesktop.writeText(text), clipboardText)
    expect(await pasteClipboard()).toBe(clipboardText)
    const request = (url) =>
      window.evaluate(async (requestUrl) => {
        const response = await globalThis.distributedDesktop.request({
          url: requestUrl,
          method: 'GET',
          headers: [],
        })
        return {
          body: new TextDecoder().decode(response.body),
          headers: response.headers,
        }
      }, url)

    await expect(request(`${endpoint}/redirect-login`)).rejects.toThrow(/desktop:request/)

    const login = await request(`${endpoint}/login`)
    expect(login.body).toBe('logged in')
    expect(login.headers).not.toContainEqual(['set-cookie', expect.any(String)])
    expect((await request(`${endpoint}/cookie`)).body).toContain('__Host-distributed_session=kept')
    // The jar is keyed by profile: the bootstrap page's login is stored under its
    // synthetic domain, never under the hub's hostname.
    const jar = () =>
      electronApp.evaluate(async ({ session }) =>
        (await session.fromPartition('persist:distributed').cookies.get({})).map((cookie) => ({
          domain: cookie.domain,
          name: cookie.name,
          value: cookie.value,
        })),
      )
    if (!packaged) {
      expect(await jar()).toEqual([
        {
          domain: 'distributed.profile.invalid',
          name: '__Host-distributed_session',
          value: 'kept',
        },
      ])
    }

    // The streaming half of the bridge: the main process holds the connection
    // and the jar; the page hears text in the pieces the server wrote — two
    // frames, not one buffered body — and never a header.
    const streamed = await window.evaluate(async (requestUrl) => {
      const frames = []
      let status = 0
      await new Promise((resolve, reject) => {
        globalThis.distributedDesktop
          .openStream(
            { url: requestUrl, headers: [] },
            {
              status: (code) => {
                status = code
              },
              chunk: (text) => frames.push(text),
              end: resolve,
              fail: (message) => reject(new Error(message)),
            },
          )
          .catch(reject)
      })
      return { frames, status }
    }, `${endpoint}/stream`)
    expect(streamed.status).toBe(200)
    expect(streamed.frames.length).toBeGreaterThanOrEqual(2)
    expect(streamed.frames[0]).toContain('first __Host-distributed_session=kept')
    expect(streamed.frames.join('')).toContain('data: second')

    const second = spawn(
      executable,
      [...rawLaunchArguments(packaged), `--user-data-dir=${userData}`, ...appArguments],
      {
        cwd: process.cwd(),
        stdio: 'ignore',
      },
    )
    await expectCleanExit(second)
    expect(await electronApp.windows()).toHaveLength(1)

    await electronApp.close()
    electronApp = await launch()
    window = await electronApp.firstWindow()
    await window.waitForURL('app://distributed/')
    expect((await request(`${endpoint}/cookie`)).body).toContain('__Host-distributed_session=kept')
    expect((await request(`${endpoint}/logout`)).body).toBe('logged out')
    expect((await request(`${endpoint}/cookie`)).body).toBe('')
    if (!packaged) expect(await jar()).toEqual([])
    expect(new Set(origins)).toEqual(new Set(['app://distributed']))
  } catch (error) {
    // Export the failed packaged document before normal window closure in finally.
    if (packaged) await electronApp.captureFailure(error)
    throw error
  } finally {
    await electronApp.close()
    await new Promise((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  }
})

// The actual preload, IPC handlers and fixed-port listener run in Electron. Only
// launching an OS browser is replaced, since this suite owns no Google account.
test('native Google login belongs to its document and releases the callback port', async () => {
  const testInfo = test.info()
  const electronApp = await electron.launch({
    executablePath: electronPath,
    args: [`--user-data-dir=${testInfo.outputPath('google-user-data')}`, '.'],
  })
  try {
    const window = await electronApp.firstWindow()
    await window.waitForURL('app://distributed/')
    await electronApp.evaluate(({ shell }) => {
      globalThis.googleLaunches = []
      shell.openExternal = async (url) => {
        globalThis.googleLaunches.push(url)
        globalThis.googleLaunched?.(url)
      }
    })
    const callback = await window.evaluate(() =>
      globalThis.distributedDesktop.googleOAuthRedirectURI(),
    )
    const mainID = await electronApp.evaluate(
      ({ BrowserWindow }) => BrowserWindow.getAllWindows()[0].id,
    )
    let launches = 0
    const start = async (state, ownerID = mainID) => {
      const url = new URL('https://accounts.google.com/o/oauth2/v2/auth')
      url.search = new URLSearchParams({
        redirect_uri: callback,
        state,
        response_type: 'code',
        code_challenge_method: 'S256',
        code_challenge: 'fixture-challenge',
      }).toString()
      // Electron can drive the real preload even after Playwright has marked
      // its page's CDP session permanently crashed.
      const started = await electronApp.evaluate(
        async ({ BrowserWindow }, { authorization, ownerID }) => {
          const launched = Promise.withResolvers()
          globalThis.googleLaunched = launched.resolve
          const contents = BrowserWindow.fromId(ownerID).webContents
          await contents.executeJavaScript(`
            globalThis.googleResult = globalThis.distributedDesktop.googleOAuth(${JSON.stringify(authorization)});
            void 0;
          `)
          // Observe the actual launch, or report an early native refusal instead
          // of hiding callback bind errors or cancellation behind a count timeout.
          const outcome = await Promise.race([
            launched.promise.then((url) => ({ url })),
            contents.executeJavaScript('globalThis.googleResult').then((result) => ({ result })),
          ])
          delete globalThis.googleLaunched
          return outcome
        },
        { authorization: { url: url.href, state }, ownerID },
      )
      return { expectedURL: url.href, started }
    }
    const begin = async (state, ownerID = mainID) => {
      const { expectedURL, started } = await start(state, ownerID)
      expect(started).toEqual({ url: expectedURL })
      launches += 1
      expect(await electronApp.evaluate(() => globalThis.googleLaunches.length)).toBe(launches)
      expect(await electronApp.evaluate(() => globalThis.googleLaunches.at(-1))).toBe(expectedURL)
    }
    // A real native startup refusal must complete the handshake, not wait for a
    // browser launch that cannot occur. The following valid login reuses the port.
    const refused = await start('short-state')
    expect(refused.started).toEqual({
      result: { state: 'short-state', error: 'Invalid Google authorization request' },
    })
    expect(await electronApp.evaluate(() => globalThis.googleLaunches)).toEqual([])
    const returned = (state) => {
      const url = new URL(callback)
      url.search = new URLSearchParams({ state, code: 'code-only-fixture' }).toString()
      return fetch(url)
    }
    const cancelled = 'cancelled-document-state-0123456789abcdef'
    await begin(cancelled)
    await electronApp.evaluate(({ BrowserWindow }) => BrowserWindow.getAllWindows()[0].hide())
    await window.evaluate(() => globalThis.distributedDesktop.cancelGoogleOAuth())
    expect(await window.evaluate(() => globalThis.googleResult)).toEqual({
      state: cancelled,
      error: 'Google authorization cancelled',
    })
    expect(
      await electronApp.evaluate(({ BrowserWindow }) =>
        BrowserWindow.getAllWindows()[0].isVisible(),
      ),
    ).toBe(false)
    await expect(returned(cancelled)).rejects.toThrow()
    await electronApp.evaluate(({ BrowserWindow }) => BrowserWindow.getAllWindows()[0].show())

    const oldState = 'reloaded-document-state-0123456789abcdef'
    await begin(oldState)
    await window.reload()
    const newState = 'replacement-document-state-0123456789abcdef'
    await begin(newState)
    expect((await returned(oldState)).status).toBe(400)
    // Hash navigation keeps the originating document and pending login alive.
    await window.evaluate(() => {
      location.hash = 'google-same-document'
    })
    expect((await returned(newState)).status).toBe(200)
    expect(await window.evaluate(() => globalThis.googleResult)).toEqual({
      state: newState,
      code: 'code-only-fixture',
    })

    const focusState = 'originating-window-state-0123456789abcdef'
    const originID = await electronApp.evaluate(async ({ app, BrowserWindow }) => {
      const main = BrowserWindow.getAllWindows()[0]
      const origin = new BrowserWindow({
        webPreferences: {
          ...main.webContents.getLastWebPreferences(),
          session: main.webContents.session,
          preload: `${app.getAppPath()}/build/preload.cjs`,
        },
      })
      await origin.loadURL('app://distributed/')
      return origin.id
    })
    // The owner is deliberately not mainWindow: a main-window focus shortcut
    // would return to the wrong authenticated renderer and fail this assertion.
    expect(originID).not.toBe(mainID)
    await begin(focusState, originID)
    await window.evaluate(() => globalThis.distributedDesktop.cancelGoogleOAuth())
    await electronApp.evaluate(
      ({ BrowserWindow }, { mainID, originID }) => {
        BrowserWindow.fromId(originID).hide()
        BrowserWindow.fromId(mainID).focus()
      },
      { mainID, originID },
    )
    expect((await returned('wrong-state')).status).toBe(400)
    expect(
      await electronApp.evaluate(
        ({ BrowserWindow }, id) => BrowserWindow.fromId(id).isVisible(),
        originID,
      ),
    ).toBe(false)
    expect((await returned(focusState)).status).toBe(200)
    expect(
      await electronApp.evaluate(
        ({ BrowserWindow }, id) =>
          BrowserWindow.fromId(id).webContents.executeJavaScript('globalThis.googleResult'),
        originID,
      ),
    ).toEqual({
      state: focusState,
      code: 'code-only-fixture',
    })
    expect(await window.evaluate(() => globalThis.googleResult)).toEqual({
      state: newState,
      code: 'code-only-fixture',
    })
    expect(
      await electronApp.evaluate(
        ({ BrowserWindow }, id) => ({
          visible: BrowserWindow.fromId(id).isVisible(),
          focused: BrowserWindow.getFocusedWindow()?.id,
        }),
        originID,
      ),
    ).toEqual({ visible: true, focused: originID })
    await expect(returned(focusState)).rejects.toThrow()
    const deniedState = 'denied-document-state-0123456789abcdef'
    await begin(deniedState, originID)
    await electronApp.evaluate(
      ({ BrowserWindow }, { mainID, originID }) => {
        BrowserWindow.fromId(originID).hide()
        BrowserWindow.fromId(mainID).focus()
      },
      { mainID, originID },
    )
    const denied = new URL(callback)
    denied.search = new URLSearchParams({ state: 'wrong-state', error: 'access_denied' }).toString()
    expect((await fetch(denied)).status).toBe(400)
    expect(
      await electronApp.evaluate(
        ({ BrowserWindow }, id) => BrowserWindow.fromId(id).isVisible(),
        originID,
      ),
    ).toBe(false)
    denied.searchParams.set('state', deniedState)
    expect((await fetch(denied)).status).toBe(200)
    expect(
      await electronApp.evaluate(
        ({ BrowserWindow }, id) =>
          BrowserWindow.fromId(id).webContents.executeJavaScript('globalThis.googleResult'),
        originID,
      ),
    ).toEqual({
      state: deniedState,
      error: 'Google authorization was declined',
    })
    expect(
      await electronApp.evaluate(
        ({ BrowserWindow }, id) => ({
          visible: BrowserWindow.fromId(id).isVisible(),
          focused: BrowserWindow.getFocusedWindow()?.id,
        }),
        originID,
      ),
    ).toEqual({ visible: true, focused: originID })
    expect(await window.evaluate(() => globalThis.googleResult)).toEqual({
      state: newState,
      code: 'code-only-fixture',
    })
    await expect(fetch(denied)).rejects.toThrow()
    await electronApp.evaluate(
      ({ BrowserWindow }, id) => BrowserWindow.fromId(id).destroy(),
      originID,
    )

    const crashedState = 'crashed-document-state-0123456789abcdef'
    await begin(crashedState)
    await Promise.all([
      window.waitForEvent('crash'),
      electronApp.evaluate(
        ({ BrowserWindow }) =>
          new Promise((resolve) => {
            const contents = BrowserWindow.getAllWindows()[0].webContents
            contents.once('render-process-gone', () => resolve())
            contents.forcefullyCrashRenderer()
          }),
      ),
    ])
    // The crash itself must release the port, before navigation can cancel login.
    const portProbe = createServer()
    const listening = once(portProbe, 'listening')
    portProbe.listen(Number(new URL(callback).port), '127.0.0.1')
    await listening
    await new Promise((resolve, reject) =>
      portProbe.close((error) => (error ? reject(error) : resolve())),
    )
    // Playwright's page.reload rejects a crashed page; recover through Electron
    // and wait for the replacement document before using its preload bridge.
    await electronApp.evaluate(
      ({ BrowserWindow }) =>
        new Promise((resolve) => {
          const contents = BrowserWindow.getAllWindows()[0].webContents
          contents.once('did-finish-load', () => resolve())
          contents.reload()
        }),
    )
    const recoveredState = 'recovered-document-state-0123456789abcdef'
    await begin(recoveredState)
    expect((await returned(crashedState)).status).toBe(400)
    expect((await returned(recoveredState)).status).toBe(200)
    const recoveredResult = await electronApp.evaluate(({ BrowserWindow }) =>
      BrowserWindow.getAllWindows()[0].webContents.executeJavaScript('globalThis.googleResult'),
    )
    expect(recoveredResult).toEqual({
      state: recoveredState,
      code: 'code-only-fixture',
    })
  } finally {
    await electronApp.close()
  }
})

// An operator who names the ANGLE backend on the command line keeps it, so
// withdrawing the Vulkan default needs no rebuild. The default is Linux-only,
// so on macOS this only shows the app leaves the value as it found it.
test("an operator's use-angle switch is left alone", async () => {
  const testInfo = test.info()
  const electronApp = await electron.launch({
    executablePath: electronPath,
    args: ['--use-angle=gl', `--user-data-dir=${testInfo.outputPath('angle-user-data')}`, '.'],
  })
  try {
    const window = await electronApp.firstWindow()
    await window.waitForURL('app://distributed/')
    expect(
      await electronApp.evaluate(({ app }) => app.commandLine.getSwitchValue('use-angle')),
    ).toBe('gl')
  } finally {
    await electronApp.close()
  }
})
