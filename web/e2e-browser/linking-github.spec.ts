import type { GithubState } from '../src/api/types.ts'
import { openOthers, projectsTab } from './projects.ts'
import { GITHUB_LOGIN, GITHUB_USER_CODE, REPOSITORIES, SELF_SIGNED } from './setup.ts'
import { expect, type Page, request, browserTest as test } from './test.ts'

/**
 * Projects come from a GitHub account, and a hub without one cannot start work
 * in a project. The account is linked on the Settings screen; this test unlinks
 * and links again through the screen the operator would use, which leaves the
 * hub as it found it.
 *
 * The hub under test is pointed at a stub GitHub — see `setup.ts` — because the
 * only seam a browser test has into what GitHub says is the address the hub
 * asks.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

/** The daemon behind it, which this test puts back by hand at the end. */
const HUB = process.env.DISTRIBUTED_BROWSER_HUB ?? ''
const BEARER = process.env.DISTRIBUTED_BROWSER_TOKEN ?? ''

/** The token the stub GitHub accepts, which is any token at all. */
const TOKEN = 'ghp_pasted-by-the-operator'

const NEXT_REPOSITORY = {
  projectId: 2001,
  namespace: 'another-account/only-here',
  provider: 'github',
  instance: 'https://github.com',
  upstreamId: 501,
  webUrl: 'https://github.com/another-account/only-here',
  source: null,
  defaultBranch: 'main',
  description: 'the newly linked account',
  activityAt: null,
  private: false,
}

const projects = projectsTab
const settings = (page: Page) => page.getByRole('button', { name: 'Settings', exact: true })
const connections = (page: Page) => page.locator('[data-github-connection]')

async function replaceGithubCredential(): Promise<void> {
  // Straight at the daemon with the run's own token: the app's storage state is
  // `localStorage` on the app's origin, which a request context has no page to
  // read it from.
  const api = await request.newContext({
    baseURL: HUB,
    extraHTTPHeaders: { authorization: `Bearer ${BEARER}` },
    ...SELF_SIGNED,
  })
  const stateResponse = await api.get('/api/github')
  expect(stateResponse.ok()).toBe(true)
  const state: GithubState = await stateResponse.json()
  const existing = state.connections[0]
  const updated = await api.put(existing ? `/api/github/${existing.id}` : '/api/github', {
    data: { token: TOKEN },
  })
  expect(updated.ok()).toBe(true)
  await api.dispose()
}

async function resetGithubCredentials(seed = true): Promise<void> {
  // This suite owns a disposable browser-test fleet, never operator credentials.
  const api = await request.newContext({
    baseURL: HUB,
    extraHTTPHeaders: { authorization: `Bearer ${BEARER}` },
    ...SELF_SIGNED,
  })
  try {
    expect((await api.delete('/api/github/device')).ok()).toBe(true)
    const response = await api.get('/api/github')
    expect(response.ok()).toBe(true)
    const state: GithubState = await response.json()
    for (const connection of state.connections) {
      expect((await api.delete(`/api/github/${connection.id}`)).ok()).toBe(true)
    }
    if (seed) expect((await api.put('/api/github', { data: { token: TOKEN } })).ok()).toBe(true)
  } finally {
    await api.dispose()
  }
}

// Other specs need the disposable fleet's original PAT, even after OAuth tests
// or a failure during connection editing.
test.afterAll(async () => {
  await resetGithubCredentials()
})

test('hides a rendered catalog while a replacement credential loads', async ({ page }) => {
  let markReplacement: () => void = () => undefined
  const replacement = new Promise<void>((resolve) => {
    markReplacement = resolve
  })
  let releaseReplacement: () => void = () => undefined
  const replacementReleased = new Promise<void>((resolve) => {
    releaseReplacement = resolve
  })
  let markDelivered: () => void = () => undefined
  const delivered = new Promise<void>((resolve) => {
    markDelivered = resolve
  })
  let catalogs = 0

  await page.clock.install()
  await page.route('**/api/repositories', async (route) => {
    catalogs += 1
    if (catalogs === 1) {
      await route.continue()

      return
    }

    markReplacement()
    await replacementReleased
    await route.fulfill({ json: { state: 'ready', repositories: [NEXT_REPOSITORY], errors: [] } })
    markDelivered()
  })

  await page.goto(APP)
  await projects(page).click()
  // Nothing is starred, so the account's repositories are in the folded section
  // rather than in the grid — which is where this test reads them.
  await openOthers(page)
  const oldRepository = page.getByText(REPOSITORIES[0]?.full_name ?? '')
  await expect(oldRepository).toBeVisible()

  await replaceGithubCredential()
  await page.clock.fastForward(2_000)
  await replacement

  // The previous generation was fully rendered, but it is not shown under the
  // replacement credential while that credential's catalog is unanswered.
  await expect(oldRepository).toHaveCount(0)
  await expect(page.getByText(NEXT_REPOSITORY.namespace)).toHaveCount(0)

  releaseReplacement()
  await delivered
  await openOthers(page)
  await expect(page.getByText(NEXT_REPOSITORY.namespace)).toBeVisible()
})

