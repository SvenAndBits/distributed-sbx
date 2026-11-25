import { capableNodes } from './lifecycle.ts'
import { projectsTab } from './projects.ts'
import { expect, browserTest as test } from './test.ts'

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''
const HUB = process.env.DISTRIBUTED_BROWSER_HUB ?? ''
const headers = { authorization: `Bearer ${process.env.DISTRIBUTED_BROWSER_TOKEN ?? ''}` }

test('opens the fixed No project editor, validates, saves and deletes configuration', async ({
  page,
  request,
}, testInfo) => {
  const read = await request.get(`${HUB}/api/adhoc-sandbox-config`, { headers })
  expect(read.ok()).toBe(true)
  expect(await read.json()).toMatchObject({ present: false })
  try {
    await page.goto(APP)
    await projectsTab(page).click()
    const card = page.locator('[data-project="0"]')
    await expect(card).toContainText('No project')
    await expect(page.getByRole('button', { name: /Other repositories/ })).toBeVisible()
    await page.screenshot({ path: testInfo.outputPath('adhoc-projects-after.png'), fullPage: true })
    await card.click()
    const screen = page.getByRole('region', { name: 'No project configuration editor' })
    const editor = screen.getByLabel('No project sandbox configuration YAML', { exact: true })
    await expect(editor).toBeVisible()
    await expect(screen).toContainText('Defaults')
    await expect(screen.getByRole('tab')).toHaveCount(1)
    await expect(screen.getByLabel('Hub Dockerfile')).toHaveCount(0)
    await expect(
      page.getByRole('button', { name: /Rename|Move project|Delete project/ }),
    ).toHaveCount(0)
    await editor.click()
    await page.keyboard.insertText('build: {dockerfile: Dockerfile}\n')
    await screen.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(screen.getByRole('alert')).toContainText('build')
    await editor.click()
    await page.keyboard.press('ControlOrMeta+a')
    await page.keyboard.insertText('network:\n  allow: [example.com]\n')
    await screen.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(screen.getByText('Unsaved', { exact: true })).toHaveCount(0)
    await expect(screen.getByRole('button', { name: 'Save', exact: true })).toBeDisabled()
    await page.reload()
    await expect(editor).toContainText('example.com')
    await screen.getByRole('button', { name: 'Configuration actions' }).click()
    await page.getByRole('menuitem', { name: 'Delete configuration' }).click()
    await page
      .getByRole('alertdialog', { name: 'Delete sandbox configuration?' })
      .getByRole('button', { name: 'Delete configuration' })
      .click()
    await expect(screen).toContainText('Defaults')
    await expect(editor).not.toContainText('example.com')
    await screen.getByRole('button', { name: '← Projects', exact: true }).click()
    await expect(card).toBeVisible()
  } finally {
    const latest = await request.get(`${HUB}/api/adhoc-sandbox-config`, { headers })
    expect(latest.ok()).toBe(true)
    const config = (await latest.json()) as { present: boolean; generation: number }
    if (config.present) {
      const deleted = await request.delete(`${HUB}/api/adhoc-sandbox-config`, {
        headers,
        data: { generation: config.generation },
      })
      expect(deleted.ok()).toBe(true)
    }
  }
})

test('offers No project without a directory or a checkout probe', async ({ page }, testInfo) => {
  // This fixture has no VM runtime. Script only its capability report; all UI and config reads are real.
  await capableNodes(page)
  await page.goto(APP)
  await page
    .getByRole('navigation', { name: 'Topics' })
    .getByRole('button', { name: 'New topic' })
    .click()
  const box = page.getByRole('dialog', { name: 'New topic' })
  const probes: string[] = []
  page.on('request', (request) => {
    if (request.url().includes('sandbox-probes')) probes.push(request.url())
  })
  await box.getByRole('radio', { name: 'No project' }).check()
  await expect(box.getByRole('radiogroup', { name: 'Placement' })).toHaveCount(0)
  await expect(box.getByLabel('Directory')).toHaveCount(0)
  await expect(box.getByRole('switch', { name: 'Docker', exact: true })).not.toBeChecked()
  await expect(box.getByText('Cloud integrations', { exact: true })).toHaveCount(0)
  expect(probes).toEqual([])
  await page.screenshot({ path: testInfo.outputPath('adhoc-new-topic-after.png'), fullPage: true })
  await box.getByRole('button', { name: 'Cancel', exact: true }).click()
})
