// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import type { SandboxHealth, TopicLifecycle } from '../api/protocol.ts'
import { operationShown, recoveryFor } from './operation-progress.tsx'
import { SandboxHealthStatus } from './sandbox-health.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it('keeps retry beside the unified status and retains the issue until observed recovery', async () => {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const requests: [string, number][] = []
  let accept: ((result: TopicLifecycle) => void) | undefined
  let refreshed = 0
  const health: SandboxHealth = {
    status: 'limited',
    revision: 12,
    relayRetryable: true,
    relayWorking: false,
    issues: [
      {
        key: 'relay',
        source: 'Relay',
        severity: 'warning',
        message: 'Port 31000 is already in use.',
      },
    ],
  }
  const api = {
    retryGuestRelay: (topic: string, revision: number) => {
      requests.push([topic, revision])
      return new Promise<TopicLifecycle>((resolve) => {
        accept = resolve
      })
    },
  }
  const render = async (value: SandboxHealth) => {
    await act(async () =>
      root.render(
        <SandboxHealthStatus
          health={value}
          topicId="tpc_test"
          api={api}
          onChange={async () => {
            refreshed++
          }}
          landing={undefined}
          onLanded={() => {}}
        />,
      ),
    )
  }
  try {
    await render(health)
    const row = host.querySelector('[data-health-status-row]')
    const button = row?.querySelector('button')
    expect(row?.textContent).toContain('Limited')
    expect(button?.textContent).toBe('Retry relay')
    if (!button) throw new Error('No inline retry button')
    await act(async () => button.click())
    expect(requests).toEqual([['tpc_test', 12]])
    expect(button.disabled).toBe(true)
    expect(host.textContent).toContain('Port 31000 is already in use.')
    if (!accept) throw new Error('Retry was not dispatched')
    await act(async () =>
      accept?.({ topicId: 'tpc_test', state: 'ready', generation: 1, revision: 13, profile: {} }),
    )
    expect(refreshed).toBe(1)
    expect(button.disabled).toBe(true)
    expect(host.textContent).toContain('Limited')
    await render({ ...health, status: 'healthy', issues: [], revision: 14 })
    expect(host.textContent).toContain('Healthy')
    expect(host.querySelector('button')).toBeNull()
  } finally {
    await act(async () => root.unmount())
    host.remove()
  }
})

it('never replaces a usable terminal or offers a hard reset for proxy-only maintenance', () => {
  for (const status of ['accepted', 'running', 'failed', 'succeeded']) {
    expect(
      operationShown({ state: 'ready', operation: { kind: 'rearm-relay', status } }),
    ).toBeUndefined()
  }
  expect(recoveryFor({ kind: 'rearm-relay', status: 'failed' })).toBeUndefined()
  expect(
    operationShown({ state: 'failed', operation: { kind: 'rearm-relay', status: 'failed' } }),
  ).toBe('failed')
})
