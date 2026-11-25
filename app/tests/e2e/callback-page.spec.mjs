import { readdir, readFile } from 'node:fs/promises'
import { createServer } from 'node:http'

import { expect, test } from '@playwright/test'

import { receiveGoogleAuthorization } from '../../build/google-oauth.js'

// CallbackPreview's approved composition, rendered with the actual web bundle's
// stylesheet and font requests. No callback CSS participates in this reference.
const referenceMarkup = `<main class="flex min-h-dvh items-center justify-center bg-surface p-6"><section class="grid w-full max-w-sm gap-5 rounded-xl border border-line bg-card p-6 shadow-sm">
  <span class="text-base font-semibold tracking-tight">Distributed</span>
  <div class="flex items-center gap-3"><span class="dot" data-choice="running"></span><h1 class="text-lg font-medium">Authorization received</h1></div>
  <button class="btn btn-primary justify-self-start">Return to Distributed</button>
</section></main>`

async function sharedUI(denied) {
  const root = new URL('../../../web/dist/', import.meta.url)
  const index = await readFile(new URL('index.html', root), 'utf8')
  const links = index.match(/<link\b[^>]*rel="stylesheet"[^>]*>/g)
  expect(links).toHaveLength(1)
  const markup = denied
    ? referenceMarkup
        .replaceAll('Authorization received', 'Authorization unsuccessful')
        .replace('data-choice="running"', 'data-choice="bad"')
    : referenceMarkup
  const routes = new Map([
    [
      '/existing-tab',
      {
        type: 'text/html',
        body: '<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Existing tab</title><link rel="icon" href="data:,"></head><body></body></html>',
      },
    ],
    [
      '/',
      {
        type: 'text/html',
        body: `<!doctype html><html lang="en"><head><meta charset="utf-8"><link rel="icon" href="data:,">${links.join('')}</head><body>${markup}</body></html>`,
      },
    ],
  ])
  for (const name of await readdir(new URL('assets/', root))) {
    if (!name.endsWith('.css') && !name.endsWith('.woff2')) continue
    routes.set(`/assets/${name}`, {
      type: name.endsWith('.css') ? 'text/css' : 'font/woff2',
      body: await readFile(new URL(`assets/${name}`, root)),
    })
  }
  const server = createServer((request, response) => {
    const asset = routes.get(request.url)
    // The fixture serves only the actual build artifacts in its route map.
    if (!asset) {
      response.writeHead(404).end()
      return
    }
    response.setHeader('Content-Type', asset.type)
    response.end(asset.body)
  })
  await new Promise((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', resolve)
  })
  return server
}

async function metrics(page) {
  await page.evaluate(() => document.fonts.ready)
  return page.evaluate(() => {
    const selectors = {
      surface: 'main',
      card: 'section',
      brand: 'section > span',
      heading: 'h1',
      dot: '.dot',
      button: '.btn',
    }
    const properties = [
      'backgroundColor',
      'color',
      'borderTopColor',
      'borderTopWidth',
      'borderRadius',
      'paddingTop',
      'paddingRight',
      'paddingBottom',
      'paddingLeft',
      'gap',
      'fontFamily',
      'fontSize',
      'fontWeight',
      'lineHeight',
      'letterSpacing',
      'boxShadow',
    ]
    return Object.fromEntries(
      Object.entries(selectors).map(([name, selector]) => {
        const element = document.querySelector(selector)
        const style = getComputedStyle(element)
        const { x, y, width, height } = element.getBoundingClientRect()
        return [
          name,
          {
            ...Object.fromEntries(properties.map((key) => [key, style[key]])),
            x,
            y,
            width,
            height,
          },
        ]
      }),
    )
  })
}

