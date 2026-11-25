import { capableNodes } from './lifecycle.ts'
import { NODE } from './setup.ts'
import { expect, type Page, browserTest as test } from './test.ts'
import { chooseProject } from './topics.ts'

/**
 * A topic's preparation runs in the background, and the topic reports it.
 *
 * A create hands the topic over the moment the hub accepts it: the
 * dialog closes, the new topic is selected, and its steps, its output and its
 * failure are the middle of the screen for as long as the node takes. Nothing
 * is sealed — another topic can be selected and another one created while it
 * runs — and there is no cancel, because there is nothing to leave.
 *
 * This fixture's node has no fork runtime or KVM, so it cannot prepare a real
 * topic. Topic creation still goes to the real hub; the lifecycle the screens read — the overview's
 * summary and the record the inline view polls — is scripted at the Hub seam.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

const topics = (page: Page) => page.getByRole('navigation', { name: 'Topics' })

const PROBE = '**/api/nodes/*/sandbox-probes'
// These preparation fixtures do not discover registry dependencies. Empty
// integration/host lists therefore carry registryDiscovery: null.

/** The project this file names, chosen rather than assumed. */
const REPO = 'acme/payments-api'

/** The image picker's floor, `min-w-[min(100%,12rem)]` at the browser's 16px. */
const PICKER_FLOOR = 192

/** Under Tailwind's `md` (768px), which is where the dialog's two columns end. */
const ONE_COLUMN = 760

/**
 * Opens the New topic dialog on the project this file names, ready to submit.
 *
 * Chosen out loud: the topic below is named after its directory, which comes
 * from the project — so leaving it to whatever the ranking puts first would
 * make this file a bet on the ranking.
 *
 * The node's capability and the probe are scripted, because this fixture's
 * node cannot really run a sandbox.
 */
async function openDialog(page: Page) {
  await capableNodes(page)
  await page.route(PROBE, (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        capable: true,
        eligible: true,
        dir: '/srv/anywhere',
        integrations: { profiles: {}, registries: [], secrets: [] },
        registryHosts: [],
        registryDiscovery: null,
      }),
    }),
  )
  await page.goto(APP)
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  const box = page.getByRole('dialog', { name: 'New topic' })
  await expect(box.getByRole('radio', { name: NODE })).toBeChecked()
  await chooseProject(box, REPO)

  return box
}

test('a definite topic create refusal releases the modal without an ambiguity retry', async ({
  page,
}) => {
  await page.route('**/api/topics', async (route) => {
    if (route.request().method() !== 'POST') {
      await route.continue()
      return
    }
    await route.fulfill({
      status: 400,
      contentType: 'application/json',
      body: JSON.stringify({ error: 'the topic request was definitely refused' }),
    })
  })

  const box = await openDialog(page)
  await box.getByRole('button', { name: 'Create', exact: true }).click()

  await expect(box.getByRole('alert')).toContainText('definitely refused')
  await expect(box.getByRole('button', { name: 'Cancel' })).toBeEnabled()
  await expect(box.getByRole('button', { name: 'Retry', exact: true })).toHaveCount(0)
})

// The versions come from the fleet's own registry through the real hub route,
// not from a scripted answer: `setup.ts` serves 2.0.0 and 2.1.0, with `latest`
// on 2.1.0's digest, which is what makes 2.1.0 the current one.
test('offers the image versions for a topic', async ({ page }) => {
  const box = await openDialog(page)
  const picker = box.getByRole('combobox', { name: 'Image' })
  // Contains rather than equals: the kit's trigger draws its own caret.
  await expect(picker).toContainText('Current (2.1.0)')

  // Measured, not asserted on a class: a list narrower than the control it
  // belongs to reads as a different control, and only a laid-out browser can
  // say whether it is.
  //
  // Under the dialog's `md:grid-cols-2`, so it lays out in one column and the
  // field is the width of the whole dialog. This is the layout that
  // discriminates: the picker is half its field with a 12rem floor under it,
  // and at two columns that floor *is* the trigger's width, which any fixed
  // 12rem list matches by accident.
  await page.setViewportSize({ width: ONE_COLUMN, height: 900 })
  await picker.click()
  // The popup rather than the listbox inside it: the list is inset by the
  // popup's own padding and border, and what has to line up with the trigger
  // is the box the operator sees.
  const popup = page.getByRole('listbox').locator('xpath=..')
  await expect(popup).toBeVisible()
  const under = await picker.boundingBox()
  const over = await popup.boundingBox()
  if (!under || !over) throw new Error('nothing to measure')
  // The precondition, not an outcome: a trigger sitting on its own floor would
  // pass the width assertion below against a list that never reads the anchor.
  expect(under.width).toBeGreaterThan(PICKER_FLOOR)
  expect(over.width).toBeGreaterThanOrEqual(under.width)

  // A press on the scrim closes the open list alone, never New topic under it.
  await page.mouse.click(5, 5)
  await expect(page.getByRole('listbox')).toHaveCount(0)
  await expect(box).toBeVisible()

  await picker.click()
  await page.getByRole('option', { name: '2.0.0', exact: true }).click()
  await expect(picker).toContainText('2.0.0')

  // With the list closed again, Escape closes New topic: the select holds the
  // dialog only while its list is open, though Base UI keeps it mounted.
  await page.keyboard.press('Escape')
  await expect(box).toHaveCount(0)
})
