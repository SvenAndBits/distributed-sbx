// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'

import type { Profile, ProfileState } from '../api/desktop.ts'
import { stubShell } from './hub-profiles.test-support.ts'
import { AddHubForm, aliasProblem, HubTabs, ManageHubs, useProfiles } from './hub-profiles.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const work: Profile = {
  host: 'hub-1a2b3c4d',
  url: 'https://hub.distributed.corp.example',
  alias: 'Work',
  color: 'blue',
}
const home: Profile = {
  host: 'hub-5e6f7a8b',
  url: 'https://reparium.eu',
  alias: 'Home',
  color: 'rose',
}
const both: ProfileState = { active: work.host, profiles: [work, home] }

afterEach(() => {
  globalThis.distributedDesktop = undefined
  vi.useRealTimers()
  document.body.replaceChildren()
})

function mount(element: ReactNode) {
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  act(() => root.render(element))
  return {
    container,
    render: (next: ReactNode) => act(() => root.render(next)),
    unmount: () => act(() => root.unmount()),
  }
}

/** Lets the bridge's promises and the renders they cause finish. */
async function settle() {
  for (let round = 0; round < 5; round++) await act(async () => {})
}

function button(name: string, within: ParentNode = document): HTMLButtonElement {
  const found = [...within.querySelectorAll('button')].find(
    (candidate) =>
      candidate.getAttribute('aria-label') === name || candidate.textContent?.trim() === name,
  )
  if (!found) throw new Error(`no button named ${name}`)
  return found
}

