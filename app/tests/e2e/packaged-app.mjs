import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { chromium, expect, test } from '@playwright/test'

export function tracePolicy(option, retry, failed) {
  const mode = typeof option === 'object' ? option.mode : option
  const recording =
    mode === 'on' ||
    mode === 'retain-on-failure' ||
    mode === 'retain-on-failure-and-retries' ||
    (mode === 'retain-on-first-failure' && retry === 0) ||
    (mode === 'on-first-retry' && retry === 1) ||
    (mode === 'on-all-retries' && retry > 0)
  return {
    recording,
    retain:
      recording &&
      (failed ||
        mode === 'on' ||
        mode === 'on-first-retry' ||
        mode === 'on-all-retries' ||
        (mode === 'retain-on-failure-and-retries' && retry > 0)),
  }
}

export async function launchPackaged(executable, userData) {
  const info = test.info()
  // An unprivileged .deb extraction cannot preserve the helper's root owner.
  const args = process.platform === 'linux' ? ['--no-sandbox'] : []
  const child = spawn(
    executable,
    [...args, `--user-data-dir=${userData}`, '--remote-debugging-port=0'],
    {
      cwd: process.cwd(),
      stdio: ['ignore', 'ignore', 'pipe'],
    },
  )
  const exit = once(child, 'exit')
  let stderr = ''
  const endpoint = await new Promise((resolve, reject) => {
    child.once('error', reject)
    child.once('exit', (code, signal) => {
      const reason = code === null ? signal : `exit ${code}`
      reject(new Error(`the packaged app exited before its window opened (${reason}):\n${stderr}`))
    })
    child.stderr.setEncoding('utf8')
    child.stderr.on('data', (chunk) => {
      stderr += chunk
      const match = stderr.match(/DevTools listening on (ws:\/\/\S+)/)
      if (match !== null) resolve(match[1])
    })
  })
  const browser = await chromium.connectOverCDP(endpoint)
  await expect.poll(() => browser.contexts().flatMap((context) => context.pages()).length).toBe(1)
  const [context] = browser.contexts()
  let captured = false
  const captureArtifacts = async (failed) => {
    // The failure path captures before finally closes Electron; close must not export twice.
    if (captured) return
    captured = true
    const screenshot = info.project.use.screenshot
    const { mode = 'off', ...options } =
      typeof screenshot === 'object' ? screenshot : { mode: screenshot }
    const retainScreenshot =
      mode === 'on' ||
      (failed && (mode === 'only-on-failure' || (mode === 'on-first-failure' && info.retry === 0)))
    if (retainScreenshot) {
      for (const [index, page] of context.pages().entries()) {
        const path = info.outputPath(`packaged-screenshot-${index}.png`)
        await page.screenshot({ ...options, path })
        await info.attach('packaged-screenshot', {
          path,
          contentType: 'image/png',
        })
      }
    }
    // Dispose the runner's request client while its artifact channel is live.
    // It is separate from Electron's production HTTP and cookie sessions.
    await context.request.dispose()
    const trace = tracePolicy(info.project.use.trace, info.retry, failed)
    if (trace.recording) {
      const path = trace.retain ? info.outputPath('packaged-trace.zip') : undefined
      await context.tracing.stop({ path })
      if (path) await info.attach('packaged-trace', { path, contentType: 'application/zip' })
    }
  }
  return {
    firstWindow: async () => context.pages()[0],
    windows: async () => context.pages(),
    captureFailure: async (error) => {
      try {
        await captureArtifacts(true)
      } catch (collectionError) {
        throw new AggregateError([error, collectionError], 'Packaged artifact collection failed')
      }
      throw error
    },
    close: async () => {
      try {
        await captureArtifacts(false)
      } finally {
        const disconnected = once(browser, 'disconnected')
        const [window] = context.pages()
        await window.close()
        const [code, signal] = await exit
        expect(signal).toBeNull()
        expect(code).toBe(0)
        await disconnected
        await browser.close()
        await info.attach('packaged-stderr', { body: stderr, contentType: 'text/plain' })
      }
    },
  }
}
