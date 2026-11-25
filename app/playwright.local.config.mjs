import { defineConfig } from '@playwright/test'

export default defineConfig({ testDir: 'tests/e2e-local', workers: 1, retries: 0, timeout: 30_000 })
