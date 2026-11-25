// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import type { HubClient } from '../api/client.ts'
import type { SandboxLogLevel } from '../api/protocol.ts'
import type { NodeView } from '../api/types.ts'
import { SandboxDiagnostics } from './settings-screen.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

function node(
  name: string,
  sandboxLogRoot: string,
  connected: boolean,
  sandboxDiagnosticsRoot = '',
): NodeView {
  return {
    id: name,
    name,
    displayName: '',
    platform: 'linux/amd64',
    version: '5.2.0',
    projectDir: '/srv/projects',
    home: '/home/distributed',
    sandboxLogRoot,
    sandboxDiagnosticsRoot,
    canCheckout: true,
    enrolledAt: '2026-09-01T00:00:00Z',
    lastSeenAt: '2026-09-16T00:00:00Z',
    connected,
  }
}

type Api = Pick<
  HubClient,
  'setSandboxLogLevel' | 'clearSandboxLogLevel' | 'setSandboxInstrumentation'
>

async function mount(
  initialLevel: SandboxLogLevel,
  nodes: NodeView[] = [],
  refuse = '',
  initialInstrumentation = false,
) {
  const written: string[] = []
  const api: Api = {
    setSandboxLogLevel: async (level) => {
      written.push(level)
      if (refuse !== '') throw new Error(refuse)
      return level
    },
    clearSandboxLogLevel: async () => {
      written.push('off')
      if (refuse !== '') throw new Error(refuse)
    },
    setSandboxInstrumentation: async (enabled) => {
      written.push(`instrumentation ${enabled}`)
      if (refuse !== '') throw new Error(refuse)
      return enabled
    },
  }
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () =>
    root.render(
      <SandboxDiagnostics
        initialLevel={initialLevel}
        initialInstrumentation={initialInstrumentation}
        nodes={nodes}
        api={api}
      />,
    ),
  )
  const toggle = () => {
    const found = host.querySelector<HTMLButtonElement>(
      '[role="switch"][aria-label="Enable sandbox logging"]',
    )
    if (!found) throw new Error('no logging switch')
    return found
  }
  const level = () => host.querySelector<HTMLElement>('[aria-label="Level"]')
  const instrumentation = () => {
    const found = host.querySelector<HTMLButtonElement>(
      '[role="switch"][aria-label="Enable sandbox instrumentation"]',
    )
    if (!found) throw new Error('no instrumentation switch')
    return found
  }
  return {
    host,
    written,
    instrumentation,
    alert: () => host.querySelector('[role="alert"]')?.textContent,
    toggle,
    level,
    choose: async (label: string) => {
      const trigger = level()
      if (!trigger) throw new Error('no Level control')
      await act(async () => {
        trigger.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }))
        trigger.click()
      })
      const option = [...document.querySelectorAll<HTMLElement>('[role="option"]')].find(
        (candidate) => candidate.textContent?.endsWith(label),
      )
      if (!option) throw new Error(`no level ${label}`)
      await act(async () => option.click())
    },
    unmount: async () => {
      await act(async () => root.unmount())
      host.remove()
    },
  }
}

it('offers only the switch while logging is off', async () => {
  const page = await mount('off', [node('io-451', '/var/lib/distributed/logs', true)])
  try {
    expect(page.toggle().getAttribute('aria-checked')).toBe('false')
    expect(page.level()).toBeNull()
    expect(page.host.textContent).not.toContain('Nothing is sanitized')
    expect(page.host.textContent).not.toContain('/var/lib/distributed/logs')
  } finally {
    await page.unmount()
  }
})

it('turns logging on at debug, and says nothing about having saved', async () => {
  const page = await mount('off')
  try {
    await act(async () => page.toggle().click())
    expect(page.written).toEqual(['debug'])
    expect(page.toggle().getAttribute('aria-checked')).toBe('true')
    expect(page.host.textContent).toContain('Nothing is sanitized. No encryption, no redaction.')
    expect(page.host.textContent).not.toContain('Saved')
    expect(page.host.textContent).not.toContain('Saving…')
  } finally {
    await page.unmount()
  }
})

