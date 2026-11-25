import { expect, type Locator, type Page, browserTest as test } from './test.ts'

/**
 * The two handles between the three columns.
 *
 * All of this is a real browser's answer and could not be anything else: the
 * widths are a layout the panel library solves against the window it is in, and
 * what is remembered is read back from a page that has actually reloaded. The
 * numbers below are the constants in `src/ui/widths.ts`, in rem, measured
 * against the root font size the page reports rather than assumed to be 16.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

/** `MIN`, `MAX`, `TERMINAL_MIN` and `DEFAULTS`, from `src/ui/widths.ts`. */
const MIN = 14
const MAX = 36
const TERMINAL_MIN = 20
const DEFAULTS = { sidebar: 19, rail: 18 }

/** Tailwind's `lg`, the width below which the columns stack. */
const LG = 64

const topics = (page: Page) => page.getByRole('navigation', { name: 'Topics' })
const detail = (page: Page) => page.getByRole('complementary', { name: 'Detail' })
const middle = (page: Page) => page.getByRole('region', { name: 'Terminal' })

const sidebarHandle = (page: Page) =>
  page.getByRole('separator', { name: 'Resize the topics sidebar' })
const railHandle = (page: Page) => page.getByRole('separator', { name: 'Resize the detail rail' })

/** How many pixels a rem is on this page, which is what every number here is in. */
function rem(page: Page): Promise<number> {
  return page.evaluate(() => Number.parseFloat(getComputedStyle(document.documentElement).fontSize))
}

/** How wide an element is drawn, in rem. */
async function width(page: Page, of: Locator): Promise<number> {
  const box = await of.boundingBox()
  if (box === null) throw new Error('the element being measured is not on the page')

  return box.width / (await rem(page))
}

/** What this browser has written down for a side, as it is stored. */
function remembered(page: Page, side: 'sidebar' | 'rail'): Promise<string | null> {
  return page.evaluate((name) => localStorage.getItem(`distributed.${name}`), side)
}

/** A real drag on a handle, by `by` pixels. */
async function drag(page: Page, handle: Locator, by: number): Promise<void> {
  const box = await handle.boundingBox()
  if (box === null) throw new Error('the handle being dragged is not on the page')

  const y = box.y + box.height / 2
  await page.mouse.move(box.x + box.width / 2, y)
  await page.mouse.down()
  await page.mouse.move(box.x + box.width / 2 + by, y, { steps: 10 })
  await page.mouse.up()
}

test('drags either sidebar, and stops at the clamp on its own width', async ({ page }) => {
  await page.goto(APP)
  await expect(topics(page)).toBeVisible()

  const px = await rem(page)

  // The precondition, so what follows cannot pass for the wrong reason: both
  // sides start at the width the app ships with.
  expect(await width(page, topics(page))).toBeCloseTo(DEFAULTS.sidebar, 1)
  expect(await width(page, detail(page))).toBeCloseTo(DEFAULTS.rail, 1)

  await drag(page, sidebarHandle(page), 4 * px)
  expect(await width(page, topics(page))).toBeCloseTo(DEFAULTS.sidebar + 4, 1)

  // The rail's handle is mirrored: dragging it left is the rail growing.
  await drag(page, railHandle(page), -3 * px)
  expect(await width(page, detail(page))).toBeCloseTo(DEFAULTS.rail + 3, 1)

  // Now shove the sidebar's handle at the right-hand edge of the window. This
  // window is wide enough that the sidebar's own maximum is what stops it —
  // the reserve the terminal keeps is the subject of the next test, at a width
  // where it is the one that binds.
  await drag(page, sidebarHandle(page), page.viewportSize()?.width ?? 0)
  expect(await width(page, topics(page))).toBeCloseTo(MAX, 1)
})

