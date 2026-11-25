// @vitest-environment jsdom
import { File as NativeFile } from 'node:buffer'
import { createServer, type Server, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { afterEach, expect, it } from 'vitest'
import { createClient, memoryTokens } from '../api/client.ts'
import { type ImagePasteTarget, terminalImagePastes } from './terminal-image-paste.ts'

let server: Server | undefined
let controller: ReturnType<typeof terminalImagePastes> | undefined
const releases: (() => void)[] = []
const originalClipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
afterEach(async () => {
  controller?.dispose()
  for (const release of releases.splice(0)) release()
  await controller?.settled()
  controller = undefined
  if (originalClipboard) Object.defineProperty(navigator, 'clipboard', originalClipboard)
  else Reflect.deleteProperty(navigator, 'clipboard')
  if (server) await new Promise<void>((resolve) => server?.close(() => resolve()))
  server = undefined
})

function gate() {
  let release: () => void = () => {}
  const promise = new Promise<void>((resolve) => {
    release = resolve
  })
  releases.push(release)
  return { promise, release }
}

type Upload = { url: string; body: Buffer; contentType: string | undefined }
const reply = (response: ServerResponse, number = 1) =>
  response
    .writeHead(201, { 'content-type': 'application/json' })
    .end(JSON.stringify({ path: `/tmp/distributed-paste-${number}.png` }))

async function loopback(handle?: (upload: Upload, response: ServerResponse) => Promise<void>) {
  const requests: Upload[] = []
  server = createServer(async (request, response) => {
    const chunks: Buffer[] = []
    for await (const chunk of request) chunks.push(Buffer.from(chunk))
    const upload = {
      url: request.url ?? '',
      body: Buffer.concat(chunks),
      contentType: request.headers['content-type'],
    }
    requests.push(upload)
    if (handle) await handle(upload, response)
    else reply(response, requests.length)
  })
  await new Promise<void>((resolve) => server?.listen(0, '127.0.0.1', resolve))
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, {
    tokens: memoryTokens(),
  })
  return { api, requests }
}

function imagePaste(host: HTMLElement, type = 'image/png') {
  const event = new Event('paste', { bubbles: true, cancelable: true })
  // Clipboard data is an operator input; jsdom does not implement DataTransfer.
  Object.defineProperty(event, 'clipboardData', {
    value: {
      getData: () => '',
      items: [
        { kind: 'file', type, getAsFile: () => new NativeFile(['image bytes'], 'image', { type }) },
      ],
    },
  })
  host.dispatchEvent(event)
  return event
}

function emptyImagePaste(host: HTMLElement) {
  const event = new Event('paste', { bubbles: true, cancelable: true })
  Object.defineProperty(event, 'clipboardData', { value: { items: [], getData: () => '' } })
  host.dispatchEvent(event)
  return event
}

function clipboard(read: () => Promise<ClipboardItem[]>) {
  // The OS clipboard is nondeterministic environmental input, absent in jsdom.
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { read } })
}

function clipboardImage(bytes: string): ClipboardItem[] {
  return [
    {
      types: ['image/png'],
      // Fetch requires Node's Blob implementation; its stream typings differ from the DOM's.
      getType: async () =>
        new NativeFile([bytes], 'image', { type: 'image/png' }) as unknown as Blob,
      presentationStyle: 'unspecified',
    },
  ]
}

const target: ImagePasteTarget = {
  nodeId: 'nod_1',
  terminalId: 'trm_1',
  topic: { id: 'tpc_1' },
}
const socket = {}
const live = { socket: () => socket }

