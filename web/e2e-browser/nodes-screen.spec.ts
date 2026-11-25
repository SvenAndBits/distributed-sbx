import { onTheClipboard } from './clipboard.ts'
import { NODE, NODE_WITH_NOWHERE_TO_WORK } from './setup.ts'
import {
  type APIRequestContext,
  expect,
  type Locator,
  type Page,
  browserTest as test,
} from './test.ts'

/**
 * The screen an operator opens when a machine is behaving oddly, and the dialog
 * on it for adding one.
 *
 * Nothing on it folds. Every card is open: the facts down the left, what is
 * checked out on the machine down the right, probe on the header — it asks the
 * daemon a question the connected badge cannot answer — and the destructive
 * one, forget, in the `⋯` menu behind a question, so that a misclick on the
 * list cannot reach it.
 *
 * The dialog issues its token on open, and a fresh one on every open: the hub
 * says a token once, so "shown once" has to mean this dialog, this time.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

/** The daemon behind it, asked what it believes so the page can be held to it. */
const HUB = process.env.DISTRIBUTED_BROWSER_HUB ?? ''
const BEARER = process.env.DISTRIBUTED_BROWSER_TOKEN ?? ''

/** Where the node under test keeps checkouts, which the row reports. */
const PROJECT_DIR = process.env.DISTRIBUTED_BROWSER_PROJECT_DIR ?? ''

/** The path that is a file, which one machine in this fleet was told to work in. */
const NOWHERE = process.env.DISTRIBUTED_BROWSER_NOWHERE ?? ''

/** The fleet, which is a screen across the top rather than something opened. */
async function openNodes(page: Page): Promise<void> {
  await page
    .getByRole('navigation', { name: 'Screens' })
    .getByRole('button', { name: 'Nodes' })
    .click()
}

/** The dialog behind Add node, so nothing matches the screen it is over. */
async function openAddNode(page: Page): Promise<Locator> {
  await page.getByRole('button', { name: 'Add node' }).click()
  const box = page.getByRole('dialog', { name: 'Add a node' })
  await expect(box).toBeVisible()

  return box
}

/** One machine's card, which is open from the moment the screen is. */
function card(page: Page, name: string): Locator {
  return page.getByRole('listitem').filter({ hasText: name })
}

/** The card's `⋯`, opened, so an item can be picked off it. */
async function actions(page: Page, name: string): Promise<Locator> {
  await card(page, name)
    .getByRole('button', { name: `More actions for ${name}` })
    .click()

  return page.getByRole('menu')
}

test('lays the facts out with nothing folded, probes, and says what came back', async ({
  page,
  request,
}) => {
  // An explicit format, so the size below does not depend on the browser's locale.
  await page.addInitScript(() => {
    localStorage.setItem(
      'distributed.formats',
      JSON.stringify({ date: 'iso', time: 'h24', number: 'comma-dot' }),
    )
  })
  await page.goto(APP)
  await openNodes(page)

  const node = card(page, NODE)
  await expect(node.getByText('online')).toBeVisible()

  // The card is the open state rather than a disclosure that happens to start
  // open: the one thing on it with a folded state is its `⋯`, and probe — which
  // used to exist only inside the fold — is on it already. Nothing below this
  // line clicks to reveal anything.
  await expect(node.getByRole('button', { expanded: false })).toHaveCount(1)
  await expect(node.getByRole('button', { expanded: false })).toHaveAccessibleName(
    `More actions for ${NODE}`,
  )
  await expect(node.getByRole('button', { name: 'probe' })).toBeVisible()

  // Which build this machine runs — a fact the old rail's Node tab carried,
  // held to what the hub actually reports rather than to a string this suite
  // happens to know.
  const reported = await nodeNamed(request, NODE)
  // Asserted non-empty first, or getByText('') would find the row whatever it
  // says and the line below would test nothing.
  expect(reported.version).not.toBe('')
  await expect(node.getByText(reported.version)).toBeVisible()
  await expect(node.getByText('providers', { exact: true })).toHaveCount(0)

  // Where work goes on this machine, and whether it can fetch a project it has
  // not got — the two facts that decide whether a project-backed topic can be
  // started here at all.
  await expect(node.getByText(`→ ${PROJECT_DIR}`)).toBeVisible()
  await expect(node.getByText('gh ✓')).toBeVisible()

  // What the machine says about itself, which the hub asks for rather than
  // remembers: how much room is left where it puts its work. A node that does
  // not answer is a node that did not answer.
  await expect(node.getByText(/^\d{1,3}(,\d{3})*(\.\d)?(B|KiB|MiB|GiB|TiB)$/)).toBeVisible()

  await node.getByRole('button', { name: 'probe' }).click()

  // A time: the daemon was asked and answered.
  await expect(node.getByText(/^answered in \d+ms$/)).toBeVisible()
})

