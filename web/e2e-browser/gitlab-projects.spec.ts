import { mkdir } from 'node:fs/promises'
import { join } from 'node:path'
import { capableNodes } from './lifecycle.ts'
import { fixtureClient } from './resources.ts'
import { expect, browserTest as test } from './test.ts'

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''
const INSTANCE = process.env.DISTRIBUTED_BROWSER_GITLAB ?? ''
const SHARED = 'acme/payments-api'
const NESTED = 'acme/platform/infra'

// Only upstream metadata and the node's sandbox capability are scripted. The
// bundle, authenticated catalog, saved identities, node inventory and
// preparation probe all use the real fleet.
test('offers nested GitLab projects in New topic without a GitHub connection', async ({ page }) => {
  const api = fixtureClient()
  const github = await api.github()
  expect(github.connections).toHaveLength(1)
  expect((await api.gitlab()).connections).toHaveLength(0)
  const existing = github.connections[0]
  if (!existing) throw new Error('GitHub fixture connection is missing')
  const [saved, overview, favorites, moves] = await Promise.all([
    api.projects(),
    api.overview(),
    api.projectFavorites(),
    api.projectMoves(),
  ])
  const githubProject = saved.projects.find(
    (one) => one.provider === 'github' && one.namespace === SHARED,
  )
  const retainedGithub =
    githubProject !== undefined &&
    (githubProject.saved === true ||
      overview.topics.some((one) => one.projectId === githubProject.projectId) ||
      favorites.some((one) => one.projectId === githubProject.projectId) ||
      moves.moves.some(
        (one) =>
          one.projectId === githubProject.projectId || one.heldBy === githubProject.projectId,
      ))
  await api.unlinkGithub(existing.id)
  try {
    await api.linkGitlab(`${INSTANCE}/gitlab`, 'fixture-personal', 'GitLab only')
    const catalog = await api.repositories()
    expect(catalog.state).toBe('ready')
    expect(catalog.errors).toEqual([])
    expect(catalog.repositories.map((one) => one.namespace).sort()).toEqual([SHARED, NESTED].sort())
    expect(catalog.repositories.every((one) => one.provider === 'gitlab')).toBe(true)
    await capableNodes(page)
    await page.goto(APP)
    await page.getByRole('button', { name: 'Projects', exact: true }).click()
    await page.getByRole('button', { name: /Other repositories/ }).click()
    await expect(page.getByRole('button', { name: NESTED, exact: true })).toBeVisible()
    await page.getByRole('button', { name: 'Topics', exact: true }).click()
    const probe = page.waitForResponse(
      (response) =>
        response.request().method() === 'POST' && response.url().includes('/sandbox-probes'),
    )
    await page
      .getByRole('navigation', { name: 'Topics' })
      .getByRole('button', { name: 'New topic' })
      .click()
    const dialog = page.getByRole('dialog', { name: 'New topic' })
    expect((await probe).ok()).toBe(true)
    await expect(dialog.getByText(/is fetching/)).toHaveCount(0)
    const choices = dialog.getByRole('radiogroup', { name: 'Project', exact: true })
    await expect(choices.getByRole('radio', { name: NESTED, exact: true })).toBeVisible()
    const selectedProject = choices.getByRole('radio', {
      name: SHARED,
      exact: true,
      disabled: false,
    })
    await expect(selectedProject).toHaveCount(1)
    await expect(
      choices.getByRole('radio', { name: SHARED, exact: true, disabled: true }),
    ).toHaveCount(retainedGithub ? 1 : 0)
    if (retainedGithub) {
      await expect(selectedProject).toHaveAccessibleDescription('GitLab')
      await expect(
        choices.getByRole('radio', { name: SHARED, exact: true, disabled: true }),
      ).toHaveAccessibleDescription(/^GitHub.*disconnected/)
    } else {
      await expect(selectedProject).not.toHaveAttribute('aria-describedby')
    }
    await expect(dialog.getByText('No GitHub account', { exact: false })).toHaveCount(0)
    await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
  } finally {
    for (const connection of (await api.gitlab()).connections) await api.unlinkGitlab(connection.id)
    await api.linkGithub('ghp_pasted-by-the-operator', existing.name)
  }
})

test('keeps a flat New topic list and disambiguates known namespace clashes across GitLab instances', async ({
  page,
}) => {
  const api = fixtureClient()
  expect((await api.github()).linked).toBe(true)
  expect((await api.gitlab()).connections).toHaveLength(0)
  try {
    await api.linkGitlab(`${INSTANCE}/gitlab`, 'fixture-personal', 'Personal')
    await api.linkGitlab(`${INSTANCE}/other`, 'fixture-work', 'Work')
    const catalog = await api.repositories()
    expect(catalog.state).toBe('ready')
    const shared = catalog.repositories.filter((one) => one.namespace === SHARED)
    expect(shared).toHaveLength(3)
    expect(new Set(shared.map((one) => one.projectId)).size).toBe(3)
    await capableNodes(page)
    await page.goto(APP)
    await page
      .getByRole('navigation', { name: 'Topics' })
      .getByRole('button', { name: 'New topic' })
      .click()
    const dialog = page.getByRole('dialog', { name: 'New topic' })
    await dialog.getByRole('searchbox', { name: 'Filter Project', exact: true }).fill(SHARED)
    const choices = dialog.getByRole('radiogroup', { name: 'Project', exact: true })
    const rows = choices.getByRole('radio', { name: SHARED, exact: true })
    await expect(rows).toHaveCount(3)
    for (const [index, origin] of [
      'GitHub',
      `GitLab · ${INSTANCE}/gitlab`,
      `GitLab · ${INSTANCE}/other`,
    ].entries()) {
      const row = rows.nth(index)
      const subtitle = row.getByText(origin, { exact: true })
      await expect(subtitle).toBeVisible()
      const originId = await subtitle.getAttribute('id')
      expect(originId).not.toBeNull()
      expect((await row.getAttribute('aria-describedby'))?.split(/\s+/)).toContain(originId)
    }
    await expect(rows.nth(0)).toHaveAccessibleDescription(/^GitHub(?:\s|$)/)
    const label = rows.nth(1).getByText(SHARED, { exact: true })
    const origin = rows.nth(1).getByText(`GitLab · ${INSTANCE}/gitlab`, { exact: true })
    const labelBox = await label.boundingBox()
    const originBox = await origin.boundingBox()
    if (!labelBox || !originBox)
      throw new Error('Project label and origin subtitle must both be visible')
    expect(originBox.y).toBeGreaterThanOrEqual(labelBox.y + labelBox.height)
    expect(await label.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true)
    await expect(choices.getByRole('group')).toHaveCount(0)
    const probe = page.waitForResponse(
      (response) =>
        response.request().method() === 'POST' && response.url().includes('/sandbox-probes'),
    )
    await rows.nth(1).click()
    expect((await probe).ok()).toBe(true)
    await expect(rows.nth(1)).toBeChecked()
    await expect(dialog.getByText(/is fetching/)).toHaveCount(0)
    const captures = process.env.DISTRIBUTED_PRODUCT_CAPTURES
    if (captures) {
      await mkdir(captures, { recursive: true })
      await page.screenshot({ path: join(captures, 'gitlab-after-topic.png') })
    }
    await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
  } finally {
    for (const connection of (await api.gitlab()).connections) await api.unlinkGitlab(connection.id)
  }
})
