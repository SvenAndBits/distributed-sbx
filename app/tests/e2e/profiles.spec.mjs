import { readFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { join } from 'node:path'

import { _electron as electron, expect, test } from '@playwright/test'
import electronPath from 'electron'

import {
  captureProfileFailure,
  createProfileTimeline,
  profileIdentifier,
  profileSnapshot,
  rendererErrors,
  saveProfileDiagnostics,
  watchProfilePage,
} from './profile-diagnostics.mjs'

// Hub profiles in the real shell: one `app://<host>` origin per hub, the
// cookie jar keyed by profile, and removal deleting a profile's data. The two
// hubs are both on 127.0.0.1 on different ports with different session
// values: the case a hostname-keyed jar gets wrong, since Electron's jar
// ignores the port.

const sessionCookie = '__Host-distributed_session'
const createdAt = '2026-10-05T10:00:00Z'

// What the hub screen asks for on its first load, answered empty so it renders.
const firstLoad = {
  '/api/hub': { enrollUrl: '', version: '8.0.0' },
  '/api/overview': {
    topics: [],
    unreachable: [],
    ending: [],
    nodeNotices: {},
    browserRequests: [],
  },
  '/api/nodes': [],
  '/api/github': { linked: false, deviceFlow: false, connections: [] },
  '/api/google': {
    configured: false,
    connected: false,
    reconnectRequired: false,
    secretsAvailable: false,
    clientId: '',
    subject: '',
    email: '',
    revision: 0,
    updatedAt: createdAt,
  },
  '/api/project-moves': { moves: [] },
  '/api/project-icons': [],
  '/api/project-favorites': [],
  '/api/project-nodes': [],
  '/api/node-icons': [],
  '/api/github/repositories': { repositories: [], errors: [] },
}

/** A loopback hub that is logged in exactly while a request carries its own session value. */
async function fakeHub(
  name,
  { logoutFails = false, beforeAuthState, beforeNodes, timeline = createProfileTimeline() } = {},
) {
  const value = `${name}-session`
  const password = `${name}-password`
  const token = `${name}-token`
  const requests = []
  const logouts = []
  const authLifecycle = []
  const authResponses = []
  const server = createServer(async (request, response) => {
    const origin = request.headers.origin ?? ''
    if (origin !== '') response.setHeader('Access-Control-Allow-Origin', origin)
    response.setHeader('Access-Control-Allow-Credentials', 'true')
    // The shell's requests carry the profile's Origin, so a JSON POST is preflighted.
    if (request.method === 'OPTIONS') {
      response.setHeader('Access-Control-Allow-Headers', 'content-type, authorization')
      response.setHeader('Access-Control-Allow-Methods', 'GET, POST, OPTIONS')
      response.writeHead(204)
      response.end()
      return
    }
    const url = new URL(request.url, 'http://fake-hub')
    const chunks = []
    for await (const chunk of request) chunks.push(chunk)
    const body = Buffer.concat(chunks).toString()
    const cookie = request.headers.cookie ?? ''
    requests.push({
      path: url.pathname,
      method: request.method,
      cookie,
      origin,
    })
    const json = (answer, status = 200) => {
      response.writeHead(status, { 'Content-Type': 'application/json' })
      response.end(JSON.stringify(answer))
    }
    const authenticated = cookie.split(/;\s*/).includes(`${sessionCookie}=${value}`)

    if (url.pathname === '/api/auth/state') {
      const answer = authResponses.shift()
      const id = authLifecycle.filter((entry) => entry.event === 'arrival').length
      const record = (event) =>
        authLifecycle.push(
          timeline({
            id,
            event,
            authenticated,
            profile: profileIdentifier(origin),
          }),
        )
      record('arrival')
      response.once('finish', () => {
        record('finish')
        answer?.resolve({ completed: true, authenticated })
      })
      response.once('close', () => {
        record('close')
        // A disconnected request must not satisfy the helper's completed-response prerequisite.
        answer?.resolve({ completed: response.writableFinished, authenticated })
      })
      // Only gated regressions hold delivery; normal fixture replies remain immediate.
      if (beforeAuthState !== undefined) await beforeAuthState()
      json({ authenticated })
    } else if (url.pathname === '/api/auth/password' && request.method === 'POST') {
      if (JSON.parse(body).password !== password) {
        json({ error: 'The password is wrong' }, 401)
        return
      }
      response.setHeader(
        'Set-Cookie',
        `${sessionCookie}=${value}; Secure; HttpOnly; SameSite=Lax; Path=/; Max-Age=3600`,
      )
      json({ token })
    } else if (url.pathname === '/api/auth/logout' && request.method === 'POST') {
      logouts.push({ cookie, origin })
      if (logoutFails) {
        json({ error: 'The hub could not end the session' }, 500)
        return
      }
      response.setHeader(
        'Set-Cookie',
        `${sessionCookie}=; Secure; HttpOnly; SameSite=Lax; Path=/; Max-Age=-1`,
      )
      json({ authenticated: false })
    } else if (Object.hasOwn(firstLoad, url.pathname)) {
      if (url.pathname === '/api/nodes' && beforeNodes !== undefined) await beforeNodes()
      json(firstLoad[url.pathname])
    } else {
      json({ error: `${url.pathname} is not served by the test hub` }, 404)
    }
  })
  await new Promise((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', resolve)
  })
  return {
    origin: `http://127.0.0.1:${server.address().port}`,
    value,
    password,
    /** What diagnostics redact from the text they keep. */
    secrets: [value, password, token],
    requests,
    logouts,
    authLifecycle,
    /** Subscribe before navigation: only an auth request arriving after this call can answer. */
    nextAuthResponse: () => {
      const answer = Promise.withResolvers()
      authResponses.push(answer)
      return answer.promise
    },
    /** The session values this hub was ever sent, never another hub's. */
    sessions: () =>
      requests.flatMap((sent) =>
        sent.cookie
          .split(/;\s*/)
          .filter((pair) => pair.startsWith(`${sessionCookie}=`))
          .map((pair) => pair.slice(sessionCookie.length + 1)),
      ),
    authStates: () => requests.filter((sent) => sent.path === '/api/auth/state'),
    close: async () => {
      server.closeAllConnections()
      await new Promise((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
    },
  }
}

function launch(userData) {
  return electron.launch({
    executablePath: electronPath,
    args: [`--user-data-dir=${userData}`, '.'],
  })
}

const mintedOrigin = /^app:\/\/hub-[0-9a-f]{8}\/$/

function hostOf(window) {
  return new URL(window.url()).host
}

/** Fills the Add hub form, on the screen or in the dialog, and connects. */
async function connect(window, hub, alias) {
  await window.getByLabel('Hub address').fill(hub.origin)
  await window.getByLabel('Alias', { exact: true }).fill(alias)
  await window.getByLabel('Password').fill(hub.password)
  await window.getByRole('button', { name: 'Connect' }).click()
}

async function addFromDialog(window, hub, alias) {
  const from = hostOf(window)
  await window.getByRole('button', { name: 'Manage hubs' }).click()
  await window
    .getByRole('dialog', { name: 'Hubs' })
    .getByRole('button', { name: 'Add hub' })
    .click()
  await connect(window.getByRole('dialog', { name: 'Add hub' }), hub, alias)
  await window.waitForURL((url) => mintedOrigin.test(url.href) && url.host !== from)
  return hostOf(window)
}

function tabs(window) {
  return window.getByRole('tablist', { name: 'Hubs' }).getByRole('tab')
}

/** Clicks a hub tab and waits until the hub behind it has answered the new page. */
async function switchTo(window, alias, host, hub, checkingScreens = () => {}) {
  const answer = hub.nextAuthResponse()
  await tabs(window).filter({ hasText: alias }).click()
  await window.waitForURL(`app://${host}/`)
  expect(await answer).toEqual({ completed: true, authenticated: true })
  checkingScreens()
  await expect(window.getByRole('navigation', { name: 'Screens' })).toBeVisible()
}

function jar(electronApp, domain) {
  return electronApp.evaluate(async ({ session }, domain) => {
    const cookies = await session
      .fromPartition('persist:distributed')
      .cookies.get(domain === undefined ? {} : { domain })
    return cookies.map((cookie) => ({
      domain: cookie.domain,
      name: cookie.name,
      value: cookie.value,
    }))
  }, domain)
}

/**
 * What a profile's origin holds, read from a hidden window on the shell's own
 * session. An origin no profile owns answers 404, and the page still commits
 * at that origin, so its storage is readable.
 */
function originStorage(electronApp, host) {
  return electronApp.evaluate(async ({ BrowserWindow, session }, host) => {
    const window = new BrowserWindow({
      show: false,
      webPreferences: { session: session.fromPartition('persist:distributed') },
    })
    try {
      await window.loadURL(`app://${host}/`)
      return await window.webContents.executeJavaScript(`(async () => ({
          origin: location.origin,
          localStorage: localStorage.length,
          databases: (await indexedDB.databases()).map((database) => database.name),
        }))()`)
    } finally {
      window.destroy()
    }
  }, host)
}

/** Writes a key and an IndexedDB database into the page's origin, as a profile in use holds them. */
async function seedStorage(window, value) {
  await window.evaluate(async (value) => {
    localStorage.setItem('profiles-spec', value)
    await new Promise((resolve, reject) => {
      const request = indexedDB.open('profiles-spec', 1)
      request.onupgradeneeded = () => request.result.createObjectStore('hubs')
      request.onerror = () => reject(request.error)
      request.onsuccess = () => {
        request.result.close()
        resolve()
      }
    })
  }, value)
}

async function storedProfiles(userData) {
  return JSON.parse(await readFile(join(userData, 'profiles.json'), 'utf8'))
}

/** A request through the page's bridge: what it answered, or why it was refused. */
function bridgeRequest(window, request) {
  return window.evaluate(
    (request) =>
      globalThis.distributedDesktop.request({ method: 'GET', headers: [], ...request }).then(
        (response) => ({ status: response.status }),
        (error) => ({ refused: error.message }),
      ),
    request,
  )
}

/**
 * Asks the page to navigate itself to `url` and answers whether the shell
 * prevented it, read from `will-navigate` after the shell's own handler ran.
 * The listener is in place before the page is asked.
 */
async function pageNavigationPrevented(electronApp, window, url) {
  await electronApp.evaluate(({ BrowserWindow }, url) => {
    const contents = BrowserWindow.getAllWindows()[0].webContents
    globalThis.profilesSpecNavigation = new Promise((resolve) => {
      const seen = (event, target) => {
        if (target !== url) return
        contents.off('will-navigate', seen)
        resolve(event.defaultPrevented)
      }
      contents.on('will-navigate', seen)
    })
  }, url)
  await window.evaluate((url) => {
    location.href = url
  }, url)
  return electronApp.evaluate(() => globalThis.profilesSpecNavigation)
}

/** Opens the hub's trash popover in the manage dialog and confirms with `button`. */
async function removeFromDialog(window, alias, button) {
  await window.getByRole('button', { name: 'Manage hubs' }).click()
  await window
    .getByRole('dialog', { name: 'Hubs' })
    .getByRole('button', { name: `Remove ${alias}` })
    .click()
  await window.getByRole('button', { name: button, exact: true }).click()
}

test('hub profiles keep separate logins and validate request ownership', async () => {
  const userData = test.info().outputPath('user-data')
  const timeline = createProfileTimeline()
  const alpha = await fakeHub('alpha', { timeline })
  const bravo = await fakeHub('bravo', { timeline })
  const electronApp = await launch(userData)
  const events = []
  let window
  try {
    window = await electronApp.firstWindow()
    watchProfilePage(window, events, timeline)
    await window.waitForURL('app://distributed/')
    await expect(window.getByLabel('Hub address')).toBeVisible()
    await expect(tabs(window)).toHaveCount(0)

    await connect(window, alpha, 'Alpha')
    await window.waitForURL(mintedOrigin)
    const hostA = hostOf(window)
    await expect(tabs(window)).toHaveText(['Alpha'])
    await expect(window.getByRole('tab', { name: 'Alpha', selected: true })).toBeVisible()
    await expect(window.getByRole('navigation', { name: 'Screens' })).toBeVisible()
    await expect
      .poll(() => alpha.authStates().at(-1))
      .toMatchObject({
        cookie: `${sessionCookie}=${alpha.value}`,
        origin: `app://${hostA}`,
      })

    const hostB = await addFromDialog(window, bravo, 'Bravo')
    await expect(tabs(window)).toHaveText(['Alpha', 'Bravo'])
    await expect(window.getByRole('tab', { name: 'Bravo', selected: true })).toBeVisible()
    await expect(window.getByRole('navigation', { name: 'Screens' })).toBeVisible()
    await expect
      .poll(() => bravo.authStates().at(-1))
      .toMatchObject({
        cookie: `${sessionCookie}=${bravo.value}`,
        origin: `app://${hostB}`,
      })

    await switchTo(window, 'Alpha', hostA, alpha)
    expect(alpha.authStates().at(-1).cookie).toBe(`${sessionCookie}=${alpha.value}`)
    await switchTo(window, 'Bravo', hostB, bravo)
    expect(bravo.authStates().at(-1).cookie).toBe(`${sessionCookie}=${bravo.value}`)
    await switchTo(window, 'Alpha', hostA, alpha)
    expect(alpha.authStates().at(-1).cookie).toBe(`${sessionCookie}=${alpha.value}`)
    expect(new Set(alpha.sessions())).toEqual(new Set([alpha.value]))
    expect(new Set(bravo.sessions())).toEqual(new Set([bravo.value]))

    // One profile per hub origin: the main process refuses it before any login.
    const loginsBefore = alpha.requests.filter((sent) => sent.path === '/api/auth/password').length
    await window.getByRole('button', { name: 'Manage hubs' }).click()
    await window
      .getByRole('dialog', { name: 'Hubs' })
      .getByRole('button', { name: 'Add hub' })
      .click()
    const adding = window.getByRole('dialog', { name: 'Add hub' })
    await connect(adding, alpha, 'Alpha again')
    await expect(adding.getByRole('alert')).toContainText(
      `a profile for ${alpha.origin} already exists`,
    )
    expect(alpha.requests.filter((sent) => sent.path === '/api/auth/password')).toHaveLength(
      loginsBefore,
    )
    await adding.getByRole('button', { name: 'Cancel' }).click()
    await expect(adding).toBeHidden()
    // The modal makes the header inert, so the tabs are read once it is closed.
    await window.getByRole('dialog', { name: 'Hubs' }).getByRole('button', { name: 'Done' }).click()
    await expect(tabs(window)).toHaveText(['Alpha', 'Bravo'])
    expect(window.url()).toBe(`app://${hostA}/`)

    // The bridge's guards, asked from the page directly. A named profile must exist.
    expect(
      await bridgeRequest(window, {
        url: `${alpha.origin}/api/auth/state`,
        profile: 'hub-deadbeef',
      }),
    ).toEqual({ refused: expect.stringContaining('no profile hub-deadbeef') })
    // A request on a profile's behalf goes to that profile's hub only.
    const alphaSeen = alpha.requests.length
    expect(
      await bridgeRequest(window, { url: `${alpha.origin}/api/auth/state`, profile: hostB }),
    ).toEqual({ refused: expect.stringContaining(`profile ${hostB} is for ${bravo.origin}`) })
    // The hub screen polls its own hub meanwhile, so the count can move; what
    // must not appear is Bravo's session on Alpha's doorstep.
    for (const request of alpha.requests.slice(alphaSeen)) {
      expect(request.cookie).not.toContain(bravo.value)
    }
    // The page's own request to another origin goes out without the page's cookies.
    expect(await bridgeRequest(window, { url: `${bravo.origin}/api/auth/state` })).toEqual({
      status: 200,
    })
    expect(bravo.authStates().at(-1)).toMatchObject({ cookie: '', origin: `app://${hostA}` })
  } catch (error) {
    await captureProfileFailure(test.info(), window, [alpha, bravo], events, error)
  } finally {
    await test.step('Close Electron', () => electronApp.close())
    await alpha.close()
    await bravo.close()
  }
})

test('profile removal clears its storage and preserves the other profile through restart', async () => {
  const userData = test.info().outputPath('user-data')
  const timeline = createProfileTimeline()
  const alpha = await fakeHub('alpha', { timeline })
  const bravo = await fakeHub('bravo', { timeline })
  let electronApp = await launch(userData)
  const events = []
  let window
  try {
    window = await electronApp.firstWindow()
    watchProfilePage(window, events, timeline)
    await window.waitForURL('app://distributed/')
    await connect(window, alpha, 'Alpha')
    await window.waitForURL(mintedOrigin)
    const hostA = hostOf(window)
    await expect(window.getByRole('navigation', { name: 'Screens' })).toBeVisible()
    // Seed Alpha before opening Bravo, so storage isolation needs no redundant switches.
    await seedStorage(window, 'alpha')
    const hostB = await addFromDialog(window, bravo, 'Bravo')
    await expect(window.getByRole('navigation', { name: 'Screens' })).toBeVisible()
    expect(await window.evaluate(() => localStorage.getItem('profiles-spec'))).toBeNull()
    await seedStorage(window, 'bravo')
    await switchTo(window, 'Alpha', hostA, alpha)
    expect(await window.evaluate(() => localStorage.getItem('profiles-spec'))).toBe('alpha')

    // Preconditions: Bravo holds storage, an IndexedDB database and its login.
    const before = await originStorage(electronApp, hostB)
    expect(before.origin).toBe(`app://${hostB}`)
    expect(before.localStorage).toBeGreaterThan(0)
    expect(before.databases).toContain('profiles-spec')
    expect(await jar(electronApp, `${hostB}.profile.invalid`)).toEqual([
      {
        domain: `${hostB}.profile.invalid`,
        name: sessionCookie,
        value: bravo.value,
      },
    ])

    await removeFromDialog(window, 'Bravo', 'Remove')
    const hubs = window.getByRole('dialog', { name: 'Hubs' })
    await expect(hubs.getByRole('textbox', { name: /^Alias for / })).toHaveCount(1)
    await hubs.getByRole('button', { name: 'Done' }).click()
    await expect(tabs(window)).toHaveText(['Alpha'])
    expect(bravo.logouts).toEqual([
      { cookie: `${sessionCookie}=${bravo.value}`, origin: `app://${hostA}` },
    ])
    expect(window.url()).toBe(`app://${hostA}/`)
    const after = await originStorage(electronApp, hostB)
    expect(after).toEqual({
      origin: `app://${hostB}`,
      localStorage: 0,
      databases: [],
    })
    expect(await jar(electronApp, `${hostB}.profile.invalid`)).toEqual([])
    expect(await jar(electronApp, `${hostA}.profile.invalid`)).toEqual([
      {
        domain: `${hostA}.profile.invalid`,
        name: sessionCookie,
        value: alpha.value,
      },
    ])
    expect(await storedProfiles(userData)).toEqual({
      active: hostA,
      profiles: [
        {
          host: hostA,
          url: alpha.origin,
          alias: 'Alpha',
          color: expect.any(String),
        },
      ],
    })

    // The active profile, its tabs and its login survive a restart.
    await electronApp.close()
    electronApp = await launch(userData)
    window = await electronApp.firstWindow()
    watchProfilePage(window, events, timeline)
    await window.waitForURL(`app://${hostA}/`)
    await expect(tabs(window)).toHaveText(['Alpha'])
    await expect(window.getByRole('tab', { name: 'Alpha', selected: true })).toBeVisible()
    await expect(window.getByRole('navigation', { name: 'Screens' })).toBeVisible()
    expect(await window.evaluate(() => localStorage.getItem('profiles-spec'))).toBe('alpha')
    expect(new Set(alpha.sessions())).toEqual(new Set([alpha.value]))
  } catch (error) {
    await captureProfileFailure(test.info(), window, [alpha, bravo], events, error)
  } finally {
    await test.step('Close Electron', () => electronApp.close())
    await alpha.close()
    await bravo.close()
  }
})

test('profile switches clear history and refuse renderer navigation to another profile', async () => {
  const alpha = await fakeHub('alpha')
  const bravo = await fakeHub('bravo')
  const electronApp = await launch(test.info().outputPath('user-data'))
  try {
    const window = await electronApp.firstWindow()
    await window.waitForURL('app://distributed/')
    await connect(window, alpha, 'Alpha')
    await window.waitForURL(mintedOrigin)
    const hostA = hostOf(window)
    const hostOther = await addFromDialog(window, bravo, 'Bravo')
    await switchTo(window, 'Alpha', hostA, alpha)
    // Every profile navigation starts the window's history over.
    expect(
      await electronApp.evaluate(({ BrowserWindow }) =>
        BrowserWindow.getAllWindows()[0].webContents.navigationHistory.canGoBack(),
      ),
    ).toBe(false)
    expect(await pageNavigationPrevented(electronApp, window, `app://${hostOther}/`)).toBe(true)
    expect(window.url()).toBe(`app://${hostA}/`)
    expect(await window.evaluate(() => location.host)).toBe(hostA)
  } finally {
    await test.step('Close Electron', () => electronApp.close())
    await alpha.close()
    await bravo.close()
  }
})

for (const outcome of ['authenticated', 'logged out', 'crashed']) {
  test(`profile switch waits for the auth answer before checking screens: ${outcome}`, async () => {
    let delivery = Promise.withResolvers()
    delivery.resolve()
    let arrival
    const timeline = createProfileTimeline()
    const alpha = await fakeHub('alpha', {
      beforeAuthState: () => {
        arrival?.resolve()
        return delivery.promise
      },
      timeline,
    })
    const bravo = await fakeHub('bravo', { timeline })
    const electronApp = await launch(test.info().outputPath('user-data'))
    const events = []
    let window
    let operation
    try {
      window = await electronApp.firstWindow()
      watchProfilePage(window, events, timeline)
      await window.waitForURL('app://distributed/')
      await connect(window, alpha, 'Alpha')
      await window.waitForURL(mintedOrigin)
      const hostA = hostOf(window)
      await expect(window.getByRole('navigation', { name: 'Screens' })).toBeVisible()
      await addFromDialog(window, bravo, 'Bravo')
      await expect(window.getByRole('tab', { name: 'Bravo', selected: true })).toBeVisible()
      await expect(window.getByRole('navigation', { name: 'Screens' })).toBeVisible()

      if (outcome === 'logged out') {
        await electronApp.evaluate(
          async ({ session }, { host, name }) => {
            const cookies = session.fromPartition('persist:distributed').cookies
            await cookies.remove(`https://${host}.profile.invalid/`, name)
            await cookies.flushStore()
          },
          { host: hostA, name: sessionCookie },
        )
      }
      const asked = alpha.authStates().length
      delivery = Promise.withResolvers()
      arrival = Promise.withResolvers()
      const navigationReady = Promise.withResolvers()
      // Keep real UI calls, but establish arrival before the helper can start its auth wait.
      const switchingPage = {
        getByRole: (...args) => window.getByRole(...args),
        waitForURL: async (...args) => {
          await window.waitForURL(...args)
          await arrival.promise
          navigationReady.resolve()
        },
      }
      let checkingScreens = false
      operation = switchTo(switchingPage, 'Alpha', hostA, alpha, () => {
        checkingScreens = true
      }).then(
        () => ({ passed: true }),
        (error) => ({ error }),
      )
      await navigationReady.promise
      // Arrival now precedes even an arrival poll's first predicate: no polling backoff can hide it.
      // This native round trip lets its resolved continuations run while the response stays held.
      expect(await window.evaluate(() => document.readyState)).toBe('complete')
      expect(alpha.authStates().length).toBeGreaterThan(asked)
      expect(alpha.authLifecycle.at(-1)).toMatchObject({ event: 'arrival' })
      expect(checkingScreens).toBe(false)
      await expect(window.getByRole('navigation', { name: 'Screens' })).not.toBeVisible()

      if (outcome === 'crashed') {
        const crashed = window.waitForEvent('crash')
        await electronApp.evaluate(({ BrowserWindow }) => {
          BrowserWindow.getAllWindows()[0].webContents.forcefullyCrashRenderer()
        })
        await crashed
      }
      delivery.resolve()
      const result = await operation
      if (outcome === 'authenticated') {
        expect(result).toEqual({ passed: true })
        expect(checkingScreens).toBe(true)
      } else {
        expect(result.error).toBeInstanceOf(Error)
        expect(result.error.message).toContain(
          outcome === 'logged out' ? 'authenticated' : 'toBeVisible',
        )
        expect(checkingScreens).toBe(outcome === 'crashed')
      }
    } catch (error) {
      await captureProfileFailure(test.info(), window, [alpha, bravo], events, error)
    } finally {
      delivery.resolve()
      await operation
      await electronApp.close()
      await alpha.close()
      await bravo.close()
    }
  })
}

test('profile diagnostics distinguish pending authentication, login and renderer errors', async () => {
  const delivery = Promise.withResolvers()
  const timeline = createProfileTimeline()
  const alpha = await fakeHub('alpha', { beforeAuthState: () => delivery.promise, timeline })
  const electronApp = await launch(test.info().outputPath('user-data'))
  try {
    const window = await electronApp.firstWindow()
    const events = []
    watchProfilePage(window, events, timeline)
    await window.waitForURL('app://distributed/')
    await connect(window, alpha, 'Alpha')
    await window.waitForURL(mintedOrigin)
    const host = hostOf(window)
    await expect.poll(() => alpha.authLifecycle.length).toBe(1)
    const pending = await profileSnapshot(window, [alpha], events)
    expect(pending.renderer).toMatchObject({
      url: `app://${host}/`,
      readyState: 'complete',
      screens: { present: false, visible: false },
      login: { present: false, visible: false },
    })
    expect(pending.auth).toEqual([
      [
        {
          id: 0,
          event: 'arrival',
          authenticated: true,
          profile: host,
          atMs: expect.any(Number),
        },
      ],
    ])
    const navigation = pending.events.findLast((entry) => entry.event === 'navigation')
    expect(navigation.profile).toBe(host)
    expect(navigation.atMs).toBeGreaterThanOrEqual(0)

    delivery.resolve()
    await expect(window.getByRole('navigation', { name: 'Screens' })).toBeVisible()
    await expect
      .poll(() => alpha.authLifecycle.map((entry) => entry.event))
      .toEqual(['arrival', 'finish', 'close'])
    await electronApp.evaluate(
      async ({ session }, { host, name }) => {
        const cookies = session.fromPartition('persist:distributed').cookies
        await cookies.remove(`https://${host}.profile.invalid/`, name)
        await cookies.flushStore()
      },
      { host, name: sessionCookie },
    )
    await window.reload()
    await expect(window.getByLabel('Password')).toBeVisible()
    const loggedOut = await profileSnapshot(window, [alpha], events)
    expect(loggedOut.renderer).toMatchObject({
      screens: { present: false, visible: false },
      login: { present: true, visible: true },
    })
    expect(loggedOut.auth[0].at(-1)).toMatchObject({ authenticated: false })

    const failed = window.waitForEvent('pageerror')
    const logged = window.waitForEvent('console', (message) => message.type() === 'error')
    await window.evaluate((secrets) => {
      console.error(`diagnostic fixture console error ${secrets.join(' ')}`)
      queueMicrotask(() => {
        throw new Error(`diagnostic fixture error ${secrets.join(' ')}`)
      })
    }, alpha.secrets)
    await failed
    await logged
    await saveProfileDiagnostics(test.info(), window, [alpha], events)
    const json = await readFile(test.info().outputPath('profile-switch-diagnostics.json'), 'utf8')
    const redactedSecrets = alpha.secrets.map(() => '[redacted]').join(' ')
    expect(JSON.parse(json).events).toContainEqual({
      event: 'pageerror',
      profile: host,
      message: `diagnostic fixture error ${redactedSecrets}`,
      stack: expect.stringContaining(`Error: diagnostic fixture error ${redactedSecrets}`),
      atMs: expect.any(Number),
    })
    expect(JSON.parse(json).events).toContainEqual({
      event: 'console',
      profile: host,
      text: `diagnostic fixture console error ${redactedSecrets}`,
      atMs: expect.any(Number),
    })
    expect(rendererErrors(events, [alpha])).toEqual([
      expect.stringMatching(
        /^console error at \d+ ms on hub-[0-9a-f]{8}: diagnostic fixture console error( \[redacted\]){3}$/,
      ),
      expect.stringMatching(
        /^pageerror at \d+ ms on hub-[0-9a-f]{8}: Error: diagnostic fixture error( \[redacted\]){3}\n/,
      ),
    ])
    for (const secret of alpha.secrets) {
      expect(json).not.toContain(secret)
    }
    const png = await readFile(test.info().outputPath('profile-switch.png'))
    expect(png.subarray(0, 8)).toEqual(Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]))
  } finally {
    delivery.resolve()
    await electronApp.close()
    await alpha.close()
  }
})

// The hub screen asks for nodes and the overview at once. Until the nodes
// answer it shows the topic sidebar, drawn from the overview; once an empty
// fleet answers, the first-run screen replaces it. Holding the nodes makes
// the sidebar render the overview on every run, not on whichever reply wins.
test('the topic sidebar renders the overview while the node list is pending', async () => {
  const nodes = Promise.withResolvers()
  const timeline = createProfileTimeline()
  const alpha = await fakeHub('alpha', { beforeNodes: () => nodes.promise, timeline })
  const electronApp = await launch(test.info().outputPath('user-data'))
  const events = []
  let window
  try {
    window = await electronApp.firstWindow()
    watchProfilePage(window, events, timeline)
    await window.waitForURL('app://distributed/')
    await connect(window, alpha, 'Alpha')
    await window.waitForURL(mintedOrigin)
    await expect(window.getByRole('navigation', { name: 'Topics' })).toBeVisible()
    await expect(window.getByRole('navigation', { name: 'Screens' })).toBeVisible()
    expect(alpha.requests.filter((sent) => sent.path === '/api/nodes')).not.toHaveLength(0)
    nodes.resolve()
    await expect(window.getByRole('navigation', { name: 'Topics' })).toBeHidden()
    await expect(window.getByRole('navigation', { name: 'Screens' })).toBeVisible()
    expect(events.filter((entry) => entry.event === 'pageerror')).toEqual([])
  } catch (error) {
    await captureProfileFailure(test.info(), window, [alpha], events, error)
  } finally {
    nodes.resolve()
    await electronApp.close()
    await alpha.close()
  }
})

test('a hub whose logout fails is removed anyway on request', async () => {
  const alpha = await fakeHub('alpha')
  const bravo = await fakeHub('bravo', { logoutFails: true })
  const electronApp = await launch(test.info().outputPath('user-data'))
  try {
    const window = await electronApp.firstWindow()
    await window.waitForURL('app://distributed/')
    await connect(window, alpha, 'Alpha')
    await window.waitForURL(mintedOrigin)
    const hostA = hostOf(window)
    const hostB = await addFromDialog(window, bravo, 'Bravo')
    await switchTo(window, 'Alpha', hostA, alpha)
    expect(await jar(electronApp, `${hostB}.profile.invalid`)).toHaveLength(1)

    await removeFromDialog(window, 'Bravo', 'Remove')
    const popover = window.getByRole('dialog', { name: 'Remove Bravo?' })
    await expect(popover.getByRole('alert')).toContainText(
      `Could not log out of ${new URL(bravo.origin).host}`,
    )
    expect(bravo.logouts).toHaveLength(1)
    const hubs = window.getByRole('dialog', { name: 'Hubs' })
    await expect(hubs.getByRole('textbox', { name: /^Alias for / })).toHaveCount(2)

    await popover.getByRole('button', { name: 'Remove anyway' }).click()
    await expect(hubs.getByRole('textbox', { name: /^Alias for / })).toHaveCount(1)
    await hubs.getByRole('button', { name: 'Done' }).click()
    await expect(tabs(window)).toHaveText(['Alpha'])
    expect(bravo.logouts).toHaveLength(1)
    expect(await jar(electronApp, `${hostB}.profile.invalid`)).toEqual([])
    expect(await originStorage(electronApp, hostB)).toMatchObject({
      localStorage: 0,
    })
  } finally {
    await electronApp.close()
    await alpha.close()
    await bravo.close()
  }
})

test('an install from before profiles becomes the distributed profile', async () => {
  const userData = test.info().outputPath('user-data')
  const alpha = await fakeHub('alpha')
  const electronApp = await launch(userData)
  try {
    const window = await electronApp.firstWindow()
    await window.waitForURL('app://distributed/')
    await expect(window.getByLabel('Hub address')).toBeVisible()

    // What the shell before profiles left behind: the hub address in the
    // bootstrap origin's storage, and the login under the hub's own hostname
    // (loopback stored as https, as the old jar did).
    await window.evaluate((origin) => {
      localStorage.setItem('distributed.hub', origin)
    }, alpha.origin)
    await seedStorage(window, 'kept')
    await electronApp.evaluate(
      async ({ session }, { name, value }) => {
        const cookies = session.fromPartition('persist:distributed').cookies
        await cookies.set({
          url: 'https://127.0.0.1/',
          name,
          value,
          path: '/',
          secure: true,
          httpOnly: true,
          sameSite: 'lax',
          expirationDate: Date.now() / 1000 + 3600,
        })
        await cookies.flushStore()
      },
      { name: sessionCookie, value: alpha.value },
    )
    expect(await jar(electronApp)).toEqual([
      { domain: '127.0.0.1', name: sessionCookie, value: alpha.value },
    ])

    await window.reload()
    await expect(window.getByRole('navigation', { name: 'Screens' })).toBeVisible()
    expect(window.url()).toBe('app://distributed/')
    await expect(tabs(window)).toHaveText(['127.0.0.1'])
    await expect(window.getByRole('tab', { name: '127.0.0.1', selected: true })).toBeVisible()
    expect(await storedProfiles(userData)).toEqual({
      active: 'distributed',
      profiles: [
        {
          host: 'distributed',
          url: alpha.origin,
          alias: '127.0.0.1',
          color: 'blue',
        },
      ],
    })
    expect(alpha.authStates().at(-1)).toMatchObject({
      cookie: `${sessionCookie}=${alpha.value}`,
      origin: 'app://distributed',
    })
    expect(await window.evaluate(() => localStorage.getItem('profiles-spec'))).toBe('kept')
    expect(await jar(electronApp)).toEqual([
      {
        domain: 'distributed.profile.invalid',
        name: sessionCookie,
        value: alpha.value,
      },
    ])

    // The adopted profile is the sole one: removing it clears the bootstrap
    // origin and reloads it as the Add hub screen.
    await removeFromDialog(window, '127.0.0.1', 'Remove')
    await expect(window.getByLabel('Hub address')).toBeVisible()
    expect(window.url()).toBe('app://distributed/')
    expect(alpha.logouts).toEqual([
      {
        cookie: `${sessionCookie}=${alpha.value}`,
        origin: 'app://distributed',
      },
    ])
    expect(await storedProfiles(userData)).toEqual({
      active: null,
      profiles: [],
    })
    expect(await jar(electronApp)).toEqual([])
    // Storage was cleared while the old page was still alive (the adopted
    // profile reloads after its data is gone), so the page could have written
    // again; the whole origin is checked, IndexedDB included.
    const cleared = await originStorage(electronApp, 'distributed')
    expect(cleared.localStorage).toBe(0)
    expect(cleared.databases).not.toContain('profiles-spec')
  } finally {
    await electronApp.close()
    await alpha.close()
  }
})

test('removing the sole profile returns to the Add hub screen', async () => {
  const userData = test.info().outputPath('user-data')
  const alpha = await fakeHub('alpha')
  const electronApp = await launch(userData)
  try {
    const window = await electronApp.firstWindow()
    await window.waitForURL('app://distributed/')
    await connect(window, alpha, 'Alpha')
    await window.waitForURL(mintedOrigin)
    const hostA = hostOf(window)
    await expect(window.getByRole('navigation', { name: 'Screens' })).toBeVisible()
    await seedStorage(window, 'alpha')
    expect(await jar(electronApp)).toEqual([
      {
        domain: `${hostA}.profile.invalid`,
        name: sessionCookie,
        value: alpha.value,
      },
    ])

    await removeFromDialog(window, 'Alpha', 'Remove')
    await window.waitForURL('app://distributed/')
    await expect(window.getByLabel('Hub address')).toBeVisible()
    await expect(tabs(window)).toHaveCount(0)
    expect(alpha.logouts).toEqual([
      { cookie: `${sessionCookie}=${alpha.value}`, origin: `app://${hostA}` },
    ])
    expect(await storedProfiles(userData)).toEqual({
      active: null,
      profiles: [],
    })
    expect(await jar(electronApp)).toEqual([])
    expect(await originStorage(electronApp, hostA)).toEqual({
      origin: `app://${hostA}`,
      localStorage: 0,
      databases: [],
    })
  } finally {
    await electronApp.close()
    await alpha.close()
  }
})