test('copies the node id nobody can see, off the menu', async ({ page, request }) => {
  await page.goto(APP)
  await openNodes(page)

  // The id is a hash and is on neither face of the card. The menu is the only
  // place it exists at all, which is the whole reason the item is there.
  await expect(card(page, NODE).getByText(/^nod_/)).toHaveCount(0)

  // A sentinel first, so a read that found a previous attempt's clipboard
  // cannot pass for this copy having happened.
  await page.evaluate(() => navigator.clipboard.writeText('nothing was copied yet'))
  expect(await onTheClipboard(page)).toBe('nothing was copied yet')

  const menu = await actions(page, NODE)
  await menu.getByRole('menuitem', { name: 'Copy node id' }).click()

  const found = await nodeNamed(request, NODE)
  expect(found.id).toMatch(/^nod_/)
  await expect.poll(() => onTheClipboard(page)).toBe(found.id)
})

test('asks before forgetting, and keeps the machine when the answer is no', async ({ page }) => {
  await page.goto(APP)
  await openNodes(page)

  const menu = await actions(page, NODE)
  await menu.getByRole('menuitem', { name: 'Forget…' }).click()

  // What forgetting costs, said in the dialog rather than in a line beside a
  // button: the credential goes with it and the machine enrolls again to come
  // back.
  const box = page.getByRole('alertdialog', { name: 'Forget this node?' })
  await expect(box).toBeVisible()
  await expect(box.getByText(/revokes this machine's credential/)).toBeVisible()

  // An alert dialog, so a press outside — which is how somebody dismisses a
  // question they had not read — leaves it standing.
  await page.mouse.click(5, 5)
  await expect(box).toBeVisible()

  await box.getByRole('button', { name: 'Keep it' }).click()
  await expect(box).toHaveCount(0)
  await expect(card(page, NODE)).toBeVisible()
})

test('forgets through the hub once, and the fleet it re-reads has lost the node', async ({
  page,
  request,
}) => {
  const { id } = await nodeNamed(request, NODE)

  // The two routes in this file that are stubbed, and they are stubbed because
  // the fleet is shared and cumulative: three nodes are enrolled once for the
  // whole run, so a forget that really landed would take a machine away from
  // every spec after this one. What is under test is the screen — that
  // confirming is what sends the DELETE, that it sends exactly one, and that it
  // reads the fleet again and draws what came back — and the hub's own deletion
  // is `hubd`'s test.
  let forgotten = false
  const forgets: string[] = []
  await page.route('**/api/nodes', async (route) => {
    if (route.request().method() !== 'GET' || !forgotten) return route.fallback()

    const answer = await route.fetch()
    const fleet = (await answer.json()) as { id: string }[]

    return route.fulfill({ response: answer, json: fleet.filter((node) => node.id !== id) })
  })
  await page.route(`**/api/nodes/${id}`, async (route) => {
    if (route.request().method() !== 'DELETE') return route.fallback()
    forgets.push(route.request().url())
    forgotten = true

    return route.fulfill({ status: 204, body: '' })
  })

  await page.goto(APP)
  await openNodes(page)
  await expect(card(page, NODE)).toBeVisible()

  const menu = await actions(page, NODE)
  await menu.getByRole('menuitem', { name: 'Forget…' }).click()
  const box = page.getByRole('alertdialog', { name: 'Forget this node?' })
  await expect(box).toBeVisible()

  // Opening the question does not answer it: nothing has been sent while the
  // dialog is standing there.
  expect(forgets).toEqual([])

  await box.getByRole('button', { name: 'Forget' }).click()
  await expect.poll(() => forgets.length).toBe(1)
  await expect(box).toHaveCount(0)

  // The card goes because the screen asked the hub what the fleet is now, not
  // because the clock came round: `POLL` in `hub-screen.tsx` is 2000ms and
  // schedules the next round only when the last one has finished, so a card
  // that is gone inside 1200ms is one the forget went and looked for.
  await expect(card(page, NODE)).toHaveCount(0, { timeout: 1200 })

  // Exactly one, after all of that: a confirmed question is one request, not
  // one per render of the card behind it.
  expect(forgets.length).toBe(1)
})

test('says a machine cannot work where it was told to, before any click', async ({ page }) => {
  await page.goto(APP)
  await openNodes(page)

  const node = page.getByRole('listitem').filter({ hasText: NODE_WITH_NOWHERE_TO_WORK })

  // Online, tunnelled, idle — and unable to do the one thing it is for,
  // because the path it was given to keep projects in is a file. Everything
  // that judges a machine by whether it answers calls this one healthy.
  await expect(node.getByText('online')).toBeVisible()

  // So the card says what is wrong up on the header, in the daemon's own words
  // and about that machine's own directory — rather than among the facts, or
  // as a failed clone after somebody starts a topic there. Named exactly: an
  // alternation that would also accept some other complaint is a test that
  // passes when the wrong thing goes wrong.
  await expect(node.getByText(`${NOWHERE} cannot be created`)).toBeVisible()

  // And it claims no room. Asking the filesystem about that path answers about
  // the disk the file is on, which would be a large number about somewhere
  // nothing can be written.
  await expect(node.getByText(/free/)).toHaveCount(0)
})

test('issues a token on open, a fresh one per open, and copies both lines', async ({ page }) => {
  await page.goto(APP)
  await openNodes(page)

  // The fleet stays where it was: the dialog opens over the list rather than
  // navigating away from it.
  const list = page.getByRole('listitem').filter({ hasText: NODE })
  await expect(list).toBeVisible()

  const box = await openAddNode(page)

  // No confirming press: opening the dialog was the request, and the line to
  // paste is the first thing it shows. The button that used to stand between
  // them is gone.
  await expect(box.getByRole('button', { name: 'Issue token' })).toHaveCount(0)
  const line = box.getByText(/distributed-node enroll /)
  await expect(line).toBeVisible()
  await expect(box.getByText(/^Expires at /)).toBeVisible()
  await expect(box).not.toContainText('shown once')
  await expect(box).not.toContainText('good for')
  await expect(box).not.toContainText('discards it')

  // Read once, so what follows is an assertion about the same token rather
  // than about there being a token. Both dashes, deliberately: `-enroll-token`
  // matches the double-dash spelling as well, so the looser pattern would keep
  // passing if this line ever went back to single-dash flags that no binary
  // accepts any more.
  const issued = (await line.textContent()) ?? ''
  expect(issued).toMatch(/--enroll-token enr_/)
  expect(issued).toMatch(/--hub \S/)
  // And nothing about where that machine keeps its projects, which this hub
  // has never seen and is told at enrollment.
  expect(issued).not.toContain('--project-dir')

  // The copy buttons put exactly what is on screen onto the clipboard: the
  // whole command beside the command, the bare token beside the token.
  await box.getByRole('button', { name: 'Copy command' }).click()
  await expect.poll(() => onTheClipboard(page)).toBe(issued)
  await box.getByRole('button', { name: 'Copy token' }).click()
  const token = issued.replace(/^.*--enroll-token /, '')
  expect(token).toMatch(/^enr_/)
  await expect.poll(() => onTheClipboard(page)).toBe(token)

  // Closing discards the token, and reopening asks for a new one — which is
  // what makes "shown once" the truth. The old dialog kept one token across
  // any number of opens.
  await page.keyboard.press('Escape')
  await expect(box).toHaveCount(0)
  await expect(list).toBeVisible()

  const again = await openAddNode(page)
  const second = again.getByText(/distributed-node enroll /)
  await expect(second).toBeVisible()
  await expect(second).not.toHaveText(issued)

  // And the next machine is a press rather than a reopen: Add another replaces
  // what is on screen with a third token.
  const before = (await second.textContent()) ?? ''
  expect(before).toMatch(/--enroll-token enr_/)
  await again.getByRole('button', { name: 'Add another' }).click()
  await expect(again.getByText(/distributed-node enroll /)).not.toHaveText(before)
})

test('puts the keyboard on Done, and back where the dialog was opened from', async ({ page }) => {
  await page.goto(APP)
  await openNodes(page)

  // Done from the moment the dialog opens, and still Done when the token
  // arrives — which is what there is to do once the line has been pasted. The
  // dialog used to put the keyboard on the panel, which is nowhere, and move it
  // here itself; now the first thing that can be tabbed to is where the
  // keyboard starts, and while the token is being issued that is this button.
  const box = await openAddNode(page)
  await expect(box.getByText(/distributed-node enroll /)).toBeVisible()
  await expect(box.getByRole('button', { name: 'Done' })).toBeFocused()

  // The button that opened it, rather than the top of the document — which is
  // where a browser puts the keyboard when the thing that had it goes away,
  // and is a whole screen of tabbing from the row somebody was working on.
  await page.keyboard.press('Escape')
  await expect(box).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Add node' })).toBeFocused()
})

test('fits a phone, dialog and all', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 760 })
  await page.goto(APP)
  await openNodes(page)

  const box = await openAddNode(page)

  // Straight at the step that has the long strings in it: a token nobody chose
  // the length of, and a command with that token in it.
  await expect(box.getByText(/distributed-node enroll /)).toBeVisible()

  // Asked of the overlay rather than of the dialog or the document: the overlay
  // is what scrolls sideways when the panel does not fit, and that scrolling is
  // what a page-level assertion never sees.
  expect(await sideways(box)).toEqual(0)

  // And nothing inside it hangs off the end either — asked of everything in
  // there rather than of the panel, whose body scrolls on both axes and would
  // absorb the answer.
  expect(await widest(box)).toBeLessThanOrEqual(0)
})

