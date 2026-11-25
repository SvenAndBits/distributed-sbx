import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { fileURLToPath } from 'node:url'
import { chromium, expect, test } from '@playwright/test'
import electronPath from 'electron'
import { relayFixture, verifyCookie } from '../../../web/e2e-local/relay-cookie.mjs'

test('Electron native networking keeps the localhost relay cookie', async ({
  browserName: _browserName,
}, testInfo) => {
  const fixture = await relayFixture()
  let child
  let context
  const launch = async () => {
    // Playwright's Electron launcher adds --no-sandbox. Launch directly to keep it enabled.
    child = spawn(
      electronPath,
      [
        fileURLToPath(new URL('../fixtures/relay-window.cjs', import.meta.url)),
        '--remote-debugging-port=0',
      ],
      {
        env: { ...fixture.env, RELAY_BROWSER_PROFILE: fixture.profile },
        stdio: ['ignore', 'ignore', 'pipe', 'ipc'],
      },
    )
    const endpoint = await new Promise((resolve, reject) => {
      let output = ''
      child.once('error', reject)
      child.once('exit', (code, signal) =>
        reject(new Error(`Electron exited (${code}, ${signal}): ${output}`)),
      )
      child.stderr.setEncoding('utf8')
      child.stderr.on('data', (chunk) => {
        output += chunk
        const match = output.match(/DevTools listening on (ws:\/\/\S+)/)
        if (match !== null) resolve(match[1])
      })
    })
    const browser = await chromium.connectOverCDP(endpoint)
    context = browser.contexts()[0]
    await expect.poll(() => context.pages().length).toBe(1)
    return context.pages()[0]
  }
  const close = async () => {
    const exited = once(child, 'exit')
    await context.pages()[0].close()
    expect(await exited).toEqual([0, null])
    child = undefined
  }
  const nativeFetch = async (scheme) => {
    const message = once(child, 'message')
    child.send(fixture.url(scheme))
    const [result] = await message
    expect(result).toMatchObject({ ok: true })
    testInfo.annotations.push({ type: scheme, description: JSON.stringify(result) })
    expect(fixture.requests.find((request) => request.path === '/main-fetch').cookie).toBe(
      '__Host-distributed_relay=proof',
    )
  }
  try {
    let page = await launch()
    await verifyCookie(page, fixture, 'http')
    await nativeFetch('http')
    await context.clearCookies()
    await expect(page.goto(`${fixture.url('https')}/untrusted`)).rejects.toThrow(
      'ERR_CERT_AUTHORITY_INVALID',
    )
    expect(fixture.requests.some((request) => request.path === '/untrusted')).toBe(false)
    await close()
    await fixture.trust()
    page = await launch()
    await verifyCookie(page, fixture, 'https')
    await nativeFetch('https')
    await close()
  } finally {
    // A failed assertion or launch must not leave the fixture process alive.
    if (child && child.exitCode === null && child.signalCode === null) {
      const exited = once(child, 'exit')
      child.kill()
      await exited
    }
    await fixture.close()
  }
})
