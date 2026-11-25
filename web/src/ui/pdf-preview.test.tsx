// @vitest-environment jsdom
import { readFile } from 'node:fs/promises'
import { createServer, type IncomingMessage, type Server, type ServerResponse } from 'node:http'
import { createRequire } from 'node:module'
import { dirname, join } from 'node:path'
import { act, useEffect, useState } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { MediaLinkResponse } from '../api/types.ts'
import { FileHeader } from './file-header.tsx'
import { FilePreview, type FilePreviewState } from './file-preview.tsx'
import { PDF_RANGE_CHUNK } from './pdf.ts'
import { pageCount } from './pdf-preview.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
// jsdom has no Web Animations API. With `ResizeObserver` stubbed for the pages,
// Base UI's scroll area measures its viewport and asks it for running animations.
Element.prototype.getAnimations = () => []

const packageRoot = dirname(createRequire(import.meta.url).resolve('pdfjs-dist/package.json'))

/** hubd's per-response node chunk bound, `mediaNodeChunkSize`. */
const NODE_CHUNK = 512 * 1024

const pdfjs = vi.hoisted(() => {
  class PDFDataRangeTransport {
    length: number
    received: [number, Uint8Array][] = []
    constructor(length: number) {
      this.length = length
    }
    onDataRange(begin: number, chunk: Uint8Array) {
      this.received.push([begin, chunk])
    }
    requestDataRange(_begin: number, _end: number) {}
    abort() {}
  }
  const textLayers: { container: HTMLElement }[] = []
  class TextLayer {
    constructor(options: { container: HTMLElement }) {
      textLayers.push(options)
    }
    render() {
      return Promise.resolve()
    }
    cancel() {}
  }
  return {
    getDocument: vi.fn(),
    GlobalWorkerOptions: { workerSrc: '' },
    PDFDataRangeTransport,
    TextLayer,
    textLayers,
  }
})
vi.mock('pdfjs-dist', () => pdfjs)

type Transport = InstanceType<typeof pdfjs.PDFDataRangeTransport>
type Options = { range: Transport } & Record<string, unknown>

interface Observed {
  callback: (entries: { isIntersecting?: boolean; contentRect?: { width: number } }[]) => void
  target: Element
  options?: IntersectionObserverInit
}
let intersections: Observed[]
let resizes: Observed[]

let server: Server
let address: string
let respond: (request: IncomingMessage, response: ServerResponse) => void
let requests: { url: string; range: string | undefined }[]
let minted: number
let root: Root
let host: HTMLDivElement
let pages: (number | undefined)[]

function page() {
  return {
    getViewport: ({ scale }: { scale: number }) => ({
      width: 600 * scale,
      height: 800 * scale,
      scale,
    }),
    render: vi.fn(() => ({ promise: Promise.resolve(), cancel: vi.fn() })),
    streamTextContent: () => ({}),
    cleanup: vi.fn(),
  }
}

function pdfDocument(numPages: number) {
  const one = page()
  return { numPages, getPage: vi.fn(async () => one), page: one }
}

/** The next `getDocument` answer: a loading task the test settles. */
function loading() {
  let resolve: (value: unknown) => void = () => undefined
  let reject: (reason: unknown) => void = () => undefined
  const promise = new Promise((settle, fail) => {
    resolve = settle
    reject = fail
  })
  const destroy = vi.fn(async () => undefined)
  pdfjs.getDocument.mockImplementationOnce(() => ({ promise, destroy }))
  return { resolve, reject, destroy }
}

