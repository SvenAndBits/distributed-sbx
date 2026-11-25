import type { GoogleStatus } from '../src/api/types.ts'
import { expect, type Locator, browserTest as test } from './test.ts'

/** The section's account controls, without the heading's ⓘ trigger. */
const accountButtons = (section: Locator) =>
  section.locator('button:not([aria-label^="Details on "])')

const baseline: GoogleStatus = {
  configured: false,
  connected: false,
  reconnectRequired: false,
  secretsAvailable: true,
  clientId: '',
  subject: '',
  email: '',
  revision: 0,
  updatedAt: '',
}
const heading = 'Google Cloud Platform (GCP) integration'

// These are status boundary fixtures for actual shipped UI; OAuth's real popup,
// ownership and completion are exercised separately in google-connection.spec.ts.
for (const state of [
  'unconfigured',
  'unlinked',
  'connected',
  'reconnect',
  'unavailable',
] as const) {
  test(`GCP account actions: ${state}`, async ({ page }) => {
    const status = {
      ...baseline,
      configured: state !== 'unconfigured',
      clientId: state === 'unconfigured' ? '' : 'web-client',
      connected: state === 'connected',
      reconnectRequired: state === 'reconnect',
      secretsAvailable: state !== 'unavailable',
      email: state === 'connected' || state === 'reconnect' ? 'operator@example.test' : '',
    }
    await page.route('**/api/google', (route) => route.fulfill({ json: status }))
    await page.goto(process.env.DISTRIBUTED_BROWSER_APP ?? '')
    await page.getByRole('button', { name: 'Settings', exact: true }).click()
    await page.getByRole('link', { name: heading, exact: true }).click()
    const section = page.locator('#google-settings')
    await expect(section.getByRole('heading', { name: heading })).toBeVisible()
    const primary =
      state === 'unconfigured'
        ? ['Configure OAuth client']
        : state === 'unavailable'
          ? ['View details']
          : state === 'connected'
            ? ['⋯']
            : [state === 'reconnect' ? 'Reconnect Google' : 'Connect Google', '⋯']
    await expect(accountButtons(section)).toHaveText(primary)
    const dot = section.locator('.dot')
    await expect(dot).toHaveAttribute(
      'data-choice',
      state === 'connected'
        ? 'running'
        : state === 'reconnect'
          ? 'asking'
          : state === 'unavailable'
            ? 'failed'
            : 'ended',
    )
    if (state === 'unconfigured') return
    if (state === 'unavailable') {
      await section.getByRole('button', { name: 'View details' }).click()
      await expect(page.getByRole('dialog', { name: 'Google connection' })).toContainText(
        'hubd service logs',
      )
      return
    }
    const trigger = section.getByRole('button', { name: 'Google account actions' })
    await trigger.click()
    await expect(page.getByRole('menuitem')).toHaveText(
      state === 'connected'
        ? [
            'Configure OAuth client',
            'Check connection',
            'Reconnect Google',
            'View connection details',
            'Disconnect Google',
          ]
        : state === 'reconnect'
          ? ['Configure OAuth client', 'View connection details', 'Disconnect Google']
          : ['Configure OAuth client', 'View connection details'],
    )
    await page.getByRole('menuitem', { name: 'Configure OAuth client' }).click()
    const dialog = page.getByRole('dialog', { name: 'Configure OAuth client' })
    await expect(dialog.getByLabel('Google client ID', { exact: true })).toHaveValue('web-client')
    await expect(
      dialog.getByText('Saving a client disconnects the current Google authorization.'),
    ).toHaveCount(state === 'unlinked' ? 0 : 1)
    await page.keyboard.press('Escape')
    await expect(dialog).not.toBeVisible()
    await expect(trigger).toBeFocused()
  })
}

