import { readFile } from 'node:fs/promises'
import { fileURLToPath } from 'node:url'
import { expect as browserExpect, chromium } from '@playwright/test'
import tailwindcss from '@tailwindcss/vite'
import { expect, it, onTestFinished } from 'vitest'
import {
  createBrowserFixtureServer,
  recordBrowserFixtureErrors,
} from '../../testing/browser-fixture.ts'
import { pdfjsAssets } from '../../vite/pdfjs-assets.ts'

const webRoot = fileURLToPath(new URL('../../', import.meta.url))

/** hubd's per-response node read bound, `mediaNodeChunkSize`. */
const NODE_CHUNK = 512 * 1024

/**
 * A one-page PDF whose content stream is longer than one node read: the
 * fixture's text is drawn after `padding` bytes of save/restore operators, so
 * the text layer shows it only if pdf.js received the whole stream.
 */
function longStreamPdf(padding: number): Buffer {
  const content = `${'q Q\n'.repeat(padding / 4)}BT /F1 24 Tf 72 720 Td (Distributed PDF fixture) Tj ET\n`
  const objects = [
    '<< /Type /Catalog /Pages 2 0 R >>',
    '<< /Type /Pages /Kids [3 0 R] /Count 1 >>',
    '<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>',
    '<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>',
    `<< /Length ${content.length} >>\nstream\n${content}endstream`,
  ]
  let pdf = '%PDF-1.4\n'
  const offsets = objects.map((object, index) => {
    const offset = pdf.length
    pdf += `${index + 1} 0 obj\n${object}\nendobj\n`
    return offset
  })
  const xref = pdf.length
  pdf += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n`
  for (const offset of offsets) pdf += `${String(offset).padStart(10, '0')} 00000 n \n`
  pdf += `trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`
  return Buffer.from(pdf, 'latin1')
}

it('renders the fixture PDF from range reads alone under the hub page policy', async () => {
  await renderInBrowser(
    await readFile(new URL('../../../filedetails/testdata/text.pdf', import.meta.url)),
  )
})

it('renders a PDF whose stream spans more than one node read', async () => {
  const pdf = longStreamPdf(2 * NODE_CHUNK)
  const ranges = await renderInBrowser(pdf)
  expect(pdf.length).toBeGreaterThan(2 * NODE_CHUNK)
  // The stream arrived across several ranges, none longer than one node read answers.
  expect(ranges.length).toBeGreaterThan(2)
  for (const range of ranges) {
    const [, first, last] = /^bytes=(\d+)-(\d+)$/.exec(range) ?? []
    expect(Number(last) - Number(first) + 1).toBeLessThanOrEqual(NODE_CHUNK)
  }
})

async function renderInBrowser(pdf: Buffer): Promise<string[]> {
  const index = await readFile(new URL('../../index.html', import.meta.url), 'utf8')
  // The policy under test is the shipped page's own, not a copy of it.
  const policy = index.match(/<meta\s+http-equiv="Content-Security-Policy"[^>]*>/)?.[0]
  if (!policy) throw new Error('index.html has no Content-Security-Policy meta element')
  const ranges: string[] = []
  const server = await createBrowserFixtureServer({
    root: webRoot,
    configFile: false,
    optimizeDeps: {
      entries: [],
      include: [
        'react',
        'react-dom/client',
        'react/jsx-dev-runtime',
        '@base-ui/react/scroll-area',
        'pdfjs-dist',
      ],
    },
    server: { host: '127.0.0.1', port: 0 },
    plugins: [
      tailwindcss(),
      pdfjsAssets(),
      {
        name: 'pdf-fixture',
        configureServer(server) {
          // Like hubd's media route for a sandbox file without a strong ETag:
          // ranges only, a whole read refused, at most one node read per answer,
          // and the node's Last-Modified in place of an ETag.
          server.middlewares.use('/fixture.pdf', (request, response) => {
            const range = request.headers.range ?? ''
            ranges.push(range)
            const bounds = /^bytes=(\d+)-(\d+)$/.exec(range)
            if (!bounds) {
              response.statusCode = 502
              response.end('{"error":"Download failed"}')
              return
            }
            const start = Number(bounds[1])
            const end = Math.min(Number(bounds[2]), start + NODE_CHUNK - 1, pdf.length - 1)
            response.statusCode = 206
            response.setHeader('Last-Modified', 'Sun, 22 Nov 2026 10:00:00 GMT')
            response.setHeader('Content-Type', 'application/pdf')
            response.setHeader('Accept-Ranges', 'bytes')
            response.setHeader('Content-Range', `bytes ${start}-${end}/${pdf.length}`)
            response.end(pdf.subarray(start, end + 1))
          })
          server.middlewares.use('/pdf-fixture', (_request, response, next) => {
            const html = `<!doctype html><html><head>${policy}</head><body><div id="root"></div>
              <script type="module" src="/testing/pdf-preview-fixture.tsx"></script></body></html>`
            void server.transformIndexHtml('/pdf-fixture', html).then((html) => {
              response.setHeader('Content-Type', 'text/html')
              response.end(html)
            }, next)
          })
        },
      },
    ],
  })
  await server.listen()
  const browser = await chromium.launch()
  onTestFinished(() => browser.close())
  const page = await browser.newPage({ viewport: { width: 1200, height: 900 } })
  recordBrowserFixtureErrors(page)
  const console: string[] = []
  page.on('console', (message) => console.push(message.text()))
  const address = server.resolvedUrls?.local[0]
  if (!address) throw new Error('PDF fixture server has no address')
  await page.goto(`${address}pdf-fixture?size=${pdf.length}`)

  await browserExpect(page.getByText('1 page', { exact: true })).toBeVisible()
  const text = page.locator('.textLayer')
  await browserExpect(text).toContainText('Distributed PDF fixture')
  // The page's placeholder goes once both the canvas and the text layer are drawn.
  const first = page.locator('section[aria-label="Page 1"]')
  await browserExpect(first.locator('.animate-pulse')).toHaveCount(0)
  // Pixels other than the page's white show the canvas was drawn.
  const inked = await first.locator('canvas').evaluate((canvas) => {
    const surface = canvas as HTMLCanvasElement
    const context = surface.getContext('2d')
    if (!context || surface.width === 0) return 0
    const { data } = context.getImageData(0, 0, surface.width, surface.height)
    let count = 0
    for (let at = 0; at < data.length; at += 4) if ((data[at] ?? 255) < 128) count++
    return count
  })
  expect(inked).toBeGreaterThan(0)
  // The worker ran as a worker, not as pdf.js's main-thread fallback.
  expect(page.workers().map((worker) => worker.url())).toContainEqual(
    expect.stringContaining('pdf.worker'),
  )
  // The character maps, standard fonts and decoders pdf.js fetches are served beside the page.
  expect(
    await page.evaluate(() =>
      Promise.all(
        [
          'cmaps/UniJIS-UTF16-H.bcmap',
          'standard_fonts/LiberationSans-Regular.ttf',
          'wasm/openjpeg.wasm',
        ].map(async (name) => (await fetch(new URL(`pdfjs/${name}`, document.baseURI))).ok),
      ),
    ),
  ).toEqual([true, true, true])
  expect(ranges.length).toBeGreaterThan(0)
  expect(ranges.every((range) => range.startsWith('bytes='))).toBe(true)
  expect(await page.evaluate(() => pdfFixture.violations)).toEqual([])
  expect(console.filter((line) => /Content.Security.Policy|Refused/i.test(line))).toEqual([])
  return ranges
}
