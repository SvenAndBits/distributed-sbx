import { expect, test } from 'vitest'

import { Vault } from './secrets.ts'

/**
 * The guard on the thing that regressed three times.
 *
 * Every previous fix was to one assertion that printed a live credential, and
 * each time the next careless line was one review away — a `toMatch` printing
 * what it received, a `not.toContain` printing the needle, a placeholder check
 * that ran before the guarded assertion and failed first. The suites those
 * lines live in need a machine, credentials and forty minutes, so nothing could
 * have caught a fourth one until it had already run in CI and put a key in a
 * job log.
 *
 * This needs none of that. It writes the careless lines on purpose, lets them
 * fail, and reads what vitest was about to print — which is the only question
 * that actually matters, and the only one the wrapper's design can get wrong.
 *
 * The value below is not a credential. It is a string shaped like one, and the
 * assertions are about whether it comes back out.
 */

/**
 * A stand-in for a live credential. Not one; nothing here talks to anything.
 *
 * Assembled at run time rather than written out, so that no credential-shaped
 * literal sits in the tree for a secret scanner to report.
 */
const LIVE = ['sk-ant-api03', 'NOT-A-REAL-KEY', '0123456789abcdef'].join('-')

/** What vitest would have printed for an assertion, without failing this test. */
function printed(assertion: () => void): string {
  try {
    assertion()
  } catch (thrown) {
    return String((thrown as Error).message)
  }

  throw new Error('the assertion was supposed to fail, so that what it prints can be read')
}

test('a secret does not print itself, however carelessly it is asserted on', () => {
  const vault = new Vault()
  const secret = vault.keep('ANTHROPIC_API_KEY', LIVE)

  // Four ways a future author might reach for it without thinking. None of
  // them is how these suites are written; all of them are what the wrapper is
  // for. `expect` takes `any`, so the compiler stops none of these — what
  // stops them is that every path vitest's printer takes to a value goes
  // through `toString`, `toJSON` or node's inspect hook, and all three answer
  // with the marker.
  const careless = [
    printed(() => expect(secret).toBe('something else')),
    printed(() => expect('a haystack').toContain(secret as unknown as string)),
    printed(() => expect(`${secret}`).toBe('something else')),
    printed(() => expect({ key: secret }).toEqual({ key: 'something else' })),
    JSON.stringify({ key: secret }),
    `${secret}`,
  ]

  for (const printout of careless) {
    expect(printout).not.toContain(LIVE)
    expect(printout).toContain('«redacted»')
  }
})

test('the vault scrubs text that carries any of the credentials it holds', () => {
  const vault = new Vault()
  vault.keep('ANTHROPIC_API_KEY', LIVE)
  vault.keep('DISTRIBUTED_GITHUB_TOKEN', 'ghp_notarealtokeneither00000')

  // All of them, which is the half that was wrong before: the suite redacted
  // one of four, and the GitHub token was as real, was written into a clone
  // URL, and reached the same shell.
  const scrubbed = vault.redact(
    `clone https://x-access-token:ghp_notarealtokeneither00000@h/r\n${LIVE}`,
  )

  expect(scrubbed).not.toContain(LIVE)
  expect(scrubbed).not.toContain('ghp_notarealtokeneither00000')
})

test('an empty credential is refused rather than kept', () => {
  // A vault holding an empty string would redact every character of every
  // message it ever touched, because '' is a substring of everything.
  expect(() => new Vault().keep('DISTRIBUTED_GITHUB_TOKEN', '')).toThrow(
    /DISTRIBUTED_GITHUB_TOKEN is empty/,
  )
})
