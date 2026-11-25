import { emptySSHStatus } from '../src/api/ssh-fixture.test-support.ts'
import { onTheClipboard } from './clipboard.ts'
import { GITHUB_LOGIN, NODE } from './setup.ts'
import { expect, type Page, browserTest as test } from './test.ts'

/**
 * The Settings screen carries the hub-wide identities a sandboxed topic needs:
 * GitHub and registry access. SSH imports and signing have their own real-hub
 * browser spec. Secret values are write-only.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''
const HUB = process.env.DISTRIBUTED_BROWSER_HUB ?? ''

const settings = (page: Page) => page.getByRole('button', { name: 'Settings', exact: true })

test('section links scroll only the settings viewport at desktop and narrow widths', async ({
  page,
}) => {
  for (const width of [1280, 390]) {
    await page.setViewportSize({ width, height: 640 })
    await page.goto(APP)
    await settings(page).click()
    const viewport = page.getByRole('main', { name: 'Settings' }).locator('.scroller')
    for (const name of ['Terminal shell', 'Relay', 'Sandbox diagnostics']) {
      await page
        .getByRole('navigation', { name: 'Settings sections' })
        .getByRole('link', { name })
        .click()
      const heading = page.getByRole('heading', { name, exact: true })
      await expect(heading).toBeVisible()
      const positions = await heading.evaluate((element) => {
        const viewport = element.closest('.scroller')
        if (!viewport) throw new Error('settings section is outside the scroll viewport')
        const heading = element.getBoundingClientRect()
        const bounds = viewport.getBoundingClientRect()
        return {
          top: heading.top,
          bottom: heading.bottom,
          viewportTop: bounds.top,
          viewportBottom: bounds.bottom,
        }
      })
      expect(positions.top).toBeGreaterThanOrEqual(positions.viewportTop)
      expect(positions.bottom).toBeLessThanOrEqual(positions.viewportBottom)
      expect(await page.evaluate(() => document.scrollingElement?.scrollTop)).toBe(0)
    }
    expect(await viewport.evaluate((element) => element.scrollTop)).toBeGreaterThan(0)
    const pageOverflow = await page.evaluate(() => {
      const root = document.scrollingElement
      if (!root) throw new Error('document has no scrolling element')
      return root.scrollHeight - root.clientHeight
    })
    expect(pageOverflow).toBeLessThanOrEqual(1)
  }
})

test('shows the GitHub connection status', async ({ page }) => {
  await page.goto(APP)
  await settings(page).click()

  // The run links an account before anything else, so the screen names it. This
  // is the real hub answering, not a stub.
  const card = page.locator('[data-github-connection]')
  await expect(card).toBeVisible()
  await expect(card.getByText(`@${GITHUB_LOGIN} · pat`, { exact: true })).toBeVisible()
  await expect(card.locator('[data-choice="running"]')).toBeVisible()
  await expect(card.getByRole('button', { name: 'Remove', exact: true })).toBeVisible()
})

test('sets and removes a registry credential without showing the PAT', async ({ page }) => {
  const status = {
    github: { connected: true, logins: [GITHUB_LOGIN] },
    ssh: emptySSHStatus(),
    registries: [] as { host: string; username: string }[],
    sandboxLogLevel: 'off',
    previewCap: 32 << 20,
    sandboxInstrumentation: false,
    relay: { enabled: false, rewriteHost: false },
    launch: { shells: { entries: [{ kind: 'sh', enabled: true }] } },
  }

  await page.route('**/api/settings', async (route) => {
    if (route.request().method() !== 'GET') return route.continue()

    return route.fulfill({ json: status })
  })
  await page.route('**/api/settings/registries/*', async (route) => {
    if (route.request().method() === 'PUT') {
      status.registries = [{ host: 'docker.io', username: 'docker-user' }]

      return route.fulfill({ json: status.registries[0] })
    }
    if (route.request().method() === 'DELETE') {
      status.registries = []

      return route.fulfill({ status: 204, body: '' })
    }

    return route.continue()
  })

  await page.goto(APP)
  await settings(page).click()

  const section = page.locator('#image-settings')
  await expect(section.getByText('No registry credential')).toBeVisible()
  await section.getByRole('button', { name: 'Add credential' }).click()
  const dialog = page.getByRole('dialog', { name: 'Registry credential' })
  await expect(dialog.getByLabel('Registry host')).toHaveValue('docker.io')
  await dialog.getByLabel('Registry username').fill('docker-user')
  await dialog.getByLabel('Registry personal access token').fill('dckr_pat_never-render-this')
  await dialog.getByRole('button', { name: 'Save credential' }).click()

  await expect(dialog).toBeHidden()
  await expect(section.getByText('1 registry')).toBeVisible()
  await expect(section.getByText('docker.io · docker-user')).toBeVisible()
  await expect(page.locator('body')).not.toContainText('dckr_pat_never-render-this')

  await section.getByRole('button', { name: 'Actions for docker.io' }).click()
  await page.getByRole('menuitem', { name: 'Remove' }).click()
  await expect(section.getByText('No registry credential')).toBeVisible()
})

