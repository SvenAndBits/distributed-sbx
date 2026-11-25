import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { resolve } from 'node:path'
import { type Browser, chromium, expect as playwrightExpect } from '@playwright/test'
import { build, type PreviewServer, preview } from 'vite'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

const browserExpect = playwrightExpect.configure({ timeout: 20_000 })

let output: string
let server: PreviewServer
let browser: Browser
let origin: string
let previewRequested = false
let previewResponse = Promise.resolve()

beforeAll(async () => {
  output = await mkdtemp(resolve(tmpdir(), 'distributed-mock-runtime-'))
  await build({
    configFile: resolve('vite.mock.config.ts'),
    resolve: {
      alias: [{ find: './catalog.tsx', replacement: resolve('testing/mock-fixtures.tsx') }],
    },
    build: { outDir: output },
    logLevel: 'error',
  })
  server = await preview({
    configFile: false,
    root: resolve('mock'),
    build: { outDir: output },
    preview: { host: '127.0.0.1', port: 0 },
    plugins: [
      {
        name: 'test-scoped-unready-preview',
        configurePreviewServer(server) {
          server.middlewares.use(async (request, response, next) => {
            if (request.url !== '/unready-preview') return next()
            previewRequested = true
            await previewResponse
            response.statusCode = 500
            response.setHeader('Content-Type', 'text/html')
            response.end('<!doctype html><title>Preview failed</title><p>Preview failed</p>')
          })
        },
      },
    ],
  })
  const address = server.httpServer.address()
  if (!address || typeof address === 'string')
    throw new Error('Mock test server has no TCP address')
  origin = `http://127.0.0.1:${address.port}`
  browser = await chromium.launch({ executablePath: chromium.executablePath() })
})

afterAll(async () => {
  await browser?.close()
  if (server)
    await new Promise<void>((done, reject) =>
      server.httpServer.close((error) => (error ? reject(error) : done())),
    )
  await rm(output, { recursive: true, force: true })
})

describe('built viewer', () => {
  it('revokes readiness before navigation commits, ignores old document messages and accepts a ready reload', async () => {
    const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } })
    const page = await context.newPage()
    try {
      await page.goto(origin)
      await browserExpect(page.locator('iframe[inert]')).toHaveCount(0)
      const selector = 'iframe[data-scenario="remove-machine/confirmation"]'
      const preview = page.locator(selector)
      const frame = page
        .frames()
        .find((frame) => frame.url().includes('scenario=remove-machine%2Fconfirmation'))
      if (!frame) throw new Error('Expected ready hidden removal preview')
      const originalURL = frame.url()
      const oldToken = await frame.evaluate(() => document.documentElement.dataset.mockReadyToken)
      if (!oldToken) throw new Error('Expected a per-document readiness token')
      const proxy = await preview.evaluateHandle((frame: HTMLIFrameElement) => frame.contentWindow)
      let releasePreview: (() => void) | undefined
      previewResponse = new Promise<void>((done) => {
        releasePreview = done
      })
      const navigation = frame.goto(`${origin}/unready-preview`)
      try {
        await browserExpect.poll(() => previewRequested).toBe(true)
        // No response has arrived: the old Document and WindowProxy still exist, but navigation revoked readiness.
        await browserExpect(preview).toHaveAttribute('data-ready', 'false')
        await browserExpect(preview).toHaveAttribute('inert', '')
      } finally {
        releasePreview?.()
        await navigation
      }
      expect(
        await preview.evaluate(
          (frame: HTMLIFrameElement, original) => frame.contentWindow === original,
          proxy,
        ),
      ).toBe(true)
      // Reproduce an old queued message's source and payload after the replacement Document is installed.
      await frame.evaluate(
        (documentToken) =>
          parent.postMessage(
            { type: 'mock-ready', scenarioId: 'remove-machine/confirmation', documentToken },
            location.origin,
          ),
        oldToken,
      )
      await page.evaluate(async () => {
        await new Promise<void>((done) =>
          requestAnimationFrame(() => requestAnimationFrame(() => done())),
        )
      })
      await browserExpect(preview).toHaveAttribute('data-ready', 'false')
      await browserExpect(preview).toHaveClass('invisible')
      await frame.goto(originalURL)
      await browserExpect(preview).toHaveAttribute('data-ready', 'true')
      expect(await frame.evaluate(() => document.documentElement.dataset.mockReadyToken)).not.toBe(
        oldToken,
      )
    } finally {
      await context.close()
    }
  })
})
