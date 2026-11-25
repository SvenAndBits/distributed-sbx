// @vitest-environment jsdom
import { act, createRef, type ReactNode, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { Field, NumberInput } from './kit.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const cleanups: (() => void)[] = []
afterEach(() => {
  for (const cleanup of cleanups.splice(0)) cleanup()
})

function mount(children: ReactNode) {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const render = (next: ReactNode) => act(() => root.render(next))
  render(children)
  cleanups.push(() => {
    act(() => root.unmount())
    host.remove()
  })
  return { host, render }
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

function Port({ changed }: { changed: (value: number | null) => void }) {
  const [value, setValue] = useState<number | null>(22)
  return (
    <Field control label="Port">
      <NumberInput
        label="Port"
        value={value}
        onValueChange={(next) => {
          setValue(next)
          changed(next)
        }}
        min={1}
        max={65535}
        required
      />
    </Field>
  )
}

it('edits and clears numbers, preserving manual invalid values and ungrouped ports', () => {
  const changed = vi.fn()
  const { host } = mount(<Port changed={changed} />)
  const input = required<HTMLInputElement>(host, 'input:not([type="hidden"])')
  const validationInput = required<HTMLInputElement>(host, 'input[aria-hidden="true"]')
  expect(input.value).toBe('22')
  expect(validationInput.min).toBe('1')
  expect(validationInput.max).toBe('65535')
  expect(validationInput.required).toBe(true)
  edit(input, '65535')
  expect(input.value).toBe('65535')
  expect(changed).toHaveBeenLastCalledWith(65535)
  edit(input, '70000')
  act(() => {
    input.focus()
    input.blur()
  })
  expect(input.value).toBe('70000')
  expect(changed).toHaveBeenLastCalledWith(70000)
  expect(validationInput.validity.rangeOverflow).toBe(true)
  edit(input, '0')
  expect(input.value).toBe('0')
  expect(changed).toHaveBeenLastCalledWith(0)
  expect(validationInput.validity.rangeUnderflow).toBe(true)
  edit(input, '')
  expect(input.value).toBe('')
  expect(changed).toHaveBeenLastCalledWith(null)
  expect(validationInput.validity.valueMissing).toBe(true)
})

it('steps by one with buttons and Alt+Arrow, clamping at caller bounds', () => {
  const { host } = mount(<Port changed={vi.fn()} />)
  const input = required<HTMLInputElement>(host, 'input:not([type="hidden"])')
  const increase = required<HTMLButtonElement>(host, 'button[aria-label="Increase Port"]')
  const decrease = required<HTMLButtonElement>(host, 'button[aria-label="Decrease Port"]')
  act(() => increase.click())
  expect(input.value).toBe('23')
  act(() => decrease.click())
  expect(input.value).toBe('22')
  act(() => {
    input.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'ArrowUp', altKey: true, bubbles: true }),
    )
  })
  expect(input.value).toBe('23')
  edit(input, '65534')
  act(() => increase.click())
  expect(input.value).toBe('65535')
  expect(increase.disabled).toBe(true)
  act(() => increase.click())
  expect(input.value).toBe('65535')
  edit(input, '2')
  act(() => decrease.click())
  expect(input.value).toBe('1')
  expect(decrease.disabled).toBe(true)
  act(() => decrease.click())
  expect(input.value).toBe('1')
})

it('forwards the native input ref and name, with automatic Field descriptions and errors', () => {
  const ref = createRef<HTMLInputElement>()
  const keydown = vi.fn()
  const view = (wrong = false) => (
    <Field control label="Port" helper={wrong ? 'Port is required' : 'SSH port'} wrong={wrong}>
      <NumberInput
        ref={ref}
        label="Port"
        defaultValue={22}
        name="port"
        autoComplete="off"
        onKeyDown={keydown}
      />
    </Field>
  )
  const { host, render } = mount(view())
  const input = required<HTMLInputElement>(host, 'input:not([type="hidden"])')
  const associated = (attribute: string) => {
    const ids = input.getAttribute(attribute)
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
  expect(ref.current).toBe(input)
  expect(required<HTMLInputElement>(host, 'input[aria-hidden="true"]').name).toBe('port')
  expect(input.autocomplete).toBe('off')
  expect(associated('aria-labelledby')).toBe('Port')
  expect(required<HTMLLabelElement>(host, 'label').htmlFor).toBe(input.id)
  expect(associated('aria-describedby')).toBe('SSH port')
  act(() => {
    ref.current?.focus()
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
  })
  expect(document.activeElement).toBe(input)
  expect(keydown).toHaveBeenCalledOnce()
  render(view(true))
  expect(input.getAttribute('aria-invalid')).toBe('true')
  expect(input.hasAttribute('data-invalid')).toBe(true)
  expect(associated('aria-describedby')).toBe('Port is required')
  render(view())
  expect(input.getAttribute('aria-invalid')).not.toBe('true')
  expect(associated('aria-describedby')).toBe('SSH port')
})

it('preserves explicit accessible names and disables the input and both steppers', () => {
  const changed = vi.fn()
  const { host } = mount(
    <Field control label="Connection">
      <NumberInput
        label="Port"
        aria-label="SSH port"
        defaultValue={22}
        disabled
        onValueChange={changed}
      />
    </Field>,
  )
  const input = required<HTMLInputElement>(host, 'input:not([type="hidden"])')
  expect(input.getAttribute('aria-label')).toBe('SSH port')
  expect(input.hasAttribute('aria-labelledby')).toBe(false)
  expect(input.disabled).toBe(true)
  const buttons = host.querySelectorAll('button')
  expect(buttons).toHaveLength(2)
  for (const button of buttons) {
    expect(button.disabled).toBe(true)
    act(() => button.click())
  }
  expect(changed).not.toHaveBeenCalled()
})
