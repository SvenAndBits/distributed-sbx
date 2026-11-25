// @vitest-environment jsdom
import { createServer, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import { createClient } from '../api/client.ts'
import type { GoogleStatus } from '../api/types.ts'
import { GoogleClientDialog } from './google-client-dialog.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (error: Error) => void
  const promise = new Promise<T>((done, fail) => {
    resolve = done
    reject = fail
  })
  return { promise, resolve, reject }
}

const status: GoogleStatus = {
  configured: true,
  connected: true,
  reconnectRequired: false,
  secretsAvailable: true,
  clientId: 'original-client',
  email: 'operator@example.test',
  subject: 'operator',
  revision: 1,
  updatedAt: '',
}

async function fixture() {
  const read = deferred<void>()
  const written = deferred<ServerResponse>()
  const delivered = deferred<void>()
  const writes: unknown[] = []
  const saved: GoogleStatus[] = []
  let cancelled = 0
  const server = createServer((request, response) => {
    if (request.method === 'PUT') {
      const chunks: Buffer[] = []
      request.on('data', (chunk: Buffer) => chunks.push(chunk))
      request.on('end', () => {
        writes.push(JSON.parse(Buffer.concat(chunks).toString()))
        written.resolve(response)
      })
    } else
      response.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify(status))
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, {
    send: async (input, init) => {
      const response = await fetch(input, init)
      const buffered = new Response(await response.arrayBuffer(), {
        status: response.status,
        headers: response.headers,
      })
      if (init?.method === 'PUT') delivered.resolve()
      else read.resolve()
      return buffered
    },
  })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const onSaved = (value: GoogleStatus) => {
    saved.push(value)
  }
  const onCancel = () => {
    cancelled++
  }
  await act(async () => {
    root.render(<GoogleClientDialog api={api} onSaved={onSaved} onCancel={onCancel} />)
  })
  await act(async () => {
    await read.promise
  })
  return {
    api,
    root,
    saved,
    writes,
    written,
    delivered,
    onSaved,
    onCancel,
    get cancelled() {
      return cancelled
    },
    async close() {
      await act(async () => root.unmount())
      host.remove()
      server.closeAllConnections()
      await new Promise<void>((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
    },
  }
}

function input(label: string) {
  const element = document.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`)
  if (!element) throw new Error(`Missing input ${label}`)
  return element
}
function button(label: string) {
  const element = [...document.querySelectorAll('button')].find(
    (element) => element.textContent === label,
  )
  if (!element) throw new Error(`Missing button ${label}`)
  return element
}
function edit(label: string, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set
  if (!setter) throw new Error('DOM input setter is required')
  setter.call(input(label), value)
  input(label).dispatchEvent(new Event('input', { bubbles: true }))
}
function selectFile(name: string, text: Promise<string>) {
  const file = new File(['client'], name, { type: 'application/json' })
  Object.defineProperty(file, 'text', { value: () => text })
  const element = input('Google OAuth client JSON')
  Object.defineProperty(element, 'files', { configurable: true, value: [file] })
  element.dispatchEvent(new Event('change', { bubbles: true }))
}
const documentJSON = (id: string) =>
  JSON.stringify({ web: { client_id: id, client_secret: `${id}-secret` } })

it('fences overlapping file successes/failures and manual edits, clears drafts on cancel', async () => {
  const view = await fixture()
  try {
    const first = deferred<string>()
    await act(async () => selectFile('old.json', first.promise))
    await act(async () => selectFile('new.json', Promise.resolve(documentJSON('new'))))
    await act(async () => first.resolve(documentJSON('old')))
    expect(input('Google client ID').value).toBe('new')
    expect(input('Google client secret').type).toBe('password')
    expect(document.body.textContent).toContain('new.json')
    const failed = deferred<string>()
    await act(async () => selectFile('failed.json', failed.promise))
    await act(async () => selectFile('latest.json', Promise.resolve(documentJSON('latest'))))
    await act(async () => failed.reject(new Error('private contents')))
    expect(document.querySelector('[role="alert"]')).toBeNull()
    const pending = deferred<string>()
    await act(async () => selectFile('pending.json', pending.promise))
    await act(async () => {
      edit('Google client ID', 'manual')
      edit('Google client secret', 'manual-secret')
    })
    await act(async () => pending.resolve(documentJSON('obsolete')))
    expect(input('Google client ID').value).toBe('manual')
    expect(input('Google client secret').value).toBe('manual-secret')
    expect(view.writes).toEqual([])
    await act(async () => button('Cancel').click())
    expect(view.cancelled).toBe(1)
    expect(input('Google client secret').value).toBe('')
    expect(document.body.textContent).not.toContain('latest.json')
  } finally {
    await view.close()
  }
})

it('sends only explicitly saved manual credentials and clears the successful draft', async () => {
  const view = await fixture()
  try {
    await act(async () => selectFile('client.json', Promise.resolve(documentJSON('uploaded'))))
    expect(document.body.textContent).toContain('disconnects the current Google authorization')
    expect(view.writes).toEqual([])
    await act(async () => {
      edit('Google client ID', 'manual')
      edit('Google client secret', 'edited-secret')
    })
    await act(async () => {
      button('Save client').click()
      await view.written.promise
    })
    expect(view.writes).toEqual([{ clientId: 'manual', clientSecret: 'edited-secret' }])
    expect(button('Cancel').disabled).toBe(true)
    await act(async () => {
      ;(await view.written.promise)
        .writeHead(200, { 'Content-Type': 'application/json' })
        .end(JSON.stringify({ ...status, connected: false, clientId: 'manual' }))
      await view.delivered.promise
    })
    expect(view.saved).toHaveLength(1)
    expect(input('Google client secret').value).toBe('')
    expect(document.body.textContent).not.toContain('client.json')
  } finally {
    await view.close()
  }
})

it('keeps a refused save editable and reports its real HTTP failure', async () => {
  const view = await fixture()
  try {
    await act(async () => selectFile('client.json', Promise.resolve(documentJSON('uploaded'))))
    await act(async () => {
      button('Save client').click()
      await view.written.promise
    })
    await act(async () => {
      ;(await view.written.promise)
        .writeHead(503, { 'Content-Type': 'application/json' })
        .end(JSON.stringify({ error: 'Credential storage is locked' }))
      await view.delivered.promise
    })
    expect(document.querySelector('[role="alert"]')?.textContent).toBe(
      'Credential storage is locked',
    )
    expect(input('Google client secret').value).toBe('uploaded-secret')
    expect(button('Save client').disabled).toBe(false)
    expect(button('Cancel').disabled).toBe(false)
    expect(view.saved).toEqual([])
  } finally {
    await view.close()
  }
})

for (const result of ['success', 'failure'] as const) {
  it(`does not deliver an old hub's save ${result} to a replacement dialog`, async () => {
    const old = await fixture()
    // A second real HTTP client, even at the same URL, is a new authenticated scope.
    const replacement = createClient(old.api.origin)
    try {
      await act(async () => {
        edit('Google client ID', 'old')
        edit('Google client secret', 'old-secret')
      })
      await act(async () => {
        button('Save client').click()
        await old.written.promise
      })
      await act(async () =>
        old.root.render(
          <GoogleClientDialog api={replacement} onSaved={old.onSaved} onCancel={old.onCancel} />,
        ),
      )
      expect(input('Google client secret').value).toBe('')
      await act(async () => {
        ;(await old.written.promise)
          .writeHead(result === 'success' ? 200 : 503, { 'Content-Type': 'application/json' })
          .end(JSON.stringify(result === 'success' ? status : { error: 'old hub failed' }))
        await old.delivered.promise
      })
      expect(old.saved).toEqual([])
      expect(document.body.textContent).not.toContain('old hub failed')
    } finally {
      await old.close()
    }
  })
}

it('discards a pending file on hub replacement and unmount', async () => {
  const view = await fixture()
  try {
    const pending = deferred<string>()
    await act(async () => selectFile('old-hub.json', pending.promise))
    await act(async () =>
      view.root.render(
        <GoogleClientDialog
          api={createClient(view.api.origin)}
          onSaved={view.onSaved}
          onCancel={view.onCancel}
        />,
      ),
    )
    await act(async () => pending.resolve(documentJSON('old-hub')))
    expect(input('Google client secret').value).toBe('')
    expect(document.body.textContent).not.toContain('old-hub.json')
    const unmounted = deferred<string>()
    await act(async () => selectFile('unmounted.json', unmounted.promise))
    await act(async () => view.root.render(null))
    await act(async () => unmounted.resolve(documentJSON('unmounted')))
    expect(document.querySelector('[role="dialog"]')).toBeNull()
    expect(view.saved).toEqual([])
  } finally {
    await view.close()
  }
})
