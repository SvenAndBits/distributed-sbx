import { spawn } from 'node:child_process'
import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { createHubDatabase, type HubDatabase } from '../e2e/hubd.ts'
import { stop } from '../e2e/stop.ts'
import type { Overview } from '../src/api/types.ts'
import { expect, browserTest as test } from './test.ts'

const binary = fileURLToPath(new URL('../../bin/distributed-hubd', import.meta.url))
const readyTimeout = 30_000

async function startHub(database: HubDatabase, app: string, relayHost: string) {
  const child = spawn(
    binary,
    [
      'serve',
      '--addr',
      'localhost:0',
      ...database.args,
      '--origins',
      app,
      '--public-url',
      'https://hub.example',
      '--relay-host',
      relayHost,
    ],
    { stdio: ['ignore', 'pipe', 'pipe'], env: { ...process.env, ...database.env } },
  )
  let output = ''
  let errors = ''
  child.stderr.on('data', (chunk: Buffer) => {
    errors += chunk.toString()
  })
  try {
    const announcement = await new Promise<{ url: string; password: string }>((resolve, reject) => {
      const timer = setTimeout(
        () => reject(new Error(`hubd did not start: ${errors}`)),
        readyTimeout,
      )
      const exited = (code: number | null) => {
        clearTimeout(timer)
        reject(new Error(`hubd exited ${code}: ${errors}`))
      }
      child.once('exit', exited)
      child.once('error', (error) => {
        clearTimeout(timer)
        reject(error)
      })
      child.stdout.on('data', (chunk: Buffer) => {
        output += chunk.toString()
        const address = /serving on (http:\/\/\S+)/.exec(output)?.[1]
        if (!address) return
        clearTimeout(timer)
        child.removeListener('exit', exited)
        resolve({
          url: `http://localhost:${new URL(address).port}`,
          password: /shown once:\s+(\S+)/.exec(output)?.[1] ?? '',
        })
      })
    })
    return { ...announcement, stop: () => stop(child) }
  } catch (error) {
    await stop(child)
    throw error
  }
}

test('accepted configuration and its global notice survive real hubd restarts', async ({
  browser,
}, info) => {
  const app = process.env.DISTRIBUTED_BROWSER_LOOPBACK_APP
  if (!app) throw new Error('The real browser app fixture is required')
  const directory = await mkdtemp(join(tmpdir(), 'distributed-config-browser-'))
  const database = await createHubDatabase(directory)
  const context = await browser.newContext()
  let running: Awaited<ReturnType<typeof startHub>> | undefined
  try {
    running = await startHub(database, app, 'relay.example:31000')
    expect(running.password).not.toBe('')
    const page = await context.newPage()
    await page.goto(app)
    await page.evaluate((url) => localStorage.setItem('distributed.hub', url), running.url)
    await page.reload()
    await page.getByLabel('Password').fill(running.password)
    await page.getByRole('button', { name: 'Log in', exact: true }).click()
    const navigation = page.getByRole('navigation', { name: 'Screens', exact: true })
    await expect(navigation).toBeVisible()
    await expect(page.getByRole('status', { name: 'Hub configuration mismatch' })).toHaveCount(0)
    await navigation.getByRole('button', { name: 'Settings', exact: true }).click()
    await expect(page.locator('#relay-settings')).toBeVisible()
    await page.screenshot({ path: info.outputPath('configuration-before.png') })

    await running.stop()
    running = undefined
    running = await startHub(database, app, 'desired.example:32000')
    expect(running.password).toBe('')
    await page.evaluate((url) => localStorage.setItem('distributed.hub', url), running.url)
    await page.reload()
    const notice = page.getByRole('status', { name: 'Hub configuration mismatch' })
    await expect(notice).toContainText('1 change pending')
    for (const screen of ['Topics', 'Projects', 'Nodes', 'Fleet', 'Settings']) {
      await navigation.getByRole('button', { name: screen, exact: true }).click()
      await expect(notice).toBeVisible()
    }
    await page.screenshot({ path: info.outputPath('configuration-after.png') })
    await page.getByRole('button', { name: 'Review changes', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: 'Pending hub configuration' })
    await expect(dialog).toContainText('relay.example:31000')
    await expect(dialog).toContainText('desired.example:32000')
    await page.screenshot({ path: info.outputPath('configuration-review.png') })
    await dialog.getByRole('button', { name: 'Close', exact: true }).click()
    await expect(notice).toBeVisible()

    await running.stop()
    running = undefined
    running = await startHub(database, app, 'relay.example:31000')
    expect(running.password).toBe('')
    await page.evaluate((url) => localStorage.setItem('distributed.hub', url), running.url)
    const overviewURL = `${running.url}/api/overview`
    const overview = page.waitForResponse(
      (response) => response.url() === overviewURL && response.ok(),
    )
    await page.reload()
    const report: Overview = await (await overview).json()
    expect(report.configuration?.differences).toEqual([])
    await expect(navigation).toBeVisible()
    await expect(notice).toHaveCount(0)
  } finally {
    await context.close()
    if (running) await running.stop()
    await rm(directory, { recursive: true, force: true })
  }
})
