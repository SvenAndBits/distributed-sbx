import { resolveConfig } from 'vite'
import { expect, it } from 'vitest'

it('builds the hub with Vite 8 browser defaults and native transforms', async () => {
  const config = await resolveConfig({}, 'build')
  expect(config.build.target).toEqual([
    'chrome111',
    'edge111',
    'firefox114',
    'safari16.4',
    'ios16.4',
  ])
  expect(config.build.minify).toBe('oxc')
  expect(config.build.cssMinify).toBe(true)
})
