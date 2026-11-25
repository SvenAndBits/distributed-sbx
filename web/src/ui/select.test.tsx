// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import { Select } from './select.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const versions = [
  { value: '2.2.0', label: 'Current (2.2.0)' },
  { value: '2.1.0', label: '2.1.0' },
]

function mount(element: React.ReactNode) {
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  act(() => root.render(element))

  return {
    container,
    unmount: () => {
      act(() => root.unmount())
      container.remove()
    },
  }
}

/** The list Base UI portals out of the container, once the trigger is clicked. */
function open(label: string) {
  const trigger = document.querySelector<HTMLElement>(`[aria-label="${label}"]`)
  if (!trigger) throw new Error(`no ${label} trigger`)
  act(() => trigger.click())
  const first = document.querySelector('[role="option"]')
  if (!first) throw new Error('the list did not open')

  return first.closest('[class*="min-w-"]')
}

// jsdom lays nothing out, so the assertion is on the rule rather than on a
// measured width: --anchor-width is Base UI's, set on the positioner from the
// trigger it opened under. What the widths come out as is measured in a real
// browser, in `web/e2e-browser/preparing-a-sandbox.spec.ts`; this one catches
// the rule being dropped from the component every list in the app shares.
it('opens no narrower than the trigger, and no narrower than 12rem', () => {
  const page = mount(
    <Select label="Image" items={versions} value="2.2.0" onChange={() => undefined} />,
  )
  try {
    const popup = open('Image')
    expect(popup?.className).toContain('min-w-[max(12rem,var(--anchor-width,0px))]')
    expect(popup?.className).not.toContain('min-w-48')
  } finally {
    page.unmount()
  }
})

it('names itself for a screen reader and reports the chosen label', () => {
  let picked = ''
  const page = mount(
    <Select label="Image" items={versions} value="2.2.0" onChange={(next) => (picked = next)} />,
  )
  try {
    const trigger = document.querySelector<HTMLElement>('[aria-label="Image"]')
    expect(trigger?.textContent).toContain('Current (2.2.0)')

    open('Image')
    const option = [...document.querySelectorAll<HTMLElement>('[role="option"]')].find(
      (candidate) => candidate.textContent?.includes('2.1.0'),
    )
    if (!option) throw new Error('no 2.1.0 option')
    act(() => option.click())
    expect(picked).toBe('2.1.0')
  } finally {
    page.unmount()
  }
})
