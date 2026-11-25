// @vitest-environment jsdom
import { act, createRef } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import type { HubClient } from '../api/client.ts'
import { OptionList } from '../ui/kit.tsx'
import { LoginScreen } from './login-screen.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root | undefined

afterEach(async () => {
  await act(async () => root?.unmount())
  root = undefined
  document.body.replaceChildren()
})

function host() {
  const element = document.createElement('div')
  document.body.append(element)
  root = createRoot(element)
  return element
}

async function type(input: HTMLInputElement, value: string) {
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set
    if (!setter) throw new Error('Missing native input value setter')
    setter.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

it('submits the standalone password Input with its native password and autocomplete props', async () => {
  const loggedIn = vi.fn()
  const logIn = vi.fn(async () => {})
  const api = {
    origin: 'https://hub.example',
    authState: async () => ({ authenticated: false }),
    logIn,
  } as unknown as HubClient
  const element = host()
  await act(async () => root?.render(<LoginScreen api={api} onLogIn={loggedIn} />))
  const input = element.querySelector<HTMLInputElement>('input[aria-label="Password"]')
  if (!input) throw new Error('Missing password Input')
  expect(input.classList.contains('text-control')).toBe(true)
  expect(input.type).toBe('password')
  expect(input.autocomplete).toBe('current-password')
  expect(element.querySelector('button')?.disabled).toBe(true)
  await type(input, 'secret')
  expect(element.querySelector('button')?.disabled).toBe(false)
  await act(async () => element.querySelector('button')?.click())
  expect(logIn).toHaveBeenCalledExactlyOnceWith('secret')
  expect(loggedIn).toHaveBeenCalledOnce()
})

it('forwards the OptionList filter ref and keeps focus while filtering production choices', async () => {
  const element = host()
  const filter = createRef<HTMLInputElement>()
  await act(async () =>
    root?.render(
      <OptionList
        name="Machine"
        choices={[
          { value: 'first', label: 'First machine' },
          { value: 'second', label: 'Second machine' },
        ]}
        chosen="first"
        onChoose={() => {}}
        collapsedAfter={1}
        filter={filter}
      />,
    ),
  )
  const input = element.querySelector<HTMLInputElement>('input[aria-label="Filter Machine"]')
  if (!input) throw new Error('Missing machine filter Input')
  expect(filter.current).toBe(input)
  expect(input.type).toBe('search')
  expect(input.classList.contains('text-control')).toBe(true)
  await act(async () => filter.current?.focus())
  await type(input, 'Second')
  expect(document.activeElement).toBe(input)
  expect(element.textContent).toContain('Second machine')
  expect(element.textContent).not.toContain('First machine')
})