test('OAuth import validates local files, preserves manual edits, copies callback and saves explicitly', async ({
  page,
}, testInfo) => {
  let status = { ...baseline }
  const writes: unknown[] = []
  await page.route('**/api/google', (route) => route.fulfill({ json: status }))
  await page.route('**/api/google/client', async (route) => {
    const body = route.request().postDataJSON() as { clientId: string; clientSecret: string }
    writes.push(body)
    status = { ...status, configured: true, clientId: body.clientId }
    await route.fulfill({ json: status })
  })
  await page.goto(process.env.DISTRIBUTED_BROWSER_APP ?? '')
  await page.getByRole('button', { name: 'Settings', exact: true }).click()
  await page.getByRole('link', { name: heading, exact: true }).click()
  const section = page.locator('#google-settings')
  await section.getByRole('button', { name: 'Configure OAuth client' }).click()
  const dialog = page.getByRole('dialog', { name: 'Configure OAuth client' })
  const upload = dialog.getByLabel('Google OAuth client JSON')
  for (const [text, error] of [
    ['{secret-private', 'Could not parse JSON'],
    [JSON.stringify({ installed: {} }), 'Installed application clients'],
    [
      JSON.stringify({ type: 'service_account', private_key: 'secret-private' }),
      'Service-account keys',
    ],
    [JSON.stringify({ web: { client_id: 'id', client_secret: 42 } }), 'client secret string'],
    [' '.repeat(65537), '64 KiB'],
  ] as const) {
    await upload.setInputFiles({
      name: 'invalid.json',
      mimeType: 'application/json',
      buffer: Buffer.from(text),
    })
    await expect(dialog.getByRole('alert')).toContainText(error)
    await expect(dialog).not.toContainText('secret-private')
    await expect(dialog.getByRole('button', { name: 'Save client' })).toBeDisabled()
  }
  const valid = {
    web: {
      client_id: 'uploaded-client',
      client_secret: 'uploaded-secret',
      redirect_uris: ['https://old.example.test'],
      auth_uri: 'https://bad.example.test',
      token_uri: 'https://bad.example.test',
      project_id: 'ignored-project',
    },
  }
  await upload.setInputFiles({
    name: 'downloaded-client.json',
    mimeType: 'application/json',
    buffer: Buffer.from(JSON.stringify(valid)),
  })
  await expect(dialog).toContainText('downloaded-client.json')
  await expect(dialog.getByLabel('Google client secret', { exact: true })).toHaveAttribute(
    'type',
    'password',
  )
  await expect(dialog).toContainText('not listed in the uploaded file')
  await expect(dialog.getByRole('link', { name: 'Google Console' })).toHaveAttribute(
    'href',
    'https://console.cloud.google.com/auth/clients',
  )
  const callback = await dialog.getByLabel('Google callback URL').inputValue()
  await dialog.getByRole('button', { name: 'Copy', exact: true }).click()
  await expect(dialog.getByRole('button', { name: 'Copied' })).toBeVisible()
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(callback)
  expect(writes).toEqual([])
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
  await section.getByRole('button', { name: 'Configure OAuth client' }).click()
  await expect(dialog.getByLabel('Google client secret', { exact: true })).toHaveValue('')
  await expect(dialog).not.toContainText('downloaded-client.json')
  valid.web.redirect_uris = [callback]
  await upload.setInputFiles({
    name: 'correct-callback.json',
    mimeType: 'application/json',
    buffer: Buffer.from(JSON.stringify(valid)),
  })
  await expect(dialog.getByLabel('Google client ID', { exact: true })).toHaveValue(
    'uploaded-client',
  )
  await expect(dialog).not.toContainText('not listed in the uploaded file')
  await dialog.getByLabel('Google client ID', { exact: true }).fill('manual-client')
  await dialog.getByLabel('Google client secret', { exact: true }).fill('manual-secret')
  await dialog.screenshot({ path: testInfo.outputPath('google-client-import.png') })
  await dialog.getByRole('button', { name: 'Save client' }).click()
  await expect(dialog).not.toBeVisible()
  expect(writes).toEqual([{ clientId: 'manual-client', clientSecret: 'manual-secret' }])
  await expect(section.getByRole('button', { name: 'Connect Google', exact: true })).toBeEnabled()
})

