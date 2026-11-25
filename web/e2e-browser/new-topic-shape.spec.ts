import { REPOSITORIES } from './setup.ts'
import { expect, type Page, browserTest as test } from './test.ts'

/**
 * What the New topic dialog looks like, rather than what it does.
 *
 * Geometry, in other words: that it fits on a laptop screen, that its columns
 * are columns, and that the list it can be asked to show all of stops on a
 * whole row. All three were wrong, and none of them is visible to a test that
 * fills the dialog in and presses the button.
 *
 * A cap in round numbers slices whatever row it lands in — `max-h-56` cut the
 * sixth in half — and a cap that is a whole number of rows cannot. That is a
 * property a browser can measure and a component test cannot, which is why
 * these are here rather than beside the component.
 *
 * What the list *offers* is `starting-in-a-project.spec.ts`'s subject: the
 * fold, the search reaching past it, and the order the projects come in. This
 * file only asks how much of that fits on the screen at once.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

const topics = (page: Page) => page.getByRole('navigation', { name: 'Topics' })

/** Every choice there is: the repositories, and the ad-hoc row after them. */
const CHOICES = REPOSITORIES.length + 1

/**
 * A laptop, and the one this has to fit on. The dialog was eight hundred and
 * thirty pixels tall stacked in one column, which is this screen with the
 * buttons below the bottom of it.
 */
const LAPTOP = { width: 1440, height: 768 }

/**
 * A window too narrow for two of them. Just under the breakpoint rather than
 * phone-sized, because what is under test is the breakpoint and a phone would
 * also be testing every other thing this app does at 390 pixels.
 */
const NARROW = { width: 700, height: 900 }

test('stands the project list beside the short questions, and fits a laptop', async ({ page }) => {
  await page.setViewportSize(LAPTOP)
  await page.goto(APP)
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  const box = page.getByRole('dialog', { name: 'New topic' })

  const project = await box.getByRole('radiogroup', { name: 'Project' }).boundingBox()
  const machine = await box.getByRole('radiogroup', { name: 'Node' }).boundingBox()
  if (project === null || machine === null) throw new Error('the dialog is not on the screen')

  // Side by side, said as the only thing that is actually true of two columns:
  // one ends before the other begins, and they overlap vertically. Asserting a
  // width or a left edge would be asserting the stylesheet back to itself.
  expect(project.x + project.width, 'the list ends before the questions begin').toBeLessThanOrEqual(
    machine.x,
  )
  expect(machine.y, 'and they are beside each other, not one after the other').toBeLessThan(
    project.y + project.height,
  )

  // The whole point of the two columns, and it has to be asked of the body
  // rather than of the dialog. The panel is `max-h-full` inside the overlay, so
  // its own height can never exceed the screen and never could — it clamped and
  // scrolled its middle instead. "Does the operator have to scroll to see the
  // questions" is the thing that was false, and this is how to ask it.
  const body = await box.evaluate((panel) => {
    // The body is an overlay scroll area; its viewport is what scrolls.
    const scrolls = panel.querySelector('.scroller')
    if (!(scrolls instanceof HTMLElement)) return null

    return { over: scrolls.scrollHeight - scrolls.clientHeight }
  })

  expect(body, 'the dialog has a scrolling body to ask about').not.toBeNull()
  expect(body?.over ?? -1, 'and nothing in it is below the fold').toBeLessThanOrEqual(0)

  await box.getByRole('button', { name: 'Cancel' }).click()
})

test('stacks into one column in a narrow window', async ({ page }) => {
  await page.setViewportSize(NARROW)
  await page.goto(APP)
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  const box = page.getByRole('dialog', { name: 'New topic' })

  const project = await box.getByRole('radiogroup', { name: 'Project' }).boundingBox()
  const machine = await box.getByRole('radiogroup', { name: 'Node' }).boundingBox()
  if (project === null || machine === null) throw new Error('the dialog is not on the screen')

  // One after the other, in the order the questions are answered. Two columns
  // at this width would be two of about three hundred pixels, which is a
  // working directory with a third of it on screen.
  expect(machine.y, 'the node comes after the list').toBeGreaterThanOrEqual(
    project.y + project.height,
  )

  await box.getByRole('button', { name: 'Cancel' }).click()
})