it('uploads to the selected topic before pasting the quoted reply', async () => {
  const { api, requests } = await loopback()
  const host = document.createElement('div')
  const pasted: string[] = []
  const reports: string[] = []
  controller = terminalImagePastes(host, api, {
    target: () => target,
    ...live,
    paste: (text) => pasted.push(text),
    report: (message) => {
      if (message) reports.push(message)
    },
  })
  const event = imagePaste(host)
  await controller.settled()
  expect(event.defaultPrevented).toBe(true)
  expect(reports).toEqual([])
  expect(requests).toHaveLength(1)
  expect(pasted).toHaveLength(1)
  const request = requests[0]
  if (!request) throw new Error('The image upload request is missing')
  const url = new URL(request.url, 'http://localhost')
  expect(url.pathname).toBe('/api/nodes/nod_1/files/clipboard-image')
  expect([...url.searchParams]).toEqual([['topic', target.topic.id]])
  expect(request.contentType).toBe('image/png')
  expect(pasted).toEqual(['"/tmp/distributed-paste-1.png" '])
  expect(request.body.toString()).toBe('image bytes')
})

it.each([
  [413, { error: 'File is too large' }, 'File is too large'],
  [
    201,
    { path: '/tmp/distributed-paste-1.png\nhello' },
    'The node returned an invalid clipboard image path',
  ],
] as const)('does not paste after status %d with reply %j', async (status, body, error) => {
  const { api, requests } = await loopback(async (_upload, response) => {
    response.writeHead(status, { 'content-type': 'application/json' }).end(JSON.stringify(body))
  })
  const reports: string[] = []
  const pasted: string[] = []
  const host = document.createElement('div')
  controller = terminalImagePastes(host, api, {
    target: () => target,
    ...live,
    paste: (text) => pasted.push(text),
    report: (message) => {
      if (message) reports.push(message)
    },
  })
  imagePaste(host)
  await controller.settled()
  expect(requests).toHaveLength(1)
  expect(reports).toEqual([`Could not paste image: ${error}`])
  expect(pasted).toEqual([])
})

it('leaves text pastes to xterm', async () => {
  const { api, requests } = await loopback()
  const host = document.createElement('div')
  controller = terminalImagePastes(host, api, {
    target: () => target,
    ...live,
    paste: () => {
      throw new Error('Image handler consumed a text paste')
    },
    report: () => {
      throw new Error('Image handler reported a text paste')
    },
  })
  const event = new Event('paste', { cancelable: true })
  Object.defineProperty(event, 'clipboardData', {
    value: { items: [{ kind: 'string', type: 'text/plain' }], getData: () => 'ordinary text' },
  })
  host.dispatchEvent(event)
  await controller.settled()
  expect(event.defaultPrevented).toBe(false)
  expect(requests).toEqual([])
})

it.each(['disconnected', 'disposed', 'topic changed'])(
  'does not upload an image when the terminal is %s before the queued operation',
  async (state) => {
    const { api, requests } = await loopback()
    const host = document.createElement('div')
    let workspace = target
    const pasted: string[] = []
    const reports: string[] = []
    controller = terminalImagePastes(host, api, {
      target: () => workspace,
      ...live,
      socket: () => (state === 'disconnected' ? undefined : socket),
      paste: (text) => pasted.push(text),
      report: (message) => {
        if (message) reports.push(message)
      },
    })
    expect(imagePaste(host).defaultPrevented).toBe(true)
    if (state === 'disposed') controller.dispose()
    if (state === 'topic changed')
      workspace = { ...target, topic: { ...target.topic, id: 'tpc_2' } }
    await controller.settled()
    expect(requests).toEqual([])
    expect(pasted).toEqual([])
    expect(reports).toEqual(
      state === 'disconnected' ? ['Could not paste image: The terminal is not connected'] : [],
    )
  },
)

