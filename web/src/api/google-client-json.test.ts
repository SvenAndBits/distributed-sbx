import { describe, expect, it } from 'vitest'
import {
  googleClientJSONLimit,
  parseGoogleClientJSON,
  readGoogleClientJSON,
} from './google-client-json.ts'

const credentials = { client_id: 'web-client', client_secret: 'secret-value' }

describe('Google Web application client import', () => {
  it('extracts only credentials and optional redirect metadata, never uploaded routing or projects', () => {
    expect(
      parseGoogleClientJSON(
        JSON.stringify({
          web: {
            ...credentials,
            redirect_uris: ['https://hub.test/?distributed_oauth=google'],
            auth_uri: 'https://attacker.test/auth',
            token_uri: 'https://attacker.test/token',
            project_id: 'not-a-topic-default',
          },
        }),
      ),
    ).toEqual({
      clientId: 'web-client',
      clientSecret: 'secret-value',
      redirectURIs: ['https://hub.test/?distributed_oauth=google'],
    })
    expect(parseGoogleClientJSON(JSON.stringify({ web: credentials })).redirectURIs).toBeUndefined()
  })
  it.each([
    ['{secret-value', 'Could not parse JSON'],
    [JSON.stringify({ installed: credentials }), 'Installed application'],
    [
      JSON.stringify({ type: 'service_account', private_key: 'secret-value' }),
      'Service-account keys',
    ],
    ['null', 'Web application'],
    ['[]', 'Web application'],
    ['{}', 'Web application'],
    [JSON.stringify({ web: { ...credentials, client_id: 42 } }), 'client ID string'],
    [JSON.stringify({ web: { ...credentials, client_id: '  ' } }), 'client ID string'],
    [JSON.stringify({ web: { client_id: 'id' } }), 'client secret string'],
    [JSON.stringify({ web: { ...credentials, client_secret: '' } }), 'client secret string'],
    [JSON.stringify({ web: { ...credentials, client_secret: {} } }), 'client secret string'],
    [JSON.stringify({ web: { ...credentials, redirect_uris: [42] } }), 'redirect URIs'],
    [JSON.stringify({ web: { ...credentials, redirect_uris: null } }), 'redirect URIs'],
  ])('rejects invalid documents without exposing their contents (%#)', (text, message) => {
    expect(() => parseGoogleClientJSON(text)).toThrow(message)
    try {
      parseGoogleClientJSON(text)
    } catch (error) {
      expect(String(error)).not.toContain('secret-value')
    }
  })
  it('accepts exactly 64 KiB and measures UTF-8 bytes rather than characters', () => {
    const text = JSON.stringify({ web: credentials })
    expect(parseGoogleClientJSON(text.padEnd(googleClientJSONLimit)).clientId).toBe('web-client')
    expect(() => parseGoogleClientJSON(text.padEnd(googleClientJSONLimit + 1))).toThrow('64 KiB')
    expect(() =>
      parseGoogleClientJSON(
        JSON.stringify({ web: credentials, extra: 'é'.repeat(googleClientJSONLimit / 2) }),
      ),
    ).toThrow('64 KiB')
  })
  it('rejects oversized files before reading and sanitizes disk read failures', async () => {
    const oversized = new File([' '.repeat(googleClientJSONLimit + 1)], 'client.json')
    Object.defineProperty(oversized, 'text', {
      value: () => {
        throw new Error('must not read oversized file')
      },
    })
    await expect(readGoogleClientJSON(oversized)).rejects.toThrow('64 KiB')
    const unreadable = new File([''], 'client.json')
    Object.defineProperty(unreadable, 'text', {
      value: () => Promise.reject(new Error('secret-value')),
    })
    await expect(readGoogleClientJSON(unreadable)).rejects.toThrow(
      'Could not read the OAuth client file. Choose it again.',
    )
  })
})
