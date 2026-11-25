import { browserTest as base, expect } from './test.ts'

export { expect } from './test.ts'

// The actual bundle and hub on separate, same-site loopback origins. HTTP
// localhost supports workers and Secure cookies without certificate exceptions.
export const test = base.extend<{ app: string }>({
  serviceWorkers: 'allow',
  ignoreHTTPSErrors: false,
  storageState: { cookies: [], origins: [] },
  // The trace snapshotter can re-fetch worker responses with caching enabled,
  // including OAuth callback URLs that the worker deliberately never caches.
  trace: { mode: 'retain-on-failure', snapshots: false },
  app: async ({ page }, use) => {
    const app = process.env.DISTRIBUTED_BROWSER_LOOPBACK_APP
    const hub = process.env.DISTRIBUTED_BROWSER_LOOPBACK_HUB
    const password = process.env.DISTRIBUTED_BROWSER_PASSWORD
    // Assert the caller started the real daemon fixture, rather than silently
    // falling back to the HTTPS origin that cannot register a worker.
    if (!app || !hub || !password)
      throw new Error('The loopback app, hub and password are required')

    await page.goto(app)
    // Finish first-install activation before navigating. Reloading during
    // clients.claim() can replace the client it claimed with an uncontrolled one.
    const controller = () =>
      page.evaluate(() => ({
        script: navigator.serviceWorker.controller?.scriptURL,
        state: navigator.serviceWorker.controller?.state,
      }))
    const expected = { script: `${app}/sw.js`, state: 'activated' }
    await expect.poll(controller).toEqual(expected)
    await page.evaluate((where) => localStorage.setItem('distributed.hub', where), hub)
    await page.reload()
    await page.getByLabel('Password').fill(password)
    await page.getByRole('button', { name: 'Log in', exact: true }).click()
    await expect(page.getByRole('navigation', { name: 'Screens' })).toBeVisible()
    expect(await controller()).toEqual(expected)
    await use(app)
  },
})
