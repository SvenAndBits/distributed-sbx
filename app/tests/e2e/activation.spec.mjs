import { spawn } from 'node:child_process'
import { once } from 'node:events'

import { _electron as electron, expect, test } from '@playwright/test'
import electronPath from 'electron'

const sandboxArgs = process.platform === 'linux' ? ['--no-sandbox'] : []

test('cold and warm OS inputs only activate the exact capability', async () => {
  const testInfo = test.info()
  const userData = testInfo.outputPath('activation-profile')
  const args = [...sandboxArgs, `--user-data-dir=${userData}`, '.']
  for (const invalid of ['distributed://activate?code=secret', 'https://attacker.example/']) {
    const child = spawn(electronPath, [...args, invalid], { stdio: 'pipe' })
    expect(await once(child, 'exit')).toEqual([0, null])
  }
  const desktop = await electron.launch({
    executablePath: electronPath,
    args: [...args, 'distributed://activate'],
  })
  try {
    const page = await desktop.firstWindow()
    await page.waitForURL('app://distributed/')
    await page.evaluate(() => {
      globalThis.activationSentinel = 'same-document'
    })
    for (const input of [
      'distributed://activate?code=secret',
      'distributed://activate/',
      'app://distributed/',
      'distributed://activate',
      undefined,
    ]) {
      await desktop.evaluate(({ app, BrowserWindow, shell }) => {
        BrowserWindow.getAllWindows()[0].hide()
        globalThis.activationExternalCalls = []
        shell.openExternal = async (url) => {
          globalThis.activationExternalCalls.push(url)
        }
        globalThis.activationReceived = new Promise((resolve) =>
          app.once('second-instance', () => resolve()),
        )
      })
      const child = spawn(electronPath, [...args, ...(input === undefined ? [] : [input])], {
        stdio: 'pipe',
      })
      expect(await once(child, 'exit')).toEqual([0, null])
      await desktop.evaluate(() => globalThis.activationReceived)
      const expected = input === undefined || input === 'distributed://activate'
      expect(
        await desktop.evaluate(({ BrowserWindow }) => BrowserWindow.getAllWindows()[0].isVisible()),
      ).toBe(expected)
      expect(await desktop.evaluate(() => globalThis.activationExternalCalls)).toEqual([])
      expect(await page.evaluate(() => globalThis.activationSentinel)).toBe('same-document')
      expect(page.url()).toBe('app://distributed/')
      expect(await desktop.windows()).toHaveLength(1)
    }
    // Exercise the macOS event path without mutating Launch Services on this host.
    for (const raw of ['distributed://activate?state=secret', 'distributed://activate']) {
      expect(
        await desktop.evaluate(({ app, BrowserWindow }, url) => {
          const window = BrowserWindow.getAllWindows()[0]
          window.hide()
          let prevented = false
          app.emit(
            'open-url',
            {
              preventDefault() {
                prevented = true
              },
            },
            url,
          )
          return { prevented, visible: window.isVisible() }
        }, raw),
      ).toEqual({ prevented: true, visible: raw === 'distributed://activate' })
    }
  } finally {
    await desktop.close()
  }
})
