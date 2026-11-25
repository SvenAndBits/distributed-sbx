// @vitest-environment jsdom
import { createServer, type Server } from 'node:http'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createClient, type HubClient } from '../api/client.ts'
import type { FileDetails } from '../api/protocol.ts'
import { HotkeyProvider } from '../ui/hotkeys.tsx'
import { rangeWithoutLayout } from '../ui/jsdom-range.test-support.ts'
import { getDocument, openWith, stubObservers } from '../ui/pdfjs.test-support.ts'
import { type Drafts, draftKey, edited, opened } from './file-editor.ts'
import { type FileMemory, FilePane } from './file-pane.tsx'

vi.mock('pdfjs-dist', () => import('../ui/pdfjs.test-support.ts'))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
rangeWithoutLayout()
// The source editor observes the theme through the browser's media-query surface.
Object.assign(window, {
  matchMedia: (media: string) => Object.assign(new EventTarget(), { media, matches: false }),
})
const MIB = 1024 * 1024
let server: Server
let api: HubClient
let root: Root
let host: HTMLDivElement
let requests: URL[]
let links: unknown[]
let details: FileDetails
let size: number
let cap: number
let status: number
let address: string
let clicked: string[]
let content: Buffer
let detailsError: string
let settingsError: string | undefined

beforeEach(async () => {
  requests = []
  links = []
  clicked = []
  size = 40 * MIB
  cap = 64 * MIB
  status = 200
  detailsError = 'Could not read file details'
  settingsError = undefined
  content = Buffer.from([0xff, 0xfe])
  details = {
    kind: 'video',
    status: 'ready',
    format: 'webm',
    media: { streams: [{ kind: 'video', codec: 'VP9' }] },
  }
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (
    this: HTMLAnchorElement,
  ) {
    clicked.push(this.href)
  })
  Object.defineProperty(URL, 'createObjectURL', {
    configurable: true,
    value: vi.fn(() => 'blob:image'),
  })
  Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: vi.fn() })
  server = createServer(async (request, response) => {
    const url = new URL(request.url ?? '', 'http://fixture')
    requests.push(url)
    response.setHeader('Content-Type', 'application/json')
    if (url.pathname.endsWith('/file-details')) {
      response.statusCode = status
      response.end(JSON.stringify(status === 200 ? { size, details } : { error: detailsError }))
    } else if (url.pathname === '/api/settings') {
      response.statusCode = settingsError ? 503 : 200
      response.end(
        JSON.stringify(
          settingsError ? { error: settingsError } : { previewCap: cap, ssh: { revision: 0 } },
        ),
      )
    } else if (url.pathname === '/api/media-links') {
      const chunks: Buffer[] = []
      for await (const chunk of request) chunks.push(chunk)
      links.push(JSON.parse(Buffer.concat(chunks).toString()))
      response.statusCode = 201
      response.end(
        JSON.stringify({
          url: `/media/link-${links.length}`,
          expiresAt: new Date(Date.now() + 300_000).toISOString(),
        }),
      )
    } else if (url.pathname.endsWith('/files/content')) {
      response.setHeader('Content-Type', 'application/octet-stream')
      response.setHeader('ETag', '"file"')
      response.end(content)
    } else {
      response.statusCode = 404
      response.end('{}')
    }
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const listening = server.address()
  if (!listening || typeof listening === 'string') throw new Error('Missing HTTP listener')
  address = `http://127.0.0.1:${listening.port}`
  api = createClient(address)
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
})
afterEach(async () => {
  act(() => root.unmount())
  host.remove()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  await new Promise<void>((resolve, reject) =>
    server.close((error) => (error ? reject(error) : resolve())),
  )
})
async function open(
  path = '/work/movie.webm',
  ready: () => void = () => expect(host.textContent).not.toContain('Computing details'),
  {
    drafts = new Map(),
    views = new Map(),
  }: { drafts?: Drafts; views?: Map<string, FileMemory> } = {},
) {
  await act(async () =>
    root.render(
      <HotkeyProvider>
        <FilePane
          api={api}
          nodeId="node"
          topicId="topic"
          root="/work"
          path={path}
          drafts={drafts}
          views={views}
          onGone={() => undefined}
          onDirty={() => undefined}
          onEditor={() => undefined}
        />
      </HotkeyProvider>,
    ),
  )
  await settled(ready)
}
/** The header bar: the element holding the file's path. */
function header(path: string) {
  const label = [...host.querySelectorAll('span')].find((span) => span.textContent === path)
  if (!label?.parentElement) throw new Error(`Header for ${path} is missing`)
  return label.parentElement
}
const contentReads = () => requests.filter((url) => url.pathname.endsWith('/files/content'))
async function settled(check: () => void) {
  await vi.waitFor(() => {
    act(() => {})
    check()
  })
}