test.describe('in a window only just wide enough for three columns', () => {
  // 64rem exactly, the narrowest window that draws them side by side. Every
  // number below is fixed by that width: a sidebar held only to its own clamp
  // would take 36 and leave the terminal 10.
  test.use({ viewport: { width: LG * 16, height: 800 } })

  test('a drag stops where the terminal would lose its floor', async ({ page }) => {
    await page.goto(APP)
    await expect(topics(page)).toBeVisible()

    expect(await width(page, topics(page))).toBeCloseTo(DEFAULTS.sidebar, 1)
    expect(await width(page, detail(page))).toBeCloseTo(DEFAULTS.rail, 1)

    await drag(page, sidebarHandle(page), page.viewportSize()?.width ?? 0)

    // Everything the window has, minus what the other two are entitled to
    // keep. The rail is pushed to its floor on the way, which is what leaves
    // the reserve as the only thing that can be stopping this: the sidebar is
    // well short of its own maximum.
    const room = LG - MIN - TERMINAL_MIN
    expect(room).toBeLessThan(MAX)
    expect(await width(page, topics(page))).toBeCloseTo(room, 1)
    expect(await width(page, middle(page))).toBeCloseTo(TERMINAL_MIN, 1)
    expect(await width(page, detail(page))).toBeCloseTo(MIN, 1)
  })

  test('fits a width remembered on a monitor this window is not', async ({ page }) => {
    await page.goto(APP)
    await expect(topics(page)).toBeVisible()

    // Wider than either side is allowed to be, and together far wider than
    // this window has — which is what a laptop opening the hub after a docked
    // monitor looks like.
    await page.evaluate(() => {
      localStorage.setItem('distributed.sidebar', '90')
      localStorage.setItem('distributed.rail', '36')
    })
    await page.reload()
    await expect(topics(page)).toBeVisible()

    const sidebar = await width(page, topics(page))
    const rail = await width(page, detail(page))

    // The precondition, and the whole point: this is an answer to what was
    // stored. A run that never read the storage would draw the two widths the
    // app ships with, and the rail would be 18 rather than everything the
    // window had left.
    expect(rail).toBeGreaterThan(DEFAULTS.rail)
    expect(sidebar).not.toBeCloseTo(DEFAULTS.sidebar, 1)

    // Nothing is off the side of the window, past its own clamp, or into the
    // terminal's reserve: 90 became the sidebar's floor, and the rail took
    // what was left over the reserve.
    //
    // How the last rem of that is split is not asserted because fractional
    // layout can round differently. The guarantee is the floor and the total,
    // and that is what is checked.
    const terminal = await width(page, middle(page))
    expect(sidebar).toBeCloseTo(MIN, 1)
    expect(rail).toBeGreaterThanOrEqual(MIN)
    expect(terminal).toBeGreaterThanOrEqual(TERMINAL_MIN)
    expect(sidebar + terminal + rail).toBeCloseTo(LG, 1)
  })
})

test('moves either handle from the keyboard, each arrow away from the terminal', async ({
  page,
}) => {
  await page.goto(APP)
  await expect(topics(page)).toBeVisible()

  const started = await width(page, topics(page))

  // `press` focuses first, so this is also the assertion that the handle is
  // reachable by the keyboard at all.
  await sidebarHandle(page).press('ArrowRight')
  const widened = await width(page, topics(page))
  expect(widened).toBeGreaterThan(started)

  await sidebarHandle(page).press('ArrowLeft')
  expect(await width(page, topics(page))).toBeCloseTo(started, 1)

  // The rail's handle is mirrored, as it is under the pointer.
  const rail = await width(page, detail(page))
  await railHandle(page).press('ArrowLeft')
  expect(await width(page, detail(page))).toBeGreaterThan(rail)

  // Home and End are the ends of the *handle's* travel. On the sidebar's
  // handle, that is the sidebar's two clamps.
  await sidebarHandle(page).press('End')
  expect(await width(page, topics(page))).toBeCloseTo(MAX, 0)

  await sidebarHandle(page).press('Home')
  expect(await width(page, topics(page))).toBeCloseTo(MIN, 0)
})

test('remembers a width per side, and gives it back after a reload', async ({ page }) => {
  await page.goto(APP)
  await expect(topics(page)).toBeVisible()

  const px = await rem(page)
  await drag(page, sidebarHandle(page), 5 * px)
  await drag(page, railHandle(page), -2 * px)

  const sidebar = await width(page, topics(page))
  const rail = await width(page, detail(page))
  // The two sides have to have ended up different, or a single remembered
  // number would pass this test.
  expect(sidebar).not.toBeCloseTo(rail, 1)

  await page.reload()
  await expect(topics(page)).toBeVisible()

  expect(await width(page, topics(page))).toBeCloseTo(sidebar, 1)
  expect(await width(page, detail(page))).toBeCloseTo(rail, 1)
})

