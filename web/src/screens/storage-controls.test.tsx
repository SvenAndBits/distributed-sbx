// @vitest-environment jsdom
import { act, type ReactNode, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { GIB, GibField } from './storage-controls.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const cleanups: (() => void)[] = []
afterEach(() => {
  for (const cleanup of cleanups.splice(0)) cleanup()
})

function mount(children: ReactNode) {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  act(() => root.render(children))
  cleanups.push(() => {
    act(() => root.unmount())
    host.remove()
  })
  return host
}

function required<T extends Element>(host: Element, selector: string) {
  const element = host.querySelector<T>(selector)
  if (!element) throw new Error(`Missing ${selector}`)
  return element
}

function edit(input: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set
  if (!setter) throw new Error('Missing native value setter')
  act(() => {
    setter.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

function Storage({ changed }: { changed: (bytes: number) => void }) {
  const [bytes, setBytes] = useState(16 * GIB)
  return (
    <GibField
      label="Root capacity (GiB)"
      bytes={bytes}
      floor={16 * GIB}
      applied={16 * GIB}
      onChange={(next) => {
        setBytes(next)
        changed(next)
      }}
    />
  )
}

it('converts edited GiB to bytes and associates applied facts and validation errors', () => {
  const changed = vi.fn()
  const host = mount(<Storage changed={changed} />)
  const input = required<HTMLInputElement>(host, 'input:not([type="hidden"])')
  const description = () => {
    const ids = input.getAttribute('aria-describedby')
    expect(ids).toBeTruthy()
    return ids
      ?.split(/\s+/)
      .map((id) => {
        const element = document.getElementById(id)
        expect(element).not.toBeNull()
        return element?.textContent
      })
      .join(' ')
  }
  expect(input.value).toBe('16')
  expect(input.getAttribute('aria-label')).toBe('Root capacity (GiB)')
  expect(required<HTMLLabelElement>(host, 'label').htmlFor).toBe(input.id)
  expect(description()).toBe('applied 16 GiB')
  edit(input, '20')
  expect(changed).toHaveBeenLastCalledWith(20 * GIB)
  expect(input.getAttribute('aria-invalid')).not.toBe('true')
  edit(input, '12')
  act(() => {
    input.focus()
    input.blur()
  })
  expect(input.value).toBe('12')
  expect(changed).toHaveBeenLastCalledWith(12 * GIB)
  expect(input.getAttribute('aria-invalid')).toBe('true')
  expect(description()).toBe('Shrinking is refused below 16 GiB')
  edit(input, '16.5')
  expect(changed).toHaveBeenLastCalledWith(16.5 * GIB)
  expect(description()).toBe('Whole GiB only')
  edit(input, '')
  expect(input.value).toBe('')
  expect(changed).toHaveBeenLastCalledWith(Number.NaN)
  expect(input.getAttribute('aria-invalid')).toBe('true')
  expect(description()).toBe('Whole GiB only')
  edit(input, '18')
  expect(input.getAttribute('aria-invalid')).not.toBe('true')
  expect(description()).toBe('applied 16 GiB')
})

it('steps in whole GiB with buttons and Alt+Arrow and respects the caller floor', () => {
  const changed = vi.fn()
  const host = mount(<Storage changed={changed} />)
  const input = required<HTMLInputElement>(host, 'input:not([type="hidden"])')
  const increase = required<HTMLButtonElement>(
    host,
    'button[aria-label="Increase Root capacity (GiB)"]',
  )
  const decrease = required<HTMLButtonElement>(
    host,
    'button[aria-label="Decrease Root capacity (GiB)"]',
  )
  expect(decrease.disabled).toBe(true)
  act(() => decrease.click())
  expect(changed).not.toHaveBeenCalled()
  act(() => increase.click())
  expect(input.value).toBe('17')
  expect(changed).toHaveBeenLastCalledWith(17 * GIB)
  act(() => {
    input.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'ArrowUp', altKey: true, bubbles: true }),
    )
  })
  expect(input.value).toBe('18')
  expect(changed).toHaveBeenLastCalledWith(18 * GIB)
  edit(input, '12')
  act(() => increase.click())
  expect(input.value).toBe('16')
  expect(changed).toHaveBeenLastCalledWith(16 * GIB)
})

it.each([false, true])('uses the default storage minimum with zero=%s', (zero) => {
  const host = mount(
    <GibField label="Reserve (GiB)" bytes={(zero ? 0 : 1) * GIB} zero={zero} onChange={vi.fn()} />,
  )
  expect(required<HTMLInputElement>(host, 'input:not([type="hidden"])').value).toBe(
    zero ? '0' : '1',
  )
  expect(
    required<HTMLButtonElement>(host, 'button[aria-label="Decrease Reserve (GiB)"]').disabled,
  ).toBe(true)
})
