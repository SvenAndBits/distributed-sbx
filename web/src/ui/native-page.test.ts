import { fileURLToPath } from 'node:url'
import { chromium } from '@playwright/test'
import { expect, it, onTestFinished } from 'vitest'
import {
  createBrowserFixtureServer,
  recordBrowserFixtureErrors,
} from '../../testing/browser-fixture.ts'
import type { DesktopBrowser } from '../api/desktop.ts'

declare global {
  var nativeFixture: {
    shown: Parameters<DesktopBrowser['show']>[0][]
    captures: string[]
    /** Every bridge call in order: capture, show, hide. */
    log: string[]
    failCapture: boolean
    failures: number
    focus: number
    stop: () => void
    isShown: () => boolean
    holdShow: boolean
    acceptShow?: () => void
  }
}

it('tracks actual layout, scroll and overlays without show/hide churn on unrelated mutations', async () => {
  const server = await createBrowserFixtureServer({
    root: fileURLToPath(new URL('../../', import.meta.url)),
    configFile: false,
    server: { host: '127.0.0.1', port: 0 },
    plugins: [
      {
        name: 'native-page-fixture',
        configureServer(server) {
          server.middlewares.use('/native-fixture', (_request, response) => {
            response.setHeader('Content-Type', 'text/html')
            response.end(`<!doctype html><style>
          body { margin: 0; } #header { height: 40px; } #content { margin-left: 100px; width: 500px; height: 400px; }
          #spacer { height: 1200px; } [role=dialog], [role=menu], [role=listbox], [role=tooltip] { position: fixed; top: 50px; left: 150px; width: 100px; height: 100px; }
        </style><div id="header"></div><div id="content"></div><div id="spacer"></div><div id="unrelated"></div>
        <script type="module">
          import { watchNativePage } from '/src/ui/native-page.ts';
          const png = Uint8Array.from(atob('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII='), (c) => c.charCodeAt(0));
          window.nativeFixture = { shown: [], captures: [], log: [], failCapture: false, failures: 0, focus: 0, holdShow: false };
          const watch = watchNativePage(document.querySelector('#content'), 'page', {
            show: async (view) => {
              nativeFixture.log.push(view ? 'show' : 'hide');
              nativeFixture.shown.push(view);
              if (view && nativeFixture.holdShow) await new Promise(resolve => { nativeFixture.acceptShow = resolve });
            },
            capture: async (id) => {
              nativeFixture.log.push('capture');
              nativeFixture.captures.push(id);
              if (nativeFixture.failCapture) throw new Error('capture refused');
              return png;
            },
          }, () => nativeFixture.failures++, () => nativeFixture.focus++);
          nativeFixture.stop = watch.stop;
          nativeFixture.isShown = watch.isShown;
        </script>`)
          })
        },
      },
    ],
  })
  await server.listen()
  const browser = await chromium.launch()
  onTestFinished(() => browser.close())
  const context = await browser.newContext({ viewport: { width: 1000, height: 800 } })
  onTestFinished(() => context.close())
  const page = await context.newPage()
  recordBrowserFixtureErrors(page)
  const address = server.resolvedUrls?.local[0]
  if (!address) throw new Error('fixture server has no address')
  await page.goto(`${address}native-fixture`)
  const shown = () => page.evaluate(() => nativeFixture.shown.at(-1))
  await expect
    .poll(shown)
    .toEqual({ id: 'page', bounds: { x: 100, y: 40, width: 500, height: 400 } })
  const count = await page.evaluate(() => nativeFixture.shown.length)
  await page.evaluate(async () => {
    document.querySelector('#unrelated')?.append('new session output')
    await new Promise(requestAnimationFrame)
  })
  expect(await page.evaluate(() => nativeFixture.shown.length)).toBe(count)
  const snapshot = () =>
    page.evaluate(() => {
      const image = document.querySelector<HTMLImageElement>('img[data-native-snapshot="page"]')
      if (!image) return null
      const { x, y, width, height } = image.getBoundingClientRect()
      return {
        blob: image.src.startsWith('blob:'),
        decoded: image.complete && image.naturalWidth > 0,
        bounds: { x, y, width, height },
      }
    })
  let captures = 0
  for (const role of ['dialog', 'alertdialog', 'menu', 'listbox', 'tooltip']) {
    await page.evaluate((role) => {
      const popup = document.createElement('div')
      popup.setAttribute('role', role)
      popup.textContent = 'Overlay'
      document.body.append(popup)
      // The imperative boundary hides before MutationObserver delivery.
      if (nativeFixture.isShown()) throw new Error('overlay left the native view shown')
    }, role)
    await expect.poll(shown).toBeNull()
    // The page was captured while still shown; its image covers the view's rectangle.
    captures += 1
    expect(await page.evaluate(() => nativeFixture.captures)).toHaveLength(captures)
    expect(await page.evaluate(() => nativeFixture.log.slice(-2))).toEqual(['capture', 'hide'])
    expect(await snapshot()).toEqual({
      blob: true,
      decoded: true,
      bounds: { x: 100, y: 40, width: 500, height: 400 },
    })
    await page.evaluate((role) => document.querySelector(`[role="${role}"]`)?.remove(), role)
    await expect.poll(shown).not.toBeNull()
    await expect.poll(() => page.evaluate(() => nativeFixture.isShown())).toBe(true)
    expect(await snapshot()).toBeNull()
  }
  // A refused capture still hides the view, without an image.
  await page.evaluate(() => {
    nativeFixture.failCapture = true
    const popup = document.createElement('div')
    popup.setAttribute('role', 'dialog')
    document.body.append(popup)
  })
  await expect.poll(shown).toBeNull()
  expect(await page.evaluate(() => nativeFixture.log.slice(-2))).toEqual(['capture', 'hide'])
  expect(await snapshot()).toBeNull()
  await page.evaluate(() => {
    nativeFixture.failCapture = false
    document.querySelector('[role="dialog"]')?.remove()
  })
  await expect.poll(() => page.evaluate(() => nativeFixture.isShown())).toBe(true)
  await page.evaluate(() => {
    const popup = document.createElement('div')
    popup.setAttribute('role', 'dialog')
    document.body.append(popup)
    if (nativeFixture.isShown()) throw new Error('overlay did not hide immediately')
    nativeFixture.holdShow = true
    popup.remove()
    if (nativeFixture.isShown()) throw new Error('pending native show was reported visible')
  })
  await expect.poll(() => page.evaluate(() => typeof nativeFixture.acceptShow)).toBe('function')
  expect(await page.evaluate(() => nativeFixture.isShown())).toBe(false)
  await page.evaluate(() => {
    if (!nativeFixture.acceptShow) throw new Error('missing native show acceptance')
    nativeFixture.holdShow = false
    nativeFixture.acceptShow()
  })
  await expect.poll(() => page.evaluate(() => nativeFixture.isShown())).toBe(true)
  await page.evaluate(() => {
    const header = document.querySelector<HTMLElement>('#header')
    const content = document.querySelector<HTMLElement>('#content')
    if (!header || !content) throw new Error('missing layout fixture')
    header.style.height = '80px'
    content.style.marginLeft = '160px'
    content.style.width = '600px'
  })
  await expect
    .poll(shown)
    .toEqual({ id: 'page', bounds: { x: 160, y: 80, width: 600, height: 400 } })
  await page.evaluate(() => window.scrollTo(0, 100))
  await expect
    .poll(shown)
    .toEqual({ id: 'page', bounds: { x: 160, y: 0, width: 600, height: 380 } })
  await page.setViewportSize({ width: 500, height: 300 })
  await expect
    .poll(shown)
    .toEqual({ id: 'page', bounds: { x: 160, y: 0, width: 340, height: 300 } })
  await page.evaluate(() => {
    const content = document.querySelector<HTMLElement>('#content')
    if (!content) throw new Error('missing native viewport')
    content.style.height = '0px'
    if (nativeFixture.isShown()) throw new Error('zero-area viewport remained shown')
  })
  await expect.poll(shown).toBeNull()
  await page.evaluate(() => {
    const content = document.querySelector<HTMLElement>('#content')
    if (!content) throw new Error('missing native viewport')
    content.style.height = '400px'
  })
  await expect.poll(() => page.evaluate(() => nativeFixture.isShown())).toBe(true)
  await page.evaluate(() => {
    document.querySelector('#content')?.remove()
    if (nativeFixture.isShown()) throw new Error('unmounted viewport remained shown')
  })
  await page.evaluate(() => nativeFixture.stop())
  await expect.poll(shown).toBeNull()
  expect(await page.evaluate(() => nativeFixture.isShown())).toBe(false)
  expect(await page.evaluate(() => nativeFixture.failures)).toBe(0)
})