it('streams video over 32 MiB and downloads through topic-scoped links', async () => {
  await open()
  await settled(() =>
    expect(host.querySelector('video')?.getAttribute('src')).toBe(`${address}/media/link-1`),
  )
  expect(host.textContent).toContain('VP9')
  expect(requests.filter((url) => url.pathname.endsWith('/files/content'))).toEqual([])
  const request = {
    nodeId: 'node',
    topic: 'topic',
    root: '/work',
    path: '/work/movie.webm',
  }
  expect(links).toEqual([{ ...request, disposition: 'inline' }])
  const info = requests.find((url) => url.pathname.endsWith('/file-details'))
  expect(info?.searchParams.get('topic')).toBe('topic')
  await act(async () => downloadButton().click())
  await settled(() => expect(clicked).toEqual([`${address}/media/link-2`]))
  expect(links[1]).toEqual({ ...request, disposition: 'attachment' })
  expect(requests.filter((url) => url.pathname.endsWith('/files/content'))).toEqual([])
})

it.each([
  { size: 33 * MIB, cap: 64 * MIB, warning: 'node transfer limit' },
  { size: 3 * MIB, cap: 2 * MIB, warning: 'Preview cap exceeded' },
])('does not whole-read an image above either limit: $warning', async (limits) => {
  size = limits.size
  cap = limits.cap
  details = { kind: 'image', status: 'ready', format: 'png', image: { width: 20, height: 30 } }
  await open('/work/image.png')
  expect(host.textContent).toContain(limits.warning)
  expect(host.textContent).toContain('20 × 30')
  expect(host.querySelector('img')).toBeNull()
  expect(requests.some((url) => url.pathname.endsWith('/files/content'))).toBe(false)
})

it('whole-reads a small image only after details and settings', async () => {
  size = 20
  details = { kind: 'image', status: 'ready', format: 'png', image: { width: 20, height: 30 } }
  await open('/work/image.png')
  await settled(() => expect(host.querySelector('img')?.getAttribute('src')).toBe('blob:image'))
  expect(requests.map((url) => url.pathname)).toEqual([
    '/api/nodes/node/file-details',
    '/api/settings',
    '/api/nodes/node/files/content',
  ])
})

it('lists an empty archive without reading content', async () => {
  details = {
    kind: 'archive',
    status: 'ready',
    format: 'zip',
    archive: { entries: [], totalSize: 0 },
  }
  await open('/work/archive.zip')
  expect(host.textContent).toContain('Empty archive')
  expect(requests.some((url) => url.pathname.endsWith('/files/content'))).toBe(false)
})

it.each([
  {
    path: '/work/note.md',
    text: 'GIF89a\n\n# Notes',
    error: 'gif: reading color table: unexpected EOF',
    selector: '.markdown-body',
  },
  {
    path: '/work/notes.txt',
    text: 'ID3 text notes',
    error: 'invalid ID3 header',
    selector: '.cm-content',
  },
])(
  'retains text editing after a parser HTTP error for $path',
  async ({ path, text, error, selector }) => {
    content = Buffer.from(text)
    status = 500
    detailsError = error
    const editor = vi.fn()
    await act(async () =>
      root.render(
        <HotkeyProvider>
          <FilePane
            api={api}
            nodeId="node"
            topicId="topic"
            root="/work"
            path={path}
            drafts={new Map()}
            views={new Map()}
            onGone={() => undefined}
            onDirty={() => undefined}
            onEditor={editor}
          />
        </HotkeyProvider>,
      ),
    )
    await settled(() =>
      expect(host.querySelector(selector)?.textContent).toContain(
        text.startsWith('ID3') ? text : 'Notes',
      ),
    )
    expect(editor).toHaveBeenCalledWith({ save: expect.any(Function) })
    expect(host.querySelector('[role="alert"]')).toBeNull()
    expect(host.querySelector('img')).toBeNull()
    expect(downloadButton().parentElement).toBe(header(path))
    expect(links).toEqual([])
    expect(requests.map((url) => url.pathname)).toEqual([
      '/api/nodes/node/file-details',
      '/api/nodes/node/files/content',
    ])
  },
)

