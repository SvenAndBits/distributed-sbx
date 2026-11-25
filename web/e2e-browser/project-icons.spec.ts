import {
  attachAccount,
  countOf,
  explained,
  onTheWire,
  watchRequests,
  whatThePageSaid,
} from './explain.ts'
import { card, clearIcon, favorite, projectsTab, setFavorite, unfavorite } from './projects.ts'
import { REPOSITORIES } from './setup.ts'
import { expect, type Page, browserTest as test } from './test.ts'

/**
 * The one thing about a project the operator owns.
 *
 * Everything else on the Projects screen is GitHub's and read-only, so this is
 * the only editable field in the app that is not part of starting work. It is
 * worth a browser test because the whole path is browser machinery — a file
 * input, a `FileReader`, a data URI — and none of it exists anywhere a unit
 * test can reach.
 *
 * The run shares one hub, and the icon is kept there per repository — so the
 * icon and the star this project needs to have a card at all are both put back
 * after every test, whatever happened to it.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

/** The first repository the stub GitHub offers, which is the one to decorate. */
const REPO = REPOSITORIES[0]?.full_name ?? ''

/**
 * The star this repository is given so it has a card to press, and the icon put
 * on it, both taken off again whatever happened. The `unfavorite` and the
 * `Remove icon` at the end of a passing test are the screen agreeing; this is
 * the run getting its state back after one that stopped halfway.
 *
 * The icon matters as much as the star, because `Apply` is offered only while
 * the dialog holds something other than what the hub already keeps: a test that
 * stopped after uploading leaves an icon the next test then uploads again, and
 * the next test presses a button the app is right to leave disabled until its
 * test times out.
 */
test.afterEach(async ({ request }) => {
  await setFavorite(request, REPO, false)
  await clearIcon(request, REPO)
})

/** A one-pixel red png. The smallest thing that is honestly an image. */
const DOT = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
)

/** A red square as an svg — the hub takes vectors too, and this proves it. */
const SQUARE = Buffer.from(
  '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><rect width="1" height="1" fill="#c00"/></svg>',
)

const projects = projectsTab

/** The icon itself, which is the button that opens the dialog. */
const iconButton = (page: Page) => page.getByRole('button', { name: `Change the icon for ${REPO}` })

const dialog = (page: Page) => page.getByRole('dialog', { name: 'Project icon' })

/**
 * Watching the icon routes, so a failure below can say whether the hub was
 * asked and what it answered.
 *
 * The svg test once failed with "element(s) not found" after waiting for the
 * image it had just uploaded, and a locator can say nothing else. A list row
 * with no image in it, a Projects screen that never opened and an upload the
 * hub never received all read the same to it, and they are three different bugs.
 */
const watchIcons = (page: Page) =>
  watchRequests(page, (path) => path.startsWith('/api/project-icons'))

/**
 * What a failed assertion about an icon has to say for itself: whether the
 * hub was asked to change one and what it answered, and what the page was
 * showing when the assertion gave up.
 *
 * Two lines, because two lines is what somebody reading a red run at a
 * distance will actually read.
 */
async function whyNoIcon(page: Page, log: string[]): Promise<string> {
  const said = await whatThePageSaid(page)
  const row = card(page, REPO)
  // Whether the screen is even the one this test is about. A Projects screen
  // that never opened and a row with no icon on it are the same "element not
  // found" to a locator, and they are not the same bug. Each asked on its own,
  // so one that cannot be answered does not take the others with it.
  const rows = await countOf(row)
  const buttons = await countOf(iconButton(page))
  const images = await countOf(row.locator('img'))
  const dialogs = await countOf(dialog(page))

  await attachAccount(log, said, '/api/project-icons')

  return [
    `was the request issued and answered? ${onTheWire(log, ['PUT', 'DELETE'], '/api/project-icons')}`,
    // A count of -1 is this having been unable to ask, which the line above
    // will usually already have explained.
    `what did the page show? ${rows} card(s) for ${REPO}, ${buttons} icon button(s), ${images} image(s), ${dialogs} dialog(s), text: ${said.slice(0, 300)}`,
  ].join('\n')
}

