import manifest from '../package.json' with { type: 'json' }
import { expect, type Page, browserTest as test } from './test.ts'

/**
 * The header says which build the operator is looking at, and says so when the
 * hub behind it is a different one.
 *
 * Both halves of that are only true in a browser: the version reaches the page
 * through a fetch of `/api/hub`, and the warning is a popover whose trigger,
 * dismissal and content are Base UI's rather than this repository's. A unit
 * test can say `mismatched` compares two strings; only this can say the header
 * ends up with a triangle on it.
 *
 * The number expected in the corner is worked out here rather than read off the
 * page, by the rule `vite.config.ts` stamps the bundle with. Read off the page
 * it would match whatever the header printed — including the hub's version,
 * which is what this change exists to stop it printing.
 *
 * The disagreeing hub is faked, and it is the one thing that is. Nothing else
 * here can produce two versions on purpose: the fixture builds its daemon from
 * the same tree that built the bundle, which is the agreeing case and is
 * asserted first.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

/** What this bundle was built as — `web/vite.config.ts`'s rule, not its value. */
const APP_VERSION = process.env.VERSION || manifest.version

/** The hub the fixture actually runs, whatever it says its version is. */
const HUB = '**/api/hub'

const header = (page: Page) => page.getByRole('banner')

const warning = (page: Page) => header(page).getByRole('button', { name: 'Versions differ' })

test('the corner names this app, and a hub of the same build is not remarked on', async ({
  page,
}) => {
  // The hub's answer, not the paint before it: the version is drawn from the
  // bundle and would be on screen either way, so waiting for the reply is what
  // makes the absence of a triangle an answer rather than a race.
  const answered = page.waitForResponse(HUB)
  await page.goto(APP)
  await answered

  await expect(header(page).getByText(`v${APP_VERSION}`, { exact: true })).toBeVisible()
  await expect(warning(page)).toHaveCount(0)
})

test('a hub of another build gets a triangle that names both', async ({ page }) => {
  // The hub's own answer, with one field rewritten: everything else the app
  // reads from this route — the enrollment address the Nodes screen prints —
  // stays what the daemon actually said.
  await page.route(HUB, async (route) => {
    const said: unknown = await (await route.fetch()).json()
    if (typeof said !== 'object' || said === null) throw new Error(`/api/hub said ${said}`)
    await route.fulfill({ json: { ...said, version: '0.0.1-another-build' } })
  })

  await page.goto(APP)

  // Still this app's version in the corner, with the hub's elsewhere: printing
  // the hub's here is what the change replaced, and it would pass every other
  // assertion in this file.
  await expect(header(page).getByText(`v${APP_VERSION}`, { exact: true })).toBeVisible()

  await warning(page).click()

  const popup = page.getByRole('dialog', { name: 'The hub and its daemon differ' })
  await expect(popup.getByText(APP_VERSION, { exact: true })).toBeVisible()
  await expect(popup.getByText('0.0.1-another-build', { exact: true })).toBeVisible()

  await page.keyboard.press('Escape')
  await expect(popup).toHaveCount(0)
})
