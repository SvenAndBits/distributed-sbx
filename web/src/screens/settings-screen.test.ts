import { expect, it } from 'vitest'

import { relayPattern } from './settings-screen.tsx'

it('states the relay origins with the relay host, port included', () => {
  expect(relayPattern('https://relay.example.com')).toBe('https://*.relay.example.com')
  expect(relayPattern('https://relay.example.com:8443')).toBe('https://*.relay.example.com:8443')
})
