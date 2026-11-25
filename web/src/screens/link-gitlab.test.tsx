// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import type { GitlabState } from '../api/types.ts'
import { type GitlabApi, LinkGitlab } from './link-gitlab.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const connected: GitlabState = {
  linked: true,
  connections: [
    {
      id: 1,
      name: 'Personal',
      instance: 'https://gitlab.com',
      accountId: 184,
      login: 'morgan',
      linkedAt: '',
      revision: 1,
      present: true,
    },
    {
      id: 2,
      name: 'Work',
      instance: 'https://code.example/gitlab',
      accountId: 184,
      login: 'morgan.dev',
      linkedAt: '',
      revision: 2,
      present: true,
    },
  ],
}

function apiFor(state = connected) {
  return {
    gitlab: vi.fn(async () => state),
    linkGitlab: vi.fn(async () => connected),
    renameGitlab: vi.fn(async () => connected),
    replaceGitlab: vi.fn(async () => connected),
    checkGitlab: vi.fn(async () => ({ id: 184, username: 'morgan' })),
    unlinkGitlab: vi.fn(async () => undefined),
  } satisfies GitlabApi
}

async function fill(label: string, value: string) {
  const input = document.querySelector<HTMLInputElement>(`[aria-label="${label}"]`)
  if (!input) throw new Error(`no input ${label}`)
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
  return input
}

async function mount(api: GitlabApi) {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () => root.render(<LinkGitlab api={api} />))
  const button = (name: string, within: ParentNode = document) => {
    const found = [...within.querySelectorAll<HTMLButtonElement>('button')].find(
      (candidate) => candidate.textContent === name,
    )
    if (!found) throw new Error(`no button ${name}`)
    return found
  }
  const click = async (name: string, within?: ParentNode) =>
    act(async () => button(name, within).click())
  const dialog = () => {
    const found = document.querySelector('[role="dialog"]')
    if (!found) throw new Error('no dialog')
    return found
  }
  return {
    host,
    button,
    click,
    dialog,
    unmount: async () => {
      await act(async () => root.unmount())
      host.remove()
    },
  }
}

it('adds a named PAT without any GitHub state and clears the secret before the next dialog', async () => {
  const api = apiFor({ linked: false, connections: [] })
  const page = await mount(api)
  try {
    expect(page.host.textContent).toContain('0 connections')
    await page.click('Add connection')
    expect(page.button('Link GitLab').disabled).toBe(true)
    expect(
      page.dialog().querySelector<HTMLInputElement>('[aria-label="Instance URL"]')?.value,
    ).toBe('https://gitlab.com')
    await fill('Connection name', ' Personal ')
    const secret = await fill('GitLab personal access token', ' fixture-secret ')
    expect(secret.type).toBe('password')
    expect(secret.autocomplete).toBe('off')
    expect(secret.closest('.field')?.textContent).toContain('Personal access token')
    await fill('Instance URL', ' https://code.example/gitlab ')
    await page.click('Link GitLab')
    expect(api.linkGitlab).toHaveBeenCalledWith(
      'https://code.example/gitlab',
      'fixture-secret',
      'Personal',
    )
    expect(document.querySelector('[role="dialog"]')).toBeNull()
    expect(page.host.textContent).not.toContain('fixture-secret')
    await page.click('Add connection')
    expect(page.dialog().querySelector<HTMLInputElement>('[type="password"]')?.value).toBe('')
    await page.click('Cancel')
  } finally {
    await page.unmount()
  }
})

it('lists instances independently and targets rename, check, replacement and removal by ID', async () => {
  const api = apiFor()
  const page = await mount(api)
  try {
    expect(page.host.textContent).toContain('@morgan · https://gitlab.com')
    expect(page.host.textContent).toContain('@morgan.dev · https://code.example/gitlab')
    const work = page.host.querySelector('[aria-label="Work"]')
    if (!work) throw new Error('no Work row')
    expect(page.button('Rename', work).classList.contains('btn')).toBe(false)
    await page.click('Rename', work)
    await fill('Connection name', 'Office')
    await page.click('Save')
    expect(api.renameGitlab).toHaveBeenCalledWith(2, 'Office')
    await page.click('Check', work)
    expect(api.checkGitlab).toHaveBeenCalledWith(2)
    expect(work.textContent).toContain('Checked @morgan')
    await page.click('Replace token', work)
    expect(page.dialog().textContent).toContain('@morgan.dev · https://code.example/gitlab')
    expect(page.dialog().querySelector('[aria-label="Instance URL"]')).toBeNull()
    expect(page.dialog().querySelector<HTMLInputElement>('[type="password"]')?.value).toBe('')
    await fill('GitLab personal access token', 'replacement')
    await page.click('Replace token', page.dialog())
    expect(api.replaceGitlab).toHaveBeenCalledWith(2, 'replacement')
    expect(work.textContent).not.toContain('Checked @morgan')
    await page.click('Remove', work)
    await page.click('Cancel')
    expect(api.unlinkGitlab).not.toHaveBeenCalled()
    await page.click('Remove', work)
    await page.click('Remove', page.dialog())
    expect(api.unlinkGitlab).toHaveBeenCalledWith(2)
    expect(page.host.querySelector('[aria-label="Work"]')).toBeNull()
    expect(page.host.querySelector('[aria-label="Personal"]')).not.toBeNull()
  } finally {
    await page.unmount()
  }
})

