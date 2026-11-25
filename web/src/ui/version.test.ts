import { describe, expect, it } from 'vitest'

import manifest from '../../package.json' with { type: 'json' }
import { appVersion, mismatched } from './version.ts'

describe('the hub against its daemon', () => {
  it('is stamped with the version its build was given', () => {
    // The same rule `vite.config.ts` applies, written out rather than imported:
    // a test that took the value from the thing under test would pass on an
    // unstamped bundle, which is the failure this is here to catch.
    expect(appVersion).toBe(process.env.VERSION || manifest.version)
  })

  it('says nothing about a hub of the same build', () => {
    expect(mismatched(appVersion)).toBe(false)
  })

  it('flags any difference, however small', () => {
    expect(mismatched('0.0.1')).toBe(true)
    expect(mismatched(`${appVersion}-dirty`)).toBe(true)
  })
})
