import type { EditorSelection } from '@codemirror/state'
import { type RefObject, useLayoutEffect } from 'react'

/** Small view state held by an open tab, independently of its fetched bytes. */
export interface ViewPosition {
  top?: number
  left?: number
  selection?: EditorSelection
}

/** Listen while mounted: unmount happens after the browser can lose its layout. */
export function useScrollPosition(
  viewport: RefObject<HTMLElement | null>,
  position: ViewPosition | undefined,
  ready: unknown,
) {
  useLayoutEffect(() => {
    const element = viewport.current
    // The caller may still be loading the bytes, or may not request memory.
    if (element === null || position === undefined || !ready) return
    element.scrollTop = position.top ?? 0
    element.scrollLeft = position.left ?? 0
    const remember = () => {
      position.top = element.scrollTop
      position.left = element.scrollLeft
    }
    element.addEventListener('scroll', remember)

    return () => element.removeEventListener('scroll', remember)
  }, [viewport, position, ready])
}
