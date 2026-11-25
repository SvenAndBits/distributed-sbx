import { emptySSHStatus } from '../src/api/ssh-fixture.test-support.ts'
import type { HubSettingsStatus } from '../src/api/types.ts'
import { expect, browserTest as test } from './test.ts'

/**
 * Initial setup points at provider connections in Settings, without requiring
 * GitHub specifically or preventing projectless work.
 *
 * The real run has three nodes enrolled and an account linked, neither of which
 * is the first-run state. So this test stubs the fleet empty and the account
 * unlinked — the two answers that put the app on the first-run screen. What is
 * under test is the app's own routing: that the requirement survives and that
 * it sends the operator to Settings.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

test('offers Git provider connections and routes to Settings', async ({ page }) => {
  // Empty fleet shows first-run; absent provider connections leave its connection control available.
  await page.route('**/api/nodes', (route) => route.fulfill({ json: [] }))
  await page.route('**/api/github', (route) =>
    route.fulfill({ json: { linked: false, deviceFlow: true, connections: [] } }),
  )
  await page.route('**/api/gitlab', (route) =>
    route.fulfill({ json: { linked: false, connections: [] } }),
  )
  await page.route('**/api/settings', (route) =>
    route.fulfill({
      json: {
        github: { connected: false, logins: [] },
        ssh: emptySSHStatus(),
        registries: [],
        sandboxLogLevel: 'off',
        previewCap: 32 << 20,
        sandboxInstrumentation: false,
        relay: { enabled: false, rewriteHost: false },
        launch: { shells: { entries: [{ kind: 'sh', enabled: true }] } },
      } satisfies HubSettingsStatus,
    }),
  )

  await page.goto(APP)

  // The connection action routes to Settings without requiring a particular provider.
  await expect(page.getByRole('heading', { name: 'Connect a node' })).toBeVisible()
  await expect(page.getByText('Connect a Git provider.')).toBeVisible()
  const open = page.getByRole('button', { name: 'Open Settings' })
  await expect(open).toBeVisible()

  await open.click()

  // Settings is where the link is now established: it says the account is not
  // connected and offers the control to connect it.
  const connections = page.locator('[data-github-connection]')
  await expect(connections.getByText('0 connections', { exact: true })).toBeVisible()
  await expect(connections.getByRole('button', { name: 'Add connection' })).toBeVisible()
})
