import { randomUUID } from 'node:crypto'
import { openProject } from './projects.ts'
import { expect, browserTest as test } from './test.ts'

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''
const HUB = process.env.DISTRIBUTED_BROWSER_HUB ?? ''
const TOKEN = process.env.DISTRIBUTED_BROWSER_TOKEN ?? ''

// The release's real hub stores these rules; no route replaces the feature under test.
// Each test owns its rule, so cleanup cannot remove another client's silence.
test('manages a global silence without a denial and sees another client remove it', async ({
  page,
  request,
}) => {
  const rule = `.silence-${randomUUID()}.example.test:8443`
  const headers = { authorization: `Bearer ${TOKEN}` }
  try {
    await page.goto(APP)
    await openProject(page, 'acme/payments-api')
    const global = page.getByRole('region', { name: 'Global silence rules' })
    await expect(global.getByRole('heading', { name: 'Global silence rules' })).toBeVisible()
    await global.getByLabel('Global silence rule', { exact: true }).fill(rule)
    await global.getByRole('button', { name: 'Add global rule', exact: true }).click()
    const row = global.getByRole('listitem').filter({ hasText: rule })
    await expect(row).toBeVisible()
    const stored = await request.get(`${HUB}/api/network-silence`, { headers })
    expect(stored.ok()).toBe(true)
    expect(((await stored.json()) as { rules: string[] }).rules).toContain(rule)

    await row.getByRole('button', { name: `View YAML for ${rule}` }).click()
    const dialog = page.getByRole('dialog', { name: 'Silence rule YAML' })
    await expect(dialog).toContainText(`network:\n  silence:\n    - "${rule}"`)
    await dialog.getByRole('button', { name: 'Close', exact: true }).click()

    // Navigate through the real project list to prove this is durable hub state,
    // not a component retaining what its form just submitted.
    await page.reload()
    await openProject(page, 'acme/payments-api')
    await expect(row).toBeVisible()
    const removed = await request.delete(`${HUB}/api/network-silence`, { headers, data: { rule } })
    expect(removed.ok()).toBe(true)
    await expect(row).toHaveCount(0)
  } finally {
    const cleanup = await request.delete(`${HUB}/api/network-silence`, { headers, data: { rule } })
    expect(cleanup.ok()).toBe(true)
  }
})
