import { mkdir } from 'node:fs/promises'
import { join } from 'node:path'
import type { GithubState, GitlabState } from '../src/api/types.ts'
import { SELF_SIGNED } from './setup.ts'
import { expect, request, browserTest as test } from './test.ts'

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''
const INSTANCE = process.env.DISTRIBUTED_BROWSER_GITLAB ?? ''

// Only GitLab's external /user boundary is a fixture. Browser, client, hubd,
// authentication, HTTPS trust and encrypted SQLite storage are real.
test('manages GitLab connections without a GitHub prerequisite', async ({ page }) => {
  const api = await request.newContext({
    baseURL: process.env.DISTRIBUTED_BROWSER_HUB,
    extraHTTPHeaders: { authorization: `Bearer ${process.env.DISTRIBUTED_BROWSER_TOKEN}` },
    ...SELF_SIGNED,
  })
  const githubResponse = await api.get('/api/github')
  expect(githubResponse.ok()).toBe(true)
  const github: GithubState = await githubResponse.json()
  expect(github.connections).toHaveLength(1)
  const existing = github.connections[0]
  if (!existing) throw new Error('the fixture must start with a GitHub connection')
  expect((await api.delete(`/api/github/${existing.id}`)).ok()).toBe(true)
  try {
    await page.goto(APP)
    await page.getByRole('button', { name: 'Settings', exact: true }).click()
    await page
      .getByRole('navigation', { name: 'Settings sections' })
      .getByRole('link', { name: 'GitLab connections', exact: true })
      .click()
    const gitlab = page.locator('[data-gitlab-connection]')
    await expect(gitlab.getByText('0 connections', { exact: true })).toBeVisible()
    const captures = process.env.DISTRIBUTED_PRODUCT_CAPTURES
    if (captures) {
      await mkdir(captures, { recursive: true })
      await page.screenshot({ path: join(captures, 'gitlab-empty.png') })
    }
    for (const [name, instance, token] of [
      ['Personal', `${INSTANCE}/gitlab`, 'fixture-personal'],
      ['Work', `${INSTANCE}/other`, 'fixture-work'],
      ['Team', `${INSTANCE}/gitlab`, 'fixture-other-account'],
    ] as const) {
      await gitlab.getByRole('button', { name: 'Add connection' }).click()
      const dialog = page.getByRole('dialog', { name: 'Add GitLab connection' })
      if (captures && name === 'Personal')
        await page.screenshot({ path: join(captures, 'gitlab-add.png') })
      await dialog.getByRole('textbox', { name: 'Connection name' }).fill(name)
      await dialog.getByLabel('Instance URL').fill(instance)
      await dialog.getByLabel('GitLab personal access token').fill(token)
      await dialog.getByRole('button', { name: 'Link GitLab' }).click()
      await expect(dialog).toHaveCount(0)
    }
    await expect(gitlab.getByText('3 connections', { exact: true })).toBeVisible()
    await expect(page.locator('[data-github-connection]')).toContainText('0 connections')
    const work = gitlab.getByRole('group', { name: 'Work', exact: true })
    await expect(work).toContainText(`@morgan · ${INSTANCE}/other`)
    await work.getByRole('button', { name: 'Rename' }).click()
    await page.getByRole('dialog').getByLabel('Connection name').fill('Office')
    await page.getByRole('dialog').getByRole('button', { name: 'Save' }).click()
    const office = gitlab.getByRole('group', { name: 'Office', exact: true })
    await office.getByRole('button', { name: 'Replace token' }).click()
    const replace = page.getByRole('dialog', { name: 'Replace token' })
    await expect(replace.getByLabel('GitLab personal access token')).toHaveValue('')
    await expect(replace.getByLabel('Instance URL')).toHaveCount(0)
    await replace.getByLabel('GitLab personal access token').fill('fixture-other-account')
    await replace.getByRole('button', { name: 'Replace token' }).click()
    await expect(replace.getByRole('alert')).toContainText('instance and account must match')
    if (captures) await page.screenshot({ path: join(captures, 'gitlab-replacement-error.png') })
    await replace.getByLabel('GitLab personal access token').fill('fixture-renamed')
    await replace.getByRole('button', { name: 'Replace token' }).click()
    await expect(replace).toHaveCount(0)
    await expect(office).toContainText('@morgan.dev')
    await office.getByRole('button', { name: 'Check', exact: true }).click()
    await expect(office).toContainText('Checked @morgan.dev')
    await expect(gitlab).not.toContainText('fixture-renamed')
    if (captures) await page.screenshot({ path: join(captures, 'gitlab-connections.png') })
    await page.setViewportSize({ width: 390, height: 844 })
    await page
      .getByRole('navigation', { name: 'Settings sections' })
      .getByRole('link', { name: 'GitLab connections', exact: true })
      .click()
    const personal = gitlab.getByRole('group', { name: 'Personal', exact: true })
    const facts = await personal.locator('.min-w-0').boundingBox()
    const rename = await personal.getByRole('button', { name: 'Rename' }).boundingBox()
    if (!facts || !rename) throw new Error('connection facts and actions must be visible')
    expect(rename.y).toBeGreaterThanOrEqual(facts.y + facts.height)
    await personal.getByRole('button', { name: 'Rename' }).hover()
    await expect(personal.getByRole('button', { name: 'Rename' })).toHaveCSS(
      'background-color',
      'rgba(0, 0, 0, 0)',
    )
    if (captures) await page.screenshot({ path: join(captures, 'gitlab-connections-narrow.png') })
    await page.setViewportSize({ width: 1280, height: 900 })
    await page.reload()
    await page.getByRole('button', { name: 'Settings', exact: true }).click()
    await expect(office).toContainText('@morgan.dev')
    for (const name of ['Office', 'Personal', 'Team']) {
      await gitlab
        .getByRole('group', { name, exact: true })
        .getByRole('button', { name: 'Remove', exact: true })
        .click()
      await page.getByRole('dialog').getByRole('button', { name: 'Remove', exact: true }).click()
      await expect(gitlab.getByRole('group', { name, exact: true })).toHaveCount(0)
    }
    await expect(gitlab).toContainText('0 connections')
  } finally {
    const response = await api.get('/api/gitlab')
    expect(response.ok()).toBe(true)
    const state: GitlabState = await response.json()
    for (const connection of state.connections)
      expect((await api.delete(`/api/gitlab/${connection.id}`)).ok()).toBe(true)
    expect(
      (
        await api.put('/api/github', {
          data: { token: 'ghp_pasted-by-the-operator', name: existing.name },
        })
      ).ok(),
    ).toBe(true)
    await api.dispose()
  }
})
