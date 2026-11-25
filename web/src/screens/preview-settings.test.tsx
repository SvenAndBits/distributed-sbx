// @vitest-environment jsdom
import { createServer, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import { createClient } from '../api/client.ts'
import { PreviewSettings } from './preview-settings.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const MIB = 1024 ** 2

function signal() {
  let resolve = () => {}
  const promise = new Promise<void>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

async function mount(cap = 32, loadFailure = '') {
  const writes: { method: string; body: string; response: ServerResponse }[] = []
  let arrival = signal()
  const loaded = signal()
  let completed = signal()
  const hub = createServer(async (request, response) => {
    if (request.url === '/api/settings') {
      response.writeHead(loadFailure ? 503 : 200, { 'Content-Type': 'application/json' })
      response.end(
        JSON.stringify(
          loadFailure ? { error: loadFailure } : { previewCap: cap * MIB, ssh: { revision: 0 } },
        ),
      )
      return
    }
    expect(request.url).toBe('/api/settings/preview-cap')
    let body = ''
    for await (const chunk of request) body += chunk
    writes.push({ method: request.method ?? '', body, response })
    arrival.resolve()
  })
  await new Promise<void>((resolve) => hub.listen(0, '127.0.0.1', resolve))
  const client = createClient(`http://127.0.0.1:${(hub.address() as AddressInfo).port}`)
  const api = {
    settings: async () => {
      try {
        return await client.settings()
      } finally {
        loaded.resolve()
      }
    },
    setPreviewCap: async (bytes: number) => {
      try {
        return await client.setPreviewCap(bytes)
      } finally {
        completed.resolve()
      }
    },
    clearPreviewCap: async () => {
      try {
        return await client.clearPreviewCap()
      } finally {
        completed.resolve()
      }
    },
  }
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () => root.render(<PreviewSettings api={api} />))
  await act(async () => loaded.promise)
  const input = () => {
    const found = host.querySelector<HTMLInputElement>('input')
    if (!found) throw new Error('no preview cap input')
    return found
  }
  const reset = () => {
    const found = [...host.querySelectorAll('button')].find(
      (button) => button.textContent === 'Use default',
    )
    if (!found) throw new Error('no default button')
    return found
  }
  return {
    host,
    writes,
    input,
    reset,
    fill: async (text: string) => {
      await act(async () => {
        input().focus()
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(
          input(),
          text,
        )
        input().dispatchEvent(new Event('input', { bubbles: true }))
      })
    },
    arrived: async () => {
      await arrival.promise
      arrival = signal()
    },
    finish: async (error = '', returnedCap?: number) => {
      const write = writes.at(-1)
      if (!write) throw new Error('no pending write')
      await act(async () => {
        write.response.writeHead(error ? 503 : write.method === 'DELETE' ? 204 : 200, {
          'Content-Type': 'application/json',
        })
        write.response.end(
          write.method === 'DELETE' && !error
            ? undefined
            : JSON.stringify(
                error ? { error } : { cap: returnedCap ?? JSON.parse(write.body).cap },
              ),
        )
        await completed.promise
      })
      completed = signal()
    },
    unmount: async () => {
      await act(async () => root.unmount())
      host.remove()
      hub.closeAllConnections()
      await new Promise<void>((resolve, reject) =>
        hub.close((error) => (error ? reject(error) : resolve())),
      )
    },
  }
}

it('loads the effective default without a Save button and saves edits in bytes', async () => {
  const page = await mount()
  try {
    expect(page.input().value).toBe('32')
    expect(page.reset().disabled).toBe(true)
    expect(page.host.textContent).toContain('32 MiB · default')
    expect(
      [...page.host.querySelectorAll('button')].some((button) => button.textContent === 'Save'),
    ).toBe(false)
    await page.fill('64')
    await page.arrived()
    expect(page.writes[0]).toMatchObject({ method: 'PUT', body: JSON.stringify({ cap: 64 * MIB }) })
    expect(page.input().disabled).toBe(false)
    expect(page.reset().disabled).toBe(true)
    expect(page.host.textContent).toContain('Saving…')
    await page.finish()
    expect(page.input().value).toBe('64')
    expect(page.host.textContent).toContain('64 MiB')
    expect(page.reset().disabled).toBe(false)
  } finally {
    await page.unmount()
  }
})

it('restores the default with DELETE', async () => {
  const page = await mount(64)
  try {
    await act(async () => {
      page.reset().focus()
      page.reset().click()
    })
    await page.arrived()
    expect(page.writes[0]).toMatchObject({ method: 'DELETE', body: '' })
    await page.finish()
    expect(page.input().value).toBe('32')
    expect(page.host.textContent).toContain('32 MiB · default')
  } finally {
    await page.unmount()
  }
})

it('rejects empty and out-of-range drafts without writing', async () => {
  const page = await mount()
  try {
    for (const value of ['', '0', '513']) {
      await page.fill(value)
      expect(page.host.querySelector('[role="alert"]')?.textContent).toBe(
        'Preview cap must be between 1 MiB and 512 MiB',
      )
      expect(page.input().getAttribute('aria-invalid')).toBe('true')
      expect(page.writes).toHaveLength(0)
    }
  } finally {
    await page.unmount()
  }
})

it('serializes pending edits and never replaces the newest draft with an older answer', async () => {
  const page = await mount()
  try {
    await page.fill('6')
    await page.arrived()
    await page.fill('64')
    expect(page.writes).toHaveLength(1)
    await page.finish()
    expect(page.input().value).toBe('64')
    await page.arrived()
    expect(page.writes[1]?.body).toBe(JSON.stringify({ cap: 64 * MIB }))
    await page.finish()
    expect(page.input().value).toBe('64')
    await page.fill('128')
    await page.arrived()
    await page.fill('')
    await page.finish()
    expect(page.input().value).toBe('')
    expect(page.host.textContent).toContain('128 MiB')
    expect(page.writes).toHaveLength(3)
  } finally {
    await page.unmount()
  }
})

it('shows save failures without changing the applied cap and can reset afterward', async () => {
  const page = await mount(64)
  try {
    await page.fill('128')
    await page.arrived()
    await page.finish('hubd is unavailable')
    expect(page.host.querySelector('[role="alert"]')?.textContent).toBe(
      'Could not save preview cap: hubd is unavailable',
    )
    expect(page.host.textContent).toContain('64 MiB')
    expect(page.input().value).toBe('128')
    await act(async () => {
      page.reset().focus()
      page.reset().click()
    })
    await page.arrived()
    await page.finish()
    expect(page.host.querySelector('[role="alert"]')).toBeNull()
    expect(page.input().value).toBe('32')
  } finally {
    await page.unmount()
  }
})

it('reports load failures and does not enable an unloaded control', async () => {
  const page = await mount(32, 'hubd is unavailable')
  try {
    expect(page.input().disabled).toBe(true)
    expect(page.reset().disabled).toBe(true)
    expect(page.host.querySelector('[role="alert"]')?.textContent).toBe(
      'Could not load preview cap: hubd is unavailable',
    )
    expect(page.writes).toHaveLength(0)
  } finally {
    await page.unmount()
  }
})

it('still saves the latest edit after an older pending write fails', async () => {
  const page = await mount()
  try {
    await page.fill('1')
    await page.arrived()
    await page.fill('512')
    await page.finish('hubd is unavailable')
    expect(page.input().value).toBe('512')
    await page.arrived()
    expect(page.writes.map(({ body }) => JSON.parse(body))).toEqual([
      { cap: MIB },
      { cap: 512 * MIB },
    ])
    await page.finish()
    expect(page.input().value).toBe('512')
    expect(page.host.textContent).toContain('512 MiB')
    expect(page.host.querySelector('[role="alert"]')).toBeNull()
  } finally {
    await page.unmount()
  }
})

it('keeps the applied cap when resetting fails', async () => {
  const page = await mount(64)
  try {
    await act(async () => page.reset().click())
    await page.arrived()
    await page.finish('hubd is unavailable')
    expect(page.host.textContent).toContain('64 MiB')
    expect(page.host.querySelector('[role="alert"]')?.textContent).toBe(
      'Could not save preview cap: hubd is unavailable',
    )
    expect(page.reset().disabled).toBe(false)
  } finally {
    await page.unmount()
  }
})
