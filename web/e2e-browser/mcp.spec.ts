import { fixtureClient } from './resources.ts'
import { expect, browserTest as test } from './test.ts'

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

test('MCP page edits and resets permissions in the real hub', async ({ page }, testInfo) => {
  const api = fixtureClient()
  const before = await api.mcpCatalog()
  const tool = before.tools.find((candidate) => candidate.name === 'get_hub')
  // Fixture validation: the test must not overwrite another test's permission.
  if (tool?.defaultLevel !== 'allow' || before.overrides.get_hub !== undefined)
    throw new Error('The fixture must start with the built-in get_hub permission')
  await page.goto(APP)
  await expect(page.getByRole('button', { name: 'MCP', exact: true })).toBeVisible()
  await page.screenshot({ path: testInfo.outputPath('hub-before-mcp-navigation.png') })
  await page.getByRole('button', { name: 'MCP', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'MCP', exact: true })).toBeVisible()
  const blocked = page.getByRole('button', { name: `${tool.title}: Blocked`, exact: true })
  try {
    await blocked.click()
    await expect(blocked).toHaveAttribute('aria-pressed', 'true')
    await expect.poll(async () => (await api.mcpCatalog()).overrides.get_hub).toBe('blocked')
    await page.screenshot({ path: testInfo.outputPath('mcp-tool-permissions.png') })
    await page.getByRole('button', { name: `Reset ${tool.title}`, exact: true }).click()
    await expect.poll(async () => (await api.mcpCatalog()).overrides.get_hub).toBeUndefined()
    await expect(
      page.getByRole('button', { name: `${tool.title}: Allow`, exact: true }),
    ).toHaveAttribute('aria-pressed', 'true')
  } finally {
    await api.setMCPTool('get_hub', undefined)
  }
})