for (const denied of [false, true]) {
  test(`the ${denied ? 'denied ' : ''}callback matches the shared UI and stays self-contained after its listener closes`, async ({
    page,
    context,
  }) => {
    const server = await sharedUI(denied)
    const reference = await context.newPage()
    const referenceURL = `http://127.0.0.1:${server.address().port}/`
    const existingTabURL = new URL('existing-tab', referenceURL).href
    const controller = new AbortController()
    const opened = Promise.withResolvers()
    const state = 'browser-document-state-0123456789abcdef'
    const pending = receiveGoogleAuthorization(
      (redirectURI) => {
        const url = new URL('https://accounts.google.com/o/oauth2/v2/auth')
        url.search = new URLSearchParams({
          redirect_uri: redirectURI,
          state,
          response_type: 'code',
          code_challenge_method: 'S256',
          code_challenge: 'fixture-challenge',
        }).toString()
        return { url: url.href, state }
      },
      async (url) => opened.resolve(url),
      controller.signal,
      0,
    )
    try {
      const requests = []
      const violations = []
      page.on('request', (request) => requests.push(request.url()))
      page.on('console', (message) => {
        if (message.type() === 'error') violations.push(message.text())
      })
      await reference.goto(referenceURL)
      // A pre-existing tab with history cannot be closed by this callback's script.
      // It must be inert: a styled predecessor can request its font after load
      // and contaminate the callback's network assertion across navigation.
      await page.goto(existingTabURL)
      expect(
        await page.evaluate(() => ({
          fonts: document.fonts.size,
          stylesheets: document.styleSheets.length,
        })),
      ).toEqual({ fonts: 0, stylesheets: 0 })
      expect(requests).toEqual([existingTabURL])
      const callback = new URL(new URL(await opened.promise).searchParams.get('redirect_uri'))
      callback.search = new URLSearchParams({
        state,
        ...(denied
          ? { error: '<script>provider-error</script>' }
          : { code: 'browser-code-fixture' }),
      }).toString()
      const response = await page.goto(callback.href)
      expect(response.status()).toBe(200)
      expect(await pending).toEqual({
        state,
        ...(denied
          ? { error: 'Google authorization was declined' }
          : { code: 'browser-code-fixture' }),
        receivedCallback: true,
      })
      await expect(fetch(callback)).rejects.toThrow()
      await expect(page).toHaveURL(`${callback.origin}${callback.pathname}`)
      await expect(page.getByRole('heading')).toHaveText(
        denied ? 'Authorization unsuccessful' : 'Authorization received',
      )
      await expect(page.locator('.dot')).toHaveAttribute('data-choice', denied ? 'bad' : 'running')
      await expect(page.getByRole('link', { name: 'Return to Distributed' })).toHaveAttribute(
        'href',
        'distributed://activate',
      )
      for (const colorScheme of ['light', 'dark']) {
        await Promise.all([
          page.emulateMedia({ colorScheme }),
          reference.emulateMedia({ colorScheme }),
        ])
        for (const width of [1280, 390]) {
          await Promise.all([
            page.setViewportSize({ width, height: 720 }),
            reference.setViewportSize({ width, height: 720 }),
          ])
          const actual = await metrics(page)
          expect(actual).toEqual(await metrics(reference))
          expect(actual.card.borderRadius).toBe('12px')
          expect(actual.card.paddingTop).toBe('24px')
          expect(actual.heading.fontSize).toBe('15px') // globals.css's actual text-lg token.
          expect(actual.button.height).toBe(32)
          expect(actual.button.backgroundColor).toBe(
            colorScheme === 'light' ? 'rgb(43, 90, 77)' : 'rgb(92, 181, 151)',
          )
          expect(
            await page.evaluate(() =>
              [...document.fonts]
                .filter((font) => font.status === 'loaded')
                .map((font) => font.family),
            ),
          ).toEqual(['Public Sans'])
          await page.screenshot({
            path: test.info().outputPath(`google-callback-${colorScheme}-${width}.png`),
          })
        }
        await page.getByRole('link').hover()
        await reference.getByRole('button').hover()
        expect(await metrics(page)).toEqual(await metrics(reference))
        await Promise.all([page.mouse.move(0, 0), reference.mouse.move(0, 0)])
      }
      expect(
        await page.evaluate(() => ({
          search: location.search,
          hash: location.hash,
          state: history.state,
        })),
      ).toEqual({ search: '', hash: '', state: null })
      // Keep the complete tab history: do not filter an unexpected request by
      // origin or timestamp, which could hide a real callback asset dependency.
      expect(requests).toEqual([existingTabURL, callback.href])
      expect(violations).toEqual([])
    } finally {
      controller.abort()
      await pending
      await reference.close()
      await new Promise((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
    }
  })
}
