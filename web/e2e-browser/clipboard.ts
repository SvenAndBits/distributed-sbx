import type { Page } from '@playwright/test'

/**
 * What the browser's clipboard holds, read by pasting it as an operator would.
 *
 * The field is made, focused, pasted into and taken away again, so the page is
 * left as it was found. It has to be focused first: the app forwards keys it
 * does not handle to the session, and a paste aimed at a terminal is a paste
 * this cannot read back.
 */
export async function onTheClipboard(page: Page): Promise<string> {
  await page.evaluate(() => {
    const box = document.createElement('textarea')
    box.id = 'what-the-clipboard-holds'
    // Off-screen rather than hidden: a field that is not rendered is a field
    // the browser will not paste into.
    box.style.position = 'fixed'
    box.style.left = '-1000px'
    box.style.top = '0'
    document.body.append(box)
    box.focus()
  })

  await page.keyboard.press('ControlOrMeta+V')

  return page.evaluate(async () => {
    const box = document.getElementById('what-the-clipboard-holds') as HTMLTextAreaElement
    // The paste lands on the event loop, not on the keypress.
    await new Promise((resolve) => requestAnimationFrame(resolve))
    const held = box.value
    box.remove()

    return held
  })
}
