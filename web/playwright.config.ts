import { defineConfig, devices } from '@playwright/test'

import { adoptFleet } from './e2e-browser/fleet.ts'
import { SELF_SIGNED } from './e2e-browser/setup.ts'

/**
 * The end-to-end test that needs a browser.
 *
 * It runs against the production bundle out of `dist`, served on its own origin,
 * with a real `distributed-hubd` and three real nodes behind it — see
 * `e2e-browser/global.ts`, which brings them up once per worker for the whole
 * run and takes them down after.
 *
 * One fleet per worker: tests can stop its nodes and change its account-wide
 * settings. Each file runs in one worker, in order.
 */

adoptFleet()

export default defineConfig({
  testDir: 'e2e-browser',
  globalSetup: './e2e-browser/global.ts',
  // Measured on 4 CPUs and a 6 GB cgroup, the CI runner's shape: a fourth
  // worker was no faster and about 0.75 GB heavier.
  workers: 3,
  fullyParallel: false,
  reporter: [
    ['list'],
    ['json', { outputFile: process.env.PLAYWRIGHT_JSON_OUTPUT_NAME ?? 'test-results/report.json' }],
  ],
  // A failure here is a wiring failure, not a flake to be papered over.
  retries: 0,
  timeout: 60_000,
  expect: { timeout: 20_000 },
  // Addresses arrive from global setup. The test fixture loads its fleet's
  // captured browser state from the output directory.
  use: {
    // DOM snapshots and the action log carry a failure; a screenshot per
    // action costs every test and is not needed to read one.
    trace: { mode: 'retain-on-failure', screenshots: false },
    // No service worker by default; worker-test.ts opts into loopback HTTP.
    //
    // Not for the reason this file used to give. It said blocking was "closer
    // to the desktop shell", which was wrong and is not why: that reasoning is
    // gone so nobody derives it again.
    //
    // The reason is `page.route`. A worker in control serves the page's
    // requests itself, and the suite's routing then sees none of them — which
    // is something this suite leans on throughout rather than in one file.
    //
    // Worker coverage uses trustworthy loopback origins instead: worker-test.ts
    // opens the same bundle and authenticates against the real hub there;
    // google-worker.spec.ts also exercises worker lifecycle and cache behavior.
    serviceWorkers: 'block',
    // Separate isolated hubs and relay origins have their own certificates;
    // the worker fleet's certificate is pinned at browser launch in test.ts.
    ...SELF_SIGNED,
  },
  // The browsers are not Playwright's own downloads. `playwright install` wants
  // Ubuntu packages, and its launch check then resolves them through the nix
  // toolchain's `ldd`, which does not know they are there. They come from
  // nixpkgs, and that check is switched off because a nix closure is not
  // something it can read; the comment at it says why.
  //
  // That pin and the
  // `@playwright/test` version in `package.json` are one decision, not two:
  // Playwright finds a browser by a build number its own release names, so the
  // two move together or it finds nothing.
  //
  projects: [
    {
      name: 'chromium',
      use: { ...devices['Desktop Chrome'], permissions: ['clipboard-read', 'clipboard-write'] },
    },
  ],
})