beforeEach(async () => {
  intersections = []
  resizes = []
  requests = []
  pages = []
  minted = 0
  pdfjs.textLayers.length = 0
  pdfjs.getDocument.mockReset()
  vi.stubGlobal(
    'IntersectionObserver',
    class {
      constructor(
        private callback: Observed['callback'],
        private options: IntersectionObserverInit,
      ) {}
      observe(target: Element) {
        intersections.push({ callback: this.callback, target, options: this.options })
      }
      disconnect() {}
    },
  )
  vi.stubGlobal(
    'ResizeObserver',
    class {
      constructor(private callback: Observed['callback']) {}
      observe(target: Element) {
        resizes.push({ callback: this.callback, target })
      }
      unobserve() {}
      disconnect() {}
    },
  )
  respond = (_request, response) => {
    response.statusCode = 404
    response.end()
  }
  server = createServer((request, response) => {
    requests.push({ url: request.url ?? '', range: request.headers.range })
    respond(request, response)
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const listening = server.address()
  if (!listening || typeof listening === 'string') throw new Error('Missing HTTP listener')
  address = `http://127.0.0.1:${listening.port}`
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
})

afterEach(async () => {
  act(() => root.unmount())
  host.remove()
  vi.unstubAllGlobals()
  await new Promise<void>((resolve, reject) =>
    server.close((error) => (error ? reject(error) : resolve())),
  )
})

const mediaLink = async (): Promise<MediaLinkResponse> => {
  minted++
  return {
    url: `${address}/media/link-${minted}`,
    expiresAt: new Date(Date.now() + 300_000).toISOString(),
  }
}

function state(size: number): FilePreviewState {
  return {
    status: 'ready',
    details: { kind: 'document', status: 'ready', format: 'pdf', document: { version: '1.4' } },
    size,
    capBytes: 64 << 20,
  }
}

/** A pane: Retry reloads the details, so the preview shows loading before it is ready again. */
function Pane({ name, size }: { name: string; size: number }) {
  const [count, setCount] = useState<number>()
  const [reloading, setReloading] = useState(false)
  useEffect(() => {
    if (reloading) setReloading(false)
  }, [reloading])
  return (
    <>
      <FileHeader path={`/work/${name}`} state={pageCount(count)} onDownload={() => {}} />
      <FilePreview
        key={name}
        name={name}
        state={reloading ? { status: 'loading' } : state(size)}
        readImage={() => Promise.reject(new Error('unused'))}
        mediaLink={mediaLink}
        onPages={(value) => {
          pages.push(value)
          setCount(value)
        }}
        onRetry={() => setReloading(true)}
      />
    </>
  )
}

async function show(name = 'manual.pdf', size = 4_812_331) {
  await act(async () => root.render(<Pane name={name} size={size} />))
}

/** What the component passed to `getDocument`, once it has. */
function options(): Options {
  const passed = pdfjs.getDocument.mock.calls[0]?.[0] as Options | undefined
  if (!passed) throw new Error('getDocument was not called')
  return passed
}

async function until(check: () => boolean) {
  await vi.waitFor(() => {
    if (!check()) throw new Error('not yet')
  })
}

it('opens the PDF from range reads with streaming, auto-fetch and scripting off', async () => {
  const task = loading()
  await show('manual.pdf', 4_812_331)
  await until(() => pdfjs.getDocument.mock.calls.length === 1)
  const passed = options()
  expect(passed.range).toBeInstanceOf(pdfjs.PDFDataRangeTransport)
  expect(passed.range.length).toBe(4_812_331)
  expect(passed).toMatchObject({ disableStream: true, disableAutoFetch: true })
  expect(passed.rangeChunkSize).toBe(PDF_RANGE_CHUNK)
  expect(PDF_RANGE_CHUNK).toBeLessThanOrEqual(NODE_CHUNK)
  // No URL: pdf.js's own URL loader starts with a whole GET.
  expect(passed).not.toHaveProperty('url')
  expect(passed).not.toHaveProperty('enableScripting')
  expect(passed.cMapUrl).toMatch(/\/pdfjs\/cmaps\/$/)
  expect(passed.standardFontDataUrl).toMatch(/\/pdfjs\/standard_fonts\/$/)
  expect(passed.wasmUrl).toMatch(/\/pdfjs\/wasm\/$/)
  expect(pdfjs.GlobalWorkerOptions.workerSrc).toMatch(/pdf\.worker\.min\.mjs/)
  expect(host.querySelector('[role="status"][aria-label="Loading PDF"]')).not.toBeNull()
  expect(host.textContent).not.toContain('page')
  task.resolve(pdfDocument(1))
})

it('reports the page count to the header and clears it on another file', async () => {
  const task = loading()
  await show('manual.pdf')
  await until(() => pdfjs.getDocument.mock.calls.length === 1)
  await act(async () => task.resolve(pdfDocument(12)))
  await until(() => host.textContent?.includes('12 pages') === true)
  expect(host.querySelectorAll('section[aria-label^="Page "]')).toHaveLength(12)
  expect(host.textContent).toContain('Version')

  const next = loading()
  await show('other.pdf')
  expect(task.destroy).toHaveBeenCalled()
  expect(pages.at(-1)).toBeUndefined()
  expect(host.textContent).not.toContain('pages')
  await act(async () => next.resolve(pdfDocument(1)))
  await until(() => host.textContent?.includes('1 page') === true)
})

it("shows a failure with Retry, which reloads the pane's details and reopens the document", async () => {
  const task = loading()
  await show()
  await until(() => pdfjs.getDocument.mock.calls.length === 1)
  await act(async () => task.reject(new Error('Invalid PDF structure')))
  await until(
    () => host.textContent?.includes('Could not read PDF: Invalid PDF structure') === true,
  )
  expect(pages.at(-1)).toBeUndefined()
  const retry = [...host.querySelectorAll('button')].find(
    (button) => button.textContent === 'Retry',
  )
  if (!retry) throw new Error('No Retry button')
  const again = loading()
  await act(async () => retry.click())
  await until(() => pdfjs.getDocument.mock.calls.length === 2)
  await act(async () => again.resolve(pdfDocument(2)))
  await until(() => host.textContent?.includes('2 pages') === true)
})

it('says a password-protected PDF is protected and asks for no password', async () => {
  const task = loading()
  await show()
  await until(() => pdfjs.getDocument.mock.calls.length === 1)
  const protectedPdf = Object.assign(new Error('No password given'), { name: 'PasswordException' })
  await act(async () => task.reject(protectedPdf))
  await until(() => host.textContent?.includes('PDF is password-protected') === true)
  expect(host.querySelector('input')).toBeNull()
  expect([...host.querySelectorAll('button')].map((button) => button.textContent)).not.toContain(
    'Retry',
  )
  expect(pages.at(-1)).toBeUndefined()
})

it('draws a page near the scrolled area and releases it when it leaves', async () => {
  const task = loading()
  await show()
  await until(() => pdfjs.getDocument.mock.calls.length === 1)
  const opened = pdfDocument(3)
  await act(async () => task.resolve(opened))
  await until(() => intersections.length === 3)
  const first = intersections[0]
  // The scrolled area around the pages, not the browser's viewport.
  const scrolled = first?.options?.root
  expect(scrolled).toBeInstanceOf(HTMLElement)
  expect(
    host.contains(scrolled as Node) && (scrolled as Node).contains(first?.target ?? null),
  ).toBe(true)
  const firstSize = resizes.find((observed) => observed.target === first?.target)
  if (!first || !firstSize) throw new Error('The first page is not observed')
  await act(async () => firstSize.callback([{ contentRect: { width: 300 } }]))
  expect(opened.page.render).not.toHaveBeenCalled()
  await act(async () => first.callback([{ isIntersecting: true }]))
  await until(() => opened.page.render.mock.calls.length === 1)
  const canvas = first.target.querySelector('canvas')
  expect(canvas?.width).toBeGreaterThan(0)
  expect(pdfjs.textLayers[0]?.container.classList.contains('textLayer')).toBe(true)
  expect(opened.getPage).toHaveBeenCalledWith(1)

  await act(async () => first.callback([{ isIntersecting: false }]))
  expect(canvas?.width).toBe(0)
  expect(opened.page.render.mock.results[0]?.value.cancel).toHaveBeenCalled()
  expect(opened.page.cleanup).toHaveBeenCalled()
})

/**
 * Answers a range like hubd for a sandbox file without a strong ETag: one node
 * read of at most 512 KiB, whatever the request's end, with `version` sent as
 * `header` and the file's total length in Content-Range.
 */
function serveRanges(
  content: Buffer,
  version: () => { header: 'ETag' | 'Last-Modified'; value: string },
  total: () => number = () => content.length,
) {
  respond = (request, response) => {
    const [, first, last] = /^bytes=(\d+)-(\d+)$/.exec(request.headers.range ?? '') ?? []
    if (first === undefined || last === undefined) {
      response.statusCode = 502
      response.end('{"error":"Download failed"}')
      return
    }
    const start = Number(first)
    const end = Math.min(Number(last), start + NODE_CHUNK - 1, content.length - 1)
    const { header, value } = version()
    response.statusCode = 206
    response.setHeader(header, value)
    response.setHeader('Content-Range', `bytes ${start}-${end}/${total()}`)
    response.end(content.subarray(start, end + 1))
  }
}

it('reads every byte with Range and renews an expired link once', async () => {
  const bytes = Buffer.from('%PDF-1.4 fixture bytes')
  serveRanges(bytes, () => ({ header: 'ETag', value: '"blob"' }))
  const ranged = respond
  respond = (request, response) => {
    // The first link has expired; hubd answers an expired link 404.
    if (request.url === '/media/link-1') {
      response.statusCode = 404
      response.end('{"error":"Media link is not available"}')
    } else ranged(request, response)
  }
  const task = loading()
  await show('manual.pdf', bytes.length)
  await until(() => pdfjs.getDocument.mock.calls.length === 1)
  const { range } = options()
  range.requestDataRange(0, 8)
  await until(() => range.received.length === 1)
  expect(Buffer.from(range.received[0]?.[1] ?? []).toString()).toBe('%PDF-1.4')
  expect(requests).toEqual([
    { url: '/media/link-1', range: 'bytes=0-7' },
    { url: '/media/link-2', range: 'bytes=0-7' },
  ])
  range.requestDataRange(8, 16)
  await until(() => range.received.length === 2)
  expect(minted).toBe(2)
  expect(requests.every((request) => request.range !== undefined)).toBe(true)
  task.resolve(pdfDocument(1))
})

it('splits a span pdf.js merged into requests a 512 KiB node read can answer', async () => {
  const content = Buffer.alloc(3 * NODE_CHUNK)
  for (let at = 0; at < content.length; at++) content[at] = at % 251
  serveRanges(content, () => ({ header: 'Last-Modified', value: 'Sun, 22 Nov 2026 10:00:00 GMT' }))
  const task = loading()
  await show('manual.pdf', content.length)
  await until(() => pdfjs.getDocument.mock.calls.length === 1)
  const { range } = options()
  const begin = 100
  const end = content.length - 7
  range.requestDataRange(begin, end)
  await until(() => range.received.length === 1)
  expect(range.received[0]?.[0]).toBe(begin)
  expect(Buffer.from(range.received[0]?.[1] ?? []).equals(content.subarray(begin, end))).toBe(true)
  expect(requests.length).toBeGreaterThan(1)
  for (const { range: asked } of requests) {
    const [, first, last] = /^bytes=(\d+)-(\d+)$/.exec(asked ?? '') ?? []
    expect(Number(last) - Number(first) + 1).toBeLessThanOrEqual(PDF_RANGE_CHUNK)
  }
  task.resolve(pdfDocument(1))
})

async function changedBetweenReads(change: () => void) {
  const task = loading()
  await show('manual.pdf', 64)
  await until(() => pdfjs.getDocument.mock.calls.length === 1)
  await act(async () => task.resolve(pdfDocument(1)))
  await until(() => host.textContent?.includes('1 page') === true)
  const { range } = options()
  range.requestDataRange(0, 8)
  await until(() => range.received.length === 1)
  change()
  range.requestDataRange(8, 16)
  await until(
    () =>
      host.textContent?.includes('Could not read PDF: The file changed while it was being read') ===
      true,
  )
  expect(task.destroy).toHaveBeenCalled()
  expect(pages.at(-1)).toBeUndefined()
}

it('fails the document when the ETag changes between range reads', async () => {
  let etag = '"first"'
  serveRanges(Buffer.alloc(64), () => ({ header: 'ETag', value: etag }))
  await changedBetweenReads(() => {
    etag = '"second"'
  })
})

it('fails the document when Last-Modified changes without an ETag', async () => {
  let modified = 'Sun, 22 Nov 2026 10:00:00 GMT'
  serveRanges(Buffer.alloc(64), () => ({ header: 'Last-Modified', value: modified }))
  await changedBetweenReads(() => {
    modified = 'Sun, 22 Nov 2026 10:05:00 GMT'
  })
})

it('fails the document when the file length changes between range reads', async () => {
  let total = 64
  serveRanges(
    Buffer.alloc(128),
    () => ({ header: 'Last-Modified', value: 'Sun, 22 Nov 2026 10:00:00 GMT' }),
    () => total,
  )
  await changedBetweenReads(() => {
    total = 128
  })
})

it('uses a pdf.js build that contains no eval or isEvalSupported option', async () => {
  // The hub's policy refuses eval on the page, and the worker is not under that
  // policy: a newer pdf.js that compiles functions again needs its option set.
  for (const file of ['build/pdf.mjs', 'build/pdf.worker.min.mjs']) {
    const source = await readFile(join(packageRoot, file), 'utf8')
    expect(source).not.toMatch(/\bnew Function\s*\(|[^.\w]eval\s*\(/)
    expect(source).not.toContain('isEvalSupported')
  }
})
