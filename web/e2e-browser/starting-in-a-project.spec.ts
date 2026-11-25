import { capableNodes } from './lifecycle.ts'
import { favorite, projectsTab, unfavorite } from './projects.ts'
import { NODE, NODE_WITHOUT_CHECKOUT, REPOSITORIES } from './setup.ts'
import { expect, type Page, browserTest as test } from './test.ts'
import { chooseProject } from './topics.ts'

/**
 * A topic starts in a project, and the project answers the questions after it.
 *
 * The operator picks a repository; the node and the working directory are
 * already filled in when they get there. The directory is not merely typed for
 * them — the project is not on the node yet, so the hub has it checked out, and
 * a topic that starts at all is a topic whose directory was fetched.
 *
 * The node under test is given a fake `gh` (see `setup.ts`) which makes the
 * directory a real clone would have made. That is the whole of what a browser
 * can tell apart: the page never sees the checkout, only that work began.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

const topics = (page: Page) => page.getByRole('navigation', { name: 'Topics' })

test('shares one repository catalog across the screens that use it', async ({ page }) => {
  const requests: string[] = []
  page.on('request', (request) => {
    if (new URL(request.url()).pathname === '/api/repositories') requests.push(request.url())
  })

  await page.goto(APP)
  await page.getByRole('button', { name: 'Projects', exact: true }).click()
  await expect(page.getByRole('button', { name: /Other repositories/ })).toBeVisible()
  await page.getByRole('button', { name: 'Topics', exact: true }).click()
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  await expect(page.getByRole('dialog', { name: 'New topic' })).toBeVisible()

  expect(requests, 'one warm catalog serves Projects and New topic').toHaveLength(1)
})

test('retries a failed first catalog load', async ({ page }) => {
  let requests = 0
  await page.route('**/api/repositories', async (route) => {
    requests += 1
    if (requests === 1) {
      await route.fulfill({
        status: 502,
        contentType: 'application/json',
        body: '{"error":"down"}',
      })

      return
    }

    await route.continue()
  })

  await page.goto(APP)
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  const box = page.getByRole('dialog', { name: 'New topic' })
  await expect(box.getByRole('radio', { name: 'acme/payments-api' })).toBeVisible()
  expect(requests).toBe(2)
  await box.getByRole('button', { name: 'Cancel' }).click()
})

test('shows five projects until asked, while search reaches the whole catalog', async ({
  page,
}) => {
  await page.goto(APP)
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  const box = page.getByRole('dialog', { name: 'New topic' })
  const projects = box.getByRole('radiogroup', { name: 'Project' })

  // Five repositories plus the project-less escape hatch, which is not a
  // project and remains visible wherever the fold lands.
  await expect(projects.getByRole('radio')).toHaveCount(6)
  await expect(projects.getByRole('radio', { name: 'acme/website' })).toHaveCount(0)

  // Search ignores the fold. This repository is below the first five in the
  // ranking — nothing is starred and nothing is being worked on in it — but is
  // still one query away and can be selected there.
  await box.getByRole('searchbox', { name: 'Filter Project' }).fill('website')
  await expect(projects.getByRole('radio')).toHaveCount(1)
  await projects.getByRole('radio', { name: 'acme/website' }).check()
  await expect(projects.getByRole('radio', { name: 'acme/website' })).toBeChecked()

  await box.getByRole('searchbox', { name: 'Filter Project' }).fill('')
  const more = box.getByRole('button', { name: /Show more/ })
  await expect(more).toHaveAttribute('aria-expanded', 'false')
  await more.click()
  await expect(box.getByRole('button', { name: 'Show less' })).toHaveAttribute(
    'aria-expanded',
    'true',
  )
  await expect(projects.getByRole('radio')).toHaveCount(REPOSITORIES.length + 1)
  await box.getByRole('button', { name: 'Cancel' }).click()
})

/**
 * The favorite the New topic dialog opens on.
 *
 * `acme/website` is last alphabetically and nothing in the run works in it, so
 * it can only reach the top of the list by being starred — which is the whole
 * of what this asserts. Unstarred in a `finally`, because the run shares one
 * hub and every other spec's dialog would open on this one otherwise.
 */
test('opens on the starred project, whatever the rest of the account is doing', async ({
  page,
}) => {
  const starred = 'acme/website'

  await page.goto(APP)
  await projectsTab(page).click()
  await favorite(page, starred)

  try {
    await page.getByRole('button', { name: 'Topics', exact: true }).click()
    await topics(page).getByRole('button', { name: 'New topic' }).click()
    const box = page.getByRole('dialog', { name: 'New topic' })
    await expect(box.getByRole('radio', { name: starred, exact: true })).toBeChecked()
    await box.getByRole('button', { name: 'Cancel' }).click()
  } finally {
    await projectsTab(page).click()
    await unfavorite(page, starred)
  }
})

