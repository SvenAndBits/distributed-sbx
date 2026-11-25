// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'

import type { Profile } from './api/desktop.ts'
import { App } from './app.tsx'
import { stubShell } from './ui/hub-profiles.test-support.ts'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
// jsdom has no media queries; theme subscription only needs their event surface.
Object.assign(window, {
  matchMedia: (media: string) => Object.assign(new EventTarget(), { media, matches: false }),
})

const work: Profile = {
  host: 'hub-1a2b3c4d',
  url: 'https://hub.distributed.corp.example',
  alias: 'Work',
  color: 'blue',
}

const home: Profile = {
  host: 'hub-5e6f7a8b',
  url: 'https://home.example',
  alias: 'Home',
  color: 'rose',
}

/** Puts the page at a profile's origin, as the shell serves it; `location.host` is the profile host. */
function pageAt(host: string) {
  const { jsdom } = globalThis as typeof globalThis & {
    jsdom: { reconfigure(options: { url: string }): void }
  }
  jsdom.reconfigure({ url: `http://${host}/` })
}

/** A hub that has nobody logged in, and accepts a logout. */
function loggedOut(path: string) {
  return path === '/api/auth/state'
    ? { status: 200, body: { authenticated: false } }
    : { status: 200, body: {} }
}

afterEach(() => {
  pageAt('localhost:3000')
  globalThis.distributedDesktop = undefined
  localStorage.clear()
  document.body.replaceChildren()
})

async function mountApp() {
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  await act(async () => root.render(<App />))
  for (let round = 0; round < 5; round++) await act(async () => {})
  return container
}

function button(name: string): HTMLButtonElement {
  const found = [...document.querySelectorAll('button')].find(
    (candidate) =>
      candidate.getAttribute('aria-label') === name || candidate.textContent?.trim() === name,
  )
  if (!found) throw new Error(`no button named ${name}`)
  return found
}

async function settle() {
  for (let round = 0; round < 5; round++) await act(async () => {})
}

it('shows the Add hub screen in the shell with no profiles', async () => {
  const shell = stubShell({ active: null, profiles: [] })
  const page = await mountApp()

  expect(page.querySelector('input[aria-label="Hub address"]')).not.toBeNull()
  expect(page.querySelector('input[aria-label="Alias"]')).not.toBeNull()
  expect(page.querySelector('[role="tab"]')).toBeNull()
  expect(shell.profiles.adopt).not.toHaveBeenCalled()
})

it('renders only the title bar until the store answers', async () => {
  const shell = stubShell({ active: null, profiles: [] })
  shell.profiles.list = () => new Promise(() => {})
  const page = await mountApp()

  expect(page.querySelector('main')).toBeNull()
  expect(page.querySelector('input')).toBeNull()
})

it('builds the client on the active profile and offers no other hub at login', async () => {
  pageAt(work.host)
  localStorage.setItem('distributed.hub', 'https://stale.example')
  const shell = stubShell({ active: work.host, profiles: [work] }, loggedOut)
  const page = await mountApp()

  expect(shell.calls).toContain('GET https://hub.distributed.corp.example/api/auth/state as page')
  expect(shell.calls.some((call) => call.includes('stale.example'))).toBe(false)
  expect(page.querySelector('input[aria-label="Password"]')).not.toBeNull()
  expect(page.textContent).toContain('https://hub.distributed.corp.example')
  expect(page.textContent).not.toContain('not this hub?')
  expect(page.querySelector('[role="tab"]')?.textContent).toBe('Work')
  expect(shell.profiles.adopt).not.toHaveBeenCalled()
})

it('builds the client on the page’s own profile while active still names another', async () => {
  // The main process writes `active` once the window has loaded the new
  // origin, so a page that has just loaded can still read the previous one.
  pageAt(work.host)
  const shell = stubShell({ active: home.host, profiles: [work, home] }, loggedOut)
  await mountApp()

  expect(shell.calls).toContain('GET https://hub.distributed.corp.example/api/auth/state as page')
  expect(shell.calls.some((call) => call.includes('home.example'))).toBe(false)
})

it('adopts an address stored before profiles existed', async () => {
  pageAt('distributed')
  localStorage.setItem('distributed.hub', 'https://old.example:8443/')
  const shell = stubShell({ active: null, profiles: [] }, loggedOut)
  await mountApp()

  expect(shell.calls[0]).toBe('adopt https://old.example:8443 old.example blue')
  expect(shell.calls).toContain('GET https://old.example:8443/api/auth/state as page')
  expect(localStorage.getItem('distributed.hub')).toBe('https://old.example:8443/')
})

it('offers a stored address that is not one on the Add hub screen', async () => {
  localStorage.setItem('distributed.hub', 'ftp://old.example')
  const shell = stubShell({ active: null, profiles: [] })
  const page = await mountApp()

  expect(shell.profiles.adopt).not.toHaveBeenCalled()
  expect(page.querySelector<HTMLInputElement>('input[aria-label="Hub address"]')?.value).toBe(
    'ftp://old.example',
  )
})

it('shows why a stored address was not adopted under the Add hub form', async () => {
  pageAt('distributed')
  localStorage.setItem('distributed.hub', 'https://old.example')
  const shell = stubShell({ active: null, profiles: [] })
  vi.mocked(shell.profiles.adopt).mockRejectedValueOnce(
    new Error('the hub address must name a host'),
  )
  const page = await mountApp()

  expect(page.querySelector<HTMLInputElement>('input[aria-label="Hub address"]')?.value).toBe(
    'https://old.example',
  )
  expect(page.querySelector('[role="alert"]')?.textContent).toBe(
    'Could not add the stored hub address: the hub address must name a host',
  )
})

it('lands on the Add hub screen after removing the sole hub', async () => {
  pageAt(work.host)
  const shell = stubShell({ active: work.host, profiles: [work] }, loggedOut)
  const page = await mountApp()

  await act(async () => button('Manage hubs').click())
  await act(async () => button('Remove Work').click())
  await act(async () => button('Remove').click())
  await settle()

  expect(shell.calls.slice(-2)).toEqual([
    'POST https://hub.distributed.corp.example/api/auth/logout as hub-1a2b3c4d',
    `remove ${work.host}`,
  ])
  expect(page.querySelector('input[aria-label="Hub address"]')).not.toBeNull()
  expect(page.querySelector('[role="tab"]')).toBeNull()
})

it('keeps the address screen in a browser', async () => {
  const page = await mountApp()

  expect(page.textContent).toContain('Where is your hub?')
  expect(page.querySelector('[role="tab"]')).toBeNull()
})
