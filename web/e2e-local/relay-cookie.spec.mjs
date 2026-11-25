import { lookup } from 'node:dns/promises'
import { chromium, expect, firefox, test } from '@playwright/test'
import { hostname, relayFixture, verifyCookie } from './relay-cookie.mjs'

test('localhost relay cookie over HTTP and trusted HTTPS', async ({ browserName }, testInfo) => {
  // Two cold persistent-profile launches and a CA-trust step, on a shared
  // runner: Firefox alone has spent the default budget starting twice.
  test.slow()
  const fixture = await relayFixture()
  const type = { chromium, firefox }[browserName]
  const launch = () =>
    type.launchPersistentContext(fixture.profile, {
      env: fixture.env,
      ignoreHTTPSErrors: false,
      chromiumSandbox: true,
    })
  let context
  try {
    // OS resolution is diagnostic, not a substitute for navigation through the browser resolver.
    const osLookup = await lookup(hostname, { all: true }).then(
      (addresses) => addresses,
      (error) => ({ error: error.code }),
    )
    context = await launch()
    testInfo.annotations.push({
      type: 'browser',
      description: JSON.stringify({ browserName, version: context.browser().version(), osLookup }),
    })
    await verifyCookie(context.pages()[0], fixture, 'http')
    await context.clearCookies()
    await expect(context.pages()[0].goto(`${fixture.url('https')}/untrusted`)).rejects.toThrow(
      /CERT_AUTHORITY_INVALID|SEC_ERROR_UNKNOWN_ISSUER/,
    )
    expect(fixture.requests.some((request) => request.path === '/untrusted')).toBe(false)
    await context.close()
    context = undefined
    await fixture.trust()
    context = await launch()
    await verifyCookie(context.pages()[0], fixture, 'https')
  } finally {
    await context?.close()
    await fixture.close()
  }
})
