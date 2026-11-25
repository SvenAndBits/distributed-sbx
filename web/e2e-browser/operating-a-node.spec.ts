import { expect, browserTest as test } from './test.ts'

/**
 * The hub as an operator meets it: a browser, a page, a mouse and a keyboard.
 *
 * Every other suite drives the modules the page is built from. This one drives
 * the page — the bundle `make build` produced, served from its own origin, the
 * real `xterm.js` with a renderer under it, and a WebSocket the browser opened.
 * What it proves that the others cannot is that those pieces are wired to each
 * other, in a build.
 *
 * There is one screen, so there is no navigation in any of this: a topic is
 * started from the sidebar and appears in the terminal, and the machine it is
 * on is never asked for by a click.
 *
 * The working directory a topic starts in is passed through the environment,
 * because the operator types it and only the setup knows where it is.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

test('the rail reflects an empty selection', async ({ page }) => {
  await page.goto(APP)

  // No selection may expose another topic's files.
  const rail = page.getByRole('complementary', { name: 'Detail' })
  await expect(rail.getByRole('heading', { name: 'Files', exact: true })).toBeVisible()
  await expect(rail).toContainText('Pick a topic that has a directory')
})
