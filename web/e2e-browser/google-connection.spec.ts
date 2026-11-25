import type { GoogleStatus } from '../src/api/types.ts'
import type { Locator } from './test.ts'
import { expect, test } from './worker-test.ts'

/** The section's account controls, without the heading's ⓘ trigger. */
const accountButtons = (section: Locator) =>
  section.locator('button:not([aria-label^="Details on "])')

function gate() {
  let resolve!: () => void
  const promise = new Promise<void>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

// The browser flow is under test here; hubd's crypto, PKCE and persistence have
// real-HTTP/SQLite coverage in hubd/api/google_test.go. Only boundary replies are fixtures.
test('Google connection returns through a real popup and same-origin channel', async ({
  page,
  context,
  app,
}, testInfo) => {
  const status: GoogleStatus = {
    clientId: '',
    configured: false,
    connected: false,
    reconnectRequired: false,
    secretsAvailable: true,
    subject: '',
    email: '',
    revision: 0,
    updatedAt: '',
  }
  const state = 'google-browser-fixture-state-0123456789abcdef'
  let completed = false
  let starts = 0
  let originalHub = ''
  let originalCookie = ''
  const startRequested = gate()
  const releaseStart = gate()
  const completeRequested = gate()
  const releaseComplete = gate()
  await page.route('**/api/google', async (route) => {
    if (route.request().method() === 'DELETE') {
      status.connected = false
      status.subject = ''
      status.email = ''
    }
    await route.fulfill({ json: status })
  })
  await page.route('**/api/google/client', async (route) => {
    expect(route.request().postDataJSON()).toEqual({
      clientId: 'client-fixture',
      clientSecret: 'client-secret-fixture',
    })
    status.clientId = 'client-fixture'
    status.configured = true
    await route.fulfill({ json: status })
  })
  await page.route('**/api/google/authorize', async (route) => {
    starts += 1
    originalHub = new URL(route.request().url()).origin
    originalCookie = (await route.request().headerValue('cookie')) ?? ''
    expect(originalCookie).toContain('__Host-distributed_session=')
    if (starts === 1) {
      startRequested.resolve()
      await releaseStart.promise
    }
    const { redirectUri } = route.request().postDataJSON() as { redirectUri: string }
    expect(new URL(redirectUri).origin).toBe(new URL(app).origin)
    const url = new URL('https://accounts.google.com/o/oauth2/v2/auth')
    url.search = new URLSearchParams({
      state,
      redirect_uri: redirectUri,
      response_type: 'code',
      code_challenge_method: 'S256',
      code_challenge: 'challenge-fixture',
    }).toString()
    await route.fulfill({
      json: { url: url.href, state, expiresAt: new Date(Date.now() + 300_000).toISOString() },
    })
  })
  await context.route('https://accounts.google.com/o/oauth2/v2/auth?**', async (route) => {
    const request = new URL(route.request().url())
    const target = new URL(request.searchParams.get('redirect_uri') ?? '')
    target.searchParams.set('state', request.searchParams.get('state') ?? '')
    target.searchParams.set('code', 'returned-code-fixture')
    await route.fulfill({
      status: 200,
      contentType: 'text/html',
      headers: { 'cross-origin-opener-policy': 'same-origin' },
      body: `<script>location.replace(${JSON.stringify(target.href)})</script>`,
    })
  })
  await page.route('**/api/google/complete', async (route) => {
    expect(route.request().postDataJSON()).toEqual({ state, code: 'returned-code-fixture' })
    expect(new URL(route.request().url()).origin).toBe(originalHub)
    expect(await route.request().headerValue('cookie')).toBe(originalCookie)
    completeRequested.resolve()
    await releaseComplete.promise
    completed = true
    status.connected = true
    status.subject = 'verified-subject'
    status.email = 'operator@example.test'
    await route.fulfill({ json: status })
  })

  await page.goto(app)
  await page.getByRole('button', { name: 'Settings', exact: true }).click()
  await page
    .getByRole('link', { name: 'Google Cloud Platform (GCP) integration', exact: true })
    .click()
  const section = page.locator('#google-settings')
  await expect(section).toContainText('Not configured')
  await section.getByRole('button', { name: 'Configure OAuth client', exact: true }).click()
  const editor = page.getByRole('dialog', { name: 'Configure OAuth client', exact: true })
  await editor
    .getByRole('textbox', { name: 'Google client ID', exact: true })
    .fill('client-fixture')
  await editor.getByLabel('Google client secret', { exact: true }).fill('client-secret-fixture')
  await editor.getByRole('button', { name: 'Save client', exact: true }).click()
  await expect(editor).not.toBeVisible()
  await expect(page.locator('body')).not.toContainText('client-secret-fixture')
  const opening = page.waitForEvent('popup')
  await section.getByRole('button', { name: 'Connect Google', exact: true }).click()
  const blank = await opening
  await startRequested.promise
  expect(blank.url()).toBe('about:blank')
  await section.getByRole('button', { name: 'Cancel login', exact: true }).click()
  await expect.poll(() => blank.isClosed()).toBe(true)
  await expect(section.getByRole('button', { name: 'Connect Google', exact: true })).toBeEnabled()
  expect(completed).toBe(false)
  releaseStart.resolve()

  await section.getByRole('button', { name: 'Connect Google', exact: true }).click()
  await completeRequested.promise
  await expect(section.getByRole('button', { name: 'Cancel login', exact: true })).toHaveCount(0)
  await expect(accountButtons(section)).toHaveCount(0)
  await expect(section).toContainText('Finishing connection')
  // Leaving during commit must not abort persistence or update an unmounted view.
  await page.getByRole('button', { name: 'Projects', exact: true }).click()
  const completion = page.waitForResponse('**/api/google/complete')
  releaseComplete.resolve()
  await completion
  await page.getByRole('button', { name: 'Settings', exact: true }).click()
  await page
    .getByRole('link', { name: 'Google Cloud Platform (GCP) integration', exact: true })
    .click()
  await expect(section).toContainText('operator@example.test')
  await expect(section.getByRole('alert')).toHaveCount(0)
  expect(completed).toBe(true)
  await section.screenshot({ path: testInfo.outputPath('google-connected.png') })
  await section.getByRole('button', { name: 'Google account actions' }).click()
  await page.getByRole('menuitem', { name: 'Disconnect Google', exact: true }).click()
  await page
    .getByRole('dialog', { name: 'Disconnect Google?' })
    .getByRole('button', { name: 'Disconnect Google', exact: true })
    .click()
  await expect(section).toContainText('Not connected')
})
