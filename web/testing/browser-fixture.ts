import { mkdtemp } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import type { Page } from '@playwright/test'
import { createServer, type InlineConfig } from 'vite'
import { expect, onTestFinished } from 'vitest'

export async function createBrowserFixtureServer(config: InlineConfig) {
  // Vite replaces cacheDir/deps on a configuration change. Concurrent fixture
  // servers must not delete or replace each other's live optimized dependencies.
  // The cache is not removed after the test: server.close() cancels the
  // dependency optimizer without waiting for a write already in progress, so
  // removing it here races that write. packaging/browser-fixture-test.sh points
  // TMPDIR at the run's retained working directory.
  const cacheDir = await mkdtemp(join(tmpdir(), 'distributed-vite-fixture-'))
  const server = await createServer({ ...config, cacheDir })
  onTestFinished(() => server.close())
  return server
}

export function recordBrowserFixtureErrors(page: Page) {
  const errors: string[] = []
  page.on('pageerror', (error) => errors.push(error.stack ?? error.message))
  page.on('requestfailed', (request) => {
    errors.push(`${request.url()}: ${request.failure()?.errorText}`)
  })
  page.on('response', (response) => {
    // Fixture validation: a failed module request must not become only a readiness timeout.
    if (!response.ok()) errors.push(`HTTP ${response.status()}: ${response.url()}`)
  })
  onTestFinished(() => expect(errors).toEqual([]))
}
