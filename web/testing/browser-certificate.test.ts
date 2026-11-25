import { execFileSync } from 'node:child_process'
import { createHash, createPublicKey } from 'node:crypto'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { expect, test } from 'vitest'
import { adoptFleet, publishFleet } from '../e2e-browser/fleet.ts'
import { certificate, type Fixture, fixtureChromiumArgs } from '../e2e-browser/setup.ts'

test('pins the actual certificate public key and carries it through the worker fleet', () => {
  const directory = mkdtempSync(join(tmpdir(), 'browser-certificate-'))
  const environment = { ...process.env }
  try {
    const tls = certificate(directory)
    const publicPem = execFileSync('openssl', ['x509', '-pubkey', '-noout'], { input: tls.cert })
    const der = createPublicKey(publicPem).export({ type: 'spki', format: 'der' })
    expect(tls.spki).toBe(createHash('sha256').update(der).digest('base64'))
    expect(certificate(directory).spki).not.toBe(tls.spki)
    const fixture: Fixture = {
      certificateSpki: tls.spki,
      gitlab: '',
      app: '',
      loopbackApp: '',
      loopbackHub: '',
      hub: '',
      token: '',
      cwd: '',
      projectDir: '',
      githubProjectDir: '',
      password: '',
      nodeControl: '',
      nowhere: '',
    }
    publishFleet(17, fixture)
    process.env.TEST_PARALLEL_INDEX = '17'
    adoptFleet()
    expect(process.env.DISTRIBUTED_BROWSER_CERTIFICATE_SPKI).toBe(tls.spki)
    expect(fixtureChromiumArgs(process.env.DISTRIBUTED_BROWSER_CERTIFICATE_SPKI)).toEqual([
      `--ignore-certificate-errors-spki-list=${tls.spki}`,
    ])
  } finally {
    process.env = environment
    rmSync(directory, { recursive: true, force: true })
  }
})

test('refuses missing fixture fingerprints instead of bypassing all certificate errors', () => {
  for (const fingerprint of [undefined, '']) {
    expect(() => fixtureChromiumArgs(fingerprint)).toThrow(
      'The browser fixture requires its certificate public-key fingerprint',
    )
  }
})