test('caps the expanded project list on a whole row, from its top', async ({ page }) => {
  await page.goto(APP)
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  const box = page.getByRole('dialog', { name: 'New topic' })
  const project = box.getByRole('radiogroup', { name: 'Project' })

  // Folded, the list is five projects and the ad-hoc row, and there is nothing
  // to cap. The cap is for the list somebody has asked to see all of — which on
  // a real account is seventy rows, and here is every fixture at once.
  // The probe changes the questions column's height and recenters the dialog;
  // measure its settled layout rather than clicking while that answer moves it.
  await expect(box.getByRole('button', { name: 'Recheck configuration' })).toBeEnabled()
  await box.getByRole('button', { name: /Show more/ }).click()
  await expect(project.getByRole('radio')).toHaveCount(CHOICES)

  // The radiogroup sits in an overlay scroll area; the box that caps and
  // scrolls it is the nearest viewport around it.
  const shape = await project
    .locator('xpath=ancestor::*[contains(@class, "scroller")][1]')
    .evaluate((list) => {
      const rows = [...list.querySelectorAll('[role="radio"]')]
      const edge = list.getBoundingClientRect()

      return {
        scrolled: list.scrollTop,
        // It has to be scrollable for any of this to be a claim about anything.
        overflows: list.scrollHeight > list.clientHeight,
        // A row that begins above the bottom edge and ends below it is a row the
        // operator sees half of.
        sliced: rows.filter((row) => {
          const box = row.getBoundingClientRect()

          return box.top < edge.bottom && box.bottom > edge.bottom
        }).length,
        whole: rows.filter((row) => row.getBoundingClientRect().bottom <= edge.bottom + 1).length,
      }
    })

  expect(shape.overflows, 'there is more below than fits').toBe(true)
  expect(shape.scrolled, 'and it opens at the top of it').toBe(0)
  expect(shape.sliced, 'with nothing cut in half at the bottom edge').toBe(0)
  // Seven, because that is what the dialog asks for. Asserted as a number
  // rather than as "some": a cap that quietly became six rows is the same class
  // of regression as one that slices, and it would pass everything above.
  expect(shape.whole, 'and seven whole rows on screen').toBe(7)

  await box.getByRole('button', { name: 'Cancel' }).click()
})

test('opens with the keyboard in the filter, and Tab reaches the list from there', async ({
  page,
}) => {
  await page.goto(APP)
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  const box = page.getByRole('dialog', { name: 'New topic' })
  const project = box.getByRole('radiogroup', { name: 'Project' })

  // Picking a project out of seventy is typing, so the keyboard starts where
  // the typing goes. Nothing else in the dialog wants it first — and this is
  // the ordinary thing a dialog does with its first control, not a special
  // case: it needed saying in code only because the list is not on the screen
  // yet when the dialog opens, so there is nothing there to focus.
  await expect(box.getByLabel('Filter Project')).toBeFocused()

  // Then Tab, which is how a keyboard moves between controls anywhere. A radio
  // group is one stop, and the stop is whichever row is chosen.
  const first = project.getByRole('radio').first()
  await expect(first).toBeChecked()
  await page.keyboard.press('Tab')
  await expect(first).toBeFocused()

  // And inside the group the arrows move the choice, which is what a radio
  // group is and what the library already does. Asserted here anyway, because
  // it is the half of the path this dialog's own filter could break.
  await page.keyboard.press('ArrowDown')
  await expect(first).not.toBeChecked()
  await expect(project.locator('[role="radio"][aria-checked="true"]')).toHaveCount(1)
  await expect(project.locator('[role="radio"][aria-checked="true"]')).toBeInViewport()

  // And Enter starts nothing — not from the list, and not from the filter. It
  // is tempting to make a filter submit, because it looks like a search box and
  // search boxes submit; the thing it would submit clones a repository onto a
  // machine and starts preparing it, skipping the questions beside the list.
  // Enter belongs to the button that says what it does and to nothing else, so
  // the dialog is still standing after both.
  await page.keyboard.press('Enter')
  await expect(box).toBeVisible()
  await box.getByLabel('Filter Project').press('Enter')
  await expect(box).toBeVisible()

  await box.getByRole('button', { name: 'Cancel' }).click()
})

