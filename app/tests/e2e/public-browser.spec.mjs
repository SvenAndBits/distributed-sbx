import { once } from 'node:events'
import { createServer } from 'node:http'
import { _electron as electron, expect, test } from '@playwright/test'
import electronPath from 'electron'

test('public native pages navigate cross-site and block local redirects, frames and windows', async ({
  browserName: _browserName,
}, info) => {
  const requests = []
  let first
  let second
  let local
  const server = createServer((request, response) => {
    response.setHeader('Access-Control-Allow-Origin', 'app://distributed')
    response.setHeader('Access-Control-Allow-Credentials', 'true')
    requests.push({
      host: request.headers.host,
      path: request.url,
      cookie: request.headers.cookie ?? '',
    })
    const url = new URL(request.url, first)
    if (url.pathname === '/hub-login') {
      response.setHeader('Set-Cookie', 'hub-secret=operator; HttpOnly; Path=/')
      response.end('logged in')
    } else if (url.pathname === '/redirect') {
      response.writeHead(302, { Location: `${second}/page` }).end()
    } else if (url.pathname === '/local-redirect') {
      response.writeHead(302, { Location: `${local}/blocked-redirect` }).end()
    } else if (url.pathname === '/favicon.ico') response.writeHead(204).end()
    else {
      response.setHeader('Content-Type', 'text/html')
      response.end(`<!doctype html><title>Public page</title><h1>${request.headers.host}</h1>
        <a href="${first}/redirect">Cross-site redirect</a>
        <a href="${first}/page" target="_blank">Cross-site window</a>
        <a href="${first}/local-redirect">Local redirect</a>
        <a href="${local}/blocked-window" target="_blank">Local window</a>
        <a href="${local}/blocked-navigation">Local navigation</a>`)
    }
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  const port = server.address().port
  first = `http://first.public.test:${port}`
  second = `http://second.public.test:${port}`
  local = `http://127.0.0.1:${port}`
  const app = await electron.launch({
    executablePath: electronPath,
    args: [
      `--user-data-dir=${info.outputPath('public-user-data')}`,
      '--no-proxy-server',
      '--host-resolver-rules=MAP first.public.test 127.0.0.1, MAP second.public.test 127.0.0.1',
      '.',
    ],
  })
  try {
    const owner = await app.firstWindow()
    await owner.waitForURL('app://distributed/')
    await owner.evaluate(() => {
      globalThis.publicStates = []
      globalThis.publicWindows = []
      globalThis.distributedDesktop.browser.onNewWindow((request) =>
        globalThis.publicWindows.push(request),
      )
      globalThis.distributedDesktop.browser.onState((state) => globalThis.publicStates.push(state))
    })
    await owner.evaluate(
      (url) => globalThis.distributedDesktop.request({ url, method: 'GET', headers: [] }),
      `${first}/hub-login`,
    )
    const initial = await owner.evaluate(
      (url) =>
        globalThis.distributedDesktop.browser.create({
          kind: 'public',
          id: 'public',
          title: 'Docs',
          url,
        }),
      `${first}/page`,
    )
    expect(initial).toMatchObject({ id: 'public', title: 'Docs', url: `${first}/page` })
    const loaded = async (url) =>
      expect
        .poll(() => owner.evaluate(() => globalThis.publicStates.at(-1)))
        .toMatchObject({ id: 'public', url, loading: false })
    await loaded(`${first}/page`)
    const page = (await app.windows()).find((candidate) => candidate.url() === `${first}/page`)
    expect(page).toBeDefined()
    await owner.evaluate(() =>
      globalThis.distributedDesktop.browser.show({
        id: 'public',
        bounds: { x: 0, y: 80, width: 700, height: 500 },
      }),
    )
    expect(
      await page.evaluate(() => ({
        process: typeof process,
        require: typeof require,
        bridge: typeof globalThis.distributedDesktop,
      })),
    ).toEqual({ process: 'undefined', require: 'undefined', bridge: 'undefined' })
    expect(
      await app.evaluate(({ BrowserWindow }) => {
        const owner = BrowserWindow.getAllWindows()[0]
        const view = owner.contentView.children.find(
          (child) => child.webContents && child.webContents !== owner.webContents,
        )
        const prefs = view.webContents.getLastWebPreferences()
        return {
          sandbox: prefs.sandbox,
          nodeIntegration: prefs.nodeIntegration,
          contextIsolation: prefs.contextIsolation,
          preload: prefs.preload ?? '',
          isolated: view.webContents.session !== owner.webContents.session,
        }
      }),
    ).toEqual({
      sandbox: true,
      nodeIntegration: false,
      contextIsolation: true,
      preload: '',
      isolated: true,
    })
    await page.getByRole('link', { name: 'Cross-site redirect', exact: true }).click()
    await loaded(`${second}/page`)
    await expect(page.getByRole('heading')).toHaveText(`second.public.test:${port}`)
    await page.getByRole('link', { name: 'Cross-site window', exact: true }).click()
    await expect
      .poll(() => owner.evaluate(() => globalThis.publicWindows))
      .toEqual([{ openerId: 'public', url: `${first}/page` }])
    expect(page.url()).toBe(`${second}/page`)
    expect(await app.windows()).toHaveLength(2)
    await owner.evaluate(
      (url) =>
        globalThis.distributedDesktop.browser.create({
          openerId: 'public',
          kind: 'relay',
          id: 'public-child',
          title: 'Child',
          url,
        }),
      `${first}/page`,
    )
    await expect
      .poll(() =>
        owner.evaluate(() =>
          globalThis.publicStates.findLast((state) => state.id === 'public-child'),
        ),
      )
      .toMatchObject({ url: `${first}/page`, loading: false })
    const child = (await app.windows()).find(
      (candidate) => candidate !== page && candidate.url() === `${first}/page`,
    )
    await child.evaluate((url) => {
      location.href = url
    }, `${second}/page`)
    await expect
      .poll(() =>
        owner.evaluate(() =>
          globalThis.publicStates.findLast((state) => state.id === 'public-child'),
        ),
      )
      .toMatchObject({ url: `${second}/page`, loading: false })
    await owner.evaluate(() => globalThis.distributedDesktop.browser.close('public-child'))
    await page.evaluate((url) => {
      location.href = url
    }, `${first}/page`)
    await loaded(`${first}/page`)
    const blocked = async () =>
      expect
        .poll(() => owner.evaluate(() => globalThis.publicStates.at(-1)?.error))
        .toBe('Localhost redirects are not supported')
    const reload = async () => {
      await owner.evaluate(() => globalThis.distributedDesktop.browser.command('public', 'reload'))
      await loaded(`${first}/page`)
      expect(await owner.evaluate(() => globalThis.publicStates.at(-1)?.error)).toBeUndefined()
    }
    for (const name of ['Local redirect', 'Local window', 'Local navigation']) {
      await page.getByRole('link', { name, exact: true }).click({ noWaitAfter: true })
      await blocked()
      expect(page.url()).toBe(`${first}/page`)
      await reload()
    }
    await page.evaluate((url) => {
      const frame = document.createElement('iframe')
      frame.src = url
      document.body.append(frame)
    }, `${second}/page`)
    await expect.poll(() => page.frames().map((frame) => frame.url())).toContain(`${second}/page`)
    for (const host of ['127.0.0.1', '[::ffff:127.0.0.1]', 'sub.localhost.']) {
      await page.evaluate((url) => {
        const frame = document.createElement('iframe')
        frame.src = url
        document.body.append(frame)
      }, `http://${host}:${port}/blocked-frame`)
      await blocked()
      await reload()
    }
    // A redirect inside a subframe also crosses the native request policy.
    await page.evaluate((url) => {
      const frame = document.createElement('iframe')
      frame.src = url
      document.body.append(frame)
    }, `${second}/local-redirect`)
    await blocked()
    for (const url of [
      `${local}/blocked-initial`,
      `http://[::ffff:127.0.0.1]:${port}/blocked-initial`,
      'https://user:secret@public.test/',
    ]) {
      await expect(
        owner.evaluate(
          (url) =>
            globalThis.distributedDesktop.browser.create({
              kind: 'public',
              id: 'invalid',
              title: 'Invalid',
              url,
            }),
          url,
        ),
      ).rejects.toThrow(/Localhost redirects|absolute HTTP/)
    }
    expect(requests.filter((request) => request.path.startsWith('/blocked'))).toEqual([])
    expect(
      requests
        .filter((request) => request.path !== '/hub-login')
        .every((request) => request.cookie === ''),
    ).toBe(true)
    expect(await app.windows()).toHaveLength(2)
  } finally {
    await app.close()
    server.closeAllConnections()
    await new Promise((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  }
})
