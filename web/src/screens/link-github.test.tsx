// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import { ApiError } from '../api/client.ts'
import type { DevicePoll, DeviceStart, GithubPause, GithubState } from '../api/types.ts'
import { when } from '../ui/format.ts'
import { type GithubApi, LinkGithub } from './link-github.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const start: DeviceStart = {
  userCode: 'WDJB-MJHT',
  verificationUri: 'https://github.com/login/device',
  expiresIn: 900,
  interval: 0.01,
}

const connected: GithubState = {
  linked: true,
  deviceFlow: true,
  connections: [
    {
      id: 1,
      name: 'Work',
      login: 'someone',
      kind: 'pat',
      linkedAt: '',
      revision: 1,
      present: true,
      pauses: [],
    },
  ],
}
const empty = (deviceFlow = true): GithubState => ({ linked: false, deviceFlow, connections: [] })

it.each([
  ['core', 'primary', true, 'REST core · primary rate limit'],
  ['shared', 'secondary', true, 'all GitHub requests · secondary rate limit'],
  ['unknown', 'unknown', false, 'resource unknown · rate limit kind unknown'],
] as const)(
  'shows %s pauses without unlinking credentials',
  async (resource, kind, deadlineKnown, text) => {
    const pause: GithubPause = {
      resource,
      kind,
      deadlineKnown,
      retryAt: new Date(Date.now() + 60_000).toISOString(),
    }
    const state = {
      ...connected,
      connections: connected.connections.map((connection) => ({ ...connection, pauses: [pause] })),
    }
    const view = await mount(state, fakeApi([]).api)
    try {
      expect(view.host.textContent).toContain(`Work: ${text}`)
      expect(view.host.textContent).toContain(when(pause.retryAt))
      expect(view.host.textContent).not.toContain('token required')
      expect(view.button('Check').disabled).toBe(false)
      if (!deadlineKnown) expect(view.host.textContent).toContain('reset unknown · next attempt')
      await view.rerender({
        ...state,
        connections: state.connections.map((connection) => ({
          ...connection,
          pauses: [{ ...pause, retryAt: new Date(Date.now() - 1).toISOString() }],
        })),
      })
      expect(view.host.textContent).not.toContain('rate limit')
      await view.rerender(connected)
      expect(view.host.textContent).not.toContain('rate limit')
    } finally {
      await view.unmount()
    }
  },
)

function fakeApi(polls: DevicePoll[]) {
  const calls: string[] = []
  const api: GithubApi = {
    linkGithub: async (token, name) => {
      calls.push(`link ${token}${name ? ` ${name}` : ''}`)
      return connected
    },
    unlinkGithub: async () => {
      calls.push('unlink')
    },
    renameGithub: async (id, name) => {
      calls.push(`rename ${id} ${name}`)
      return connected
    },
    replaceGithub: async (id, token) => {
      calls.push(`replace ${id} ${token}`)
      return connected
    },
    checkGithub: async (id) => {
      calls.push(`check ${id}`)
      return { login: 'someone' }
    },
    cancelDeviceFlow: async () => {
      calls.push('cancel')
    },
    startDeviceFlow: async (options) => {
      calls.push(options?.id ? `start ${options.id}` : 'start')
      return start
    },
    pollDeviceFlow: async () => {
      calls.push('poll')
      const next = polls.shift()
      if (!next) throw new Error('polled past the script')
      return next
    },
  }
  return { api, calls }
}

