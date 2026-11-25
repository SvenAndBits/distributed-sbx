import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { dirname, join } from 'node:path'
import { describe, expect, it } from 'vitest'

const require = createRequire(import.meta.url)
const json = (path: URL) => JSON.parse(readFileSync(path, 'utf8'))
const flake = new URL('../../packaging/devbox/playwright/', import.meta.url)

describe('Playwright browser pair', () => {
  it("uses the installed driver's complete upstream catalog", () => {
    const installed = JSON.parse(
      readFileSync(
        join(dirname(require.resolve('playwright-core/package.json')), 'browsers.json'),
        'utf8',
      ),
    )
    expect(json(new URL('browsers.json', flake))).toEqual(installed)
  })

  it('pins both suites to the same driver release', () => {
    const version = require('playwright-core/package.json').version
    for (const suite of ['web', 'app']) {
      const manifest = json(new URL(`../../${suite}/package.json`, import.meta.url))
      expect(manifest.devDependencies['@playwright/test']).toBe(version)
    }
  })

  it('supplies native archive hashes for only the selected browser components', () => {
    const hashes = json(new URL('hashes.json', flake))
    expect(Object.keys(hashes).sort()).toEqual([
      'chromium',
      'chromium-headless-shell',
      'ffmpeg',
      'firefox',
    ])
    for (const systems of Object.values(hashes)) {
      expect(Object.keys(systems as object).sort()).toEqual([
        'aarch64-darwin',
        'aarch64-linux',
        'x86_64-linux',
      ])
    }
  })
})