test('keeps an icon changed while an older catalog refresh was in flight', async ({ page }) => {
  let reads = 0
  let markStaleRead: () => void = () => undefined
  const staleRead = new Promise<void>((resolve) => {
    markStaleRead = resolve
  })
  let releaseStaleRead: () => void = () => undefined
  const staleReadReleased = new Promise<void>((resolve) => {
    releaseStaleRead = resolve
  })
  let markStaleAnswer: () => void = () => undefined
  const staleAnswer = new Promise<void>((resolve) => {
    markStaleAnswer = resolve
  })

  await page.clock.install()
  await page.route('**/api/project-icons', async (route) => {
    if (route.request().method() !== 'GET') {
      await route.continue()

      return
    }

    reads += 1
    if (reads !== 2) {
      await route.continue()

      return
    }

    const response = await route.fetch()
    markStaleRead()
    await staleReadReleased
    await route.fulfill({ response })
    markStaleAnswer()
  })

  await page.goto(APP)
  await projects(page).click()
  await expect(page.getByRole('button', { name: /Other repositories/ })).toBeVisible()
  await favorite(page, REPO)

  await page.clock.fastForward(5 * 60 * 1_000)
  await staleRead
  // Only the refresh needs synthetic time. Dialog focus and transitions use
  // browser timers, while the stale HTTP response remains held independently.
  await page.clock.resume()

  await iconButton(page).click()
  await dialog(page)
    .getByLabel(`Icon for ${REPO}`)
    .setInputFiles({ name: 'dot.png', mimeType: 'image/png', buffer: DOT })
  // The dialog holds something other than what the hub keeps, which is the
  // whole of what `Apply` is offered for. See the same line in the test above.
  await expect(dialog(page).getByRole('button', { name: 'Apply' })).toBeEnabled()
  await dialog(page).getByRole('button', { name: 'Apply' }).click()

  const shown = card(page, REPO).locator('img')
  await expect(shown).toHaveAttribute('src', /^data:image\/png;base64,/)

  releaseStaleRead()
  await staleAnswer
  await expect(shown).toHaveAttribute('src', /^data:image\/png;base64,/)

  await iconButton(page).click()
  await dialog(page).getByRole('button', { name: 'Remove icon' }).click()
  await expect(dialog(page).locator('img')).toHaveCount(0)
  await dialog(page).getByRole('button', { name: 'Apply' }).click()
  await expect(shown).toHaveCount(0)
  await unfavorite(page, REPO)
})

test('takes an svg icon, whole way through', async ({ page }) => {
  // Watched from before the first navigation, so the list this screen reads on
  // the way in is in the log too.
  const log = watchIcons(page)

  await page.goto(APP)
  await projects(page).click()
  await favorite(page, REPO)

  // The precondition every test here is handed: no icon on this project. It is
  // the `afterEach` that owes it rather than whatever ran last, so this test
  // starts from it whether or not the test above finished.
  //
  // Not wrapped: nothing has been asked of the hub by this page yet, so the
  // wire line would read "no PUT/DELETE /api/project-icons was issued" every
  // time and mean nothing.
  const shown = card(page, REPO).locator('img')
  await expect(shown).toHaveCount(0)

  await iconButton(page).click()
  await dialog(page)
    .getByLabel(`Icon for ${REPO}`)
    .setInputFiles({ name: 'square.svg', mimeType: 'image/svg+xml', buffer: SQUARE })
  await expect(dialog(page).getByRole('button', { name: 'Apply' })).toBeEnabled()
  await dialog(page).getByRole('button', { name: 'Apply' }).click()

  // Kept by the hub as what it is — a vector, not something transcoded.
  await explained(
    () => expect(shown).toHaveAttribute('src', /^data:image\/svg\+xml;base64,/),
    () => whyNoIcon(page, log),
  )

  await iconButton(page).click()
  await dialog(page).getByRole('button', { name: 'Remove icon' }).click()
  await expect(dialog(page).locator('img')).toHaveCount(0)
  await dialog(page).getByRole('button', { name: 'Apply' }).click()
  await explained(
    () => expect(shown).toHaveCount(0),
    () => whyNoIcon(page, log),
  )
  await unfavorite(page, REPO)
})
