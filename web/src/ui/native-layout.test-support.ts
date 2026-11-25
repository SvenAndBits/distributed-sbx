import { vi } from 'vitest'

/** jsdom has no layout engine; the browser helper test separately exercises real geometry. */
export function nativeLayoutFixture() {
  let width = 500
  let height = 300
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(
    () => new DOMRect(0, 40, width, height),
  )
  vi.spyOn(HTMLElement.prototype, 'getClientRects').mockImplementation(function (
    this: HTMLElement,
  ) {
    const rect = this.getBoundingClientRect()
    const rects =
      this.isConnected &&
      rect.width > 0 &&
      rect.height > 0 &&
      getComputedStyle(this).display !== 'none'
        ? [rect]
        : []
    return Object.assign(rects, { item: (index: number) => rects[index] ?? null })
  })
  return {
    setSize: (nextWidth: number, nextHeight: number) => {
      width = nextWidth
      height = nextHeight
      document.body.dataset.nativeLayout = `${width}:${height}`
    },
  }
}
