// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it } from 'vitest'
import { Unreachable } from './unreachable.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
})

async function mount({
  reason,
  onRetry = async () => {},
}: {
  reason?: string
  onRetry?: () => Promise<unknown>
} = {}) {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  await act(async () =>
    root.render(<Unreachable node="optiplex" reason={reason} onRetry={onRetry} />),
  )
  expect(host.textContent).not.toContain('The hub last heard')
  expect(host.textContent).not.toContain('none to lose')
  return host
}

it('renders the exact down heading and raw reason in mono without explanatory text', async () => {
  const reason =
    'Could not list terminals: Get "http://127.0.0.1:44639/terminals": context deadline exceeded'
  const host = await mount({ reason })
  expect(host.querySelector('h2')?.textContent).toBe('optiplex is unreachable')
  const lines = host.querySelectorAll('p')
  expect(lines).toHaveLength(1)
  expect(lines[0]?.textContent).toBe(reason)
  expect(lines[0]?.classList.contains('font-mono')).toBe(true)
  expect(host.querySelector('button')?.textContent).toBe('Retry connection')
})

it('renders no body when the node is down without a reason', async () => {
  const host = await mount()
  expect(host.querySelector('h2')?.textContent).toBe('optiplex is unreachable')
  expect(host.querySelector('p')).toBeNull()
})

it('disables Retry while pending, shows its failure and clears it on a successful retry', async () => {
  let reject!: (error: Error) => void
  const pending = new Promise<void>((_resolve, rejectPending) => {
    reject = rejectPending
  })
  let attempts = 0
  const host = await mount({
    onRetry: () => {
      attempts++
      return attempts === 1 ? pending : Promise.resolve()
    },
  })
  const button = host.querySelector('button')
  if (!button) throw new Error('Missing Retry connection button')
  await act(async () => button.click())
  expect(attempts).toBe(1)
  expect(button.disabled).toBe(true)
  await act(async () => reject(new Error('Could not refresh overview')))
  expect(button.disabled).toBe(false)
  expect(host.querySelector('[role="alert"]')?.textContent).toBe('Could not refresh overview')
  await act(async () => button.click())
  expect(attempts).toBe(2)
  expect(button.disabled).toBe(false)
  expect(host.querySelector('[role="alert"]')).toBeNull()
})
