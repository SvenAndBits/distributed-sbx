import { defineConfig } from 'vitest/config'

/**
 * The end-to-end tests that need a machine of their own.
 *
 * Out of `make test` on purpose: they install packages and enable a user unit
 * on the machine they run on, so they run only on a throwaway sandbox runner
 * guest. `make e2e-sandbox-package` installs the node's .deb and sandboxes a
 * topic into a microVM; `make e2e-vm-update` has the packaged doctor move the
 * machine from one release to the next, and `make e2e-vm-install` has it
 * install everything. Each target names its file, and this config is what they
 * share.
 */

export default defineConfig({
  test: {
    include: ['e2e-vm/**/*.test.ts'],
    // One machine, installed once, driven through a sequence — so a file is
    // the unit of parallelism and there is nothing to run beside it.
    fileParallelism: false,
    // Generous, because the first test to ask for the machine waits for its
    // packages to be built and installed. What each assertion is actually
    // allowed is written where the assertion is, in the timeout it waits with.
    testTimeout: 30 * 60_000,
    hookTimeout: 30 * 60_000,
  },
})