it('does not upload after disconnecting during a delayed clipboard read', async () => {
  const { api, requests } = await loopback()
  const reading = gate()
  const operationStarted = gate()
  const releaseClipboard = gate()
  clipboard(async () => {
    reading.release()
    await releaseClipboard.promise
    return clipboardImage('delayed image')
  })
  let connected = true
  const pasted: string[] = []
  const reports: string[] = []
  const host = document.createElement('div')
  controller = terminalImagePastes(host, api, {
    target: () => target,
    ...live,
    socket: () => (connected ? socket : undefined),
    paste: (text) => pasted.push(text),
    report: (message) => {
      if (message) reports.push(message)
      else operationStarted.release()
    },
  })
  expect(emptyImagePaste(host).defaultPrevented).toBe(true)
  await reading.promise
  await operationStarted.promise
  expect(requests).toEqual([])
  connected = false
  releaseClipboard.release()
  await controller.settled()
  expect(requests).toEqual([])
  expect(pasted).toEqual([])
  expect(reports).toEqual(['Could not paste image: The terminal is not connected'])
})

it.each(['disposed', 'another terminal in the same topic', 'socket reconnected'])(
  'suppresses the pasted path when %s while the HTTP response is pending',
  async (state) => {
    const received = gate()
    const respond = gate()
    const { api, requests } = await loopback(async (_upload, response) => {
      received.release()
      await respond.promise
      reply(response)
    })
    let workspace = target
    let currentSocket = socket
    const pasted: string[] = []
    const reports: string[] = []
    const host = document.createElement('div')
    controller = terminalImagePastes(host, api, {
      target: () => workspace,
      socket: () => currentSocket,
      paste: (text) => pasted.push(text),
      report: (message) => {
        if (message) reports.push(message)
      },
    })
    imagePaste(host)
    await received.promise
    expect(requests).toHaveLength(1)
    expect(requests[0]?.body.toString()).toBe('image bytes')
    expect(pasted).toEqual([])
    if (state === 'disposed') controller.dispose()
    if (state === 'another terminal in the same topic')
      workspace = { ...target, terminalId: 'trm_2' }
    if (state === 'socket reconnected') currentSocket = {}
    respond.release()
    await controller.settled()
    expect(requests).toHaveLength(1)
    expect(pasted).toEqual([])
    expect(reports).toEqual([])
  },
)

it('captures each rapid empty paste clipboard before serializing uploads', async () => {
  const received = gate()
  const respond = gate()
  const { api, requests } = await loopback(async (_upload, response) => {
    if (requests.length === 1) {
      received.release()
      await respond.promise
    }
    reply(response, requests.length)
  })
  let bytes = 'first image'
  const reads: string[] = []
  clipboard(async () => {
    reads.push(bytes)
    return clipboardImage(bytes)
  })
  const pasted: string[] = []
  const reports: string[] = []
  const host = document.createElement('div')
  controller = terminalImagePastes(host, api, {
    target: () => target,
    ...live,
    paste: (text) => pasted.push(text),
    report: (message) => {
      if (message) reports.push(message)
    },
  })
  expect(emptyImagePaste(host).defaultPrevented).toBe(true)
  bytes = 'second image'
  expect(emptyImagePaste(host).defaultPrevented).toBe(true)
  bytes = 'clipboard changed again'
  expect(reads).toEqual(['first image', 'second image'])
  await received.promise
  expect(requests).toHaveLength(1)
  expect(pasted).toEqual([])
  respond.release()
  await controller.settled()
  expect(reports).toEqual([])
  expect(requests.map((request) => request.body.toString())).toEqual([
    'first image',
    'second image',
  ])
  expect(pasted).toEqual(['"/tmp/distributed-paste-1.png" ', '"/tmp/distributed-paste-2.png" '])
})

it('rejects unsupported images before upload', async () => {
  const { api, requests } = await loopback()
  const host = document.createElement('div')
  const reports: string[] = []
  controller = terminalImagePastes(host, api, {
    target: () => target,
    ...live,
    paste: () => {
      throw new Error('An unsupported image was pasted')
    },
    report: (message) => {
      if (message) reports.push(message)
    },
  })
  imagePaste(host, 'image/svg+xml')
  await controller.settled()
  expect(reports).toEqual(['Could not paste image: Image paste does not support image/svg+xml'])
  expect(requests).toEqual([])
})
