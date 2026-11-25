import { fixtureClient } from './resources.ts'
import { expect, type Page, browserTest as test } from './test.ts'

/**
 * The hub comes back to where the operator was: the screen, the chosen
 * topic, the tab on top of the pane bar, the file tabs and how far each was
 * scrolled.
 *
 * A reload is the browser's version of what a desktop profile switch does: the
 * window loads another origin and comes back to this one, and everything the
 * page held in memory is gone. Both read the same origin-scoped storage, so
 * this suite proves the mechanism for both.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

const screens = (page: Page) => page.getByRole('navigation', { name: 'Screens' })

test('a remembered project page reopens for a repository the catalog does not list', async ({
  page,
}) => {
  const api = fixtureClient()
  const repository = (await api.repositories()).repositories.find(
    (one) => one.provider === 'github' && one.namespace === 'acme/ledger',
  )
  if (!repository) throw new Error('The retained project fixture is missing')
  const projectId = String(repository.projectId)
  const starred = (await api.projectFavorites()).some(
    (one) => one.projectId === repository.projectId,
  )
  await api.setProjectFavorite(projectId)
  try {
    // Store the real local identity, then remove discovery, not its retained descriptor.
    await page.addInitScript(
      (project) =>
        localStorage.setItem('distributed.view', JSON.stringify({ screen: 'project', project })),
      projectId,
    )
    await page.route('**/api/repositories', (route) =>
      route.fulfill({ json: { state: 'ready', repositories: [], errors: [] } }),
    )
    await page.goto(APP)
    await expect(page.getByRole('heading', { name: repository.namespace })).toBeVisible()
    await expect(screens(page).getByRole('button', { name: 'Projects' })).toHaveAttribute(
      'aria-current',
      'true',
    )
    await expect(page.getByRole('main', { name: 'Projects' })).toHaveCount(0)
  } finally {
    if (!starred) await api.clearProjectFavorite(projectId)
  }
})

for (const screen of ['project', 'project-config']) {
  test(`a remembered ${screen} page without its project opens the Projects screen`, async ({
    page,
  }) => {
    await page.addInitScript(
      (screen) => localStorage.setItem('distributed.view', JSON.stringify({ screen })),
      screen,
    )
    await page.goto(APP)
    await expect(page.getByRole('main', { name: 'Projects' })).toBeVisible()
  })
}