test('source check details report their time, scope and result without claiming profile IAM', async ({
  page,
}) => {
  const status: GoogleStatus = {
    ...baseline,
    configured: true,
    connected: true,
    clientId: 'client',
    email: 'operator@example.test',
  }
  await page.route('**/api/google', (route) => route.fulfill({ json: status }))
  await page.route('**/api/google/check', async (route) => {
    expect(route.request().postDataJSON()).toEqual({ serviceAccount: '' })
    status.lastCheck = {
      checkedAt: '2026-09-12T12:00:00Z',
      stage: 'refresh',
      serviceAccount: '',
      error: '',
    }
    await route.fulfill({ json: { checkedAt: status.lastCheck.checkedAt, serviceAccount: '' } })
  })
  await page.goto(process.env.DISTRIBUTED_BROWSER_APP ?? '')
  await page.getByRole('button', { name: 'Settings', exact: true }).click()
  await page.getByRole('link', { name: heading, exact: true }).click()
  await page.getByRole('button', { name: 'Google account actions' }).click()
  await page.getByRole('menuitem', { name: 'Check connection' }).click()
  const details = page.getByRole('dialog', { name: 'Google connection' })
  await expect(details).toContainText('Source OAuth refresh')
  await expect(details).toContainText('Verified')
  await expect(details).toContainText('does not verify every profile’s resource IAM permissions')
  await expect(details).not.toContainText('Not checked')
})

test('loading and failed account reads do not pretend the client is unconfigured', async ({
  page,
}) => {
  let release!: () => void
  const pending = new Promise<void>((resolve) => {
    release = resolve
  })
  let reads = 0
  await page.route('**/api/google', async (route) => {
    if (++reads === 1) {
      await pending
      await route.fulfill({ status: 503, json: { error: 'Status read unavailable' } })
    } else await route.fulfill({ json: baseline })
  })
  await page.goto(process.env.DISTRIBUTED_BROWSER_APP ?? '')
  await page.getByRole('button', { name: 'Settings', exact: true }).click()
  await page.getByRole('link', { name: heading, exact: true }).click()
  const section = page.locator('#google-settings')
  await expect(section).toContainText('Loading…')
  await expect(accountButtons(section)).toHaveCount(0)
  release()
  await expect(section).toContainText('Status unavailable')
  await expect(section).not.toContainText('Not configured')
  await section.getByRole('button', { name: 'Retry' }).click()
  await expect(accountButtons(section)).toHaveText(['Configure OAuth client'])
})

test('disconnect publishes the committed status even if its following status read fails', async ({
  page,
}) => {
  let disconnected = false
  const connected: GoogleStatus = {
    ...baseline,
    configured: true,
    connected: true,
    clientId: 'web-client',
    email: 'operator@example.test',
    subject: 'operator',
  }
  await page.route('**/api/google', async (route) => {
    if (route.request().method() === 'DELETE') {
      disconnected = true
      await route.fulfill({ json: { ...baseline, configured: true, clientId: 'web-client' } })
    } else if (disconnected) {
      await route.fulfill({ status: 503, json: { error: 'Status reload unavailable' } })
    } else await route.fulfill({ json: connected })
  })
  await page.goto(process.env.DISTRIBUTED_BROWSER_APP ?? '')
  await page.getByRole('button', { name: 'Settings', exact: true }).click()
  await page.getByRole('link', { name: heading, exact: true }).click()
  await page.getByRole('button', { name: 'Google account actions' }).click()
  await page.getByRole('menuitem', { name: 'Disconnect Google' }).click()
  await page
    .getByRole('dialog', { name: 'Disconnect Google?' })
    .getByRole('button', { name: 'Disconnect Google', exact: true })
    .click()
  const section = page.locator('#google-settings')
  await expect(section).toContainText('Not connected')
  await expect(section.getByRole('alert')).toContainText('Status reload unavailable')
  await expect(section.getByRole('button', { name: 'Connect Google', exact: true })).toBeEnabled()
  await section.getByRole('button', { name: 'Google account actions' }).click()
  await expect(page.getByRole('menuitem', { name: 'Disconnect Google' })).toHaveCount(0)
})
