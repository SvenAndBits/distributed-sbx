import { writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { _electron as electron, expect, test } from '@playwright/test'
import electronPath from 'electron'
import { topicBrowserFixture } from './topic-browser-fixture.mjs'

async function native(app) {
  return app.evaluate(({ BrowserWindow, WebContentsView }) => {
    const window = BrowserWindow.getAllWindows()[0]
    return window.contentView.children
      .filter((view) => view.webContents && view.webContents !== window.webContents)
      .map((view) => ({
        url: view.webContents.getURL(),
        nativePage: view instanceof WebContentsView,
        visible: view.getVisible(),
        bounds: view.getBounds(),
      }))
  })
}

async function screenshot(app, info, name) {
  // capturePage captures only the hub renderer, omitting its native child views.
  // Capture the real desktop compositor so the evidence includes the page pane.
  const image = await app.evaluate(async ({ desktopCapturer, screen }) => {
    const sources = await desktopCapturer.getSources({
      types: ['screen'],
      thumbnailSize: screen.getPrimaryDisplay().size,
    })
    return sources[0].thumbnail.toPNG().toString('base64')
  })
  const path = process.env.TOPIC_BROWSER_SCREENSHOTS
    ? join(process.env.TOPIC_BROWSER_SCREENSHOTS, name)
    : info.outputPath(name)
  await writeFile(path, Buffer.from(image, 'base64'))
  await info.attach(name, { path, contentType: 'image/png' })
}

/** A topic's row in the sidebar; its name also titles its dashboard and tab. */
function topicRow(owner, name) {
  return owner.getByRole('navigation', { name: 'Topics' }).getByText(name, { exact: true })
}

async function connectHub(owner, fixture) {
  await owner.waitForURL('app://distributed/')
  // Add a hub through the real profile flow. Mutating a running bootstrap
  // page's legacy address races its pending adoption effect with the reload.
  await owner.getByLabel('Hub address').fill(fixture.origin)
  await owner.getByLabel('Alias', { exact: true }).fill('Desktop fixture')
  await owner.getByLabel('Password').fill('fixture-password')
  await owner.getByRole('button', { name: 'Connect', exact: true }).click()
  await expect(owner.getByRole('navigation', { name: 'Screens' })).toBeVisible()
}

async function enterTopic(owner, fixture) {
  await connectHub(owner, fixture)
  await topicRow(owner, 'Preview work').click()
  await expect(owner.getByRole('tab', { name: 'Preview work', exact: true })).toBeVisible()
}

async function captureExternal(app) {
  // Only substitute the OS boundary; all hub controls and preload requests remain real.
  await app.evaluate(({ shell }) => {
    globalThis.externalURLs = []
    shell.openExternal = async (url) => globalThis.externalURLs.push(url)
  })
}

test('topic browser integrates the shipped hub with native page panes', async ({
  browserName: _browserName,
}, info) => {
  const fixture = await topicBrowserFixture()
  const app = await electron.launch({
    executablePath: electronPath,
    args: [`--user-data-dir=${info.outputPath('user-data')}`, '.'],
  })
  const errors = []
  try {
    const owner = await app.firstWindow()
    owner.on('pageerror', (error) => errors.push(error.message))
    owner.on('console', (message) => {
      if (message.type() === 'error') errors.push(message.text())
    })
    await connectHub(owner, fixture)
    await topicRow(owner, 'Preview work').click()
    const fleet = owner.getByRole('region', { name: 'Fleet', exact: true })
    await expect(fleet).toContainText('0 machines')
    await expect(fleet.getByRole('button', { name: 'Grant access', exact: true })).toBeEnabled()
    await expect(fleet.getByRole('alert')).toHaveCount(0)
    await expect(owner.getByRole('tab', { name: 'Preview work', exact: true })).toBeVisible()
    await screenshot(app, info, 'topic-browser-before.png')
    await topicRow(owner, 'Preview work').click()
    await owner.getByRole('button', { name: 'Open port 3000', exact: true }).click()
    const portOpened = app.waitForEvent('window')
    await owner.getByRole('button', { name: 'Open in browser', exact: true }).click()
    await expect(owner.getByLabel('Page address')).toHaveValue(`${fixture.origin}/`)
    const port = await portOpened
    await port.waitForURL(`${fixture.origin}/`)
    await expect(port.getByRole('heading')).toHaveText('Development server')
    await expect(owner.getByRole('tab', { name: /Development server/ })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    await port.getByLabel('Draft').fill('Preserved native page')
    await expect
      .poll(() => native(app))
      .toEqual([
        {
          url: `${fixture.origin}/`,
          nativePage: true,
          visible: true,
          bounds: expect.objectContaining({
            width: expect.any(Number),
            height: expect.any(Number),
          }),
        },
      ])
    expect(
      JSON.parse(fixture.requests.find((request) => request.path.endsWith('/relay-leases')).body),
    ).toEqual({ port: 3000, rewriteHost: true })
    const showPort = async () => {
      await owner.getByRole('tab', { name: /Development server/ }).click()
      await expect.poll(() => native(app)).toHaveLength(1)
      await expect(port.getByLabel('Draft')).toHaveValue('Preserved native page')
    }

    await owner.getByRole('tab', { name: 'Preview work', exact: true }).click()
    await expect.poll(() => native(app)).toEqual([])
    await showPort()
    await topicRow(owner, 'Preview work').click()
    await expect.poll(() => native(app)).toEqual([])
    await showPort()
    await topicRow(owner, 'Other work').click()
    await expect.poll(() => native(app)).toEqual([])
    await expect(fleet).toContainText('0 machines')
    await expect(fleet.getByRole('button', { name: 'Grant access', exact: true })).toBeEnabled()
    await expect(fleet.getByRole('alert')).toHaveCount(0)
    await topicRow(owner, 'Preview work').click()
    await showPort()
    await owner.getByText('notes.txt', { exact: true }).click()
    await expect.poll(() => native(app)).toEqual([])
    await expect(owner.getByRole('tab', { name: /notes.txt/ })).toBeVisible()
    await expect(owner.locator('.cm-content')).toContainText('Topic notes')
    await showPort()

    await screenshot(app, info, 'topic-browser-after.png')

    expect(await app.windows()).toHaveLength(2)
    expect(
      fixture.requests
        .filter((request) => request.path === '/__distributed/bootstrap')
        .map((request) => request.cookie),
    ).toEqual([''])
    expect(fixture.requests.findLast((request) => request.path === '/').cookie).toBe(
      '__Host-distributed_relay=page',
    )
    for (const path of [
      '/api/fleet',
      '/api/fleet/requests',
      '/api/topics/topic-0/fleet',
      '/api/topics/topic-1/fleet',
    ]) {
      expect(fixture.requests).toContainEqual(expect.objectContaining({ method: 'GET', path }))
    }
    expect(fixture.unexpected).toEqual([])
  } finally {
    await app.close()
    await fixture.close()
    // Keep renderer failures in the report even when a missing screen times out first.
    expect(errors).toEqual([])
  }
})
