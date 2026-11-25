import { capableNodes } from './lifecycle.ts'
import { expect, type Page, browserTest as test } from './test.ts'

/**
 * What every dialog in the app now agrees about.
 *
 * `Modal` was one component used everywhere, and it got the hard half right —
 * focus moved in on open and went back to the opener on close — while missing
 * the things only a library gets right. Tab walked straight out of the dialog
 * and into the page behind it, because `aria-modal="true"` is a claim and not a
 * mechanism, and the screen behind stayed in the accessibility tree for the
 * same reason. Every open dialog put its own listener on the document, so one
 * Escape closed all of them. There was no scroll lock anywhere in the app.
 *
 * It is Base UI's `Dialog` and `AlertDialog` now. Four of the first five below
 * fail against the old component, measured by reverting `web/src` and running
 * this file: the trap, the hidden page behind, Escape, and the question a press
 * outside must not answer. The fifth — the scroll lock — passes either way, and
 * the comment on it says why it is here regardless. Escape is asserted on a
 * dialog opened inside another, which is drawn as a page of it.
 *
 * These are properties of the library rather than of any one screen, so each is
 * asserted once, on the screen where it has something to bite on.
 *
 * The last one is `Modal`'s own rather than the library's: a centred panel that
 * changes height under a press must not move the control out from under it.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

/** The list every topic row lives in. */
const topics = (page: Page) => page.getByRole('navigation', { name: 'Topics' })

/**
 * The dialogs that are open, as a number.
 *
 * CSS rather than `getByRole`, and the difference is the whole point of these
 * tests: a modal dialog puts `aria-hidden="true"` on everything else on the
 * page, which takes it out of the accessibility tree. Measured — it is
 * `aria-hidden` and a marker attribute, not the real `inert`, so pointer events
 * and a scripted `.focus()` are not what is being stopped here. So with two
 * open, a role query for the outer one finds nothing, and an assertion written
 * that way would report the nesting working when the outer dialog had simply
 * been closed.
 */
const open = (page: Page) => page.locator('[role="dialog"], [role="alertdialog"]')

/** The fleet, which is a screen across the top rather than something opened. */
async function openNodes(page: Page): Promise<void> {
  await page
    .getByRole('navigation', { name: 'Screens' })
    .getByRole('button', { name: 'Nodes' })
    .click()
}

/**
 * Where the keyboard is, said as one of five things.
 *
 * Named answers rather than a boolean, because the ones that are not `inside`
 * are not all the same news and a boolean would flatten them into the reading
 * that makes an assertion pass for the wrong reason. `nowhere` is the document
 * itself, which is what a browser falls back to mid-hop. `guard` is one of the
 * library's own sentinel spans, which live outside the popup on purpose and
 * bounce whatever lands on them back in. `outside` is the only failure — a real
 * element on the screen behind the scrim.
 */
async function keyboard(page: Page): Promise<string> {
  return page.evaluate(() => {
    const here = document.activeElement
    const popup = document.querySelector('[role="dialog"], [role="alertdialog"]')
    if (popup === null) return 'no dialog'
    if (here === null || here === document.body) return 'nowhere'
    if (popup.contains(here)) return 'inside'
    if (here.hasAttribute('data-base-ui-focus-guard')) return 'guard'

    return `outside: ${here.tagName}`
  })
}

/** What has the keyboard, named the way a person would name it. */
async function focused(page: Page): Promise<string> {
  return page.evaluate(() => {
    const here = document.activeElement
    if (here === null) return 'nothing'

    return (
      here.getAttribute('aria-label') ??
      here.getAttribute('name') ??
      here.textContent?.trim().slice(0, 24) ??
      here.tagName
    )
  })
}

