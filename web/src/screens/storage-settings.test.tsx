// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import type { HubClient } from '../api/client.ts'
import type { SandboxDockerSettings } from '../api/protocol.ts'
import { StorageDefaults } from './storage-settings.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const GIB = 1024 ** 3
const stored: SandboxDockerSettings = {
  enabled: true,
  capacities: { rootBytes: 8 * GIB, workingBytes: 32 * GIB, volumeBytes: 8 * GIB },
}

type Api = Pick<HubClient, 'sandboxStorageDefaults' | 'setSandboxStorageDefaults'>

async function mount(refuse = '') {
  const written: SandboxDockerSettings[] = []
  const api: Api = {
    sandboxStorageDefaults: async () => stored,
    setSandboxStorageDefaults: async (settings) => {
      written.push(settings)
      if (refuse !== '') throw new Error(refuse)
      return settings
    },
  }
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () => root.render(<StorageDefaults api={api} />))
  const button = (name: string, within: ParentNode = document) => {
    const found = [...within.querySelectorAll<HTMLButtonElement>('button')].find(
      (candidate) => (candidate.getAttribute('aria-label') ?? candidate.textContent) === name,
    )
    if (!found) throw new Error(`no button ${name}`)
    return found
  }
  const dialog = () => {
    const found = document.querySelector('[role="dialog"]')
    if (!found) throw new Error('no dialog')
    return found
  }
  const toggle = () => {
    const found = host.querySelector<HTMLButtonElement>('[role="switch"]')
    if (!found) throw new Error('no Docker switch')
    return found
  }
  const capacity = (label: string) => {
    const field = dialog().querySelector<HTMLInputElement>(
      `input[aria-label="${label} capacity (GiB)"]`,
    )
    if (!field) throw new Error(`no ${label} field`)
    return field
  }
  const fill = (label: string, gib: number) => {
    const field = capacity(label)
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(
      field,
      String(gib),
    )
    field.dispatchEvent(new Event('input', { bubbles: true }))
  }
  return {
    host,
    written,
    button,
    dialog,
    toggle,
    capacity,
    fill,
    alert: () => host.querySelector('[role="alert"]')?.textContent,
    unmount: async () => {
      await act(async () => root.unmount())
      host.remove()
    },
  }
}

it('states what a new sandbox topic is created with', async () => {
  const page = await mount()
  try {
    expect(page.host.textContent).toContain('enabled for new sandbox topics')
    expect(page.host.textContent).toContain('root 8 GiB · docker working 32 GiB · volumes 8 GiB')
    expect(page.toggle().getAttribute('aria-checked')).toBe('true')
    expect(document.querySelector('[role="dialog"]')).toBeNull()
  } finally {
    await page.unmount()
  }
})

it('saves the Docker default on change, keeping the capacities', async () => {
  const page = await mount()
  try {
    await act(async () => page.toggle().click())
    expect(page.written).toEqual([{ ...stored, enabled: false }])
    expect(page.toggle().getAttribute('aria-checked')).toBe('false')
    expect(page.host.textContent).toContain('disabled for new sandbox topics')
  } finally {
    await page.unmount()
  }
})

it('puts the switch back and reports the section failure when the hub refuses', async () => {
  const page = await mount('the hub refused the default')
  try {
    await act(async () => page.toggle().click())
    expect(page.toggle().getAttribute('aria-checked')).toBe('true')
    expect(page.alert()).toBe('the hub refused the default')
  } finally {
    await page.unmount()
  }
})

it('saves edited capacities with the Docker default beside them', async () => {
  const page = await mount()
  try {
    await act(async () => page.button('Edit capacities').click())
    expect(page.capacity('Docker working data').value).toBe('32')
    await act(async () => page.fill('Docker working data', 40))
    await act(async () => page.button('Save', page.dialog()).click())
    expect(page.written).toEqual([
      { enabled: true, capacities: { ...stored.capacities, workingBytes: 40 * GIB } },
    ])
    expect(document.querySelector('[role="dialog"]')).toBeNull()
    expect(page.host.textContent).toContain('docker working 40 GiB')
  } finally {
    await page.unmount()
  }
})

it('keeps a refused capacity save in the dialog, with the error behind no backdrop', async () => {
  const page = await mount('working data cannot shrink')
  try {
    await act(async () => page.button('Edit capacities').click())
    await act(async () => page.fill('Docker volumes', 4))
    await act(async () => page.button('Save', page.dialog()).click())
    expect(page.dialog().querySelector('[role="alert"]')?.textContent).toBe(
      'working data cannot shrink',
    )
    expect(page.button('Save', page.dialog()).disabled).toBe(false)
    expect(page.host.textContent).toContain('volumes 8 GiB')
  } finally {
    await page.unmount()
  }
})
