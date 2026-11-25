// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import type { HubClient } from '../api/client.ts'
import type { RegistryCredentialStatus } from '../api/types.ts'
import { RegistryCredentials } from './settings-screen.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

type Api = Pick<HubClient, 'setRegistryCredential' | 'clearRegistryCredential'>

async function mount(
  registries: RegistryCredentialStatus[] | undefined,
  answers: Partial<Api> = {},
) {
  const saved: [string, string, string][] = []
  const cleared: string[] = []
  let changes = 0
  const api: Api = {
    setRegistryCredential: async (host, username, token) => {
      saved.push([host, username, token])
      if (answers.setRegistryCredential) return answers.setRegistryCredential(host, username, token)
      return { host, username }
    },
    clearRegistryCredential: async (host) => {
      cleared.push(host)
      if (answers.clearRegistryCredential) await answers.clearRegistryCredential(host)
    },
  }
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () =>
    root.render(
      <RegistryCredentials
        registries={registries}
        api={api}
        onChange={async () => {
          changes++
        }}
      />,
    ),
  )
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
  const field = (label: string) => {
    const found = dialog().querySelector<HTMLInputElement>(`[aria-label="${label}"]`)
    if (!found) throw new Error(`no field ${label}`)
    return found
  }
  const type = (label: string, value: string) => {
    const input = field(label)
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  }
  const menuItem = async (name: string) => {
    const found = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find(
      (candidate) => candidate.textContent === name,
    )
    if (!found) throw new Error(`no menu item ${name}`)
    await act(async () => found.click())
  }
  return {
    host,
    saved,
    cleared,
    changes: () => changes,
    alert: () => host.querySelector('[role="alert"]')?.textContent,
    button,
    dialog,
    field,
    type,
    menuItem,
    open: async (name: string) => {
      const trigger = button(name)
      await act(async () => {
        trigger.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }))
        trigger.click()
      })
    },
    unmount: async () => {
      await act(async () => root.unmount())
      host.remove()
    },
  }
}

it('asks the hub before it states a count', async () => {
  const page = await mount(undefined)
  try {
    expect(page.host.textContent).toBe('Asking the hub…')
    expect(document.querySelector('button')).toBeNull()
  } finally {
    await page.unmount()
  }
})

it('offers the first credential as the primary action and stores exactly what was typed', async () => {
  const page = await mount([])
  try {
    expect(page.host.textContent).toContain('No registry credential')
    expect(page.button('Add credential').className).toContain('btn-primary')
    await act(async () => page.button('Add credential').click())
    await act(async () => {
      page.type('Registry username', 'octocat')
      page.type('Registry personal access token', 'ghp_token')
    })
    await act(async () => page.button('Save credential', page.dialog()).click())
    expect(page.saved).toEqual([['ghcr.io', 'octocat', 'ghp_token']])
    expect(page.changes()).toBe(1)
    expect(document.querySelector('[role="dialog"]')).toBeNull()
  } finally {
    await page.unmount()
  }
})

it('states each stored host and username, and counts them', async () => {
  const page = await mount([
    { host: 'docker.io', username: 'octocat' },
    { host: 'ghcr.io', username: 'acme' },
  ])
  try {
    expect(page.host.textContent).toContain('2 registries')
    expect(page.host.textContent).toContain('docker.io · octocat')
    expect(page.host.textContent).toContain('ghcr.io · acme')
    expect(page.button('Add credential').className).not.toContain('btn-primary')
  } finally {
    await page.unmount()
  }
})

it('replaces a stored token against the stored host, which it will not let be edited', async () => {
  const page = await mount([{ host: 'ghcr.io', username: 'acme' }])
  try {
    await page.open('Actions for ghcr.io')
    await page.menuItem('Replace token')
    expect(page.field('Registry host').value).toBe('ghcr.io')
    expect(page.field('Registry host').readOnly).toBe(true)
    expect(page.field('Registry username').value).toBe('acme')
    await act(async () => page.type('Registry personal access token', 'ghp_second'))
    await act(async () => page.button('Save credential', page.dialog()).click())
    expect(page.saved).toEqual([['ghcr.io', 'acme', 'ghp_second']])
    expect(page.changes()).toBe(1)
  } finally {
    await page.unmount()
  }
})

it('keeps a refused save in the dialog, with the error the page cannot show', async () => {
  const page = await mount([], {
    setRegistryCredential: async () => {
      throw new Error('the registry refused the token')
    },
  })
  try {
    await act(async () => page.button('Add credential').click())
    await act(async () => {
      page.type('Registry username', 'octocat')
      page.type('Registry personal access token', 'ghp_token')
    })
    await act(async () => page.button('Save credential', page.dialog()).click())
    expect(page.dialog().querySelector('[role="alert"]')?.textContent).toBe(
      'the registry refused the token',
    )
    expect(page.button('Save credential', page.dialog()).disabled).toBe(false)
    expect(page.changes()).toBe(0)
  } finally {
    await page.unmount()
  }
})

it('removes a stored credential from its own menu', async () => {
  const page = await mount([{ host: 'ghcr.io', username: 'acme' }])
  try {
    await page.open('Actions for ghcr.io')
    await page.menuItem('Remove')
    expect(page.cleared).toEqual(['ghcr.io'])
    expect(page.changes()).toBe(1)
  } finally {
    await page.unmount()
  }
})

it('reports a refused removal under its own card, and offers the menu again', async () => {
  const page = await mount([{ host: 'ghcr.io', username: 'acme' }], {
    clearRegistryCredential: async () => {
      throw new Error('the hub refused')
    },
  })
  try {
    await page.open('Actions for ghcr.io')
    await page.menuItem('Remove')
    expect(page.alert()).toBe('the hub refused')
    expect(page.changes()).toBe(0)
    expect(page.button('Actions for ghcr.io').disabled).toBe(false)
  } finally {
    await page.unmount()
  }
})
