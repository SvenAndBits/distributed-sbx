// @vitest-environment jsdom
import { createServer, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import { createClient, type HubClient } from '../api/client.ts'
import type { GoogleStatus } from '../api/types.ts'
import { GoogleClientDialog } from './google-client-dialog.tsx'
import { googleConnectionLabel, useGoogleStatus } from './google-status.ts'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

// The shared dialog can be opened by a parent (New topic) while its independent
// status read is pending. Keep the original real-HTTP stale-read regression at
// that reusable seam; the Settings loading row now correctly offers no actions.
function ClientConfiguration({ api, onSaved }: { api: HubClient; onSaved: () => void }) {
  const { status, failure, accept, refresh } = useGoogleStatus(api)
  const [editing, setEditing] = useState(false)
  return (
    <>
      <p>{googleConnectionLabel(status)}</p>
      {failure && <p role="alert">{failure}</p>}
      <button type="button" onClick={() => setEditing(true)}>
        Configure OAuth client
      </button>
      <button type="button" disabled={!status?.configured}>
        Connect Google
      </button>
      {editing && (
        <GoogleClientDialog
          api={api}
          onCancel={() => setEditing(false)}
          onSaved={(saved) => {
            accept(saved)
            setEditing(false)
            void refresh()
            onSaved()
          }}
        />
      )}
    </>
  )
}

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

for (const stale of ['success', 'failure'] as const) {
  it(`ignores an initial status ${stale} delivered after configuration succeeds`, async () => {
    const initial = deferred<ServerResponse>()
    const initialDelivered = deferred<void>()
    const refreshed = deferred<void>()
    const postSaveRefreshed = deferred<void>()
    const configured = deferred<unknown>()
    const saved = deferred<void>()
    const reopened = deferred<void>()
    const old: GoogleStatus = {
      configured: false,
      connected: false,
      reconnectRequired: false,
      secretsAvailable: true,
      revision: 0,
      updatedAt: '',
      clientId: '',
      subject: '',
      email: '',
    }
    const current = { ...old, configured: true, clientId: 'new-client', revision: 1 }
    let reads = 0
    const server = createServer((request, response) => {
      if (request.url !== '/api/google' && request.url !== '/api/google/client') {
        response.writeHead(404).end()
        return
      }
      if (request.method === 'PUT') {
        const chunks: Buffer[] = []
        request.on('data', (chunk: Buffer) => chunks.push(chunk))
        request.on('end', () => {
          configured.resolve(JSON.parse(Buffer.concat(chunks).toString()))
          response
            .writeHead(200, { 'Content-Type': 'application/json' })
            .end(JSON.stringify(current))
        })
      } else if (++reads === 1) initial.resolve(response)
      else
        response.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify(current))
    })
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
    const origin = `http://127.0.0.1:${(server.address() as AddressInfo).port}`
    let sentReads = 0
    const api = createClient(origin, {
      send: async (input, init) => {
        const first = init?.method === undefined && ++sentReads === 1
        const postSave = init?.method === undefined && sentReads === 3
        const reopening = init?.method === undefined && sentReads === 4
        const response = await fetch(input, init)
        const buffered = new Response(await response.arrayBuffer(), {
          status: response.status,
          headers: response.headers,
        })
        if (init?.method === undefined) {
          if (postSave) postSaveRefreshed.resolve()
          if (reopening) reopened.resolve()
          if (first) initialDelivered.resolve()
          else refreshed.resolve()
        }
        return buffered
      },
    })
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    const button = (label: string) => {
      const found = [...document.querySelectorAll('button')].find((b) => b.textContent === label)
      if (!found) throw new Error(`Missing button: ${label}`)
      return found
    }
    try {
      await act(async () => {
        root.render(<ClientConfiguration api={api} onSaved={() => saved.resolve()} />)
      })
      const held = await initial.promise
      expect(host.textContent).toContain('Loading…')
      await act(async () => button('Configure OAuth client').click())
      await act(async () => {
        await refreshed.promise
      })
      await act(async () => {
        const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set
        if (!set) throw new Error('DOM input setter is required')
        for (const [label, value] of [
          ['Google client ID', 'new-client'],
          ['Google client secret', 'new-secret'],
        ]) {
          const input = document.querySelector(`input[aria-label="${label}"]`)
          if (!input) throw new Error(`Missing input: ${label}`)
          set.call(input, value)
          input.dispatchEvent(new Event('input', { bubbles: true }))
        }
      })
      expect(button('Save client').disabled).toBe(false)
      await act(async () => {
        button('Save client').click()
        await saved.promise
        // Settle the newer read before releasing the obsolete one, so it cannot
        // clear an incorrectly published stale failure before we observe it.
        await postSaveRefreshed.promise
      })
      expect(await configured.promise).toEqual({
        clientId: 'new-client',
        clientSecret: 'new-secret',
      })
      expect(host.textContent).toContain('Not connected')
      expect(button('Connect Google').disabled).toBe(false)
      expect(host.querySelector('[role="alert"]')).toBeNull()
      await act(async () => {
        held
          .writeHead(stale === 'success' ? 200 : 503, { 'Content-Type': 'application/json' })
          .end(JSON.stringify(stale === 'success' ? old : { error: 'obsolete read failed' }))
        await initialDelivered.promise
      })
      expect(host.textContent).toContain('Not connected')
      expect(host.textContent).not.toContain('obsolete read failed')
      expect(host.querySelector('[role="alert"]')).toBeNull()
      expect(button('Connect Google').disabled).toBe(false)
      await act(async () => button('Configure OAuth client').click())
      await act(async () => {
        await reopened.promise
      })
      expect(
        document.querySelector<HTMLInputElement>('input[aria-label="Google client ID"]')?.value,
      ).toBe('new-client')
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

it('renders a current status failure through the same configuration harness', async () => {
  const received = deferred<ServerResponse>()
  const delivered = deferred<void>()
  const server = createServer((_request, response) => received.resolve(response))
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const origin = `http://127.0.0.1:${(server.address() as AddressInfo).port}`
  const api = createClient(origin, {
    send: async (input, init) => {
      const response = await fetch(input, init)
      const buffered = new Response(await response.arrayBuffer(), {
        status: response.status,
        headers: response.headers,
      })
      delivered.resolve()
      return buffered
    },
  })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () => {
      root.render(
        <ClientConfiguration
          api={api}
          onSaved={() => {
            throw new Error('Unexpected save')
          }}
        />,
      )
    })
    const held = await received.promise
    expect(host.textContent).toContain('Loading…')
    expect(host.querySelector('[role="alert"]')).toBeNull()
    await act(async () => {
      held
        .writeHead(503, { 'Content-Type': 'application/json' })
        .end(JSON.stringify({ error: 'current read failed' }))
      await delivered.promise
    })
    expect(host.querySelector('[role="alert"]')?.textContent).toBe('current read failed')
  } finally {
    await act(async () => root.unmount())
    host.remove()
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  }
})
