import { createClient, type HubClient, memoryTokens } from '../src/api/client.ts'
import type { Fixture } from './setup.ts'

/** The suite's real hub, over its loopback listener with its operator token. */
export function fixtureClient(fixture?: Pick<Fixture, 'loopbackHub' | 'token'>): HubClient {
  const hub = fixture ? fixture.loopbackHub : process.env.DISTRIBUTED_BROWSER_LOOPBACK_HUB
  const token = fixture ? fixture.token : process.env.DISTRIBUTED_BROWSER_TOKEN
  // Fixture callers must have started the real fleet through global setup.
  if (!hub || !token) throw new Error('The browser fixture hub and token are required')
  const tokens = memoryTokens()
  tokens.write(token)
  return createClient(hub, { tokens })
}
