import type { HubSettingsStatus, RelaySettingsStatus } from '../src/api/types.ts'
import { type APIRequestContext, expect, browserTest as test } from './test.ts'

async function readRelay(request: APIRequestContext, hub: string): Promise<RelaySettingsStatus> {
  const response = await request.get(`${hub}/api/settings`)
  expect(response.ok()).toBe(true)
  const settings = (await response.json()) as HubSettingsStatus
  expect(typeof settings.relay.rewriteHost).toBe('boolean')
  return settings.relay
}

async function withRewriteHostDisabled(
  request: APIRequestContext,
  hub: string,
  run: () => Promise<void>,
) {
  const original = await readRelay(request, hub)
  try {
    const setup = await request.put(`${hub}/api/settings/relay`, { data: { rewriteHost: false } })
    expect(setup.ok()).toBe(true)
    expect(await readRelay(request, hub)).toEqual({ ...original, rewriteHost: false })
    await run()
  } finally {
    // Restore the shared hub even if a browser assertion or the scenario's write fails.
    // API requests bypass page routes, including the deliberate write-failure route.
    const restored = await request.put(`${hub}/api/settings/relay`, {
      data: { rewriteHost: original.rewriteHost },
    })
    expect(restored.ok()).toBe(true)
    expect(await readRelay(request, hub)).toEqual(original)
  }
}

for (const enabled of [false, true]) {
  test(`Relay availability stays read-only while changing its independent default (configured=${enabled})`, async ({
    page,
  }, testInfo) => {
    const hub = process.env.DISTRIBUTED_BROWSER_HUB
    const app = process.env.DISTRIBUTED_BROWSER_APP
    // The caller must start the real, authenticated shared-hub fixture.
    if (!hub || !app) throw new Error('The browser app and hub are required')
    await withRewriteHostDisabled(page.request, hub, async () => {
      let refuse = false
      const writes: unknown[] = []
      // The selected availability fact, whatever relay the shared hub has.
      const availability = ({ origin: _, ...relay }: RelaySettingsStatus): RelaySettingsStatus =>
        enabled ? { ...relay, enabled, origin: 'https://relay.example.com' } : { ...relay, enabled }
      await page.route('**/api/settings', async (route) => {
        const response = await route.fetch()
        expect(response.ok()).toBe(true)
        const settings = (await response.json()) as HubSettingsStatus
        await route.fulfill({ json: { ...settings, relay: availability(settings.relay) } })
      })
      await page.route('**/api/settings/relay', async (route) => {
        writes.push(route.request().postDataJSON())
        if (refuse) {
          await route.fulfill({ status: 503, json: { error: 'Relay default could not be saved' } })
          return
        }
        // Exercise the real setting write, then supply the selected availability fact.
        const response = await route.fetch()
        expect(response.ok()).toBe(true)
        const relay = (await response.json()) as RelaySettingsStatus
        await route.fulfill({ json: availability(relay) })
      })
      await page.goto(app)
      await page.getByRole('button', { name: 'Settings', exact: true }).click()
      await page.getByRole('link', { name: 'Relay', exact: true }).click()
      const section = page.locator('#relay-settings')
      const status = section.getByRole('status', { name: 'Relay availability' })
      const toggle = section.getByRole('switch', { name: 'Rewrite Host header' })
      await expect(status).toHaveText(
        enabled
          ? 'https://relay.example.comports on https://*.relay.example.com'
          : 'Not configured',
      )
      await expect(toggle).not.toBeChecked()
      await expect(toggle).toBeEnabled()
      await expect(toggle).toHaveAccessibleDescription(
        /does not enable Relay or change active leases/,
      )
      await toggle.click()
      await expect(toggle).toBeChecked()
      await expect(toggle).toBeEnabled()
      await expect(status).toHaveText(
        enabled
          ? 'https://relay.example.comports on https://*.relay.example.com'
          : 'Not configured',
      )
      refuse = true
      await toggle.click()
      await expect(page.getByRole('alert')).toContainText('Relay default could not be saved')
      await expect(toggle).toBeChecked()
      await expect(toggle).toBeEnabled()
      expect(writes).toEqual([{ rewriteHost: true }, { rewriteHost: false }])
      await page.setViewportSize({ width: 390, height: 844 })
      await page.emulateMedia({ colorScheme: 'dark' })
      await page.getByRole('link', { name: 'Relay', exact: true }).click()
      const statusBox = await status.boundingBox()
      const toggleBox = await toggle.boundingBox()
      expect(statusBox).not.toBeNull()
      expect(toggleBox).not.toBeNull()
      expect(toggleBox?.y).toBeGreaterThan((statusBox?.y ?? 0) + (statusBox?.height ?? 0))
      expect(toggleBox?.x).toBeGreaterThan(300)
      await expect(section.getByRole('switch')).toHaveCount(1)
      await section.screenshot({ path: testInfo.outputPath(`relay-${enabled}-narrow-dark.png`) })
    })
  })
}

test('restores the shared Relay setting when a scenario fails after a real write', async ({
  request,
}) => {
  const hub = process.env.DISTRIBUTED_BROWSER_HUB
  // Cleanup is tested against the same real hub as the browser scenarios.
  if (!hub) throw new Error('The browser hub is required')
  const original = await readRelay(request, hub)
  const failure = new Error('Scenario interrupted after saving the Relay setting')
  await expect(
    withRewriteHostDisabled(request, hub, async () => {
      const changed = await request.put(`${hub}/api/settings/relay`, {
        data: { rewriteHost: !original.rewriteHost },
      })
      expect(changed.ok()).toBe(true)
      expect(await readRelay(request, hub)).toEqual({
        ...original,
        rewriteHost: !original.rewriteHost,
      })
      throw failure
    }),
  ).rejects.toBe(failure)
  expect(await readRelay(request, hub)).toEqual(original)
})