it('keeps token errors in the dialog and seals pending writes', async () => {
  const api = apiFor()
  let reject: (error: Error) => void = () => undefined
  api.replaceGitlab.mockImplementation(
    () =>
      new Promise((_resolve, refuse) => {
        reject = refuse
      }),
  )
  const page = await mount(api)
  try {
    await page.click('Replace token')
    await fill('GitLab personal access token', 'wrong-account')
    await page.click('Replace token', page.dialog())
    expect(page.button('Cancel').disabled).toBe(true)
    expect(page.button('Checking token…').disabled).toBe(true)
    expect(page.dialog().querySelector<HTMLInputElement>('[type="password"]')?.disabled).toBe(true)
    await act(async () => reject(new Error('GitLab connection instance and account must match')))
    expect(page.dialog().querySelector('[role="alert"]')?.textContent).toBe(
      'GitLab connection instance and account must match',
    )
    expect(page.button('Cancel').disabled).toBe(false)
    expect(page.host.textContent).toContain('2 connections')
    await page.click('Cancel')
  } finally {
    await page.unmount()
  }
})

it('shows check failures per connection and permits missing-token replacement', async () => {
  const api = apiFor({
    ...connected,
    connections: connected.connections.map((connection) => ({
      ...connection,
      present: connection.id !== 2,
    })),
  })
  api.checkGitlab.mockRejectedValueOnce(new Error('GitLab returned 401'))
  const page = await mount(api)
  try {
    const work = page.host.querySelector('[aria-label="Work"]')
    if (!work) throw new Error('no Work row')
    expect(work.textContent).toContain('token required')
    expect(page.button('Check', work).disabled).toBe(true)
    expect(page.button('Replace token', work).disabled).toBe(false)
    await page.click('Check')
    expect(page.host.textContent).toContain('GitLab returned 401')
    await page.click('Check')
    expect(page.host.textContent).not.toContain('GitLab returned 401')
    expect(page.host.textContent).toContain('Checked @morgan')
  } finally {
    await page.unmount()
  }
})

it('reports a failed state read instead of showing an empty list and retries', async () => {
  const api = apiFor()
  api.gitlab.mockRejectedValueOnce(new Error('Could not load GitLab connections'))
  const page = await mount(api)
  try {
    expect(page.host.querySelector('[role="alert"]')?.textContent).toBe(
      'Could not load GitLab connections',
    )
    expect(page.host.textContent).not.toContain('0 connections')
    await page.click('Retry')
    expect(api.gitlab).toHaveBeenCalledTimes(2)
    expect(page.host.textContent).toContain('2 connections')
  } finally {
    await page.unmount()
  }
})

it('disables checks during a pending check without blocking other connection edits', async () => {
  const api = apiFor()
  let finish: (user: { id: number; username: string }) => void = () => undefined
  api.checkGitlab.mockImplementation(
    () =>
      new Promise((resolve) => {
        finish = resolve
      }),
  )
  const page = await mount(api)
  try {
    const personal = page.host.querySelector('[aria-label="Personal"]')
    const work = page.host.querySelector('[aria-label="Work"]')
    if (!personal || !work) throw new Error('both connection rows are required')
    await page.click('Check', personal)
    expect(page.button('Checking…', personal).disabled).toBe(true)
    expect(page.button('Rename', personal).disabled).toBe(true)
    expect(page.button('Check', work).disabled).toBe(true)
    expect(page.button('Rename', work).disabled).toBe(false)
    await act(async () => finish({ id: 184, username: 'morgan' }))
    expect(page.button('Check', personal).disabled).toBe(false)
    expect(personal.textContent).toContain('Checked @morgan')
  } finally {
    await page.unmount()
  }
})