async function fill(label: string, value: string) {
  const input = document.querySelector<HTMLInputElement>(`[aria-label="${label}"]`)
  if (!input) throw new Error(`no input ${label}`)
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

async function mount(github: GithubState, api: GithubApi) {
  const changes: number[] = []
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const rerender = (state: GithubState) =>
    act(async () =>
      root.render(
        <LinkGithub
          github={state}
          api={api}
          onChange={async () => {
            changes.push(1)
          }}
          onFailure={() => undefined}
        />,
      ),
    )
  await rerender(github)
  const button = (name: string) => {
    const found = [...document.querySelectorAll<HTMLButtonElement>('button')].find(
      (candidate) => (candidate.getAttribute('aria-label') ?? candidate.textContent) === name,
    )
    if (!found) throw new Error(`no button ${name}`)
    return found
  }
  const dialog = () => document.querySelector('[role="dialog"]')
  return {
    host,
    changes,
    button,
    dialog,
    rerender,
    unmount: async () => {
      await act(async () => root.unmount())
      host.remove()
    },
  }
}

it('opens the dialog on the authorize way and the footer follows the tab', async () => {
  const { api } = fakeApi([])
  const page = await mount(empty(), api)
  try {
    expect(page.dialog()).toBeNull()
    await act(async () => page.button('Add connection').click())
    expect(page.dialog()?.getAttribute('aria-label')).toBe('Add GitHub connection')
    expect(page.button('Authorize on GitHub').disabled).toBe(false)
    const tab = [...document.querySelectorAll<HTMLElement>('[role="tab"]')].find(
      (candidate) => candidate.textContent === 'Paste a token',
    )
    if (!tab) throw new Error('no token tab')
    await act(async () => tab.click())
    expect(page.button('Link GitHub').disabled).toBe(true)
  } finally {
    await page.unmount()
  }
})

it('opens on the token way without an OAuth app, and says what authorizing needs', async () => {
  const { api, calls } = fakeApi([])
  const page = await mount(empty(false), api)
  try {
    await act(async () => page.button('Add connection').click())
    const tab = (name: string) => {
      const found = [...document.querySelectorAll<HTMLElement>('[role="tab"]')].find(
        (candidate) => candidate.textContent === name,
      )
      if (!found) throw new Error(`no tab ${name}`)
      return found
    }
    expect(tab('Paste a token').getAttribute('aria-selected')).toBe('true')
    expect(page.button('Link GitHub')).toBeDefined()

    await act(async () => tab('Authorize').click())
    expect(page.dialog()?.textContent).toContain('DISTRIBUTED_GITHUB_CLIENT_ID=<client-id>')
    expect(page.button('Authorize on GitHub').disabled).toBe(true)
    expect(calls).toEqual([])
  } finally {
    await page.unmount()
  }
})

it('polls from inside the dialog and tells the screen once the hub says linked', async () => {
  vi.useFakeTimers()
  const { api, calls } = fakeApi([{ state: 'pending' }, { state: 'linked' }])
  const page = await mount(empty(), api)
  try {
    await act(async () => page.button('Add connection').click())
    await act(async () => page.button('Authorize on GitHub').click())
    expect(page.dialog()?.textContent).toContain('WDJB-MJHT')
    expect(page.button('Waiting for GitHub…').disabled).toBe(true)
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20)
    })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20)
    })
    expect(calls).toEqual(['start', 'poll', 'poll'])
    expect(page.changes).toHaveLength(1)
    expect(page.dialog()).toBeNull()
  } finally {
    vi.useRealTimers()
    await page.unmount()
  }
})

it('keeps a refused token in the dialog with the reason', async () => {
  const { api } = fakeApi([])
  api.linkGithub = async () => {
    throw new Error('that token has no repo scope')
  }
  const page = await mount(empty(false), api)
  try {
    await act(async () => page.button('Add connection').click())
    const field = document.querySelector<HTMLInputElement>('[aria-label="GitHub token"]')
    if (!field) throw new Error('no token field')
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(
        field,
        'ghp_x',
      )
      field.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await act(async () => page.button('Link GitHub').click())
    expect(page.dialog()?.querySelector('[role="alert"]')?.textContent).toBe(
      'that token has no repo scope',
    )
    expect(page.changes).toHaveLength(0)
  } finally {
    await page.unmount()
  }
})