it('retains size, Download and Retry after a settings failure', async () => {
  settingsError = 'Could not load settings'
  await open()
  expect(host.textContent).toContain('Could not preview file')
  expect(host.textContent).toContain(settingsError)
  expect(host.textContent).toContain('40 MB')
  expect(host.querySelector('video')).toBeNull()
  expect(requests.some((url) => url.pathname.endsWith('/files/content'))).toBe(false)
  const download = [...host.querySelectorAll('button')].find(
    (button) => button.textContent === 'Download',
  )
  if (!download) throw new Error('Download button is missing')
  await act(async () => download.click())
  await settled(() => expect(clicked).toEqual([`${address}/media/link-1`]))
  expect(links).toEqual([
    {
      nodeId: 'node',
      topic: 'topic',
      root: '/work',
      path: '/work/movie.webm',
      disposition: 'attachment',
    },
  ])
  settingsError = undefined
  const retry = [...host.querySelectorAll('button')].find(
    (button) => button.textContent === 'Retry',
  )
  if (!retry) throw new Error('Retry button is missing')
  await act(async () => retry.click())
  await settled(() =>
    expect(host.querySelector('video')?.getAttribute('src')).toBe(`${address}/media/link-2`),
  )
  expect(host.textContent).not.toContain('Could not load settings')
  expect(host.textContent).toContain('VP9')
  expect(requests.filter((url) => url.pathname === '/api/settings')).toHaveLength(2)
  expect(requests.filter((url) => url.pathname.endsWith('/file-details'))).toHaveLength(2)
  expect(requests.some((url) => url.pathname.endsWith('/files/content'))).toBe(false)
})

it('shows a details failure and retries without a whole read', async () => {
  status = 500
  await open(undefined, () => expect(host.textContent).toContain('Could not preview file'))
  expect(downloadButton().parentElement).toBe(header('/work/movie.webm'))
  status = 200
  const retry = [...host.querySelectorAll('button')].find(
    (button) => button.textContent === 'Retry',
  )
  if (!retry) throw new Error('Retry button is missing')
  await act(async () => retry.click())
  await settled(() =>
    expect(host.querySelector('video')?.getAttribute('src')).toBe(`${address}/media/link-1`),
  )
  expect(requests.filter((url) => url.pathname.endsWith('/file-details'))).toHaveLength(2)
  expect(requests.some((url) => url.pathname.endsWith('/files/content'))).toBe(false)
})

function downloadButtons() {
  return [...host.querySelectorAll('button')].filter((button) => button.textContent === 'Download')
}
function downloadButton() {
  const [download, ...others] = downloadButtons()
  if (!download) throw new Error('Download button is missing')
  expect(others).toEqual([])
  return download
}

it('downloads a node file through the desktop shell with its base name', async () => {
  details = { kind: 'other', status: 'ready' }
  const download = vi.fn(async (_url: string, _filename?: string) => {})
  vi.stubGlobal('distributedDesktop', { download })
  await open('/work/docs/plan.pdf')
  await act(async () => downloadButton().click())
  await settled(() => expect(download).toHaveBeenCalledOnce())
  expect(download).toHaveBeenCalledWith(`${address}/media/link-1`, 'plan.pdf')
  expect(links).toEqual([
    {
      nodeId: 'node',
      topic: 'topic',
      root: '/work',
      path: '/work/docs/plan.pdf',
      disposition: 'attachment',
    },
  ])
  expect(clicked).toEqual([])
})

it('shows a failed desktop download of a node file', async () => {
  details = { kind: 'other', status: 'ready' }
  vi.stubGlobal('distributedDesktop', {
    download: vi.fn(async () => {
      throw new Error('invalid file transfer URL')
    }),
  })
  await open('/work/docs/plan.pdf')
  await act(async () => downloadButton().click())
  await settled(() => expect(host.textContent).toContain('invalid file transfer URL'))
  expect(clicked).toEqual([])
})