/**
 * How far the overlay a dialog sits in scrolls sideways.
 *
 * The overlay rather than the panel, because the panel cannot answer: it is a
 * flex item that shrinks to what it is given, so a dialog too wide for a phone
 * shows up as its container overflowing, not as the dialog measuring wide. And
 * the overlay is `fixed`, so the document never scrolls however badly this goes.
 */
async function sideways(box: Locator): Promise<number> {
  return box.evaluate((panel) => {
    const overlay = panel.parentElement

    if (overlay === null) throw new Error('the dialog is not in an overlay')

    return Math.max(0, overlay.scrollWidth - overlay.clientWidth)
  })
}

/**
 * How far the worst offender inside a dialog hangs off its own end.
 *
 * Every element rather than the panel, because a scroller absorbs what its
 * children overflow by: the dialog's body is `overflow-y-auto`, which is
 * `overflow-x: auto` as far as a browser is concerned, so a paragraph running
 * off the side of it never reaches the panel's `scrollWidth`.
 */
async function widest(box: Locator): Promise<number> {
  return box.evaluate((panel) =>
    [panel, ...panel.querySelectorAll('*')].reduce(
      (worst, node) => Math.max(worst, node.scrollWidth - node.clientWidth),
      0,
    ),
  )
}

/** What the hub says about one node, by the name the row shows. */
async function nodeNamed(
  request: APIRequestContext,
  name: string,
): Promise<{ id: string; version: string }> {
  const answer = await request.get(`${HUB}/api/nodes`, {
    headers: { Authorization: `Bearer ${BEARER}` },
  })
  expect(answer.ok()).toBe(true)

  const nodes = (await answer.json()) as {
    id: string
    name: string
    version: string
  }[]
  const node = nodes.find((candidate) => candidate.name === name)
  if (node === undefined) throw new Error(`no node called ${name}`)

  return node
}
