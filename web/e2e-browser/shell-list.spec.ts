import { expect, type Page, browserTest as test } from './test.ts'

/**
 * The terminal shell list under Settings: reordered by drag and by keyboard,
 * switched, written to the real hub as each change is made and read back in
 * that order.
 *
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''
const HUB = process.env.DISTRIBUTED_BROWSER_HUB ?? ''

const settings = (page: Page) => page.getByRole('button', { name: 'Settings', exact: true })
const list = (page: Page) =>
  page.getByRole('grid', { name: 'Terminal shells, in the order they are tried' })
// Reads whatever rows the grid holds on that tick — evaluateAll never waits
// — so every order assertion on it polls until the grid has settled.
const rowNames = (page: Page) =>
  list(page)
    .getByRole('row')
    .evaluateAll((rows) => rows.map((row) => row.getAttribute('data-shell') ?? ''))

// The run seeds the list with /bin/sh first for every other spec's terminal;
// whatever this one does to it is put back, pass or fail.
let seeded: { entries: { kind: string; enabled: boolean }[] }
test.beforeEach(async ({ request }) => {
  seeded = (await (await request.get(`${HUB}/api/settings`)).json()).launch.shells
})
test.afterEach(async ({ request }) => {
  const restored = await request.put(`${HUB}/api/settings/shells`, { data: seeded })
  expect(restored.ok()).toBe(true)
})

test('reorders the shells by drag and keyboard, switches one, and the hub keeps the order', async ({
  page,
  request,
}) => {
  await page.goto(APP)
  await settings(page).click()
  await expect(list(page)).toBeVisible()
  await expect.poll(() => rowNames(page)).toEqual(['custom', 'fish', 'zsh', 'bash', 'nu'])

  // Every draggable row wears its grip, and the row is what carries the
  // cursor: React Aria leaves the handle to the keyboard and drags the row.
  const fish = list(page).getByRole('row', { name: 'fish' })
  const grip = fish.getByRole('button', { name: /Drag/ })
  await expect(grip).toBeVisible()
  await expect(grip).toHaveCSS('opacity', '1')
  // Opacity alone would hold for a grip drawn at no size or in no colour, and
  // the point is that the operator sees something: it has a box and ink.
  expect((await grip.boundingBox())?.width ?? 0).toBeGreaterThan(0)
  await expect(grip).not.toHaveCSS('color', 'rgba(0, 0, 0, 0)')
  await expect(fish).toHaveCSS('cursor', 'grab')

  // A pointer drags the row: bash above Custom.
  const bash = list(page).getByRole('row', { name: 'bash' })
  await bash.dragTo(list(page).getByRole('row', { name: 'Custom' }))
  await expect.poll(() => rowNames(page)).toEqual(['bash', 'custom', 'fish', 'zsh', 'nu'])

  // The keyboard takes the handle: nu, last, lifted and moved up. Where
  // exactly one arrow lands is React Aria's, so what is asserted is the
  // effect — nu is earlier than it was — and the order read back after it.
  const handle = list(page).getByRole('row', { name: 'nu' }).getByRole('button', { name: /Drag/ })
  await handle.focus()
  await page.keyboard.press('Enter')
  // Keyboard drag starts asynchronously; the drop indicator, not the source
  // handle, must own focus before navigation and commit are delivered.
  await expect(
    list(page).locator('.react-aria-DropIndicator[data-drop-target]').getByRole('button'),
  ).toBeFocused()
  await page.keyboard.press('ArrowUp')
  await page.keyboard.press('Enter')
  // The row count is five before and after the drop, so only the order says
  // the commit has landed.
  await expect.poll(async () => (await rowNames(page)).slice(0, 4)).toContain('nu')
  const order = await rowNames(page)
  expect(order).toHaveLength(5)

  await page.getByRole('switch', { name: 'nu is tried' }).click()
  await expect(page.getByRole('switch', { name: 'sh is tried', exact: true })).toBeDisabled()

  // Every change was written as it was made: what the hub holds is the order
  // shown, sh last, without anything being pressed.
  const seededEnabled = new Map(seeded.entries.map((entry) => [entry.kind, entry.enabled]))
  const expected = {
    entries: [
      ...order.map((kind) =>
        kind === 'custom'
          ? { kind, enabled: true, paths: ['/bin/sh'], args: ['-l'] }
          : { kind, enabled: kind === 'nu' ? true : (seededEnabled.get(kind) ?? false) },
      ),
      { kind: 'sh', enabled: true },
    ],
  }
  await expect
    .poll(async () => (await (await request.get(`${HUB}/api/settings`)).json()).launch.shells)
    .toEqual(expected)

  await page.reload()
  await settings(page).click()
  await expect.poll(() => rowNames(page)).toEqual(order)
})