test('keeps partial repositories visible and clears connection errors on recovery', async ({
  page,
}) => {
  let recovered = false
  await page.clock.install()
  await page.route('**/api/repositories', (route) =>
    route.fulfill({
      json: {
        state: recovered ? 'ready' : 'partial',
        repositories: [NEXT_REPOSITORY],
        errors: recovered
          ? []
          : [
              {
                provider: 'github',
                instance: 'https://github.com',
                connectionId: 999,
                name: 'Work',
                message: 'GitHub refused the repository listing',
              },
            ],
      },
    }),
  )
  await page.goto(APP)
  await projects(page).click()
  await openOthers(page)
  await expect(page.getByText(NEXT_REPOSITORY.namespace)).toBeVisible()
  await expect(page.getByRole('alert')).toContainText('Work: GitHub refused the repository listing')
  recovered = true
  await page.clock.fastForward(5 * 60 * 1_000)
  await expect(page.getByText('Work: GitHub refused the repository listing')).toHaveCount(0)
  await expect(page.getByText(NEXT_REPOSITORY.namespace)).toBeVisible()
})

/**
 * The other way in: a code the operator types into GitHub, and a hub that finds
 * out by asking.
 *
 * Nothing here opens github.com. What the browser is responsible for is putting
 * a code on the screen and noticing when the hub says the account is linked —
 * the authorization itself happens somewhere this test is not, which is the
 * whole point of the flow.
 */