it.each([
  {
    kind: 'text',
    path: '/work/notes.txt',
    setup: () => {
      details = { kind: 'other', status: 'ready' }
      size = 12
      content = Buffer.from('plain notes\n')
    },
    shows: () => expect(host.querySelector('.cm-content')?.textContent).toContain('plain notes'),
  },
  {
    kind: 'image',
    path: '/work/image.png',
    setup: () => {
      details = { kind: 'image', status: 'ready', format: 'png', image: { width: 20, height: 30 } }
      size = 20
    },
    shows: () => expect(host.querySelector('img')).not.toBeNull(),
  },
  {
    kind: 'media',
    path: '/work/movie.webm',
    setup: () => {},
    shows: () => expect(host.querySelector('video')).not.toBeNull(),
  },
  {
    kind: 'archive',
    path: '/work/archive.zip',
    setup: () => {
      details = {
        kind: 'archive',
        status: 'ready',
        format: 'zip',
        archive: { entries: [], totalSize: 0 },
      }
    },
    shows: () => expect(host.textContent).toContain('Empty archive'),
  },
  {
    kind: 'other',
    path: '/work/blob.bin',
    setup: () => {
      details = { kind: 'other', status: 'ready' }
      size = 2
    },
    shows: () => expect(host.textContent).toContain('application/octet-stream'),
  },
])('offers Download in the header for $kind files', async ({ path, setup, shows }) => {
  setup()
  await open(path, shows)
  const bar = header(path)
  expect(bar.textContent).toContain('Download')
  expect(downloadButton().closest('div')).toBe(bar)
  await act(async () => downloadButton().click())
  await settled(() => expect(links.at(-1)).toMatchObject({ path, disposition: 'attachment' }))
})

it('puts the face switch for a markdown file in the header', async () => {
  details = { kind: 'other', status: 'ready' }
  size = 9
  content = Buffer.from('# Notes\n')
  await open('/work/note.md', () => expect(host.querySelector('.markdown-body')).not.toBeNull())
  const faces = header('/work/note.md').querySelector('[role="radiogroup"]')
  expect(faces?.getAttribute('aria-label')).toBe('File view')
  expect([...(faces?.querySelectorAll('[role="radio"]') ?? [])].map((r) => r.textContent)).toEqual([
    'Preview',
    'Source',
    'Changes',
  ])
  expect(downloadButton().closest('div')).toBe(header('/work/note.md'))
})

it('shows a failed download of a text file as an alert', async () => {
  details = { kind: 'other', status: 'ready' }
  size = 12
  content = Buffer.from('plain notes\n')
  vi.stubGlobal('distributedDesktop', {
    download: vi.fn(async () => {
      throw new Error('invalid file transfer URL')
    }),
  })
  await open('/work/notes.txt', () =>
    expect(host.querySelector('.cm-content')?.textContent).toContain('plain notes'),
  )
  await act(async () => downloadButton().click())
  await settled(() =>
    expect(host.querySelector('[role="alert"]')?.textContent).toBe('invalid file transfer URL'),
  )
})

it('offers Download on a restored draft without asking for details', async () => {
  const where = {
    nodeId: 'node',
    topicId: 'topic',
    root: '/work',
    path: '/work/notes.txt',
  }
  const key = draftKey(where)
  const drafts: Drafts = new Map([
    [key, { where, state: edited(opened('before', '"file"'), 'after') }],
  ])
  const views = new Map<string, FileMemory>([
    [key, { where, preview: {}, source: {}, changes: {} }],
  ])
  await open(where.path, () => expect(host.querySelector('.cm-content')).not.toBeNull(), {
    drafts,
    views,
  })
  expect(requests).toEqual([])
  expect(downloadButtons()).toHaveLength(1)
})

it("shows a PDF's page count, and Retry reopens it at the size details report now", async () => {
  stubObservers()
  details = { kind: 'document', status: 'ready', format: 'pdf', document: { version: '1.7' } }
  size = 64
  openWith({ failure: new Error('The file changed while it was being read') })
  await open('/work/manual.pdf', () =>
    expect(host.textContent).toContain(
      'Could not read PDF: The file changed while it was being read',
    ),
  )
  expect(getDocument.mock.calls.at(-1)?.[0].range.length).toBe(64)
  expect(header('/work/manual.pdf').textContent).not.toContain('page')
  // The file grew; Retry reloads its details before reopening it.
  size = 128
  openWith({ numPages: 3 })
  const retry = [...host.querySelectorAll('button')].find(
    (button) => button.textContent === 'Retry',
  )
  if (!retry) throw new Error('No Retry button')
  await act(async () => retry.click())
  await settled(() => expect(header('/work/manual.pdf').textContent).toContain('3 pages'))
  expect(getDocument.mock.calls.at(-1)?.[0].range.length).toBe(128)
  expect(contentReads()).toEqual([])
})