it('names the linked account and unlinks from its row', async () => {
  const { api, calls } = fakeApi([])
  const page = await mount(connected, api)
  try {
    expect(page.host.textContent).toContain('Work')
    expect(page.host.textContent).toContain('@someone · pat')
    await act(async () => page.button('Remove').click())
    await act(async () =>
      document.querySelector<HTMLButtonElement>('[role="dialog"] .btn-danger')?.click(),
    )
    expect(calls).toEqual(['unlink'])
    expect(page.changes).toHaveLength(1)
  } finally {
    await page.unmount()
  }
})

it('polls at the pace GitHub sets, and does not reopen the dialog after the link', async () => {
  vi.useFakeTimers()
  const { api, calls } = fakeApi([{ state: 'pending', interval: 0.03 }, { state: 'linked' }])
  const page = await mount(empty(), api)
  try {
    await act(async () => page.button('Add connection').click())
    await act(async () => page.button('Authorize on GitHub').click())
    // Nothing before the first interval has passed.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5)
    })
    expect(calls).toEqual(['start'])
    await act(async () => {
      await vi.advanceTimersByTimeAsync(6)
    })
    expect(calls).toEqual(['start', 'poll'])
    // GitHub widened the pace to 30 ms: the old 10 ms would have polled by now.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15)
    })
    expect(calls).toEqual(['start', 'poll'])
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20)
    })
    expect(calls).toEqual(['start', 'poll', 'poll'])
    expect(page.changes).toHaveLength(1)
    // The hub answers linked; then unlinking must not find the dialog open.
    await page.rerender(connected)
    expect(page.dialog()).toBeNull()
    await page.rerender(empty())
    expect(page.dialog()).toBeNull()
    expect(page.button('Add connection')).toBeDefined()
  } finally {
    vi.useRealTimers()
    await page.unmount()
  }
})

it('starts over after a cancelled code, and stops asking the hub', async () => {
  vi.useFakeTimers()
  const { api, calls } = fakeApi([{ state: 'pending' }])
  const page = await mount(empty(), api)
  try {
    await act(async () => page.button('Add connection').click())
    await act(async () => page.button('Authorize on GitHub').click())
    await act(async () => page.button('Cancel').click())
    expect(page.dialog()).toBeNull()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50)
    })
    expect(calls).toEqual(['start', 'cancel'])
    await act(async () => page.button('Add connection').click())
    expect(page.dialog()?.textContent).not.toContain('WDJB-MJHT')
    expect(page.button('Authorize on GitHub').disabled).toBe(false)
  } finally {
    vi.useRealTimers()
    await page.unmount()
  }
})

it('adds a named PAT while another connection is already linked', async () => {
  const { api, calls } = fakeApi([])
  const page = await mount({ ...connected, deviceFlow: false }, api)
  try {
    await act(async () => page.button('Add connection').click())
    await page.rerender({ ...connected, deviceFlow: false })
    expect(page.dialog()).not.toBeNull()
    await fill('Connection name', 'Personal')
    await fill('GitHub token', 'second-pat')
    await act(async () => page.button('Link GitHub').click())
    expect(calls).toEqual(['link second-pat Personal'])
    expect(page.changes).toHaveLength(1)
    expect(page.dialog()).toBeNull()
  } finally {
    await page.unmount()
  }
})

it('renames, checks, and replaces the selected PAT', async () => {
  const { api, calls } = fakeApi([])
  const page = await mount(connected, api)
  try {
    await act(async () => page.button('Rename').click())
    await fill('Connection name', 'Office')
    await act(async () => page.button('Save').click())
    await act(async () => page.button('Check').click())
    expect(page.host.textContent).toContain('Checked @someone')
    await act(async () => page.button('Replace token').click())
    await fill('GitHub token', 'replacement')
    await act(async () => page.button('Link GitHub').click())
    expect(calls).toEqual(['rename 1 Office', 'check 1', 'replace 1 replacement'])
    expect(page.host.textContent).not.toContain('Checked @someone')
  } finally {
    await page.unmount()
  }
})