test('saves the relay default while disabled, retaining the saved value after a failed write', async ({
  page,
}) => {
  await page.goto(APP)
  await settings(page).click()
  await page.getByRole('link', { name: 'Relay', exact: true }).click()
  const toggle = page.getByRole('switch', { name: 'Rewrite Host header' })
  await expect(toggle).not.toBeChecked()
  await expect(toggle).toBeEnabled()
  await expect(page.getByRole('status', { name: 'Relay availability' })).toHaveText(
    'Not configured',
  )

  await page.route(
    '**/api/settings/relay',
    (route) =>
      route.fulfill({
        status: 500,
        json: { error: 'relay setting could not be saved' },
      }),
    { times: 1 },
  )
  await toggle.click()
  await expect(page.getByRole('alert')).toHaveText('relay setting could not be saved')
  await expect(toggle).not.toBeChecked()
  await expect(toggle).toBeEnabled()

  // The successful writes and reloads use the real hub and its SQLite settings.
  await toggle.focus()
  await page.keyboard.press('Space')
  await expect(toggle).toBeChecked()
  await expect(page.getByRole('alert')).toHaveCount(0)
  await page.reload()
  await settings(page).click()
  await expect(toggle).toBeChecked()
  await toggle.click()
  await expect(toggle).not.toBeChecked()
  await expect(toggle).toBeEnabled()
  await page.reload()
  await settings(page).click()
  await expect(toggle).not.toBeChecked()
})

test('saves Sandbox instrumentation on the hub and lists each node directory', async ({ page }) => {
  const root = '/var/lib/distributed/.distributed/data/instrumentation'
  let fleet = 0
  await page.route('**/api/nodes', async (route) => {
    const response = await route.fetch()
    const nodes = (await response.json()) as Array<Record<string, unknown>>
    for (const node of nodes) node.sandboxDiagnosticsRoot = root
    fleet = nodes.length
    return route.fulfill({ response, json: nodes })
  })

  await page.goto(APP)
  await settings(page).click()
  await page.getByRole('link', { name: 'Sandbox diagnostics' }).click()
  const section = page.locator('#diagnostics-settings')
  const toggle = section.getByRole('switch', { name: 'Enable sandbox instrumentation' })
  await expect(toggle).not.toBeChecked()
  await expect(section.getByText(root)).toHaveCount(0)

  try {
    await toggle.click()
    await expect(toggle).toBeChecked()
    // One row per node, each with the directory it reported.
    await expect.poll(() => fleet).toBeGreaterThan(0)
    await expect(section.getByText(root)).toHaveCount(fleet)

    // The real hub kept it: a fresh load reads it back.
    await page.reload()
    await settings(page).click()
    await expect(toggle).toBeChecked()

    await toggle.click()
    await expect(toggle).not.toBeChecked()
    await expect(section.getByText(root)).toHaveCount(0)
    await page.reload()
    await settings(page).click()
    await expect(toggle).not.toBeChecked()
  } finally {
    // The fleet's hub is shared with the other specs: whatever failed above,
    // instrumentation is off when this test ends.
    const response = await page.request.put(`${HUB}/api/settings/sandbox-instrumentation`, {
      data: { enabled: false },
      headers: { origin: new URL(APP).origin },
    })
    expect(response.ok()).toBe(true)
  }
})

