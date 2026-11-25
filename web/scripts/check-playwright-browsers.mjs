import { access } from 'node:fs/promises'

import { chromium } from '@playwright/test'

// Playwright exposes full Chromium here while its default headless launch uses
// the shell. Devbox installs both from one atomic browser derivation, so the
// exposed executable is the supported revision sentinel for both.
const executablePath = chromium.executablePath()

try {
  await access(executablePath)
} catch {
  console.error('Playwright cannot find browser builds supplied by devbox:')
  console.error(`  chromium: ${executablePath}`)
  console.error(
    'Bump the nixpkgs revision in packaging/devbox/playwright/flake.nix and the @playwright/test version in web/package.json together.',
  )
  process.exitCode = 1
}