test('keeps Tab inside the dialog, in both directions', async ({ page }) => {
  await page.goto(APP)
  await expect(topics(page).getByRole('button', { name: 'New topic' })).toBeVisible()
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  await expect(open(page)).toHaveCount(1)

  // The precondition, asserted rather than assumed: this dialog has several
  // things to Tab between. A trap over one control is a trap nothing can
  // escape from for reasons that have nothing to do with trapping.
  const stops = await page.evaluate(() => {
    const popup = document.querySelector('[role="dialog"]')
    if (popup === null) return 0

    return popup.querySelectorAll(
      'a[href], button, input, select, textarea, [tabindex]:not([tabindex="-1"])',
    ).length
  })
  expect(stops).toBeGreaterThan(3)

  // Round the whole dialog and past the end of it, and check after every
  // single press rather than only at the end — a trap that let go once and
  // caught the keyboard again on the next press would look identical from the
  // last press alone.
  //
  // Where it comes to rest, and deliberately only that.
  //
  // The instant after the key is released is not a place the keyboard is.
  // Tabbing off the last control really does hand focus out of the popup, and
  // the library's manager pulls it back; the states in between are real and
  // they are measurable. Sampled with no wait at all, Chromium can show the
  // whole path — a guard span, then the document, and occasionally the `Hub`
  // button on the page behind. An assertion about what is sampled in flight
  // would be an assertion about browser scheduling. Where the keyboard is *left* is
  // the property, and it is left in the dialog every time. The old component
  // left it in the sidebar on the second press and it stayed there.
  const names: string[] = []
  for (let press = 0; press < stops + 4; press += 1) {
    await page.keyboard.press('Tab')
    await expect.poll(() => keyboard(page)).toBe('inside')
    names.push(await focused(page))
  }

  // And it really moved, and really wrapped: more than one thing was focused,
  // and something was focused twice — which is what going round means and what
  // separates a trap from a keyboard that never left the first button.
  expect(new Set(names).size).toBeGreaterThan(1)
  expect(names.length).toBeGreaterThan(new Set(names).size)

  for (let press = 0; press < stops + 4; press += 1) {
    await page.keyboard.press('Shift+Tab')
    await expect.poll(() => keyboard(page)).toBe('inside')
  }
})

test('takes the screen behind the dialog out of the accessibility tree', async ({ page }) => {
  await page.goto(APP)
  await expect(topics(page).getByRole('button', { name: 'New topic' })).toBeVisible()

  // The other half of what `aria-modal="true"` used to promise on its own. The
  // trap above is about Tab; this is about a screen reader, which does not use
  // Tab to move and would otherwise read the whole page behind the scrim as if
  // it were still there to be used.
  //
  // The screen switcher is the landmark this asks about, and it is asked for
  // by role: it is exactly what a reader would navigate by.
  const behind = page.getByRole('navigation', { name: 'Screens' })
  await expect(behind).toHaveCount(1)

  await topics(page).getByRole('button', { name: 'New topic' }).click()
  await expect(open(page)).toHaveCount(1)
  await expect(behind).toHaveCount(0)

  // Given back on close — hidden is a state, not a one-way door, and a page
  // left hidden behind a dialog that has gone is worse than one never hidden.
  await page.keyboard.press('Escape')
  await expect(open(page)).toHaveCount(0)
  await expect(behind).toHaveCount(1)
})

/**
 * The one here that the old component passes too, and it is worth saying why
 * rather than letting somebody rediscover it.
 *
 * The app has never had a scroll lock. It got away with it because the shell is
 * exactly one viewport tall — `h-dvh` in `hub-screen.tsx` — so the document
 * itself never scrolls, and every overlay was `fixed`, so a wheel over one
 * never chained into the list underneath. Both of those are accidents of the
 * current layout rather than decisions about dialogs, and the first screen that
 * scrolls the document would have lost the property with nothing to say so.
 *
 * Now the library holds it: the dialog is portalled out of whatever scrolls,
 * and `<html>` is locked for as long as one is open. This test is what stops
 * the property being an accident again.
 */
