import { vi } from 'vitest'

import type { DesktopProfiles, Profile, ProfileColor, ProfileState } from '../api/desktop.ts'

type Input = { url: string; alias: string; color: ProfileColor }
type Change = { host: string; alias?: string; color?: ProfileColor }

/** What a stubbed hub answers one request with. */
export interface Answer {
  status: number
  body?: unknown
}

/**
 * A desktop bridge with an in-memory profile store, for the renderer's side of
 * hub profiles. `calls` is every profile operation and hub request in order,
 * which is what the add and remove flows are judged by.
 */
export function stubShell(
  initial: ProfileState,
  answer: (path: string, method: string) => Answer = () => ({ status: 200, body: {} }),
) {
  let state = initial
  const listeners = new Set<(state: ProfileState) => void>()
  const calls: string[] = []
  const publish = (next: ProfileState) => {
    state = next
    for (const listener of listeners) listener(state)
  }
  let reserved: Profile | undefined

  const profiles: DesktopProfiles = {
    list: vi.fn(async () => state),
    reserve: vi.fn(async (input: Input) => {
      calls.push(`reserve ${input.url} ${input.alias} ${input.color}`)
      const profile = { host: 'hub-0a1b2c3d', ...input }
      reserved = profile
      return profile
    }),
    commit: vi.fn(async (host: string) => {
      calls.push(`commit ${host}`)
      if (reserved?.host !== host) throw new Error(`No reservation for ${host}`)
      const profile = reserved
      publish({ active: host, profiles: [...state.profiles, profile] })
      return profile
    }),
    adopt: vi.fn(async (input: Input) => {
      calls.push(`adopt ${input.url} ${input.alias} ${input.color}`)
      const profile = { host: 'distributed', ...input }
      publish({ active: profile.host, profiles: [profile] })
      return profile
    }),
    switch: vi.fn(async (host: string) => {
      calls.push(`switch ${host}`)
    }),
    update: vi.fn(async (change: Change) => {
      calls.push(`update ${JSON.stringify(change)}`)
      publish({
        ...state,
        profiles: state.profiles.map((p) => (p.host === change.host ? { ...p, ...change } : p)),
      })
    }),
    remove: vi.fn(async (host: string) => {
      calls.push(`remove ${host}`)
      if (reserved?.host === host && !state.profiles.some((p) => p.host === host)) {
        reserved = undefined
        return
      }
      const profiles = state.profiles.filter((p) => p.host !== host)
      publish({ active: state.active === host ? null : state.active, profiles })
    }),
    onChange: vi.fn((listener: (state: ProfileState) => void) => {
      listeners.add(listener)
      return () => listeners.delete(listener)
    }),
  }

  const request = vi.fn(
    async (input: { url: string; method: string; profile?: string; body?: ArrayBuffer }) => {
      const path = new URL(input.url).pathname
      calls.push(`${input.method} ${input.url} as ${input.profile ?? 'page'}`)
      const answered = answer(path, input.method)
      return {
        status: answered.status,
        statusText: '',
        headers: [['content-type', 'application/json']] as [string, string][],
        body: new TextEncoder().encode(JSON.stringify(answered.body ?? {})).buffer,
      }
    },
  )

  const refused = async (): Promise<never> => {
    throw new Error('Unexpected desktop bridge call')
  }
  globalThis.distributedDesktop = {
    request,
    openStream: vi.fn(refused),
    download: refused,
    writeText: vi.fn(),
    readClipboardImage: vi.fn(),
    openExternal: vi.fn(),
    googleOAuthRedirectURI: vi.fn(),
    googleOAuth: vi.fn(),
    cancelGoogleOAuth: vi.fn(),
    setTitleBarTheme: vi.fn(async () => undefined),
    profiles,
  }

  return {
    profiles,
    request,
    calls,
    get state() {
      return state
    },
  }
}
