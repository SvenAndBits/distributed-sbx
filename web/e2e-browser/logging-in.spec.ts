import { expect, type Page, browserTest as test } from './test.ts'

/**
 * The way in, in a browser.
 *
 * This is the one suite that starts with an empty browser — everything else
 * begins from the storage `global.ts` wrote — so it is the only place that can
 * show the two questions a first run actually asks, in order: which hub, and
 * then who are you. It is also the only place that can show the hub refusing
 * someone.
 *
 * Nothing here checks a URL, because there are none to check. The app is one
 * page with no router: which of these screens is up is a fact about the browser
 * rather than about the address bar, which is what lets the same bundle be
 * opened from a static host, a file, or a desktop shell.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''
const HUB = process.env.DISTRIBUTED_BROWSER_HUB ?? ''
const PASSWORD = process.env.DISTRIBUTED_BROWSER_PASSWORD ?? ''

/** Nothing remembered, whatever the rest of the run has been doing. */
test.use({ storageState: { cookies: [], origins: [] } })

/**
 * Opens the app and answers its first question, which a browser that has never
 * seen this hub has to answer before there is anything else to look at.
 */
async function connect(page: Page): Promise<void> {
  await page.goto(APP)
  await page.getByLabel('Hub address').fill(HUB)
  await page.getByRole('button', { name: 'Connect' }).click()
}

test('asks where the hub is, and says so when the answer is not one', async ({ page }) => {
  await page.goto(APP)

  // Nothing is asked before the app knows who to ask it of.
  await expect(page.getByLabel('Password')).toHaveCount(0)

  // A whole address, and still not one a hub could be at — which is the answer
  // an operator gets by pasting the wrong line out of a config file.
  await page.getByLabel('Hub address').fill('ftp://hub.example')
  await page.getByRole('button', { name: 'Connect' }).click()
  await expect(page.getByRole('alert')).toHaveText('Hub address must use HTTP or HTTPS')

  await page.getByLabel('Hub address').fill(HUB)
  await page.getByRole('button', { name: 'Connect' }).click()

  // Answered, so the next question is the operator's.
  await expect(page.getByLabel('Password')).toBeVisible()
})

test('lets nobody in without the password, and the operator in with it', async ({ page }) => {
  await connect(page)

  // There is nothing behind the door.
  await expect(page.getByRole('button', { name: 'Add node' })).toHaveCount(0)

  await page.getByLabel('Password').fill('not the password')
  await page.getByRole('button', { name: 'Log in' }).click()
  await expect(page.getByRole('alert')).toHaveText('that is not the password')

  await page.getByLabel('Password').fill(PASSWORD)
  await page.getByRole('button', { name: 'Log in' }).click()

  // The way in lands on the one screen, with its list of topics on it.
  await expect(page.getByRole('button', { name: 'New topic' })).toBeVisible()
})