test('authorizes on GitHub with a code, and links when the hub says so', async ({ page }) => {
  await page.goto(APP)
  await settings(page).click()

  await expect(page.getByText(`@${GITHUB_LOGIN} · pat`, { exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Remove', exact: true }).click()
  await page.getByRole('dialog').getByRole('button', { name: 'Remove', exact: true }).click()
  await expect(connections(page).getByText('0 connections', { exact: true })).toBeVisible()

  await connections(page).getByRole('button', { name: 'Add connection' }).click()
  await page.getByRole('button', { name: 'Authorize on GitHub' }).click()

  // The code, and where to type it. Both come from the hub, which got them from
  // GitHub: the browser invented neither.
  await expect(page.getByText(GITHUB_USER_CODE)).toBeVisible()
  await expect(page.getByRole('link', { name: 'https://github.com/login/device' })).toBeVisible()

  // The device code is the hub's half and must not be on the screen at all.
  await expect(page.locator('body')).not.toContainText('a-device-code')

  // Nothing else to do here: the stub says pending once and then hands over a
  // token, and the dialog closes by itself when it does.
  await expect(page.getByText(`@${GITHUB_LOGIN} · oauth`, { exact: true })).toBeVisible()
  await expect(page.getByRole('dialog', { name: 'Add GitHub connection' })).toHaveCount(0)
  await projects(page).click()
  await openOthers(page)
  for (const repository of REPOSITORIES) {
    await expect(page.getByText(repository.full_name)).toBeVisible()
  }
})

test('offers ad-hoc work and keeps disconnected project choices unavailable without connections', async ({
  page,
}) => {
  await page.goto(APP)
  await settings(page).click()
  await page.getByRole('button', { name: 'Remove', exact: true }).click()
  await page.getByRole('dialog').getByRole('button', { name: 'Remove', exact: true }).click()
  await expect(connections(page).getByText('0 connections', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Topics', exact: true }).click()

  await page
    .getByRole('navigation', { name: 'Topics' })
    .getByRole('button', { name: 'New topic' })
    .click()
  const box = page.getByRole('dialog', { name: 'New topic' })

  // Saved projects remain visible, but only ad-hoc work can be started without metadata.
  const project = box.getByRole('radiogroup', { name: 'Project' })
  await expect(project.getByRole('radio', { disabled: false })).toHaveCount(1)
  await expect(project.getByRole('radio', { name: 'No project' })).toBeChecked()
  await expect(box.getByRole('button', { name: 'Connections · 0' })).toBeVisible()
  await expect(box).not.toContainText('asking GitHub')

  // The rest of the dialog is answerable either way: a machine to run it on.
  await expect(
    box.getByRole('radiogroup', { name: 'Node' }).getByRole('radio').first(),
  ).toBeVisible()

  await box.getByRole('button', { name: 'Cancel' }).click()
})

test('manages two named PAT connections for the same login independently', async ({ page }) => {
  await resetGithubCredentials(false)
  try {
    await page.goto(APP)
    await settings(page).click()
    await expect(connections(page).getByText('0 connections', { exact: true })).toBeVisible()
    for (const name of ['Work', 'Personal']) {
      await connections(page).getByRole('button', { name: 'Add connection' }).click()
      const dialog = page.getByRole('dialog', { name: 'Add GitHub connection' })
      await dialog.getByRole('textbox', { name: 'Connection name' }).fill(name)
      await dialog.getByRole('tab', { name: 'Paste a token' }).click()
      await dialog.getByRole('textbox', { name: 'GitHub token' }).fill(`${TOKEN}-${name}`)
      await dialog.getByRole('button', { name: 'Link GitHub' }).click()
      await expect(dialog).toHaveCount(0)
    }
    await expect(connections(page).getByText('2 connections', { exact: true })).toBeVisible()
    await expect(page.getByText(`@${GITHUB_LOGIN} · pat`, { exact: true })).toHaveCount(2)
    await page
      .getByRole('group', { name: 'Work', exact: true })
      .getByRole('button', { name: 'Rename' })
      .click()
    await page.getByRole('dialog').getByRole('textbox', { name: 'Connection name' }).fill('Office')
    await page.getByRole('dialog').getByRole('button', { name: 'Save' }).click()
    const office = page.getByRole('group', { name: 'Office', exact: true })
    await office.getByRole('button', { name: 'Replace token' }).click()
    await page
      .getByRole('dialog')
      .getByRole('textbox', { name: 'GitHub token' })
      .fill(`${TOKEN}-replacement`)
    await page.getByRole('dialog').getByRole('button', { name: 'Link GitHub' }).click()
    await office.getByRole('button', { name: 'Check', exact: true }).click()
    await expect(office).toContainText(`Checked @${GITHUB_LOGIN}`)
    for (const name of ['Office', 'Personal']) {
      await page
        .getByRole('group', { name, exact: true })
        .getByRole('button', { name: 'Remove', exact: true })
        .click()
      await page.getByRole('dialog').getByRole('button', { name: 'Remove', exact: true }).click()
      await expect(page.getByRole('group', { name, exact: true })).toHaveCount(0)
    }
    await expect(connections(page).getByText('0 connections', { exact: true })).toBeVisible()
  } finally {
    await resetGithubCredentials()
  }
})

test('recovers a pending GitHub authorization after reload', async ({ page }) => {
  await resetGithubCredentials()
  try {
    await page.clock.install()
    // Freeze the renderer before its first poll; hubd retains the real pending flow.
    await page.clock.pauseAt(new Date())
    await page.goto(APP)
    await settings(page).click()
    await connections(page).getByRole('button', { name: 'Add connection' }).click()
    await page.getByRole('button', { name: 'Authorize on GitHub' }).click()
    await expect(page.getByText(GITHUB_USER_CODE)).toBeVisible()
    await page.reload()
    await settings(page).click()
    await connections(page).getByRole('button', { name: 'Add connection' }).click()
    await page.getByRole('button', { name: 'Authorize on GitHub' }).click()
    const dialog = page.getByRole('dialog', { name: 'Add GitHub connection' })
    await expect(dialog.getByRole('alert')).toBeVisible()
    await expect(dialog.getByRole('button', { name: 'Authorize on GitHub' })).toBeDisabled()
    await dialog.getByRole('button', { name: 'Cancel authorization' }).click()
    await expect(dialog.getByRole('alert')).toHaveCount(0)
    await dialog.getByRole('button', { name: 'Authorize on GitHub' }).click()
    await expect(dialog.getByText(GITHUB_USER_CODE)).toBeVisible()
    await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
    await expect(dialog).toHaveCount(0)
  } finally {
    await resetGithubCredentials()
  }
})