it('targets OAuth reauthorization and cancels its server flow', async () => {
  const { api, calls } = fakeApi([])
  const page = await mount(
    {
      ...connected,
      connections: connected.connections.map((connection) => ({ ...connection, kind: 'oauth' })),
    },
    api,
  )
  try {
    await act(async () => page.button('Re-authorize').click())
    await act(async () => page.button('Authorize on GitHub').click())
    await act(async () => page.button('Cancel').click())
    expect(calls).toEqual(['start 1', 'cancel'])
    expect(page.dialog()).toBeNull()
  } finally {
    await page.unmount()
  }
})

it('shows missing migrated credentials and permits replacement', async () => {
  const { api } = fakeApi([])
  const page = await mount(
    {
      ...connected,
      linked: false,
      connections: connected.connections.map((connection) => ({ ...connection, present: false })),
    },
    api,
  )
  try {
    expect(page.host.textContent).toContain('token required')
    expect(page.button('Check').disabled).toBe(true)
    expect(page.button('Replace token').disabled).toBe(false)
  } finally {
    await page.unmount()
  }
})

it('waits for a late start response before releasing its cancelled flow', async () => {
  const { api, calls } = fakeApi([])
  let release: (value: DeviceStart) => void = () => undefined
  api.startDeviceFlow = () =>
    new Promise((resolve) => {
      release = resolve
    })
  const page = await mount(connected, api)
  try {
    await act(async () => page.button('Add connection').click())
    await act(async () => page.button('Authorize on GitHub').click())
    await act(async () => page.button('Cancel').click())
    expect(page.dialog()).not.toBeNull()
    await act(async () => release(start))
    expect(calls).toEqual(['cancel'])
    expect(page.dialog()).toBeNull()
  } finally {
    await page.unmount()
  }
})

it('keeps a flow available when cancellation fails and permits retry', async () => {
  const { api, calls } = fakeApi([])
  let refuse = true
  api.cancelDeviceFlow = async () => {
    calls.push('cancel')
    if (refuse) throw new Error('Could not cancel GitHub authorization')
  }
  const page = await mount(empty(), api)
  try {
    await act(async () => page.button('Add connection').click())
    await act(async () => page.button('Authorize on GitHub').click())
    await act(async () => page.button('Cancel').click())
    expect(page.dialog()?.textContent).toContain(start.userCode)
    expect(page.dialog()?.querySelector('[role="alert"]')?.textContent).toContain(
      'Could not cancel',
    )
    refuse = false
    await act(async () => page.button('Cancel').click())
    expect(calls).toEqual(['start', 'cancel', 'cancel'])
    expect(page.dialog()).toBeNull()
  } finally {
    await page.unmount()
  }
})

it('explicitly cancels a pending authorization after a start conflict before retrying', async () => {
  const { api, calls } = fakeApi([])
  let pending = true
  api.startDeviceFlow = async () => {
    calls.push('start')
    if (pending) throw new ApiError(409, 'GitHub authorization is already pending')
    return start
  }
  api.cancelDeviceFlow = async () => {
    calls.push('cancel')
    pending = false
  }
  const page = await mount(connected, api)
  try {
    await act(async () => page.button('Add connection').click())
    await act(async () => page.button('Authorize on GitHub').click())
    expect(page.dialog()?.textContent).toContain('GitHub authorization is already pending')
    expect(page.button('Authorize on GitHub').disabled).toBe(true)
    expect(calls).toEqual(['start'])
    await act(async () => page.button('Cancel authorization').click())
    expect(page.dialog()?.querySelector('[role="alert"]')).toBeNull()
    expect(page.button('Authorize on GitHub').disabled).toBe(false)
    await act(async () => page.button('Authorize on GitHub').click())
    expect(page.dialog()?.textContent).toContain(start.userCode)
    expect(calls).toEqual(['start', 'cancel', 'start'])
  } finally {
    await page.unmount()
  }
})
