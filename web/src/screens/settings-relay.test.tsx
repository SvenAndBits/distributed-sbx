// @vitest-environment jsdom
import { createServer, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import { createClient } from '../api/client.ts'
import { emptySSHStatus } from '../api/ssh-fixture.test-support.ts'
import type { GoogleStatus, HubSettingsStatus } from '../api/types.ts'
import { HotkeyProvider } from '../ui/hotkeys.tsx'
import { SettingsScreen } from './settings-screen.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

const settings: HubSettingsStatus = {
  relay: { enabled: false, rewriteHost: false },
  github: { connected: false, logins: [] },
  ssh: emptySSHStatus(),
  registries: [],
  sandboxLogLevel: 'off',
  previewCap: 32 << 20,
  sandboxInstrumentation: false,
  launch: { shells: { entries: [{ kind: 'sh', enabled: true }] } },
}
const google: GoogleStatus = {
  configured: false,
  connected: false,
  reconnectRequired: false,
  secretsAvailable: true,
  clientId: '',
  subject: '',
  email: '',
  revision: 0,
  updatedAt: '',
}

for (const result of ['success', 'failure'] as const) {
  it(`ignores a previous hub's Relay write ${result} after replacement`, async () => {
    const written = deferred<ServerResponse>()
    const delivered = deferred<void>()
    const oldRead = deferred<void>()
    const newRead = deferred<void>()
    const server = createServer((request, response) => {
      if (request.url?.endsWith('/fleet')) {
        response
          .writeHead(200, { 'Content-Type': 'application/json' })
          .end(JSON.stringify({ revision: 0, credentials: [], machines: [] }))
        return
      }
      if (request.url?.endsWith('/settings/sandbox-storage')) {
        response.writeHead(200, { 'Content-Type': 'application/json' }).end(
          JSON.stringify({
            enabled: true,
            capacities: {
              rootBytes: 8 * 1024 ** 3,
              workingBytes: 32 * 1024 ** 3,
              volumeBytes: 8 * 1024 ** 3,
            },
          }),
        )
        return
      }
      if (request.method === 'PUT') {
        written.resolve(response)
        return
      }
      const answer = request.url?.endsWith('/google')
        ? google
        : request.url?.endsWith('/gitlab')
          ? { linked: false, connections: [] }
          : request.url?.startsWith('/new/')
            ? {
                ...settings,
                relay: { enabled: true, rewriteHost: false, origin: 'https://relay.example.com' },
              }
            : settings
      response.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify(answer))
    })
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
    const origin = `http://127.0.0.1:${(server.address() as AddressInfo).port}`
    const client = (prefix: string) =>
      createClient(`${origin}/${prefix}`, {
        send: async (input, init) => {
          const response = await fetch(input, init)
          const buffered = new Response(await response.arrayBuffer(), {
            status: response.status,
            headers: response.headers,
          })
          if (init?.method === 'PUT') delivered.resolve()
          else if (String(input).endsWith('/settings'))
            (prefix === 'old' ? oldRead : newRead).resolve()
          return buffered
        },
      })
    const old = client('old')
    const replacement = client('new')
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    const changed = async () => undefined
    const toggle = () => {
      const found = host.querySelector<HTMLElement>(
        '[role="switch"][aria-label="Rewrite Host header"]',
      )
      if (!found) throw new Error('Relay switch is required')
      return found
    }
    try {
      await act(async () =>
        root.render(
          <HotkeyProvider>
            <SettingsScreen api={old} github={undefined} nodes={[]} onChange={changed} />
          </HotkeyProvider>,
        ),
      )
      await act(async () => {
        await oldRead.promise
      })
      expect(host.querySelector('[aria-label="Relay availability"]')?.textContent).toBe(
        'Not configured',
      )
      expect(host.querySelector('#fleet-key-settings h3')?.textContent).toBe('SSH keys')
      expect(host.querySelector('#ssh-settings h3')?.textContent).toBe('SSH keys and signing')
      await act(async () => {
        toggle().click()
        await written.promise
      })
      await act(async () =>
        root.render(
          <HotkeyProvider>
            <SettingsScreen api={replacement} github={undefined} nodes={[]} onChange={changed} />
          </HotkeyProvider>,
        ),
      )
      await act(async () => {
        await newRead.promise
      })
      await act(async () => {
        ;(await written.promise)
          .writeHead(result === 'success' ? 200 : 503, { 'Content-Type': 'application/json' })
          .end(
            JSON.stringify(
              result === 'success'
                ? { enabled: false, rewriteHost: true }
                : { error: 'Old Relay write failed' },
            ),
          )
        await delivered.promise
      })
      // The configured relay is named, with the origins it serves under it.
      expect(host.querySelector('[aria-label="Relay availability"]')?.textContent).toBe(
        'https://relay.example.comports on https://*.relay.example.com',
      )
      expect(toggle().getAttribute('aria-checked')).toBe('false')
      expect(host.textContent).not.toContain('Old Relay write failed')
    } finally {
      await act(async () => root.unmount())
      host.remove()
      server.closeAllConnections()
      await new Promise<void>((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
    }
  })
}
