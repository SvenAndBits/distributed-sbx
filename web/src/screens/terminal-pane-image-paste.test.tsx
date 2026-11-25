// @vitest-environment jsdom
import { File as NativeFile } from 'node:buffer'
import { createServer, type Server } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act, createRef } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { WebSocket as NodeWebSocket, type RawData, WebSocketServer } from 'ws'
import { createClient, memoryTokens } from '../api/client.ts'
import { TerminalPane } from './terminal-pane.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void> | void)[] = []
beforeEach(() => {
  // jsdom has no layout, no system theme and no WebGL; sockets and HTTP stay real.
  vi.stubGlobal('matchMedia', (media: string) =>
    Object.assign(new EventTarget(), {
      matches: false,
      media,
      onchange: null,
      addListener() {},
      removeListener() {},
    }),
  )
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  )
  // jsdom's events are not Node's: the socket is the ws client, a real one.
  vi.stubGlobal('WebSocket', NodeWebSocket)
  // jsdom has no font loading; the terminal's faces count as present.
  Object.defineProperty(document, 'fonts', {
    configurable: true,
    value: Object.assign(new EventTarget(), {
      check: () => true,
      load: () => Promise.resolve([]),
      ready: Promise.resolve(),
    }),
  })
})
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
  vi.unstubAllGlobals()
})

async function until(what: () => boolean, whatFor: string): Promise<void> {
  const deadline = Date.now() + 5000
  while (!what()) {
    if (Date.now() > deadline) throw new Error(`gave up waiting for ${whatFor}`)
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 10))
    })
  }
}

// An image pasted into a topic's shell terminal is uploaded to the topic's
// sandbox and its quoted path typed into that terminal's socket.
it('pastes an image into a shell terminal', async () => {
  const uploads: string[] = []
  const hub: Server = createServer((request, response) => {
    uploads.push(request.url ?? '')
    request.resume()
    request.on('end', () =>
      response
        .writeHead(201, { 'content-type': 'application/json' })
        .end(JSON.stringify({ path: '/tmp/distributed-paste-1.png' })),
    )
  })
  await new Promise<void>((resolve) => hub.listen(0, '127.0.0.1', resolve))
  cleanup.push(
    () =>
      new Promise<void>((resolve) => {
        hub.closeAllConnections()
        hub.close(() => resolve())
      }),
  )
  const typed: string[] = []
  const node = new WebSocketServer({ host: '127.0.0.1', port: 0 })
  node.on('connection', (socket) => {
    socket.send(JSON.stringify({ type: 'snapshot', cols: 80, rows: 24, data: '$ ' }))
    socket.on('message', (data: RawData, isBinary: boolean) => {
      if (isBinary) typed.push(data.toString())
    })
  })
  await new Promise<void>((resolve) => node.once('listening', resolve))
  cleanup.push(() => new Promise<void>((resolve) => node.close(() => resolve())))
  const socketUrl = `ws://127.0.0.1:${(node.address() as AddressInfo).port}/attach/nod_1/terminals/trm_1`

  const api = createClient(`http://127.0.0.1:${(hub.address() as AddressInfo).port}`, {
    tokens: memoryTokens(),
  })
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    container.remove()
  })
  const focusFrom = createRef<Element>()
  await act(async () =>
    root.render(
      <TerminalPane
        api={api}
        focusFrom={focusFrom}
        topicId="tpc_1"
        open={() => Promise.resolve(socketUrl)}
        node="Machine"
        terminal="trm_1"
        imageTarget={{
          nodeId: 'nod_1',
          terminalId: 'trm_1',
          topic: { id: 'tpc_1' },
        }}
      />,
    ),
  )
  const pane = container.querySelector('[data-terminal="trm_1"]')
  if (!(pane instanceof HTMLElement)) throw new Error('The shell terminal pane is missing')
  await until(() => node.clients.size === 1, 'the terminal socket to open')

  const target = pane.querySelector('textarea') ?? pane
  const event = new Event('paste', { bubbles: true, cancelable: true })
  // Clipboard data is an operator input; jsdom does not implement DataTransfer.
  Object.defineProperty(event, 'clipboardData', {
    value: {
      getData: () => '',
      items: [
        {
          kind: 'file',
          type: 'image/png',
          getAsFile: () => new NativeFile(['image bytes'], 'image', { type: 'image/png' }),
        },
      ],
    },
  })
  target.dispatchEvent(event)

  await until(() => typed.join('').includes('/tmp/distributed-paste-1.png'), 'the pasted path')
  expect(event.defaultPrevented).toBe(true)
  expect(uploads).toEqual(['/api/nodes/nod_1/files/clipboard-image?topic=tpc_1'])
  expect(typed.join('')).toContain('"/tmp/distributed-paste-1.png" ')
})
