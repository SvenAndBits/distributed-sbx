import { createHash, generateKeyPairSync, randomBytes } from 'node:crypto'
import type { SSHSettingsStatus } from './types.ts'

export function emptySSHStatus(): SSHSettingsStatus {
  return {
    revision: 0,
    keys: [],
    authenticationKeyId: '',
    signingKeyId: '',
    committerName: '',
    committerEmail: '',
    additionalKnownHosts: '',
    knownHosts: '',
    registration: {},
  }
}

/** Ephemeral test-only Ed25519 identity; Node exports JWK but not OpenSSH containers. */
export function sshIdentity() {
  const pair = generateKeyPairSync('ed25519')
  const jwk = pair.privateKey.export({ format: 'jwk' })
  if (!jwk.x || !jwk.d) throw new Error('Ed25519 public and private bytes are required')
  const publicBytes = Buffer.from(jwk.x, 'base64url')
  const privateBytes = Buffer.concat([Buffer.from(jwk.d, 'base64url'), publicBytes])
  const uint32 = (value: number) => {
    const buffer = Buffer.alloc(4)
    buffer.writeUInt32BE(value)
    return buffer
  }
  const field = (value: Buffer | string) => {
    const buffer = Buffer.from(value)
    return Buffer.concat([uint32(buffer.length), buffer])
  }
  const publicBlob = Buffer.concat([field('ssh-ed25519'), field(publicBytes)])
  const check = randomBytes(4)
  const privateBlob = Buffer.concat([
    check,
    check,
    field('ssh-ed25519'),
    field(publicBytes),
    field(privateBytes),
    field('browser-test'),
  ])
  const blockSize = 8
  const padding = Buffer.from(
    Array.from({ length: blockSize - (privateBlob.length % blockSize) }, (_, index) => index + 1),
  )
  const encoded = Buffer.concat([
    Buffer.from('openssh-key-v1\0'),
    field('none'),
    field('none'),
    field(''),
    uint32(1),
    field(publicBlob),
    field(Buffer.concat([privateBlob, padding])),
  ]).toString('base64')
  return {
    privateKey: `-----BEGIN OPENSSH PRIVATE KEY-----\n${encoded}\n-----END OPENSSH PRIVATE KEY-----\n`,
    publicKey: `ssh-ed25519 ${publicBlob.toString('base64')}`,
    fingerprint: `SHA256:${createHash('sha256').update(publicBlob).digest('base64').replace(/=+$/, '')}`,
  }
}