test('Tab reaches the chosen project when the catalog answers after the dialog opens', async ({
  page,
}) => {
  let release = () => {}
  const held = new Promise<void>((resolve) => {
    release = resolve
  })
  await page.route(/\/api\/repositories(\?|$)/, async (route) => {
    await held
    await route.continue()
  })
  await page.goto(APP)
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  const box = page.getByRole('dialog', { name: 'New topic' })
  await expect(box.getByText('Loading projects…')).toBeVisible()
  release()

  await expect(box.getByLabel('Filter Project')).toBeFocused()
  const first = box.getByRole('radiogroup', { name: 'Project' }).getByRole('radio').first()
  await expect(first).toBeChecked()
  await page.keyboard.press('Tab')
  await expect(first).toBeFocused()
})

/**
 * A project name is one nowrap line, so a row allowed to be as wide as it is
 * grew the list past its pane — and the pane draws a vertical bar and no
 * horizontal one, so the name ran off the edge where nothing could scroll it
 * back. The row is held to the width it is handed and the name ellipsizes.
 */
test('ellipsizes a long project name rather than scroll the list sideways', async ({ page }) => {
  const long = 'acme/a-really-quite-extraordinarily-long-repository-name-that-keeps-going'

  // The fixture catalog is short enough that every name fits. This account has
  // one repository whose name does not.
  await page.route('**/api/repositories', async (route) =>
    route.fulfill({
      json: {
        state: 'ready',
        errors: [],
        repositories: [
          ...REPOSITORIES.map((repository, index) => ({
            projectId: 10001 + index,
            upstreamId: repository.id,
            namespace: repository.full_name,
            provider: 'github',
            instance: 'https://github.com',
            source: null,
            defaultBranch: 'main',
            webUrl: `https://github.com/${repository.full_name}`,
            description: repository.description,
            activityAt: repository.pushed_at,
            private: repository.private,
          })),
          {
            projectId: 3001,
            upstreamId: 501,
            namespace: long,
            provider: 'github',
            instance: 'https://github.com',
            source: null,
            defaultBranch: 'main',
            webUrl: `https://github.com/${long}`,
            description: '',
            activityAt: '2026-01-01T00:00:00Z',
            private: false,
          },
        ],
      },
    }),
  )

  await page.goto(APP)
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  const box = page.getByRole('dialog', { name: 'New topic' })
  const project = box.getByRole('radiogroup', { name: 'Project' })

  // The list is folded, so the long name is only on screen once it is asked
  // for — which is where the sideways scroll was seen.
  const more = box.getByRole('button', { name: /Show more/ })
  await expect(more).toBeVisible()
  await more.click()

  const row = project.getByRole('radio', { name: long })
  await expect(row).toBeVisible()

  const shape = await row.evaluate((element, name) => {
    const label = [...element.querySelectorAll('span.truncate')].find(
      (span) => span.textContent === name,
    )
    const scroller = element.closest('.scroller')
    if (!(label instanceof HTMLElement) || !(scroller instanceof HTMLElement)) return null

    const edge = scroller.getBoundingClientRect()

    return {
      // Wider than what it was given, so it is drawn cut and ends in an ellipsis.
      clipped: label.scrollWidth > label.clientWidth,
      ellipsis: getComputedStyle(label).textOverflow,
      // The whole of it a scroll area that draws no sideways bar could hide.
      sideways: scroller.scrollWidth - scroller.clientWidth,
      withinPane: element.getBoundingClientRect().right <= edge.right + 1,
    }
  }, long)

  if (shape === null) throw new Error('the long project row is not on the screen')
  expect(shape.clipped, 'the name is too long for its row, so it is cut').toBe(true)
  expect(shape.ellipsis, 'and the cut ends in an ellipsis rather than at the edge').toBe('ellipsis')
  expect(shape.sideways, 'the list has nothing to scroll sideways to').toBe(0)
  expect(shape.withinPane, 'and the row stays inside the pane').toBe(true)

  await box.getByRole('button', { name: 'Cancel' }).click()
})
