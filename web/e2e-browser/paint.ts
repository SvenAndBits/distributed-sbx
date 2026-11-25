import { expect, type Locator, type Page } from '@playwright/test'

/**
 * Waits for the page to have drawn whatever just happened to it.
 *
 * Playwright's input calls resolve when the event was dispatched, not when the
 * page has finished reacting to it, so the next command can land in the same
 * millisecond as the last one. Two things in this suite were reading a page
 * mid-render because of it: a press on a React Flow port, which the canvas then
 * declined to start a connection from, and a terminal measured against the well
 * it replaces.
 *
 * Two frames rather than one: the first is the render that was scheduled, the
 * second is the one where what it changed can be read back. This is a wait for
 * the page, not for the clock — under Chromium both frames had gone by before
 * the next command arrived, which is why neither was visible until the suite
 * ran in a software-rendered engine.
 */
export async function drawn(page: Page): Promise<void> {
  await page.evaluate(
    () =>
      new Promise<void>((resolve) => {
        requestAnimationFrame(() => requestAnimationFrame(() => resolve()))
      }),
  )
}

/**
 * Asserts that a `Scrolled` list scrolls only inside its own viewport.
 *
 * A row's absolutely positioned descendant, such as an `sr-only` label, is
 * clipped by the list's viewport only when its containing block is inside that
 * viewport. Otherwise it overflows into the enclosing `main`, which a
 * `scrollIntoView` can then scroll, or, when nothing is positioned, into the
 * document, which draws a second window scrollbar.
 */
export async function scrollsOnlyInside(list: Locator): Promise<void> {
  const escaped = await list.locator('.scroller').evaluate((scroller) => {
    const positioned = [...scroller.querySelectorAll('*')].filter(
      (element) => getComputedStyle(element).position === 'absolute',
    )
    if (positioned.length === 0) throw new Error('the list has no absolutely positioned element')
    return positioned
      .filter((element) => {
        const parent = (element as HTMLElement).offsetParent
        return parent === null || !scroller.contains(parent)
      })
      .map((element) => element.outerHTML.slice(0, 80))
  })
  expect(escaped).toEqual([])
}
