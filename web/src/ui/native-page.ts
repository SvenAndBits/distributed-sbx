import type { DesktopBrowser } from '../api/desktop.ts'

// Base UI's public popup roles cover menus, context menus, selects, comboboxes,
// dialogs, popovers and tooltips. Retain exiting portals until their DOM is gone.
const overlays =
  '[role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"], [role="tooltip"], [data-native-overlay]'

type NativeView = NonNullable<Parameters<DesktopBrowser['show']>[0]>

/** One visible native child; DOM changes only cross IPC if visibility or bounds change. */
export function watchNativePage(
  element: HTMLElement,
  id: string,
  browser: DesktopBrowser,
  onTrouble: () => void,
  onShown?: () => void,
) {
  let frame = 0
  let disposed = false
  let previous = ''
  let current: NativeView | null = null
  let dragging = false
  let operation = 0
  let shown: boolean | undefined
  let snapshot: HTMLImageElement | undefined
  const unfreeze = () => {
    if (!snapshot) return
    URL.revokeObjectURL(snapshot.src)
    snapshot.remove()
    snapshot = undefined
  }
  // A hub overlay cannot paint over the native view. Before the view hides under one, copy its
  // pixels into an image at the same rectangle, so the overlay opens over the page, not a blank.
  const freeze = async (view: NativeView, dispatch: number) => {
    try {
      const png = await browser.capture(view.id)
      if (disposed || operation !== dispatch) return
      unfreeze()
      const image = document.createElement('img')
      image.alt = ''
      image.dataset.nativeSnapshot = view.id
      image.src = URL.createObjectURL(new Blob([png], { type: 'image/png' }))
      Object.assign(image.style, {
        position: 'fixed',
        left: `${view.bounds.x}px`,
        top: `${view.bounds.y}px`,
        width: `${view.bounds.width}px`,
        height: `${view.bounds.height}px`,
        pointerEvents: 'none',
      })
      element.append(image)
      snapshot = image
      // Decode before the hide so the first frame without the view already shows the image.
      await image.decode()
    } catch {
      // The image is an improvement, not a requirement: a capture that fails or arrives late
      // leaves the hide to proceed without it, and an image that cannot be decoded is removed.
      unfreeze()
    }
  }
  const update = () => {
    cancelAnimationFrame(frame)
    frame = 0
    if (disposed) return
    const rect = element.getBoundingClientRect()
    const covered = [...document.querySelectorAll<HTMLElement>(overlays)].some(
      (popup) =>
        popup.getClientRects().length > 0 && getComputedStyle(popup).visibility !== 'hidden',
    )
    const blocked = document.hidden || covered
    const left = Math.max(0, rect.left)
    const top = Math.max(0, rect.top)
    const right = Math.min(window.innerWidth, rect.right)
    const bottom = Math.min(window.innerHeight, rect.bottom)
    const view =
      blocked || !element.isConnected || right <= left || bottom <= top
        ? null
        : {
            id,
            bounds: { x: left, y: top, width: right - left, height: bottom - top },
          }
    const next = JSON.stringify(view)
    if (!view) shown = false
    if (next !== previous) {
      previous = next
      const dispatch = ++operation
      shown = false
      // Only a hide for an overlay needs the image; a hidden window has no one looking.
      const still =
        !view && covered && !document.hidden && current
          ? freeze(current, dispatch)
          : Promise.resolve()
      current = view
      void still
        .then(() => {
          // An overlay that closed during the capture has already dispatched its own show.
          if (disposed || operation !== dispatch) return
          return browser.show(view)
        })
        .then(() => {
          // The DOM may have changed before its observer or this IPC reply runs.
          if (disposed || operation !== dispatch) return
          update()
          // A superseded show cannot mark the current hidden or repositioned view visible.
          if (!disposed && view && operation === dispatch) {
            // The live view paints above the image again; drop the image only now.
            unfreeze()
            shown = true
            onShown?.()
          }
        })
        .catch(() => {
          // A stale IPC failure cannot hide or fail its successor.
          if (disposed || operation !== dispatch) return
          shown = false
          onTrouble()
        })
    }
    if (dragging) schedule()
  }
  const schedule = () => {
    if (!frame && !disposed) frame = requestAnimationFrame(update)
  }
  const down = () => {
    dragging = true
    schedule()
  }
  const up = () => {
    dragging = false
    schedule()
  }
  const resize = new ResizeObserver(schedule)
  for (let ancestor: HTMLElement | null = element; ancestor; ancestor = ancestor.parentElement)
    resize.observe(ancestor)
  const mutations = new MutationObserver(update)
  mutations.observe(document.body, {
    subtree: true,
    childList: true,
    attributes: true,
    characterData: true,
  })
  window.addEventListener('resize', schedule)
  window.addEventListener('scroll', schedule, true)
  window.addEventListener('focus', schedule)
  document.addEventListener('visibilitychange', schedule)
  document.addEventListener('pointerdown', down, true)
  document.addEventListener('pointerup', up, true)
  document.addEventListener('pointercancel', up, true)
  window.visualViewport?.addEventListener('resize', schedule)
  window.visualViewport?.addEventListener('scroll', schedule)
  update()
  const stop = () => {
    disposed = true
    shown = false
    unfreeze()
    cancelAnimationFrame(frame)
    resize.disconnect()
    mutations.disconnect()
    window.removeEventListener('resize', schedule)
    window.removeEventListener('scroll', schedule, true)
    window.removeEventListener('focus', schedule)
    document.removeEventListener('visibilitychange', schedule)
    document.removeEventListener('pointerdown', down, true)
    document.removeEventListener('pointerup', up, true)
    document.removeEventListener('pointercancel', up, true)
    window.visualViewport?.removeEventListener('resize', schedule)
    window.visualViewport?.removeEventListener('scroll', schedule)
    void browser.show(null).catch(onTrouble)
  }
  return {
    stop,
    isShown: () => {
      // Recheck the same layout/overlay rules at dispatch and acknowledgment boundaries.
      if (disposed) return false
      update()
      return shown === true
    },
  }
}
