import { defineConfig } from '@playwright/test'

export default defineConfig({
  testDir: 'e2e-local',
  workers: 1,
  retries: 0,
  timeout: 30_000,
  projects: [
    { name: 'chromium', use: { browserName: 'chromium' } },
    { name: 'firefox', use: { browserName: 'firefox' } },
  ],
})
