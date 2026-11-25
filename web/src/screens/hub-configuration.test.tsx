// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import type { HubConfigurationStatus } from '../api/types.ts'
import { HubConfiguration } from './hub-configuration.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it('keeps the mismatch visible after closing its review and removes it when resolved', async () => {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const status: HubConfigurationStatus = {
    accepted: { DISTRIBUTED_RELAY_HOST: 'relay.example' },
    desired: { DISTRIBUTED_RELAY_HOST: 'changed.example' },
    differences: [
      { key: 'DISTRIBUTED_RELAY_HOST', accepted: 'relay.example', desired: 'changed.example' },
    ],
    observedAt: '2026-10-01T09:00:00Z',
    revision: 'fixture',
  }
  try {
    await act(async () => root.render(<HubConfiguration status={status} />))
    expect(host.querySelector('[aria-label="Hub configuration mismatch"]')).not.toBeNull()
    expect(host.querySelector('[aria-label="Dismiss"]')).toBeNull()
    const review = host.querySelector('button')
    if (!review) throw new Error('Review changes button is missing')
    await act(async () => review.click())
    const dialog = document.querySelector('[role="dialog"]')
    expect(dialog?.textContent).toContain('relay.example')
    expect(dialog?.textContent).toContain('changed.example')
    const close = [...document.querySelectorAll('button')].find(
      (button) => button.textContent === 'Close',
    )
    if (!close) throw new Error('Close button is missing')
    await act(async () => close.click())
    expect(host.textContent).toContain('1 change pending')
    await act(async () => root.render(<HubConfiguration status={{ ...status, differences: [] }} />))
    expect(host.textContent).toBe('')
  } finally {
    await act(async () => root.unmount())
    host.remove()
  }
})
