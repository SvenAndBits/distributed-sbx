import { type APIRequestContext, expect, type Locator, type Page } from './test.ts'

/**
 * The Projects screen, as the tests that are not about it have to use it.
 *
 * It is a grid of what the operator starred, and a fresh hub has nothing
 * starred — so every repository begins in the folded section below, and
 * reaching one means opening that section. The hub is shared across the run,
 * which is why `favorite` has `unfavorite` beside it: a test that stars a
 * project puts it back.
 */

export const projectsTab = (page: Page) =>
  page.getByRole('button', { name: 'Projects', exact: true })

/**
 * One starred project's card, which is what the grid is made of, and the button
 * inside it that opens the project's page. The card carries three controls, so
 * the two are not the same element.
 */
export const card = (page: Page, repo: string): Locator =>
  page.locator(`li:has([data-project-name="${repo}"])`)

export const cardBody = (page: Page, repo: string): Locator =>
  page.locator(`[data-project-name="${repo}"]`)

/** Opens the folded section holding every repository nobody starred. */
export async function openOthers(page: Page): Promise<void> {
  const others = page.getByRole('button', { name: /Other repositories/ })
  if ((await others.getAttribute('aria-expanded')) !== 'true') await others.click()
  await expect(page.getByLabel('Filter repositories')).toBeVisible()
}

/**
 * Stars a repository, from the section it starts in.
 *
 * Every name here is matched exactly: `getByRole` matches an accessible name by
 * substring, and "Favorite acme/x" is a substring of "Unfavorite acme/x" — so
 * the inexact locator finds the star that undoes what it was asked to do.
 */
export async function favorite(page: Page, repo: string): Promise<void> {
  await openOthers(page)
  await page.getByLabel('Filter repositories').fill(repo)
  await page.getByRole('button', { name: `Favorite ${repo}`, exact: true }).click()
  await expect(card(page, repo)).toBeVisible()
  await page.getByLabel('Filter repositories').fill('')
}

/** Unstars it again, which is what a test that starred one owes the next one. */
export async function unfavorite(page: Page, repo: string): Promise<void> {
  await page.getByRole('button', { name: `Unfavorite ${repo}`, exact: true }).click()
  await expect(card(page, repo)).toHaveCount(0)
}

/**
 * Opens an unstarred project's own page, out of the folded section. A starred
 * one is opened by pressing its card — `cardBody` — which is what
 * `project-favorites.spec.ts` does. The two callers here open projects nothing
 * has starred, and the specs that do star one (`project-icons.spec.ts`,
 * `starting-in-a-project.spec.ts`) put it back, so this path stays the one
 * they need.
 */
export async function openProject(page: Page, repo: string): Promise<void> {
  await projectsTab(page).click()
  await openOthers(page)
  await page.getByLabel('Filter repositories').fill(repo)
  await page.getByRole('button', { name: repo, exact: true }).click()
  await projectPageSettled(page, repo)
}

/**
 * Waits for a project page and for its Readiness answers. The answers land in
 * one render and can wrap, moving every section below the table: a pointer
 * click aimed before that render can be pressed on one element and released on
 * another, which clicks neither.
 */
export async function projectPageSettled(page: Page, repo: string): Promise<void> {
  await expect(page.getByRole('heading', { name: repo })).toBeVisible()
  await expect(page.getByRole('region', { name: 'Readiness' })).toHaveAttribute(
    'aria-busy',
    'false',
  )
}

/**
 * The stars and the icons, through the hub rather than through the screen.
 *
 * A test that starred a project or gave it a picture owes the run the state it
 * found, and a failure halfway through leaves the screen in no state to give it
 * back — so the specs that change either clean up here instead, in an
 * `afterEach` that runs whatever happened.
 */

const HUB = process.env.DISTRIBUTED_BROWSER_HUB ?? ''
const BEARER = process.env.DISTRIBUTED_BROWSER_TOKEN ?? ''

export type Favorite = { projectId: number; createdAt: string }

export async function projectIdOf(request: APIRequestContext, namespace: string): Promise<number> {
  const answer = await request.get(`${HUB}/api/repositories`, {
    headers: { authorization: `Bearer ${BEARER}` },
  })
  expect(answer.ok(), 'the hub answered for its project catalog').toBe(true)
  const catalog = (await answer.json()) as import('../src/api/types.ts').Catalog
  expect(catalog.state, 'project fixture catalog must be available').toBe('ready')
  const matches = catalog.repositories.filter(
    (one) => one.provider === 'github' && one.namespace === namespace,
  )
  expect(matches, `exact GitHub project ${namespace}`).toHaveLength(1)
  const project = matches[0]
  if (project === undefined) throw new Error(`Missing fixture project ${namespace}`)
  return project.projectId
}

export async function favoritesOf(request: APIRequestContext): Promise<Favorite[]> {
  const answer = await request.get(`${HUB}/api/project-favorites`, {
    headers: { authorization: `Bearer ${BEARER}` },
  })
  expect(answer.ok(), 'the hub answered for its favorites').toBe(true)

  return (await answer.json()) as Favorite[]
}

/**
 * Takes a project's icon off, through the hub.
 *
 * Beside `setFavorite` and for the same reason: the run shares one hub, the
 * icon is kept there per repository, and a test that stopped after uploading
 * one leaves it behind for whoever runs next. It is not the screen agreeing —
 * that is the dialog's own `Remove icon` — it is the run getting its state
 * back. Clearing an icon a project does not have is fine.
 */
export async function clearIcon(request: APIRequestContext, repo: string): Promise<void> {
  const projectId = await projectIdOf(request, repo)
  const answer = await request.delete(`${HUB}/api/project-icons/${projectId}`, {
    headers: { authorization: `Bearer ${BEARER}` },
  })
  expect(answer.ok(), `the hub took the icon off ${repo}`).toBe(true)
}

/** Stars or unstars one project. Unstarring one that is not starred is fine. */
export async function setFavorite(
  request: APIRequestContext,
  repo: string | number,
  on: boolean,
): Promise<void> {
  const projectId = typeof repo === 'number' ? repo : await projectIdOf(request, repo)
  const answer = on
    ? await request.put(`${HUB}/api/project-favorites/${projectId}`, {
        headers: { authorization: `Bearer ${BEARER}` },
      })
    : await request.delete(`${HUB}/api/project-favorites/${projectId}`, {
        headers: { authorization: `Bearer ${BEARER}` },
      })
  expect(answer.ok(), `the hub ${on ? 'starred' : 'unstarred'} ${repo}`).toBe(true)
}
