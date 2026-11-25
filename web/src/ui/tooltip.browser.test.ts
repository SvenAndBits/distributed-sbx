import { fileURLToPath } from 'node:url'
import { expect as browserExpect, chromium } from '@playwright/test'
import tailwindcss from '@tailwindcss/vite'
import { expect, it, onTestFinished } from 'vitest'
import {
  createBrowserFixtureServer,
  recordBrowserFixtureErrors,
} from '../../testing/browser-fixture.ts'

it('lets the pointer reach a sibling button covered by a tooltip', async () => {
  const server = await createBrowserFixtureServer({
    root: fileURLToPath(new URL('../../', import.meta.url)),
    configFile: false,
    optimizeDeps: {
      entries: [],
      include: ['react', 'react-dom/client', 'react/jsx-dev-runtime', '@base-ui/react/tooltip'],
    },
    server: { host: '127.0.0.1', port: 0 },
    plugins: [
      tailwindcss(),
      {
        name: 'tooltip-fixture',
        configureServer(server) {
          server.middlewares.use('/tooltip-fixture', (_request, response, next) => {
            response.setHeader('Content-Type', 'text/html')
            const html = `<!doctype html><div id="root"></div><script type="module">
              import '/src/globals.css';
              import { createElement as h } from 'react';
              import { createRoot } from 'react-dom/client';
              import { Tooltip as BaseTooltip } from '@base-ui/react/tooltip';
              import { Tooltip } from '/src/ui/tooltip.tsx';
              createRoot(document.querySelector('#root')).render(
                h(BaseTooltip.Provider, { delay: 0 },
                  h('div', { className: 'fixed left-24 top-24 flex flex-col' },
                    h(Tooltip, { content: 'Upper actions' },
                      h('button', {
                        className: 'size-7', 'aria-label': 'Upper actions',
                        onClick: () => { document.querySelector('output').textContent = 'Upper clicked' },
                      }, '⋯')),
                    h(Tooltip, { content: 'Lower actions' },
                      h('button', { className: 'size-7', 'aria-label': 'Lower actions' }, '⋯')),
                    h('output', null, 'Not clicked'))));
            </script>`
            void server
              .transformIndexHtml('/tooltip-fixture', html)
              .then((html) => response.end(html), next)
          })
        },
      },
    ],
  })
  await server.listen()
  const browser = await chromium.launch()
  onTestFinished(() => browser.close())
  const page = await browser.newPage()
  recordBrowserFixtureErrors(page)
  const address = server.resolvedUrls?.local[0]
  if (!address) throw new Error('Tooltip fixture server has no address')
  await page.goto(`${address}tooltip-fixture`)

  const upper = page.getByRole('button', { name: 'Upper actions' })
  const lower = page.getByRole('button', { name: 'Lower actions' })
  await lower.hover()
  const tooltip = page.getByRole('tooltip', { name: 'Lower actions' })
  await browserExpect(tooltip).toBeVisible()
  const upperBox = await upper.boundingBox()
  const tooltipBox = await tooltip.boundingBox()
  expect(upperBox).not.toBeNull()
  expect(tooltipBox).not.toBeNull()
  if (!upperBox || !tooltipBox) throw new Error('Tooltip overlap fixture has no geometry')
  const left = Math.max(upperBox.x, tooltipBox.x)
  const right = Math.min(upperBox.x + upperBox.width, tooltipBox.x + tooltipBox.width)
  const top = Math.max(upperBox.y, tooltipBox.y)
  const bottom = Math.min(upperBox.y + upperBox.height, tooltipBox.y + tooltipBox.height)
  // Fixture validation: the pointer must enter the popup's actual overlap with the sibling.
  expect(right).toBeGreaterThan(left)
  expect(bottom).toBeGreaterThan(top)
  const point = { x: (left + right) / 2, y: (top + bottom) / 2 }
  await page.mouse.move(point.x, point.y)
  await browserExpect(tooltip).not.toBeVisible()
  await browserExpect(page.getByRole('tooltip', { name: 'Upper actions' })).toBeVisible()
  // Use raw coordinates: locator.click() would wait for an obstructing popup to disappear.
  await page.mouse.click(point.x, point.y)
  await browserExpect(page.locator('output')).toHaveText('Upper clicked')
})
