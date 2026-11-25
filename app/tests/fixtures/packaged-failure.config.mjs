import { defineConfig } from '@playwright/test'

export default defineConfig({
  testDir: '.',
  testMatch: 'packaged-failure.probe.mjs',
  workers: 1,
  retries: 0,
  timeout: 30_000,
  reporter: 'json',
  use: { trace: 'retain-on-failure', screenshot: 'only-on-failure' },
})
