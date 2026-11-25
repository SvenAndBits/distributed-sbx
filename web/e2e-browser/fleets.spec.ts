import { expect, test } from '@playwright/test'

// Read at module scope, the way the specs read it: this is the value a spec
// sees when its file loads, before any fixture runs.
const HUB = process.env.DISTRIBUTED_BROWSER_HUB

test('each worker loads its specs against a fleet of its own', () => {
  const { parallelIndex, config } = test.info()
  const fleets = Array.from(
    { length: config.workers },
    (_, index) => process.env[`DISTRIBUTED_BROWSER_HUB_${index}`],
  )

  expect(fleets.every((hub) => hub?.startsWith('https://localhost:'))).toBe(true)
  expect(new Set(fleets).size).toBe(config.workers)
  expect(HUB).toBe(fleets[parallelIndex])
})