test('says a node cannot check a project out before anything is clicked', async ({ page }) => {
  await capableNodes(page)
  await page.goto(APP)
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  const box = page.getByRole('dialog', { name: 'New topic' })

  // Nothing has been started, nothing has failed: the second node has no way to
  // fetch a repository, and this is the hub saying so while it can still be
  // acted on — on the row, in two words. A warning rather than a refusal: the
  // checkout may already be there, and the probe is the authority on that.
  // Named for the reason rather than the symptom: a machine with no `gh` is
  // missing a program, and a machine with no project directory is configured
  // wrong. Only one of them is fixed by installing something.
  const other = box
    .getByRole('radiogroup', { name: 'Node' })
    .getByRole('radio', { name: NODE_WITHOUT_CHECKOUT })
  await expect(other).toBeEnabled()
  await expect(other).toContainText('no gh')

  // An ad-hoc topic needs no checkout and no probe, so the same row has
  // nothing to warn about and Create is there to press.
  await box.getByRole('radio', { name: 'No project' }).check()
  await expect(other).not.toContainText('no gh')
  await other.check()
  await expect(box.getByRole('button', { name: 'Create', exact: true })).toBeEnabled()

  await box.getByRole('button', { name: 'Cancel' }).click()
})

test('moves the project choice with the arrow keys, and paints the chosen row', async ({
  page,
}) => {
  await page.goto(APP)
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  const box = page.getByRole('dialog', { name: 'New topic' })
  const project = box.getByRole('radiogroup', { name: 'Project' })
  const firstName = await project
    .locator('[role="radio"][aria-checked="true"]')
    .getAttribute('aria-label')
  expect(firstName).not.toBeNull()
  const first = project.getByRole('radio', { name: String(firstName), exact: true })

  // The precondition, out loud: one ranked project is the answer until the
  // operator says otherwise.
  await expect(first).toBeChecked()

  // An arrow moves the choice, not only the focus — that is what a radio group
  // is. Asserted order-free: whichever row is next, it is checked now, and it
  // is the only one.
  await first.press('ArrowDown')
  await expect(first).not.toBeChecked()
  const chosen = project.locator('[role="radio"][aria-checked="true"]')
  await expect(chosen).toHaveCount(1)

  // And the choice can be seen, not only heard. The chosen row's look keys off
  // the same state the group announces; when these rows stopped being native
  // inputs, any styling still keyed on `:checked` would have died silently and
  // left every assertion above green. Compared against an unchosen row rather
  // than against a hex, so it holds in either theme.
  const painted = await chosen.evaluate((el) => {
    const style = getComputedStyle(el)
    return { fill: style.backgroundColor, edge: style.borderColor }
  })
  const plain = await first.evaluate((el) => {
    const style = getComputedStyle(el)
    return { fill: style.backgroundColor, edge: style.borderColor }
  })
  expect(painted.fill, 'the chosen row is filled in').not.toBe(plain.fill)
  expect(painted.edge, 'and its border says so too').not.toBe(plain.edge)

  await box.getByRole('button', { name: 'Cancel' }).click()
})

test('a checkout that fails says so in the dialog, and leaves no topic behind', async ({
  page,
}) => {
  // The probe that gates Create ensures the checkout, and this is what it
  // answers when the clone does not happen — the stage it stopped at and the
  // machine's own message, exactly as the node reports one. Scripted, because
  // the machine that really cannot fetch (no `gh`) is no longer offered for a
  // project at all; what is under test is what the dialog does with the
  // answer.
  const REASON = 'gh repo clone acme/ledger: GraphQL: Could not resolve to a Repository'
  await page.route('**/api/nodes/*/sandbox-probes', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ failure: { stage: 'checkout clone', error: REASON } }),
    }),
  )
  await capableNodes(page)

  await page.goto(APP)
  await topics(page).getByRole('button', { name: 'New topic' }).click()
  const box = page.getByRole('dialog', { name: 'New topic' })
  await chooseProject(box, 'acme/ledger')

  // In the dialog's one line for what stopped it, naming the machine and the
  // project — and behind the details, the node's own words. Create cannot be
  // pressed: a probe that could not answer is not a topic to make.
  await expect(box.getByRole('alert')).toHaveCount(1)
  await expect(box.getByRole('alert')).toContainText(`${NODE} could not clone acme/ledger`)
  await expect(box.getByRole('switch', { name: 'GCP auth integration' })).toHaveCount(0)
  const rechecked = page.waitForResponse((response) => response.url().endsWith('/sandbox-probes'))
  await box.getByRole('button', { name: 'Retry', exact: true }).click()
  await rechecked
  await expect(box.getByRole('alert')).toHaveCount(1)
  await box.getByRole('button', { name: 'Details on acme/ledger' }).click()
  await expect(page.getByText(REASON)).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(box).toBeVisible()
  await expect(box.getByRole('button', { name: 'Create', exact: true })).toBeDisabled()

  // And nothing was created. Counted in the DOM rather than on screen: the
  // list is behind the dialog, and closing it first would only add a click
  // that can race a re-render.
  await expect(topics(page).getByRole('button', { name: 'ledger' })).toHaveCount(0)
})
