import { mkdirSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'

import { chromium, type FullConfig, request } from '@playwright/test'

import { publishFleet } from './fleet.ts'
import { type Fixture, fixtureChromiumArgs, SELF_SIGNED, start } from './setup.ts'

/**
 * One app, one hub and three nodes per worker for the whole run, brought up
 * before the browsers open, and one already-connected browser state per fleet
 * saved for the tests that are not about getting in.
 *
 * Tests stop nodes and change account-wide state, so no two running tests may
 * share a fleet: each worker gets its own, published under its parallel index
 * (`fleet.ts`). Browser state lives in the run's output directory, one file
 * per fleet.
 */

/** A fleet's browser state lives beside the run's test artifacts. */
export const loggedInState = (outputDir: string, fleet: number) =>
  join(outputDir, `logged-in-${fleet}.json`)

export default async function globalSetup(config: FullConfig): Promise<() => Promise<void>> {
  const started = await Promise.allSettled(
    Array.from({ length: config.workers }, async (_, index) => {
      const running = await start()
      try {
        await prepareFixture(running.fixture)
        await connected(
          running.fixture,
          config.projects.map((project) => loggedInState(project.outputDir, index)),
        )
      } catch (error) {
        await running.stop()
        throw error
      }
      publishFleet(index, running.fixture)
      return running.stop
    }),
  )
  const stops = started.flatMap((fleet) => (fleet.status === 'fulfilled' ? [fleet.value] : []))
  const stopAll = async (): Promise<void> => {
    await Promise.all(stops.map((stop) => stop()))
  }
  const failed = started.find((fleet) => fleet.status === 'rejected')
  if (failed !== undefined) {
    await stopAll()
    throw failed.reason
  }

  return stopAll
}

/**
 * The account-wide state every test starts from.
 *
 * A hub with no GitHub account linked cannot start a topic, so the account is
 * linked here for every test that is about something else. The unlinked state
 * is a test of its own, and it unlinks and links back within itself.
 * A terminal in these tests types at /bin/sh: the hub's default list would
 * pick whatever fish or zsh whoever is running the suite happens to have, and
 * a test that types `pwd` at fish and at bash is a test with two answers.
 */
async function prepareFixture(fixture: Fixture): Promise<void> {
  const api = await request.newContext({
    baseURL: fixture.hub,
    // A dedicated fleet must not inherit another hub's test storage state.
    storageState: { cookies: [], origins: [] },
    extraHTTPHeaders: { authorization: `Bearer ${fixture.token}` },
    ...SELF_SIGNED,
  })
  try {
    const shells = await api.put('/api/settings/shells', {
      data: {
        entries: [
          { kind: 'custom', enabled: true, paths: ['/bin/sh'], args: ['-l'] },
          { kind: 'fish', enabled: false },
          { kind: 'zsh', enabled: false },
          { kind: 'bash', enabled: false },
          { kind: 'nu', enabled: false },
          { kind: 'sh', enabled: true },
        ],
      },
    })
    if (!shells.ok())
      throw new Error(`seed the shell list: ${shells.status()} ${await shells.text()}`)
    const linked = await api.put('/api/github', { data: { token: 'ghp_pasted-by-the-operator' } })
    if (!linked.ok()) {
      // Fixture diagnostics must identify upstream failures without credentials.
      const body = (await linked.text())
        .replaceAll('ghp_pasted-by-the-operator', '[redacted]')
        .replaceAll(fixture.token, '[redacted]')
        .replaceAll(fixture.password, '[redacted]')
      throw new Error(`the hub would not link its GitHub: ${linked.status()} ${body}`)
    }
  } finally {
    await api.dispose()
  }
}

/**
 * Saves the state a browser is in after answering both questions the app asks
 * on a first run: which hub, and then the password.
 *
 * Half of it is captured rather than written now. Where the hub is still lives
 * in the app origin's `localStorage`, and that half can be written by hand. The
 * session cannot: it is a cookie the hub sets on its own origin, `HttpOnly`, so
 * there is no way to fabricate it and no way for a page to write it. The only
 * way to have one is to log in — so this logs in, over real HTTP, and keeps
 * what the browser was left holding.
 *
 * The key name is the app's own, from `src/api/hub-url.ts`; a rename there is
 * meant to fail here.
 */
async function connected(
  { app, hub, password, certificateSpki }: Fixture,
  paths: string[],
): Promise<void> {
  const browser = await chromium.launch({ args: fixtureChromiumArgs(certificateSpki) })
  try {
    const context = await browser.newContext(SELF_SIGNED)

    // The address first, in the app's own origin, because the page has to be on
    // that origin to write it — and the app reads it before it asks anything.
    const page = await context.newPage()
    await page.goto(app)
    await page.evaluate((where) => localStorage.setItem('distributed.hub', where), hub)

    // Then the password, through the screen an operator uses. The cookie that
    // comes back is the thing being captured.
    await page.reload()
    await page.getByLabel('Password').fill(password)
    await page.getByRole('button', { name: 'Log in' }).click()
    await page.getByRole('navigation', { name: 'Screens' }).waitFor()

    const state = JSON.stringify(await context.storageState(), null, 2)
    for (const path of paths) {
      mkdirSync(dirname(path), { recursive: true })
      writeFileSync(path, state, { mode: 0o600 })
    }
  } finally {
    await browser.close()
  }
}
