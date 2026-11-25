import { afterEach, expect, it, vi } from 'vitest'

import {
  inDesktopShell,
  openThroughShell,
  styleDesktopTitleBar,
  transport,
  writeThroughShell,
} from './desktop.ts'

async function unexpectedFileTransfer(): Promise<never> {
  throw new Error('Unexpected file transfer')
}

afterEach(() => {
  globalThis.distributedDesktop = undefined
  vi.unstubAllGlobals()
})

it('uses the browser fetch when there is no desktop bridge', async () => {
  const send = vi.fn(async () => new Response('browser'))
  vi.stubGlobal('fetch', send)

  expect(inDesktopShell()).toBe(false)
  expect(await (await transport()('https://hub.example/api')).text()).toBe('browser')
  expect(send).toHaveBeenCalledOnce()
})

it('serializes a request through the desktop bridge and reconstructs its response', async () => {
  const request = vi.fn(async () => ({
    status: 201,
    statusText: 'Created',
    headers: [['content-type', 'application/json']] as [string, string][],
    body: new TextEncoder().encode('{"ok":true}').buffer,
  }))
  globalThis.distributedDesktop = {
    request,
    openStream: vi.fn(),
    download: unexpectedFileTransfer,
    writeText: vi.fn(),
    readClipboardImage: vi.fn(),
    openExternal: vi.fn(),
    googleOAuthRedirectURI: vi.fn(),
    googleOAuth: vi.fn(),
    cancelGoogleOAuth: vi.fn(),
    setTitleBarTheme: vi.fn(),
  }

  const response = await transport()('https://hub.example/api/topics', {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: '{"name":"work"}',
  })

  expect(inDesktopShell()).toBe(true)
  expect(response.status).toBe(201)
  expect(await response.json()).toEqual({ ok: true })
  expect(request).toHaveBeenCalledWith({
    url: 'https://hub.example/api/topics',
    method: 'POST',
    headers: [['content-type', 'application/json']],
    body: new TextEncoder().encode('{"name":"work"}').buffer,
  })
})

it('uses the narrow native operations exposed by the shell', async () => {
  const writeText = vi.fn(async () => undefined)
  const openExternal = vi.fn(async () => undefined)
  const setTitleBarTheme = vi.fn(async () => undefined)
  globalThis.distributedDesktop = {
    request: vi.fn(),
    openStream: vi.fn(),
    download: unexpectedFileTransfer,
    writeText,
    readClipboardImage: vi.fn(),
    openExternal,
    googleOAuthRedirectURI: vi.fn(),
    googleOAuth: vi.fn(),
    cancelGoogleOAuth: vi.fn(),
    setTitleBarTheme,
  }

  await writeThroughShell('copied')
  await openThroughShell('https://example.test/pr/1')
  await styleDesktopTitleBar('dark')

  expect(writeText).toHaveBeenCalledWith('copied')
  expect(openExternal).toHaveBeenCalledWith('https://example.test/pr/1')
  expect(setTitleBarTheme).toHaveBeenCalledWith('dark')
})

it('does not style native chrome in a browser', async () => {
  await expect(styleDesktopTitleBar('light')).resolves.toBeUndefined()
})