test.describe('when a drag pushes the far column along', () => {
  test.use({ viewport: { width: LG * 16, height: 800 } })

  test('writes down the side whose handle was moved, and only that one', async ({ page }) => {
    await page.goto(APP)
    await expect(topics(page)).toBeVisible()

    // Both sides remembered at the width the app ships with, so what is in
    // storage afterwards can only have been put there by this drag.
    await page.evaluate(() => {
      localStorage.setItem('distributed.sidebar', '19')
      localStorage.setItem('distributed.rail', '18')
    })
    await page.reload()
    await expect(topics(page)).toBeVisible()

    await drag(page, sidebarHandle(page), page.viewportSize()?.width ?? 0)

    // The precondition: the rail really was pushed, all the way to its floor.
    // Nothing below means anything if it stayed where it was.
    expect(await width(page, detail(page))).toBeCloseTo(MIN, 1)

    const sidebar = await width(page, topics(page))
    expect(Number(await remembered(page, 'sidebar'))).toBeCloseTo(sidebar, 1)

    // The rail's handle was not touched. What the rail is *drawn* at is this
    // window running out of room, and writing that down would make a narrow
    // window the last word on a width that was set somewhere else.
    expect(await remembered(page, 'rail')).toBe('18')

    // Which is not a technicality: on a screen with room for it, the rail is
    // back at the width it was left at, beside a sidebar that kept the change.
    await page.setViewportSize({ width: 1600, height: 800 })
    await page.reload()
    await expect(topics(page)).toBeVisible()
    expect(await width(page, detail(page))).toBeCloseTo(DEFAULTS.rail, 1)
    expect(await width(page, topics(page))).toBeCloseTo(sidebar, 1)
  })
})

test('puts the default back on a double click, and remembers that too', async ({ page }) => {
  await page.goto(APP)
  await expect(topics(page)).toBeVisible()

  const px = await rem(page)
  await drag(page, sidebarHandle(page), 6 * px)
  expect(await width(page, topics(page))).toBeCloseTo(DEFAULTS.sidebar + 6, 1)

  await sidebarHandle(page).dblclick()
  expect(await width(page, topics(page))).toBeCloseTo(DEFAULTS.sidebar, 1)

  // A reset that only lasted until the next visit would be a reset that did not
  // happen — the drag before it is what is in storage at this point.
  await page.reload()
  await expect(topics(page)).toBeVisible()
  expect(await width(page, topics(page))).toBeCloseTo(DEFAULTS.sidebar, 1)
})

test('keeps the terminal through a window dragged across the breakpoint', async ({ page }) => {
  await page.setViewportSize({ width: 1400, height: 800 })
  await page.goto(APP)
  await expect(topics(page)).toBeVisible()

  const px = await rem(page)
  await drag(page, sidebarHandle(page), 3 * px)
  const sidebar = await width(page, topics(page))

  // A mark the app knows nothing about, which therefore only survives if this
  // is the same element afterwards. The middle column is where the terminal
  // lives: its socket, its emulator and its scrollback all go with it if it is
  // rebuilt, and a window dragged over 1024px is not an instruction to restart
  // the terminal anybody is watching.
  await middle(page).evaluate((element) => element.setAttribute('data-still-here', 'yes'))

  await page.setViewportSize({ width: 700, height: 800 })
  await expect(sidebarHandle(page)).toHaveCount(0)
  await expect(middle(page)).toHaveAttribute('data-still-here', 'yes')

  await page.setViewportSize({ width: 1400, height: 800 })
  await expect(sidebarHandle(page)).toBeVisible()
  await expect(middle(page)).toHaveAttribute('data-still-here', 'yes')

  // And the columns are where they were left, rather than back at the width
  // the app ships with.
  expect(await width(page, topics(page))).toBeCloseTo(sidebar, 1)
})

test.describe('on a screen too narrow to put them side by side', () => {
  test.use({ viewport: { width: 390, height: 800 } })

  test('stacks the columns and offers no handle at all', async ({ page }) => {
    await page.goto(APP)
    await expect(topics(page)).toBeVisible()

    // The handles are still in the tree — taking them out would take the
    // terminal with them — but nothing can reach them: `display: none` is out
    // of the accessibility tree and out of the tab order alike, which is what
    // a role query answers about.
    await expect(page.getByRole('separator')).toHaveCount(0)

    expect(await width(page, topics(page))).toBeCloseTo(390 / (await rem(page)), 1)
    expect(await width(page, detail(page))).toBeCloseTo(390 / (await rem(page)), 1)
  })
})
