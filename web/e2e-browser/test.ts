import {
  type APIRequestContext,
  type BrowserContext,
  test as base,
  expect,
  type Locator,
  type Page,
  request,
} from '@playwright/test'
import { loggedInState } from './global.ts'
import { fixtureChromiumArgs } from './setup.ts'

export type { APIRequestContext, Locator, Page }
export { expect, request }

export const browserTest = base.extend<{ routesFinished: undefined }>({
  launchOptions: async ({ launchOptions }, use) => {
    await use({
      ...launchOptions,
      args: [
        ...(launchOptions.args ?? []),
        ...fixtureChromiumArgs(process.env.DISTRIBUTED_BROWSER_CERTIFICATE_SPKI),
      ],
    })
  },
  // biome-ignore lint/correctness/noEmptyPattern: Playwright discovers dependencies from the destructured argument; only TestInfo is needed here.
  storageState: async ({}, use, info) => {
    await use(loggedInState(info.project.outputDir, info.parallelIndex))
  },
  /**
   * Lets every route handler finish before the page and the context close.
   *
   * The hub polls `/api/overview` for as long as a page is open, so a helper's
   * handler — `lifecycle.ts`'s overview patch is the common one — is regularly
   * inside `route.fetch` when the body's last assertion returns, and Playwright
   * fails a test whose handler is still running once the test ends. Waited out
   * here, after the body and before the page closes, so no spec has to unroute
   * what it registered.
   *
   * `wait`, not `ignoreErrors`: `ignoreErrors` tells Playwright's route
   * dispatch to drop what a handler throws, for the rest of the test, so a spec
   * that sets it swallows a real failure in a handler it still depends on.
   * Waiting sets nothing: a handler that throws is still reported the way it
   * always is, through that dispatch. This also runs after the body, so it can
   * hide nothing a test asserts on. The daemons outlive every test — the fleet
   * belongs to the run — so a handler waited on here still has a hub to reach.
   * The wait itself goes through `unrouteAllAndWait`, which says why.
   */
  routesFinished: [
    async ({ context, page }, use) => {
      await use(undefined)
      // A spec that drives the service worker closes its own page
      // (google-worker.spec.ts), and a closed page has no handler left to run.
      if (!page.isClosed()) await unrouteAllAndWait(page)
      await unrouteAllAndWait(context)
    },
    { auto: true },
  ],
})

/** Matches no request: the route `unrouteAllAndWait` holds while it waits. */
const nothing = '**/__routes-finished__'

/**
 * `unrouteAll({ behavior: 'wait' })`, without the race Playwright has in it.
 *
 * The overview is polled and refetched, so two of its handlers are often in
 * flight at once when a test ends. Playwright (1.61.1) empties
 * the route list first and waits after; the first handler to return then finds
 * the list empty and switches interception off, which hands the second one's
 * request to the network while its handler still holds it — and that handler's
 * `route.fulfill` fails with "Route is already handled!". Reproduced alone with
 * two held requests; this passes it.
 *
 * So a route that matches nothing stands in the list for the length of the
 * wait, and goes last, once no handler is left to run. It is registered in the
 * same tick `unrouteAll` is called — after that call has emptied the list, and
 * before any handler can return into it.
 */
export async function unrouteAllAndWait(target: Page | BrowserContext): Promise<void> {
  const waited = target.unrouteAll({ behavior: 'wait' })
  const held = target.route(nothing, () => undefined)
  await Promise.all([waited, held])
  await target.unroute(nothing)
}
