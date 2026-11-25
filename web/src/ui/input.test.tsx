// @vitest-environment jsdom
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { act, createRef, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { Field, Input, Switch } from './kit.tsx'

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

function associatedText(control: Element, attribute: string) {
  const ids = control.getAttribute(attribute)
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

it('keeps label actions beside the control label and applies layout classes', () => {
  const { host } = mount(
    <Field
      control
      label="Browser session credential"
      className="min-w-0"
      labelExtra={<button type="button">Details</button>}
    >
      <Input type="password" />
    </Field>,
  )
  const input = required<HTMLInputElement>(host, 'input')
  const label = required<HTMLLabelElement>(host, 'label')
  const button = required<HTMLButtonElement>(host, 'button')
  expect(label.textContent).toBe('Browser session credential')
  expect(associatedText(input, 'aria-labelledby')).toBe('Browser session credential')
  expect(label.contains(button)).toBe(false)
  expect(label.parentElement).toBe(button.parentElement)
  expect(label.htmlFor).toBe(input.id)
  expect(required(host, '.field').classList.contains('min-w-0')).toBe(true)
})

it('keeps layout label actions outside the hidden heading without associating children', () => {
  const { host } = mount(
    <Field label="Key file" className="flex-1" labelExtra={<button type="button">Details</button>}>
      <Input aria-label="Private key" />
    </Field>,
  )
  expect(host.querySelector('label')).toBeNull()
  expect(required(host, '[aria-hidden="true"]').textContent).toBe('Key file')
  expect(required(host, 'button').closest('[aria-hidden="true"]')).toBeNull()
  expect(required(host, 'input').getAttribute('aria-label')).toBe('Private key')
  expect(required(host, '.field').classList.contains('flex-1')).toBe(true)
})

it('associates its label and helper and updates automatic error state', () => {
  const view = (wrong = false) => (
    <Field
      control
      label="Repository"
      helper={wrong ? 'Repository is required' : 'Repository URL'}
      wrong={wrong}
    >
      <Input />
    </Field>
  )
  const { host, render } = mount(view())
  const input = required<HTMLInputElement>(host, 'input')
  expect(associatedText(input, 'aria-labelledby')).toBe('Repository')
  expect(required<HTMLLabelElement>(host, 'label').htmlFor).toBe(input.id)
  expect(associatedText(input, 'aria-describedby')).toBe('Repository URL')
  expect(input.getAttribute('aria-invalid')).not.toBe('true')

  render(view(true))
  expect(input.getAttribute('aria-invalid')).toBe('true')
  expect(input.hasAttribute('data-invalid')).toBe(true)
  expect(associatedText(input, 'aria-describedby')).toBe('Repository is required')

  render(view())
  expect(input.getAttribute('aria-invalid')).not.toBe('true')
  expect(associatedText(input, 'aria-describedby')).toBe('Repository URL')
})

it('preserves caller accessible-name and standalone validation props', () => {
  const { host } = mount(
    <>
      <Field control label="Repository">
        <Input aria-label="Repository URL" />
      </Field>
      <Field control label="Note">
        <Input multiline aria-label="Topic note" />
      </Field>
      <Field control label="Filter">
        <Input aria-label="Filter input" aria-labelledby="filter-name" />
      </Field>
      <span id="filter-name">Archive filter</span>
      <Input aria-label="Search" aria-describedby="search-error" aria-invalid="true" />
      <span id="search-error">Invalid search</span>
    </>,
  )
  const input = required(host, 'input[aria-label="Repository URL"]')
  // An automatic aria-labelledby would override the caller's accessible name.
  expect(input.hasAttribute('aria-labelledby')).toBe(false)
  expect(input.getAttribute('aria-label')).toBe('Repository URL')
  expect(required<HTMLLabelElement>(host, 'label').htmlFor).toBe(input.id)
  const note = required(host, 'textarea[aria-label="Topic note"]')
  expect(note.hasAttribute('aria-labelledby')).toBe(false)
  const filter = required(host, 'input[aria-label="Filter input"]')
  expect(associatedText(filter, 'aria-labelledby')).toBe('Archive filter')
  const search = required(host, 'input[aria-label="Search"]')
  expect(search.hasAttribute('aria-labelledby')).toBe(false)
  expect(search.getAttribute('aria-invalid')).toBe('true')
  expect(associatedText(search, 'aria-describedby')).toBe('Invalid search')
})

it('forwards native input props and ref', () => {
  const ref = createRef<HTMLInputElement>()
  const keydown = vi.fn()
  const { host } = mount(
    <Input
      ref={ref}
      aria-label="Token"
      type="password"
      name="token"
      autoComplete="off"
      defaultValue="secret"
      className="min-w-0 flex-1"
      onKeyDown={keydown}
    />,
  )
  const input = required<HTMLInputElement>(host, 'input')
  expect(ref.current).toBe(input)
  expect(input.type).toBe('password')
  expect(input.name).toBe('token')
  expect(input.autocomplete).toBe('off')
  expect(input.value).toBe('secret')
  expect(input.classList.contains('flex-1')).toBe(true)
  act(() => {
    ref.current?.focus()
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
  })
  expect(document.activeElement).toBe(input)
  expect(keydown).toHaveBeenCalledOnce()
})

it.each([false, true])('preserves native change events for multiline=%s', (multiline) => {
  const changed = vi.fn()
  const { host } = mount(
    multiline ? (
      <Input multiline defaultValue="before" onChange={(event) => changed(event.currentTarget)} />
    ) : (
      <Input defaultValue="before" onChange={(event) => changed(event.currentTarget)} />
    ),
  )
  const control = required<HTMLInputElement | HTMLTextAreaElement>(host, '.text-control')
  const prototype = multiline ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype
  const setValue = Object.getOwnPropertyDescriptor(prototype, 'value')?.set
  if (!setValue) throw new Error('Missing native value setter')
  act(() => {
    // jsdom has no typing action; update the native value, then dispatch the
    // browser input event rather than calling a React handler directly.
    setValue.call(control, 'after')
    control.dispatchEvent(new Event('input', { bubbles: true }))
  })
  expect(changed).toHaveBeenCalledExactlyOnceWith(control)
  expect(control.value).toBe('after')
})

it('renders a native textarea with ref and Field associations', () => {
  const ref = createRef<HTMLTextAreaElement>()
  const keydown = vi.fn()
  const { host, render } = mount(
    <Field control label="Note" helper="Note is required" wrong>
      <Input
        multiline
        ref={ref}
        className="min-h-24"
        name="note"
        rows={4}
        wrap="off"
        value={'first\nsecond'}
        readOnly
        onKeyDown={(event) => keydown(event.currentTarget.value)}
      />
    </Field>,
  )
  const textarea = required<HTMLTextAreaElement>(host, 'textarea')
  expect(host.querySelector('input')).toBeNull()
  expect(ref.current).toBe(textarea)
  expect(textarea.name).toBe('note')
  expect(textarea.rows).toBe(4)
  expect(textarea.wrap).toBe('off')
  expect(textarea.value).toBe('first\nsecond')
  expect(textarea.readOnly).toBe(true)
  expect(textarea.classList.contains('text-control')).toBe(true)
  expect(textarea.classList.contains('min-h-24')).toBe(true)
  expect(associatedText(textarea, 'aria-labelledby')).toBe('Note')
  expect(associatedText(textarea, 'aria-describedby')).toBe('Note is required')
  expect(textarea.getAttribute('aria-invalid')).toBe('true')
  act(() => {
    ref.current?.focus()
    textarea.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
  })
  expect(document.activeElement).toBe(textarea)
  expect(keydown).toHaveBeenCalledWith('first\nsecond')
  render(<Input multiline ref={ref} value="updated" readOnly disabled />)
  expect(ref.current?.value).toBe('updated')
  expect(ref.current?.disabled).toBe(true)
})

it('retains individual Switch names and state inside layout-only Field', () => {
  const changed = vi.fn()
  const { host } = mount(
    <Field label="Integrations">
      <Switch label="Hub MCP" checked onChange={changed} />
      <Switch label="Docker" checked={false} onChange={changed} />
    </Field>,
  )
  const switches = host.querySelectorAll('[role="switch"]')
  expect(switches).toHaveLength(2)
  const mcp = switches[0]
  const docker = switches[1]
  expect(mcp).toBeDefined()
  expect(docker).toBeDefined()
  if (!mcp || !docker) throw new Error('Missing integration switches')
  expect(associatedText(mcp, 'aria-labelledby')).toBe('Hub MCP')
  expect(associatedText(docker, 'aria-labelledby')).toBe('Docker')
  expect(mcp.getAttribute('aria-checked')).toBe('true')
  expect(docker.getAttribute('aria-checked')).toBe('false')
  act(() => docker.dispatchEvent(new MouseEvent('click', { bubbles: true })))
  expect(changed).toHaveBeenCalledOnce()
  expect(changed.mock.calls[0]?.[0]).toBe(true)
  expect(required(host, '.field > span').getAttribute('aria-hidden')).toBe('true')
})

it('retains read-only facts without a Field context', () => {
  const { host } = mount(
    <Field label="Repository" helper="Unavailable" wrong>
      <span>SvenAndBits/distributed-sbx</span>
    </Field>,
  )
  expect(required(host, '.field > span').getAttribute('aria-hidden')).toBe('true')
  expect(host.querySelector('label')).toBeNull()
  expect(host.querySelector('[aria-labelledby]')).toBeNull()
  expect(host.textContent).toContain('SvenAndBits/distributed-sbx')
  expect(host.textContent).toContain('Unavailable')
})

it('shares content sizing, viewport cap and invalid focus styling without legacy overrides', () => {
  // jsdom cannot lay out Tailwind or field-sizing. Assert the production CSS
  // contract here; the approved browser mock covers growth and computed borders.
  const css = readFileSync(join(import.meta.dirname, '..', 'globals.css'), 'utf8')
  expect(css).toMatch(
    /textarea\.text-control\s*\{[^}]*max-h-\[50vh\][^}]*resize-y[^}]*overflow-y-auto[^}]*field-sizing: content;/,
  )
  expect(css).toMatch(/\.text-control\s*\{[^}]*focus:border-accent/)
  expect(css).toMatch(
    /\.text-control\[aria-invalid=["']true["']\],\s*\.text-control\[data-invalid\]\s*\{\s*@apply border-bad-edge;/,
  )
  expect(css.indexOf('.text-control[data-invalid]')).toBeGreaterThan(
    css.indexOf('focus:border-accent', css.indexOf('.text-control {')),
  )
  expect(css).not.toMatch(/\.field (input|select)(:focus)?\s*[,{]/)
})