test('stops the screen behind the scrim from scrolling', async ({ page }) => {
  // Short enough that the fleet does not fit in it, which is what gives this
  // test something that scrolls.
  await page.setViewportSize({ width: 900, height: 320 })
  await page.goto(APP)
  await openNodes(page)

  // A CSS locator, for the same reason as `open` above: with the dialog up this
  // element carries `aria-hidden`, and a role query would not find it.
  const behind = page.locator('main .scroller')
  const where = () => behind.evaluate((element) => element.scrollTop)
  const wheel = async () => {
    await page.mouse.move(450, 200)
    await page.mouse.wheel(0, 240)
  }

  // The fleet arrives after the screen does: until the hub has answered for
  // the nodes the list is empty, fits, and a wheel over it moves nothing. So
  // the list overflowing is the precondition, and a frame painted with it is
  // what the wheel is hit-tested against: the compositor scrolls a wheel
  // against the last frame it committed, not the DOM as it stands.
  await expect
    .poll(() => behind.evaluate((element) => element.scrollHeight - element.clientHeight))
    .toBeGreaterThan(0)
  await page.evaluate(
    () => new Promise((painted) => requestAnimationFrame(() => requestAnimationFrame(painted))),
  )

  // The reason this test is on this screen: the fleet list really does scroll
  // when nothing is over it. Everything below is about the same wheel at the
  // same point doing nothing instead.
  expect(await where()).toBe(0)
  await wheel()
  await expect.poll(where).toBeGreaterThan(0)

  await behind.evaluate((element) => {
    element.scrollTop = 0
  })
  await page.getByRole('button', { name: 'Add node' }).click()
  await expect(open(page)).toHaveCount(1)

  await wheel()
  await wheel()

  // Nothing moved: not the list behind, and not the document either.
  expect(await where()).toBe(0)
  expect(await page.evaluate(() => document.documentElement.scrollTop)).toBe(0)

  // And it is given back. A scroll lock that never lifts is the same bug the
  // other way round.
  await page.keyboard.press('Escape')
  await expect(open(page)).toHaveCount(0)
  await wheel()
  await expect.poll(where).toBeGreaterThan(0)
})

test('holds still under a press while its content changes height', async ({ page }) => {
  // The New topic dialog is the one that changes on its own: it asks the node
  // about the preselected project as it opens, and the answer takes a card
  // out of the right-hand column. Held here, so the answer can be made to land
  // between a press and its release — the window a quick click on a cold page
  // falls into, which is where startTopic lost its choice of No project.
  let answer: () => void = () => {}
  const held = new Promise<void>((resolve) => {
    answer = resolve
  })
  let asked = false
  await page.route('**/api/nodes/*/sandbox-probes', async (route) => {
    asked = true
    await held
    await route.continue()
  })
  // A node that cannot run sandboxes is not chosen, so nothing would be probed.
  await capableNodes(page)

  await page.goto(APP)
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  const box = page.getByRole('dialog', { name: 'New topic' })
  const row = box.getByRole('radio', { name: 'No project', exact: true })
  await expect(row).toHaveAttribute('aria-checked', 'false')
  await expect.poll(() => asked).toBe(true)
  const checking = box.getByText(/is fetching/)
  await expect(checking).toBeVisible()

  const panel = await box.boundingBox()
  const at = await row.boundingBox()
  if (panel === null || at === null) throw new Error('the dialog and its row are on screen')

  // Near the row's top edge: the answer shrinks the dialog, centring slides
  // every row down, and a release in the old place lands above this row.
  // Pressed in the row's middle, the slide is too short to show anything.
  await page.mouse.move(at.x + at.width / 2, at.y + 4)
  await page.mouse.down()
  answer()
  await expect(checking).toHaveCount(0)
  expect((await box.boundingBox())?.y).toBe(panel.y)
  await page.mouse.up()

  await expect(row).toHaveAttribute('aria-checked', 'true')
})
