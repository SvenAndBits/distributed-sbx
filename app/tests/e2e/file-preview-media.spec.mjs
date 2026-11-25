import { _electron as electron, expect, test } from '@playwright/test'
import electronPath from 'electron'
import { topicBrowserFixture } from './topic-browser-fixture.mjs'

test("desktop plays a topic file's VP9 and Opus through an authenticated media link without a renderer cookie", async ({
  browserName: _browserName,
}, info) => {
  const fixture = await topicBrowserFixture('movie')
  const app = await electron.launch({
    executablePath: electronPath,
    args: ['.', `--user-data-dir=${info.outputPath('media-user-data')}`],
  })
  try {
    const window = await app.firstWindow()
    await window.waitForURL('app://distributed/')
    await window.evaluate(
      (origin) => localStorage.setItem('distributed.hub', origin),
      fixture.origin,
    )
    await window.reload()
    await window.getByLabel('Password').fill('fixture-password')
    await window.getByRole('button', { name: 'Log in', exact: true }).click()
    await window
      .getByRole('navigation', { name: 'Topics' })
      .getByText('Preview work', { exact: true })
      .click()
    const detail = window.getByRole('complementary', { name: 'Detail' })
    await detail.getByText('movie.webm', { exact: true }).click()
    const player = window.locator('video')
    await expect(player).toBeVisible()
    await expect(player).toHaveAttribute('src', `${fixture.origin}/media/fixture-movie`)
    await player.evaluate(async (video) => {
      await video.play()
    })
    await expect.poll(() => player.evaluate((video) => video.currentTime)).toBeGreaterThan(0)
    expect(
      await player.evaluate((video) => ({ width: video.videoWidth, error: video.error?.message })),
    ).toMatchObject({ width: 64, error: undefined })
    expect(fixture.mediaReads.length).toBeGreaterThan(0)
    expect(
      fixture.mediaReads.every((read) => read.range?.startsWith('bytes=') && read.cookie === ''),
    ).toBe(true)
    const mint = fixture.requests.find((request) => request.path === '/api/media-links')
    expect(mint?.cookie).toContain('hub-session=operator')
    expect(JSON.parse(mint.body)).toEqual({
      nodeId: 'node-1',
      topic: 'topic-0',
      root: '/workspace',
      path: '/workspace/movie.webm',
      disposition: 'inline',
    })
    expect(fixture.requests.filter((request) => request.path.endsWith('/files/content'))).toEqual(
      [],
    )
    expect(fixture.unexpected).toEqual([])
    const screenshot = info.outputPath('desktop-media-playing.png')
    await window.screenshot({ path: screenshot })
    await info.attach('desktop-media-playing', {
      path: screenshot,
      contentType: 'image/png',
    })
  } finally {
    await app.close()
    await fixture.close()
  }
})

test('desktop renders a topic PDF from range reads under the bundled worker', async ({
  browserName: _browserName,
}, info) => {
  const fixture = await topicBrowserFixture('pdf')
  const app = await electron.launch({
    executablePath: electronPath,
    args: ['.', `--user-data-dir=${info.outputPath('pdf-user-data')}`],
  })
  try {
    const window = await app.firstWindow()
    await window.waitForURL('app://distributed/')
    await window.evaluate(
      (origin) => localStorage.setItem('distributed.hub', origin),
      fixture.origin,
    )
    await window.reload()
    await window.getByLabel('Password').fill('fixture-password')
    await window.getByRole('button', { name: 'Log in', exact: true }).click()
    await window
      .getByRole('navigation', { name: 'Topics' })
      .getByText('Preview work', { exact: true })
      .click()
    const detail = window.getByRole('complementary', { name: 'Detail' })
    await detail.getByText('text.pdf', { exact: true }).click()
    await expect(window.getByText('1 page', { exact: true })).toBeVisible()
    await expect(window.locator('.textLayer')).toContainText('Distributed PDF fixture')
    // The bundled worker ran from the app's own origin, not pdf.js's main-thread fallback.
    expect(window.workers().map((worker) => worker.url())).toContainEqual(
      expect.stringMatching(/^app:\/\/distributed\/assets\/pdf\.worker/),
    )
    // The character maps, standard fonts and decoders pdf.js fetches ship beside the page.
    expect(
      await window.evaluate(() =>
        Promise.all(
          [
            'cmaps/UniJIS-UTF16-H.bcmap',
            'standard_fonts/LiberationSans-Regular.ttf',
            'wasm/openjpeg.wasm',
          ].map(async (name) => (await fetch(new URL(`pdfjs/${name}`, document.baseURI))).ok),
        ),
      ),
    ).toEqual([true, true, true])
    expect(fixture.mediaReads.length).toBeGreaterThan(0)
    expect(
      fixture.mediaReads.every((read) => read.range?.startsWith('bytes=') && read.cookie === ''),
    ).toBe(true)
    expect(fixture.unexpected).toEqual([])
    const screenshot = info.outputPath('desktop-pdf-rendered.png')
    await window.screenshot({ path: screenshot })
    await info.attach('desktop-pdf-rendered', { path: screenshot, contentType: 'image/png' })
  } finally {
    await app.close()
    await fixture.close()
  }
})
