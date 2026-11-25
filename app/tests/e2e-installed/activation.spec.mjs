import { spawn, spawnSync } from 'node:child_process'
import { once } from 'node:events'
import { mkdir, readFile, writeFile } from 'node:fs/promises'
import path from 'node:path'

import { chromium, expect, test } from '@playwright/test'

import { verifyLinuxProtocol } from '../../scripts/protocol-metadata.mjs'

async function browserProcessID(root) {
  const { processInfo } = await root.send('SystemInfo.getProcessInfo')
  const browsers = processInfo.filter((process) => process.type === 'browser')
  expect(browsers).toHaveLength(1)
  expect(browsers[0].id).toBeGreaterThan(0)
  return browsers[0].id
}

async function connectProfile(userData) {
  const portFile = path.join(userData, 'DevToolsActivePort')
  let endpoint
  await expect
    .poll(async () => {
      try {
        endpoint = await readFile(portFile, 'utf8')
        return endpoint.split('\n').length >= 2
      } catch (error) {
        // The OS-launched process creates this file when its CDP listener is ready.
        if (error.code === 'ENOENT') return false
        throw error
      }
    })
    .toBe(true)
  const [port] = endpoint.split('\n')
  const browser = await chromium.connectOverCDP(`http://127.0.0.1:${port}`)
  const root = await browser.newBrowserCDPSession()
  const processID = await browserProcessID(root)
  await expect.poll(() => browser.contexts().flatMap((context) => context.pages()).length).toBe(1)
  const page = browser.contexts()[0].pages()[0]
  await page.waitForURL('app://distributed/')
  const cdp = await page.context().newCDPSession(page)
  // Playwright emulates focus by default; OS dispatch must prove native focus.
  await cdp.send('Emulation.setFocusEmulationEnabled', { enabled: false })
  return { browser, page, root, processID }
}

async function closeProfile(browser) {
  // Closing a CDP client only disconnects it. Close the app's windows and wait
  // for the root connection to end before disposing the client or its profile.
  const disconnected = once(browser, 'disconnected')
  for (const context of browser.contexts()) for (const page of context.pages()) await page.close()
  await disconnected
  await browser.close()
}

test('the installed Linux MIME handler dispatches cold and warm packaged activation in isolated XDG', async () => {
  const testInfo = test.info()
  expect(process.platform).toBe('linux')
  const executable = path.resolve(process.env.DISTRIBUTED_APP_EXECUTABLE)
  const root = path.resolve(path.dirname(executable), '../..')
  const desktop = verifyLinuxProtocol(root)
  const home = testInfo.outputPath('os-home')
  const userData = path.join(home, 'profile')
  const data = path.join(home, 'data')
  const applications = path.join(data, 'applications')
  const config = path.join(home, 'config')
  await Promise.all([applications, config, userData].map((dir) => mkdir(dir, { recursive: true })))
  const env = {
    ...process.env,
    HOME: home,
    XDG_CONFIG_HOME: config,
    XDG_DATA_HOME: data,
    XDG_DATA_DIRS: data,
  }
  // Install the package's desktop entry in a private user XDG tree. Only the
  // installation prefix and test process flags differ from a system installation.
  const installed = desktop.replace(/^Exec=.*$/m, (line) => {
    expect(line).toBe('Exec=/opt/Distributed/distributed-app %U')
    return `Exec="${executable}" --no-sandbox --user-data-dir="${userData}" --remote-debugging-port=0 %U`
  })
  await writeFile(path.join(applications, 'distributed-app.desktop'), installed)
  const run = (args) => {
    const result = spawnSync('gio', args, {
      env,
      encoding: 'utf8',
      ...(args[0] === 'open' ? { stdio: 'ignore' } : {}),
    })
    if (result.error) throw result.error
    expect(result.status, result.stderr).toBe(0)
    return result.stdout
  }
  run(['mime', 'x-scheme-handler/distributed', 'distributed-app.desktop'])
  expect(run(['mime', 'x-scheme-handler/distributed'])).toContain('distributed-app.desktop')
  // Invalid cold inputs exit rather than leaving an app window running.
  for (const raw of ['distributed://activate?code=secret', 'app://distributed/']) {
    const child = spawn(executable, ['--no-sandbox', `--user-data-dir=${userData}`, raw], {
      env,
      stdio: 'pipe',
    })
    expect(await once(child, 'exit')).toEqual([0, null])
  }
  run(['open', 'distributed://activate'])
  const { browser, page, root: browserRoot, processID } = await connectProfile(userData)
  const isolatedData = path.join(home, 'isolated-profile')
  const isolated = spawn(
    executable,
    ['--no-sandbox', `--user-data-dir=${isolatedData}`, '--remote-debugging-port=0'],
    { env, stdio: 'ignore' },
  )
  const isolatedExit = once(isolated, 'exit')
  const {
    browser: otherBrowser,
    page: otherPage,
    processID: isolatedProcessID,
  } = await connectProfile(isolatedData)
  try {
    expect(isolatedProcessID).not.toBe(processID)
    await page.evaluate(() => {
      globalThis.activationSentinel = 'registered-installation'
    })
    await otherPage.evaluate(() => {
      globalThis.activationSentinel = 'isolated-profile'
    })
    await otherPage.bringToFront()
    await expect.poll(() => otherPage.evaluate(() => document.hasFocus())).toBe(true)
    await expect.poll(() => page.evaluate(() => document.hasFocus())).toBe(false)
    run(['open', 'distributed://activate'])
    await expect.poll(() => page.evaluate(() => document.hasFocus())).toBe(true)
    expect(await page.evaluate(() => globalThis.activationSentinel)).toBe('registered-installation')
    expect(await otherPage.evaluate(() => globalThis.activationSentinel)).toBe('isolated-profile')
    expect(await otherPage.evaluate(() => document.hasFocus())).toBe(false)
    // DevToolsActivePort is a startup rendezvous, not an instance identifier.
    // Every GIO launch has --remote-debugging-port=0; the losing process can
    // overwrite that shared file while Electron finishes its deferred app.quit.
    // Query the original live root session instead: no reconnect or file race.
    expect(await browserProcessID(browserRoot)).toBe(processID)
    expect(browser.contexts().flatMap((context) => context.pages())).toHaveLength(1)
    for (const raw of [
      'distributed://activate?state=secret',
      'distributed://activate/',
      'https://attacker.example/',
    ]) {
      await otherPage.bringToFront()
      await expect.poll(() => otherPage.evaluate(() => document.hasFocus())).toBe(true)
      await expect.poll(() => page.evaluate(() => document.hasFocus())).toBe(false)
      const child = spawn(executable, ['--no-sandbox', `--user-data-dir=${userData}`, raw], {
        env,
        stdio: 'pipe',
      })
      expect(await once(child, 'exit')).toEqual([0, null])
      expect(await page.evaluate(() => document.hasFocus())).toBe(false)
      expect(page.url()).toBe('app://distributed/')
      expect(await page.evaluate(() => globalThis.activationSentinel)).toBe(
        'registered-installation',
      )
    }
    // Ordinary second launch still focuses this registered profile.
    const child = spawn(executable, ['--no-sandbox', `--user-data-dir=${userData}`], {
      env,
      stdio: 'pipe',
    })
    expect(await once(child, 'exit')).toEqual([0, null])
    await expect.poll(() => page.evaluate(() => document.hasFocus())).toBe(true)
    expect(await browserProcessID(browserRoot)).toBe(processID)
  } finally {
    await Promise.all([closeProfile(otherBrowser), closeProfile(browser)])
    expect(await isolatedExit).toEqual([0, null])
  }
})