function type(label: string, value: string) {
  const field = document.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`)
  if (!field) throw new Error(`no field named ${label}`)
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(field, value)
    field.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

function alerts(): string[] {
  return [...document.querySelectorAll('[role="alert"]')].map((node) => node.textContent ?? '')
}

it('renders nothing without the desktop bridge', () => {
  let seen: ProfileState | undefined | 'unread' = 'unread'
  function Probe() {
    seen = useProfiles()
    return null
  }
  const page = mount(
    <>
      <Probe />
      <HubTabs state={both} />
    </>,
  )

  expect(seen).toBeUndefined()
  expect(page.container.innerHTML).toBe('')
})

it('reads the store and follows its pushes', async () => {
  const shell = stubShell(both)
  let seen: ProfileState | undefined
  function Probe() {
    seen = useProfiles()
    return null
  }
  mount(<Probe />)
  await settle()
  expect(seen).toEqual(both)

  await act(() => shell.profiles.update({ host: home.host, alias: 'Lab' }))
  expect(seen?.profiles[1]?.alias).toBe('Lab')
})

it('shows one tab per hub, the active one selected, and switches only on a click', async () => {
  const long = { ...home, alias: 'x'.repeat(40) }
  const shell = stubShell({ active: work.host, profiles: [work, long] })
  const page = mount(<HubTabs state={{ active: work.host, profiles: [work, long] }} />)

  const tabs = [...page.container.querySelectorAll<HTMLElement>('[role="tab"]')]
  expect(tabs.map((tab) => tab.textContent)).toEqual(['Work', 'x'.repeat(40)])
  expect(tabs.map((tab) => tab.getAttribute('aria-selected'))).toEqual(['true', 'false'])
  expect(tabs[1]?.title).toBe('reparium.eu')
  // A 40-character alias is cut by the tab, never by the store.
  expect(tabs[1]?.className).toContain('max-w-40')
  expect(tabs[1]?.querySelector('.truncate')?.textContent).toBe('x'.repeat(40))

  act(() => tabs[0]?.focus())
  act(() => {
    tabs[0]?.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }))
  })
  expect(shell.profiles.switch).not.toHaveBeenCalled()

  act(() => tabs[1]?.click())
  await settle()
  expect(shell.calls).toEqual([`switch ${home.host}`])
})

it('shows a refused switch beside the tabs', async () => {
  const shell = stubShell(both)
  // Rejected as Electron delivers it, with the channel in front of the problem.
  vi.mocked(shell.profiles.switch).mockRejectedValueOnce(
    new Error(
      "Error invoking remote method 'desktop:profiles-switch': Error: Could not load app://hub-5e6f7a8b/",
    ),
  )
  const page = mount(<HubTabs state={both} />)

  act(() => page.container.querySelectorAll<HTMLElement>('[role="tab"]')[1]?.click())
  await settle()

  expect(alerts()).toEqual(['Could not load app://hub-5e6f7a8b/'])
})

it('refuses an address or an alias before reserving anything', async () => {
  const shell = stubShell({ active: null, profiles: [] })
  mount(<AddHubForm taken={[]} />)

  expect(button('Connect').disabled).toBe(true)
  type('Hub address', 'ftp://hub.example')
  type('Alias', 'Home')
  type('Password', 'hunter2')
  await act(async () => button('Connect').click())
  await settle()
  expect(alerts()).toEqual(['Hub address must use HTTP or HTTPS'])

  type('Hub address', 'reparium.eu')
  type('Alias', 'x'.repeat(41))
  await act(async () => button('Connect').click())
  await settle()
  expect(alerts()).toEqual(['Alias must be 1–40 characters'])

  type('Alias', 'Ho\u0007me')
  await act(async () => button('Connect').click())
  await settle()
  expect(alerts()).toEqual(['Alias must not contain control characters'])

  expect(shell.calls).toEqual([])
})

it('counts an alias in code points and refuses every control character', () => {
  expect(aliasProblem('\u{1F600}'.repeat(40))).toBeUndefined()
  expect(aliasProblem('\u{1F600}'.repeat(41))).toBe('Alias must be 1–40 characters')
  expect(aliasProblem('Home\u0085')).toBe('Alias must not contain control characters')
  expect(aliasProblem('Ho\u007fme')).toBe('Alias must not contain control characters')
})

it('reserves, logs in with the reserved host, then commits', async () => {
  const shell = stubShell(both, (path) =>
    path === '/api/auth/password' ? { status: 200, body: { token: 't' } } : { status: 404 },
  )
  const added = vi.fn()
  mount(<AddHubForm taken={both.profiles} onAdded={added} />)

  type('Hub address', ' lab.example:8440/ ')
  type('Alias', '  Lab ')
  type('Password', 'hunter2')
  await act(async () => button('Connect').click())
  await settle()

  // Blue and rose are taken, so the first free colour is the default.
  expect(shell.calls).toEqual([
    'reserve https://lab.example:8440 Lab violet',
    'POST https://lab.example:8440/api/auth/password as hub-0a1b2c3d',
    'commit hub-0a1b2c3d',
  ])
  expect(added).toHaveBeenCalledOnce()
  expect(alerts()).toEqual([])
})

it('shows a refused reservation and logs in to nothing', async () => {
  const shell = stubShell(both)
  vi.mocked(shell.profiles.reserve).mockRejectedValueOnce(
    new Error('reparium.eu is already added as Home'),
  )
  mount(<AddHubForm taken={both.profiles} />)

  type('Hub address', 'https://reparium.eu')
  type('Alias', 'Again')
  type('Password', 'hunter2')
  await act(async () => button('Connect').click())
  await settle()

  expect(alerts()).toEqual(['reparium.eu is already added as Home'])
  expect(shell.request).not.toHaveBeenCalled()
  expect(shell.profiles.commit).not.toHaveBeenCalled()
})

it('shows a refused login, commits nothing and releases the reservation', async () => {
  const shell = stubShell({ active: null, profiles: [] }, () => ({
    status: 401,
    body: { error: 'wrong password' },
  }))
  mount(<AddHubForm taken={[]} />)

  type('Hub address', 'reparium.eu')
  type('Alias', 'Home')
  type('Password', 'nope')
  await act(async () => button('Connect').click())
  await settle()

  expect(alerts()).toEqual(['wrong password'])
  expect(shell.calls).toEqual([
    'reserve https://reparium.eu Home blue',
    'POST https://reparium.eu/api/auth/password as hub-0a1b2c3d',
    'remove hub-0a1b2c3d',
  ])
  expect(shell.state.profiles).toEqual([])
})

it('leaves a refused commit to the main process to roll back', async () => {
  const shell = stubShell(both, () => ({ status: 200, body: { token: 't' } }))
  vi.mocked(shell.profiles.commit).mockRejectedValueOnce(new Error('Alias Lab is already used'))
  mount(<AddHubForm taken={both.profiles} />)

  type('Hub address', 'lab.example')
  type('Alias', 'Lab')
  type('Password', 'hunter2')
  await act(async () => button('Connect').click())
  await settle()

  expect(alerts()).toEqual(['Alias Lab is already used'])
  // The main process rolled the commit back; the form removes nothing itself.
  expect(shell.calls.at(-1)).toBe('POST https://lab.example/api/auth/password as hub-0a1b2c3d')
  expect(shell.profiles.remove).not.toHaveBeenCalled()
})

it('disables the active hub’s trash while another hub exists', () => {
  stubShell(both)
  mount(<ManageHubs state={both} onAdd={() => {}} onCancel={() => {}} />)

  expect(button('Remove Work').disabled).toBe(true)
  expect(button('Remove Home').disabled).toBe(false)
})

it('enables the sole hub’s trash although it is the active one', () => {
  const sole = { active: work.host, profiles: [work] }
  stubShell(sole)
  mount(<ManageHubs state={sole} onAdd={() => {}} onCancel={() => {}} />)

  expect(button('Remove Work').disabled).toBe(false)
})

it('logs out of a hub with its own cookies, then removes it', async () => {
  const shell = stubShell(both)
  mount(<ManageHubs state={both} onAdd={() => {}} onCancel={() => {}} />)

  await act(async () => button('Remove Home').click())
  expect(document.body.textContent).toContain('Remove Home?')
  await act(async () => button('Remove').click())
  await settle()

  expect(shell.calls).toEqual([
    'POST https://reparium.eu/api/auth/logout as hub-5e6f7a8b',
    `remove ${home.host}`,
  ])
})

it('offers Remove anyway when the logout fails, and it removes without logging out', async () => {
  const shell = stubShell(both, () => ({ status: 502, body: { error: 'connection refused' } }))
  mount(<ManageHubs state={both} onAdd={() => {}} onCancel={() => {}} />)

  await act(async () => button('Remove Home').click())
  await act(async () => button('Remove').click())
  await settle()

  expect(alerts()).toEqual(['Could not log out of reparium.eu: connection refused'])
  expect(shell.profiles.remove).not.toHaveBeenCalled()

  await act(async () => button('Remove anyway').click())
  await settle()

  expect(shell.calls).toEqual([
    'POST https://reparium.eu/api/auth/logout as hub-5e6f7a8b',
    `remove ${home.host}`,
  ])
})

it('writes an alias once typing pauses and a colour at once', async () => {
  vi.useFakeTimers()
  const shell = stubShell(both)
  mount(<ManageHubs state={both} onAdd={() => {}} onCancel={() => {}} />)

  type('Alias for Home', 'Hom')
  type('Alias for Home', 'House')
  act(() => vi.advanceTimersByTime(299))
  expect(shell.profiles.update).not.toHaveBeenCalled()
  await act(async () => vi.advanceTimersByTime(1))
  expect(shell.calls).toEqual([`update {"host":"${home.host}","alias":"House"}`])

  const violet = [
    ...document.querySelectorAll<HTMLElement>('[aria-label="Colour for Home"] [role="radio"]'),
  ].find((radio) => radio.textContent === 'violet')
  await act(async () => violet?.click())
  expect(shell.calls.at(-1)).toBe(`update {"host":"${home.host}","color":"violet"}`)
})

it('says why an alias is refused and does not write it', async () => {
  vi.useFakeTimers()
  const shell = stubShell(both)
  mount(<ManageHubs state={both} onAdd={() => {}} onCancel={() => {}} />)

  type('Alias for Home', '   ')
  await act(async () => vi.advanceTimersByTime(300))

  expect(alerts()).toEqual(['Alias must be 1–40 characters'])
  expect(shell.profiles.update).not.toHaveBeenCalled()
})

it('writes a pending alias when the dialog closes inside the pause', async () => {
  vi.useFakeTimers()
  const shell = stubShell(both)
  const page = mount(<ManageHubs state={both} onAdd={() => {}} onCancel={() => {}} />)

  type('Alias for Home', 'House')
  page.unmount()

  expect(shell.calls).toEqual([`update {"host":"${home.host}","alias":"House"}`])
})
