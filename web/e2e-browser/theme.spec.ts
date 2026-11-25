import { CODE_FAMILY, TERMINAL_FAMILY } from '../src/fonts/families.ts'
import { expect, type Page, browserTest as test } from './test.ts'

/**
 * The two palettes, and the typefaces they are set in.
 *
 * Both are things only a browser can answer. The colours are `light-dark()`
 * pairs resolved from the `color-scheme` in force on the root element, so
 * nothing in the app's own source says what any element ends up being painted;
 * and a webfont that is declared, hashed into the bundle and never actually
 * loaded looks exactly like one that works until you read a glyph. So this asks
 * the page what it drew rather than what it meant to.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

/** The two canvases, as the browser reports them. */
const PAPER = 'rgb(239, 237, 232)'
const NIGHT = 'rgb(16, 15, 14)'

const topics = (page: Page) => page.getByRole('navigation', { name: 'Topics' })

async function selectTheme(page: Page, theme: 'system' | 'light' | 'dark'): Promise<void> {
  await page.getByRole('button', { name: /^Theme:/ }).click()
  await page.getByRole('menuitemradio', { name: new RegExp(`^${theme}`) }).click()
  await expect(page.getByRole('menu')).toHaveCount(0)
}

test('switches the hub between the two palettes, and remembers which', async ({ page }) => {
  await page.goto(APP)
  await expect(topics(page)).toBeVisible()

  // This browser's desktop is light and nobody has chosen otherwise, so the
  // stylesheet's own answer is the one on screen.
  await expect(page.locator('body')).toHaveCSS('background-color', PAPER)

  await page.getByRole('button', { name: /^Theme:/ }).click()
  await expect(page.getByRole('menuitemradio', { name: /^system/ })).toHaveAttribute(
    'aria-checked',
    'true',
  )
  await expect(page.getByRole('menuitemradio', { name: /^dark/ })).toHaveAttribute(
    'aria-checked',
    'false',
  )
  await page.keyboard.press('Escape')

  await selectTheme(page, 'dark')
  await expect(page.locator('body')).toHaveCSS('background-color', NIGHT)
  // Not just the body: the header is a surface, and a surface that stayed
  // paper-white would be the half-converted palette this is really about.
  await expect(page.getByRole('banner')).toHaveCSS('background-color', 'rgb(21, 20, 19)')

  // And it survives the tab being closed, which is the whole reason the choice
  // is stored rather than held in a component.
  await page.reload()
  await expect(topics(page)).toBeVisible()
  await expect(page.locator('body')).toHaveCSS('background-color', NIGHT)

  await selectTheme(page, 'light')
  await expect(page.locator('body')).toHaveCSS('background-color', PAPER)
})

test.describe('on a dark desktop', () => {
  test.use({ colorScheme: 'dark' })

  test('opens dark without being asked, and gives light back when it is', async ({ page }) => {
    await page.goto(APP)
    await expect(topics(page)).toBeVisible()

    // No stored choice and no JavaScript involved in the decision: this is the
    // stylesheet following the operating system, which is what makes the first
    // paint right rather than corrected a frame later.
    await expect(page.locator('body')).toHaveCSS('background-color', NIGHT)
    expect(await page.evaluate(() => document.documentElement.dataset.theme)).toBeUndefined()

    // An operator on a dark desktop who wants a light hub is a real person, and
    // the override has to win over the system rather than agree with it.
    await selectTheme(page, 'light')
    await expect(page.locator('body')).toHaveCSS('background-color', PAPER)

    await selectTheme(page, 'system')
    await expect(page.locator('body')).toHaveCSS('background-color', NIGHT)
    expect(await page.evaluate(() => localStorage.getItem('distributed.theme'))).toBeNull()
    await page.reload()
    await expect(page.locator('body')).toHaveCSS('background-color', NIGHT)
  })
})

test.describe('on a phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, colorScheme: 'dark' })

  test('follows the desktop, and leaves the header room for the tabs', async ({ page }) => {
    await page.goto(APP)
    await expect(topics(page)).toBeVisible()

    await expect(page.locator('body')).toHaveCSS('background-color', NIGHT)
    await selectTheme(page, 'light')
    await expect(page.locator('body')).toHaveCSS('background-color', PAPER)

    // The icon-sized trigger fits where the old text switch did not.
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
    )
    expect(overflow).toBeLessThanOrEqual(0)
  })
})

test.describe('on a tablet', () => {
  test.use({ viewport: { width: 768, height: 1024 }, colorScheme: 'dark' })

  test('is still offered the switch, because the header still fits it', async ({ page }) => {
    await page.goto(APP)
    await expect(topics(page)).toBeVisible()

    // The band between a phone and a laptop. Hiding the control here as well
    // would have been simpler and would have left a half-screen window with no
    // way to ask for the other theme — so the breakpoint is the width the
    // header actually runs out at, and this is the other side of it.
    await selectTheme(page, 'light')
    await expect(page.locator('body')).toHaveCSS('background-color', PAPER)

    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
    )
    expect(overflow).toBeLessThanOrEqual(0)
  })
})

test('draws itself in the typefaces it ships, rather than the ones it asks for', async ({
  page,
}) => {
  await page.goto(APP)
  await expect(topics(page)).toBeVisible()

  // What the browser actually has, rather than `document.fonts.check`, which
  // answers `true` for a family nothing ever declared — it is asking whether
  // text can be drawn, and text can always be drawn. This asks the face set
  // instead: every family declared, and `loaded` rather than merely named — a
  // `.woff2` that 404s leaves the family in the stylesheet, the `font-family`
  // reading exactly as it does below, and the fallback quietly on screen.
  //
  // The two Nerd Font families are asked for out loud first: no glyph on this
  // screen is set in them, and a face nothing has used yet sits `unloaded`
  // however sound its file is. `load` is the same fetch rendering would
  // trigger, so a missing file still fails here.
  const faces = await page.evaluate(
    async (families) => {
      await Promise.all(
        families.flatMap((family) =>
          ['12px', 'bold 12px', 'italic 12px', 'bold italic 12px'].map((face) =>
            document.fonts.load(`${face} "${family}"`),
          ),
        ),
      )
      await document.fonts.ready

      return [...document.fonts]
        .map((face) => `${face.family} ${face.weight} ${face.style} ${face.status}`)
        .sort()
    },
    [TERMINAL_FAMILY, CODE_FAMILY],
  )
  expect(faces).toEqual(
    [
      'JetBrains Mono 100 800 normal loaded',
      'Public Sans 100 900 normal loaded',
      ...[TERMINAL_FAMILY, CODE_FAMILY].flatMap((family) => [
        `${family} 400 normal loaded`,
        `${family} 700 normal loaded`,
        `${family} 400 italic loaded`,
        `${family} 700 italic loaded`,
      ]),
    ].sort(),
  )

  await expect(page.getByRole('banner')).toHaveCSS('font-family', /Public Sans/)
})
