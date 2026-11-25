import { defineConfig } from '@playwright/test'

if (!process.env.DISTRIBUTED_APP_EXECUTABLE)
  throw new Error('Packaged checks need DISTRIBUTED_APP_EXECUTABLE')

export default defineConfig({
  testDir: 'tests',
  testMatch: ['e2e/shell.spec.mjs', 'e2e-installed/*.spec.mjs'],
  workers: 1,
  retries: 0,
  timeout: 30_000,
})
