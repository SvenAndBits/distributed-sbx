import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { resolve } from 'node:path'
import { build, type PreviewServer, preview } from 'vite'
import { expect, browserTest as test } from './test.ts'

let server: PreviewServer
let output: string
let origin: string

test.beforeAll(async () => {
  output = await mkdtemp(resolve(tmpdir(), 'distributed-mock-viewer-'))
  // Exercise the shipped template and build, with a fixed catalog instead of
  // the operator's gitignored, change-specific mock files.
  await build({
    configFile: resolve('vite.mock.config.ts'),
    resolve: {
      alias: [{ find: './catalog.tsx', replacement: resolve('testing/mock-fixtures.tsx') }],
    },
    build: { outDir: output },
    logLevel: 'error',
  })
  server = await preview({
    configFile: resolve('vite.mock.config.ts'),
    build: { outDir: output },
    preview: { host: '127.0.0.1', port: 0, open: false },
  })
  const address = server.httpServer.address()
  if (!address || typeof address === 'string') throw new Error('Mock preview has no TCP address')
  origin = `http://127.0.0.1:${address.port}`
})

test.afterAll(async () => {
  await new Promise<void>((resolve, reject) => {
    server.httpServer.close((error) => (error ? reject(error) : resolve()))
  })
  await rm(output, { recursive: true })
})

test('groups scenes and retains painted previews, focus and edits during navigation', async ({
  page,
}) => {
  const failures: string[] = []
  page.on('pageerror', (error) => failures.push(error.message))
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto(origin)
  await expect(page.locator('iframe')).toHaveCount(15)
  await expect(page.locator('iframe[inert]')).toHaveCount(0)
  await expect(page.getByRole('tab')).toHaveText([
    'New topic dialog',
    'Remove machine',
    'Notices',
    'Project picker',
    'Sandbox preparation',
    'Storage settings',
    'Fleet credentials',
  ])
  await expect(page.getByRole('tabpanel')).toHaveCount(1)
  expect(await page.evaluate(() => scrollY)).toBe(0)
  expect(await page.evaluate(() => document.activeElement?.tagName)).not.toBe('IFRAME')

  const frame = page.frameLocator('iframe[title="Host · Projects preview"]')
  await expect(frame.getByRole('dialog', { name: 'New topic' })).toBeVisible()
  await frame.getByRole('textbox', { name: 'Topic name' }).fill('Retain this edit')
  const documents = await Promise.all(
    page.frames().map((frame) => frame.evaluateHandle(() => document)),
  )
  const navigations: string[] = []
  page.on('framenavigated', (frame) => navigations.push(frame.url()))
  const viewerURL = page.url()
  const toolbar = await page.locator('.mock-bar').evaluateHandle((element) => element)
  const toc = page.getByRole('navigation', { name: 'New topic dialog scenarios' })
  await expect(toc.getByRole('button')).toHaveCount(8)
  for (const button of await toc.getByRole('button').all()) {
    await button.click()
    expect(page.url()).toBe(viewerURL)
    expect(await toolbar.evaluate((element) => element.isConnected)).toBe(true)
    await expect(page.locator('.mock-bar')).toBeInViewport()
    expect(
      await page.locator('.mock-bar').evaluate((element) => element.getBoundingClientRect().top),
    ).toBe(0)
  }
  const target = page.locator('[id="scenario-new-topic/sandbox-error"]')
  await expect(target).toBeInViewport()
  const top = await target.evaluate((element) => element.getBoundingClientRect().top)
  expect(top).toBeGreaterThan(40)
  expect(top).toBeLessThan(100)
  await expect(toc).toBeInViewport()

  // Inspect each section on its first visit, not just previously painted scenarios in the first tab.
  for (const title of [
    'Remove machine',
    'Notices',
    'Project picker',
    'Sandbox preparation',
    'Storage settings',
    'Fleet credentials',
  ]) {
    await page.getByRole('tab', { name: title, exact: true }).click()
    const contents = page.getByRole('navigation', { name: `${title} scenarios` })
    for (const button of await contents.getByRole('button').all()) {
      await button.click()
      await expect(
        page.getByTitle(`${await button.innerText()} preview`, { exact: true }),
      ).toBeInViewport()
      expect(page.url()).toBe(viewerURL)
      expect(await toolbar.evaluate((element) => element.isConnected)).toBe(true)
      expect(
        await page.locator('.mock-bar').evaluate((element) => element.getBoundingClientRect().top),
      ).toBe(0)
    }
  }

  for (const name of [
    'Remove machine',
    'Notices',
    'New topic dialog',
    'Notices',
    'New topic dialog',
  ]) {
    const tab = page.getByRole('tab', { name, exact: true })
    await tab.click()
    await expect(tab).toBeFocused()
    await expect(page.getByRole('tabpanel')).toHaveCount(1)
    await expect(page.locator('iframe.invisible')).toHaveCount(0)
  }
  expect(navigations).toEqual([])
  for (const [i, frame] of page.frames().entries()) {
    expect(await frame.evaluate((original) => document === original, documents[i])).toBe(true)
  }
  await expect(frame.getByRole('textbox', { name: 'Topic name' })).toHaveValue('Retain this edit')

  await page.getByRole('button', { name: 'Dark', exact: true }).click()
  for (const child of page.frames().slice(1)) {
    await expect(child.locator('html')).toHaveAttribute('data-theme', 'dark')
  }
  await page.getByRole('tab', { name: 'Remove machine', exact: true }).click()
  const removal = page.frameLocator('iframe[title="Confirmation preview"]')
  await expect(removal.getByRole('alertdialog', { name: 'Remove machine' })).toBeVisible()
  await removal.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(removal.getByRole('alertdialog')).toHaveCount(0)
  await page.getByRole('tab', { name: 'Notices', exact: true }).click()
  await page.getByRole('tab', { name: 'Remove machine', exact: true }).click()
  await expect(removal.getByRole('alertdialog')).toHaveCount(0)

  await page.setViewportSize({ width: 390, height: 844 })
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(390)
  await page.getByRole('tab', { name: 'New topic dialog', exact: true }).click()
  const bar = page.locator('.mock-bar')
  await expect
    .poll(() => bar.evaluate((element) => element.getBoundingClientRect().height))
    .toBeGreaterThan(96)
  await toc.getByRole('button', { name: 'Sandbox · Project retrieval error', exact: true }).click()
  await expect
    .poll(async () => {
      const sectionTop = await target.evaluate((element) => element.getBoundingClientRect().top)
      const barBottom = await bar.evaluate((element) => element.getBoundingClientRect().bottom)
      return sectionTop - barBottom
    })
    .toBeGreaterThanOrEqual(27)
  await expect(target).toBeInViewport()
  expect(failures).toEqual([])
})