it('saves a chosen level on change', async () => {
  const page = await mount('debug')
  try {
    await page.choose('Trace')
    expect(page.written).toEqual(['trace'])
  } finally {
    await page.unmount()
  }
})

it('puts the switch back and reports a refused write', async () => {
  const page = await mount('off', [], 'the setting could not be saved')
  try {
    await act(async () => page.toggle().click())
    expect(page.written).toEqual(['debug'])
    expect(page.toggle().getAttribute('aria-checked')).toBe('false')
    expect(page.alert()).toBe('the setting could not be saved')
    expect(page.level()).toBeNull()
  } finally {
    await page.unmount()
  }
})

it('turns logging off through the hub, and takes the level and the nodes away with it', async () => {
  const page = await mount('trace', [node('io-451', '/var/lib/distributed/logs', true)])
  try {
    expect(page.host.textContent).toContain('/var/lib/distributed/logs')
    await act(async () => page.toggle().click())
    expect(page.written).toEqual(['off'])
    expect(page.level()).toBeNull()
    expect(page.host.textContent).not.toContain('/var/lib/distributed/logs')
  } finally {
    await page.unmount()
  }
})

it('lists each node that reported a directory, and no node while none has', async () => {
  const reported = await mount('debug', [
    node('io-451', '/var/lib/distributed/logs', true),
    node('io-452', '', false),
  ])
  try {
    expect(reported.host.textContent).toContain('io-451')
    expect(reported.host.textContent).toContain('/var/lib/distributed/logs')
    expect(reported.host.textContent).not.toContain('io-452')
    expect(reported.host.querySelector('[data-choice="running"]')).not.toBeNull()
  } finally {
    await reported.unmount()
  }
  const silent = await mount('debug', [node('io-452', '', false)])
  try {
    expect(silent.level()).not.toBeNull()
    expect(silent.host.textContent).not.toContain('io-452')
    expect(silent.host.textContent).not.toContain('No node has reported')
  } finally {
    await silent.unmount()
  }
})

it('turns instrumentation on and off independently of logging, listing node directories while on', async () => {
  const diagnostics = '/var/lib/distributed/.distributed/data/instrumentation'
  const page = await mount('off', [
    node('io-451', '/var/lib/distributed/logs', true, diagnostics),
    node('io-452', '/var/lib/distributed/logs', false),
  ])
  try {
    expect(page.instrumentation().getAttribute('aria-checked')).toBe('false')
    expect(page.host.textContent).not.toContain(diagnostics)

    await act(async () => page.instrumentation().click())
    expect(page.written).toEqual(['instrumentation true'])
    expect(page.instrumentation().getAttribute('aria-checked')).toBe('true')
    expect(page.toggle().getAttribute('aria-checked')).toBe('false')
    expect(page.host.textContent).toContain(diagnostics)
    // Only the node that reported a directory is listed, and not the log root.
    expect(page.host.textContent).not.toContain('io-452')
    expect(page.host.textContent).not.toContain('/var/lib/distributed/logs')

    await act(async () => page.instrumentation().click())
    expect(page.written).toEqual(['instrumentation true', 'instrumentation false'])
    expect(page.host.textContent).not.toContain(diagnostics)
  } finally {
    await page.unmount()
  }
})

it('lists no node while none has reported an instrumentation directory', async () => {
  const page = await mount('off', [node('io-452', '', true)], '', true)
  try {
    expect(page.instrumentation().getAttribute('aria-checked')).toBe('true')
    expect(page.host.textContent).not.toContain('io-452')
  } finally {
    await page.unmount()
  }
})

it('puts the instrumentation switch back and reports a refused write', async () => {
  const page = await mount('off', [], 'could not change sandbox instrumentation')
  try {
    await act(async () => page.instrumentation().click())
    expect(page.instrumentation().getAttribute('aria-checked')).toBe('false')
    expect(page.alert()).toBe('could not change sandbox instrumentation')
  } finally {
    await page.unmount()
  }
})
