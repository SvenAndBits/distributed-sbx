// @vitest-environment jsdom
import { act, StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, test } from 'vitest'
import { Scrolled } from './scroll-area.tsx'
import { storedScroll } from './view-memory.ts'

/**
 * Base UI marks its Root `presentation`. A `<main>` rendered as the Root
 * must keep being the page's main landmark, or every screen loses the name
 * the tests and screen readers find it by.
 */
test('a rendered landmark keeps its role; a plain area is presentational', async () => {
  ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  const host = document.createElement('div')
  document.body.append(host)
  await act(async () => {
    createRoot(host).render(
      <>
        <Scrolled render={<main aria-label="Projects" />}>landmark</Scrolled>
        <Scrolled>plain</Scrolled>
      </>,
    )
  })
  expect(host.querySelector('main')?.hasAttribute('role')).toBe(false)
  // The screen has no heading to name it, so the landmark's label is the name.
  expect(host.querySelector('main')?.getAttribute('aria-label')).toBe('Projects')
  expect(host.querySelector(':scope > div')?.getAttribute('role')).toBe('presentation')
  // The viewport is what scrolls, and what a test reaches for.
  expect(host.querySelectorAll('.scroller')).toHaveLength(2)
})

/**
 * Base UI's Content carries `min-width: fit-content`, which grows the box the
 * children are laid out in to the widest of them. An area that scrolls one way
 * has no bar to reach that overflow with, so the growth is a list pushed out
 * past its own edge and nothing else — the sidebar did exactly that under a
 * long topic name.
 */
test('a vertical area lays its content out in the viewport; a both-ways one does not', async () => {
  ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  const host = document.createElement('div')
  document.body.append(host)
  await act(async () => {
    createRoot(host).render(
      <>
        <Scrolled>down only</Scrolled>
        <Scrolled axis="both">every way</Scrolled>
      </>,
    )
  })
  const [down, both] = [...host.querySelectorAll('.scroller > div')]
  expect((down as HTMLElement).style.minWidth).toBe('0px')
  expect((both as HTMLElement).style.minWidth).toBe('fit-content')
})

/**
 * jsdom lays nothing out, so every element's `scrollTop` reads 0 there. The
 * offset is held per element here instead, clamped to `limit.max` the way a
 * browser clamps to a list's height: what is under test is when the area
 * applies and records it.
 */
function holdScrollOffsets(limit: { max: number }): () => void {
  const original = Object.getOwnPropertyDescriptor(Element.prototype, 'scrollTop')
  const offsets = new WeakMap<Element, number>()
  Object.defineProperty(Element.prototype, 'scrollTop', {
    configurable: true,
    get(this: Element) {
      return offsets.get(this) ?? 0
    },
    set(this: Element, value: number) {
      offsets.set(this, Math.min(value, limit.max))
    },
  })
  return () => {
    if (original) Object.defineProperty(Element.prototype, 'scrollTop', original)
  }
}

const restores: (() => void)[] = []
afterEach(() => {
  for (const restore of restores.splice(0)) restore()
  localStorage.clear()
})

/** A remembered area for `key`, drawn with `ready` as the test says. */
function area(key: string) {
  ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const draw = (ready: boolean) =>
    act(async () => {
      root.render(<Scrolled remember={{ key, ready }}>rows</Scrolled>)
    })
  const viewport = () => host.querySelector('.scroller') as HTMLElement
  const scroll = (top: number) => {
    viewport().scrollTop = top
    viewport().dispatchEvent(new Event('scroll'))
  }
  return { root, draw, viewport, scroll }
}

test('a remembered area waits for its rows, restores once, and records each scroll', async () => {
  restores.push(holdScrollOffsets({ max: 1000 }))
  localStorage.setItem('distributed.scroll.topics', '240')
  const { root, draw, viewport, scroll } = area('topics')

  await draw(false)
  // The rows the offset was measured against are not there yet.
  expect(viewport().scrollTop).toBe(0)

  await draw(true)
  expect(viewport().scrollTop).toBe(240)

  scroll(90)
  // Kept until the page goes away, then written once.
  expect(storedScroll('topics')).toBe(240)
  window.dispatchEvent(new Event('pagehide'))
  expect(storedScroll('topics')).toBe(90)

  // The rows reload, as a search does: the operator stays where they are,
  // whatever the memory says by then.
  scroll(30)
  await draw(false)
  localStorage.setItem('distributed.scroll.topics', '500')
  await draw(true)
  expect(viewport().scrollTop).toBe(30)

  // Leaving the screen writes too.
  scroll(60)
  await act(async () => root.unmount())
  expect(storedScroll('topics')).toBe(60)
})

test('a restore the list cannot hold yet keeps the stored offset', async () => {
  const limit = { max: 100 }
  restores.push(holdScrollOffsets(limit))
  localStorage.setItem('distributed.scroll.topics', '240')
  const { root, draw, viewport } = area('topics')

  await draw(true)
  expect(viewport().scrollTop).toBe(100)
  // The browser reports the clamped restore as a scroll; it is not the
  // operator's, so the stored offset survives the page going away.
  viewport().dispatchEvent(new Event('scroll'))
  window.dispatchEvent(new Event('pagehide'))
  expect(storedScroll('topics')).toBe(240)

  // The operator's own scroll is written.
  limit.max = 1000
  viewport().scrollTop = 70
  viewport().dispatchEvent(new Event('scroll'))
  await act(async () => root.unmount())
  expect(storedScroll('topics')).toBe(70)
})

test('a clamped restore keeps the stored offset when StrictMode runs the effect twice', async () => {
  ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  restores.push(holdScrollOffsets({ max: 100 }))
  localStorage.setItem('distributed.scroll.topics', '240')
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () => {
    root.render(
      <StrictMode>
        <Scrolled remember={{ key: 'topics', ready: true }}>rows</Scrolled>
      </StrictMode>,
    )
  })
  const viewport = host.querySelector('.scroller') as HTMLElement
  expect(viewport.scrollTop).toBe(100)
  viewport.dispatchEvent(new Event('scroll'))
  window.dispatchEvent(new Event('pagehide'))
  expect(storedScroll('topics')).toBe(240)
  await act(async () => root.unmount())
})
