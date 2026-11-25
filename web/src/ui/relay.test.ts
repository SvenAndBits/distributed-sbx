import { afterEach, expect, it, vi } from 'vitest'
import { loopbackTarget, openRelay } from './relay.ts'

afterEach(() => vi.unstubAllGlobals())

it('carries loopback scheme, port, path, query and fragment without inventing a Host override', () => {
  for (const host of [
    'localhost',
    'localhost.',
    'app.localhost',
    'app.localhost.',
    '127.0.0.1',
    '127.2.3.4',
    '[::1]',
    '[::ffff:127.0.0.1]',
  ]) {
    expect(loopbackTarget(`https://${host}:8443/a%20b?x=1&y=2#section`)).toEqual({
      port: 8443,
      scheme: 'https',
      path: '/a%20b?x=1&y=2#section',
    })
  }
  expect(loopbackTarget('http://localhost/')).toEqual({ port: 80, scheme: 'http', path: '/' })
  expect(loopbackTarget('https://[::1]/')).toEqual({ port: 443, scheme: 'https', path: '/' })
  expect(loopbackTarget('http://127.1/')).toEqual({ port: 80, scheme: 'http', path: '/' })
})

it('leaves ordinary external links alone and refuses local credentials', () => {
  for (const href of [
    'https://example.com/a',
    'http://localhost.example:3000/',
    'http://10.0.0.1/',
  ]) {
    expect(loopbackTarget(href)).toBeUndefined()
  }
  expect(() => loopbackTarget('http://user:password@localhost:3000/')).toThrow('credentials')
})

it('reserves the tab before asking the node and navigates only to the bootstrap ticket', async () => {
  const order: string[] = []
  const replace = vi.fn()
  const tab = {
    opener: {},
    document: { title: '', body: { textContent: '' } },
    location: { replace },
    close: vi.fn(),
  }
  vi.stubGlobal('window', {
    open: () => {
      order.push('tab')
      return tab
    },
  })
  const openRelayLease = vi.fn(async () => {
    order.push('lease')
    expect(tab.opener).toBeNull()
    return {
      leaseId: 'lease',
      url: 'https://lease.proxy.test/',
      bootstrapUrl: 'https://lease.proxy.test/__distributed/bootstrap?t=once&to=%2F',
    }
  })
  await openRelay({ openRelayLease }, 'topic', { port: 3000, scheme: 'http' }, '/a?b=c#d')
  expect(order).toEqual(['tab', 'lease'])
  expect(openRelayLease).toHaveBeenCalledWith('topic', { port: 3000, scheme: 'http' })
  expect(replace).toHaveBeenCalledExactlyOnceWith(
    'https://lease.proxy.test/__distributed/bootstrap?t=once&to=%2Fa%3Fb%3Dc%23d',
  )
  expect(tab.close).not.toHaveBeenCalled()
})

it('closes a reserved tab on refusal without navigating to operator localhost', async () => {
  const replace = vi.fn()
  const close = vi.fn()
  vi.stubGlobal('window', {
    open: () => ({ opener: null, document: { body: {} }, location: { replace }, close }),
  })
  await expect(
    openRelay(
      {
        openRelayLease: async () => {
          throw new Error('relay is off')
        },
      },
      'topic',
      { port: 3000 },
    ),
  ).rejects.toThrow('relay is off')
  expect(close).toHaveBeenCalledOnce()
  expect(replace).not.toHaveBeenCalled()
})

it('does not mint a ticket when the browser blocks the reserved tab', async () => {
  vi.stubGlobal('window', { open: () => null })
  const openRelayLease = vi.fn()
  await expect(openRelay({ openRelayLease }, 'topic', { port: 3000 })).rejects.toThrow('blocked')
  expect(openRelayLease).not.toHaveBeenCalled()
})

it('uses the feature-detected desktop system browser without reserving a renderer tab', async () => {
  const openExternal = vi.fn(async () => {})
  const open = vi.fn()
  vi.stubGlobal('distributedDesktop', { openExternal })
  vi.stubGlobal('window', { open })
  await openRelay(
    {
      openRelayLease: async () => ({
        leaseId: 'lease',
        url: 'https://lease.proxy.test/',
        bootstrapUrl: 'https://lease.proxy.test/__distributed/bootstrap?t=once&to=%2F',
      }),
    },
    'topic',
    { port: 3000, rewriteHost: false },
  )
  expect(open).not.toHaveBeenCalled()
  expect(openExternal).toHaveBeenCalledWith(
    'https://lease.proxy.test/__distributed/bootstrap?t=once&to=%2F',
  )
})