test('autosaves Sandbox logging, reverts failures, and shows the same node path', async ({
  page,
}) => {
  const root = '/var/lib/distributed/.distributed/data/logs'
  let level = 'off'
  let failNextWrite = true

  await page.route('**/api/nodes', async (route) => {
    const response = await route.fetch()
    const nodes = (await response.json()) as Array<Record<string, unknown>>
    for (const node of nodes) node.sandboxLogRoot = root
    return route.fulfill({ response, json: nodes })
  })
  await page.route('**/api/settings/sandbox-log-level', async (route) => {
    const method = route.request().method()
    if (failNextWrite) {
      failNextWrite = false
      return route.fulfill({ status: 500, json: { error: 'the setting could not be saved' } })
    }
    if (method === 'DELETE') level = 'off'
    else level = ((await route.request().postDataJSON()) as { level: string }).level
    return method === 'DELETE'
      ? route.fulfill({ status: 204, body: '' })
      : route.fulfill({ json: { level } })
  })

  await page.goto(APP)
  await settings(page).click()
  await page.getByRole('link', { name: 'Sandbox diagnostics' }).click()
  await expect(page.getByRole('heading', { name: 'Sandbox diagnostics' })).toBeVisible()

  const section = page.locator('#diagnostics-settings')
  const toggle = section.getByRole('switch', { name: 'Enable sandbox logging' })
  await expect(toggle).not.toBeChecked()
  await toggle.click()
  // The alert under this section's card is the only report of a refused write;
  // without waiting for it, an unchecked switch could be one that had not
  // moved yet.
  await expect(section.getByRole('alert')).toContainText('the setting could not be saved')
  await expect(toggle).not.toBeChecked()
  await expect(section.getByRole('combobox', { name: 'Level' })).toBeHidden()

  await toggle.click()
  await expect(toggle).toBeChecked()
  const choice = section.getByRole('combobox', { name: 'Level' })
  await expect(choice).toContainText('Debug')
  await choice.click()
  await page.getByRole('option', { name: 'Trace' }).click()
  // The switches and the level each carry a Saving status; none says anything
  // once the hub has taken the write, and the route is what proves the hub
  // took this one.
  await expect(section.getByRole('status')).toHaveText(['', '', ''])
  await expect.poll(() => level).toBe('trace')
  await expect(choice).toContainText('Trace')
  await expect(page.getByText(root).first()).toBeVisible()
  await expect(page.getByRole('button', { name: 'Copy path' }).first()).toBeVisible()

  // The same path is reachable beside the machine it belongs to, off that
  // node's own menu on the Nodes screen — the one place it is wanted with a
  // machine in mind rather than with the setting.
  await page.getByRole('button', { name: 'Nodes', exact: true }).click()
  // A sentinel first: the path here is a constant, so a read that found the
  // previous attempt's copy would pass without this copy having happened.
  await page.evaluate(() => navigator.clipboard.writeText('nothing was copied yet'))
  expect(await onTheClipboard(page)).toBe('nothing was copied yet')
  await page.getByRole('button', { name: `More actions for ${NODE}` }).click()
  await page.getByRole('menuitem', { name: 'Copy sandbox log path' }).click()
  await expect.poll(() => onTheClipboard(page)).toBe(root)
})
