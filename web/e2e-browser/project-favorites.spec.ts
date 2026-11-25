import {
  card,
  type Favorite,
  favoritesOf,
  openOthers,
  projectsTab,
  setFavorite,
  unfavorite,
} from './projects.ts'
import { REPOSITORIES } from './setup.ts'
import { expect, browserTest as test } from './test.ts'

/**
 * The star, which is the whole of what the Projects screen is.
 *
 * An account holds hundreds of repositories and an operator works in a handful.
 * Nothing the hub can read tells the two apart, so the operator says: a starred
 * project is a card in the grid, and everything else is folded away below.
 *
 * Worth a browser test rather than a unit test because the star is a round trip
 * — the hub keeps it, and a reload is the only proof it did — and because the
 * fold is a real disclosure whose panel is not in the page while it is closed.
 *
 * The run shares one hub, so every test here puts the stars back the way it
 * found them — and rather than trusting that, each test starts from a hub with
 * no stars on it at all. Cleared through the hub's own API in `beforeEach` and
 * put back in `afterEach`: the alternative, reading the current favorites and
 * asserting counts relative to them, would make "the grid is empty and says so"
 * a claim this file could no longer make outright.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

/** What was starred before this file ran, cleared for it and put back after. */
let borrowed: Favorite[] = []

test.beforeEach(async ({ request }) => {
  borrowed = await favoritesOf(request)
  for (const one of borrowed) await setFavorite(request, one.projectId, false)
})

test.afterEach(async ({ request }) => {
  for (const one of await favoritesOf(request)) await setFavorite(request, one.projectId, false)
  for (const one of borrowed) await setFavorite(request, one.projectId, true)
})

/**
 * The repository this suite stars. Nothing else in the run works in it, so a
 * topic count read off a card here is this file's own topic and not whatever
 * ran before it.
 */
const REPO = 'acme/command-line'

test('starts with only No project and the account folded below it', async ({ page }) => {
  await page.goto(APP)
  await projectsTab(page).click()

  await expect(page.locator('[data-project]')).toHaveCount(1)
  await expect(page.locator('[data-project="0"]')).toContainText('No project')

  // Closed, and closed means not in the page: a repository nobody starred is
  // not on this screen until the section is opened.
  await expect(page.getByRole('button', { name: `Favorite ${REPO}`, exact: true })).toHaveCount(0)

  const others = page.getByRole('button', { name: /Other repositories/ })
  await expect(others).toHaveAttribute('aria-expanded', 'false')
  await expect(others).toContainText(String(REPOSITORIES.length))
})

test('stars a repository into the grid, keeps it, and gives it back', async ({ page }) => {
  await page.goto(APP)
  await projectsTab(page).click()
  await openOthers(page)

  // The filter is how one repository is found among an account's worth of them.
  await page.getByLabel('Filter repositories').fill(REPO)
  await expect(page.getByRole('button', { name: `Favorite ${REPO}`, exact: true })).toBeVisible()
  await expect(
    page.getByRole('button', { name: `Favorite ${REPOSITORIES[0]?.full_name}`, exact: true }),
  ).toHaveCount(0)

  await page.getByRole('button', { name: `Favorite ${REPO}`, exact: true }).click()

  // This fleet's node cannot run sandboxes; the sandbox mark stays hidden.
  await expect(card(page, REPO)).toBeVisible()
  await expect(card(page, REPO).getByRole('img', { name: 'Sandbox available' })).toHaveCount(0)
  await expect(card(page, REPO)).not.toContainText('host only')
  await expect(card(page, REPO)).toContainText('no topics')
  // And out of the section it came from, which is the same fact seen from the
  // other side.
  await expect(page.getByRole('button', { name: `Favorite ${REPO}`, exact: true })).toHaveCount(0)

  // The hub keeps it. A star that only lived in this tab would look identical
  // until the next time the operator opened the app.
  await page.reload()
  await projectsTab(page).click()
  await expect(card(page, REPO)).toBeVisible()

  await unfavorite(page, REPO)
  await expect(page.locator('[data-project]')).toHaveCount(1)
  await expect(page.locator('[data-project="0"]')).toContainText('No project')

  await page.reload()
  await projectsTab(page).click()
  await expect(card(page, REPO)).toHaveCount(0)
})
