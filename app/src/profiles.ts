/**
 * The hub profiles the desktop app knows: one `app://<host>` origin per hub,
 * each bound to its hub for life. Pure state transitions over the
 * `profiles.json` document; `profile-store.ts` owns the file.
 */

export const profileColors = ['blue', 'violet', 'rose', 'sand'] as const
export type ProfileColor = (typeof profileColors)[number]

export interface Profile {
  host: string
  url: string
  alias: string
  color: ProfileColor
}

export interface ProfileState {
  active: string | null
  profiles: Profile[]
}

export interface ProfileInput {
  url: string
  alias: string
  color: ProfileColor
}

export interface ProfileChange {
  host: string
  alias?: string
  color?: ProfileColor
}

/**
 * The origin the window loads while no profile is active: the Add hub screen
 * renders there and holds no data worth keeping. An install from before
 * profiles keeps its storage under this origin, so adoption reuses it.
 */
export const bootstrapHost = 'distributed'

export const emptyProfiles: ProfileState = Object.freeze({ active: null, profiles: [] })

const mintedHost = /^hub-[0-9a-f]{8}$/
const maximumAliasLength = 40

/** Parses `profiles.json`; a document that does not parse or validate is refused whole. */
export function parseProfiles(text: string): ProfileState {
  let raw: unknown
  try {
    raw = JSON.parse(text)
  } catch (error) {
    throw new Error(
      `profiles are not valid JSON: ${error instanceof Error ? error.message : String(error)}`,
    )
  }
  return validateProfiles(raw)
}

export function serializeProfiles(state: ProfileState): string {
  return `${JSON.stringify(validateProfiles(state), null, 2)}\n`
}

/**
 * The one validator for the file and every write. Returns a copy holding only
 * the known fields, so an unknown field never reaches the disk.
 */
export function validateProfiles(raw: unknown): ProfileState {
  if (!isRecord(raw)) throw new Error('profiles must be an object')
  const { active, profiles } = raw
  if (active !== null && typeof active !== 'string') {
    throw new Error('the active profile must be a host or null')
  }
  if (!Array.isArray(profiles)) throw new Error('profiles must be a list')

  const valid = profiles.map(validateProfile)
  const hosts = new Set<string>()
  const origins = new Set<string>()
  const aliases = new Set<string>()
  for (const profile of valid) {
    if (hosts.has(profile.host)) throw new Error(`profile host ${profile.host} is used twice`)
    hosts.add(profile.host)
    const origin = new URL(profile.url).origin
    if (origins.has(origin)) throw new Error(`a profile for ${origin} already exists`)
    origins.add(origin)
    if (aliases.has(profile.alias))
      throw new Error(`a profile named ${profile.alias} already exists`)
    aliases.add(profile.alias)
  }
  if (active !== null && !hosts.has(active)) {
    throw new Error(`the active profile ${active} is not in the list`)
  }
  return { active, profiles: valid }
}

function validateProfile(raw: unknown): Profile {
  if (!isRecord(raw)) throw new Error('a profile must be an object')
  const { host, url, alias, color } = raw
  if (typeof host !== 'string' || (host !== bootstrapHost && !mintedHost.test(host))) {
    throw new Error(`profile host ${String(host)} must be hub-<8 hex digits> or ${bootstrapHost}`)
  }
  return { host, url: validateUrl(url), alias: validateAlias(alias), color: validateColor(color) }
}

function validateUrl(raw: unknown): string {
  if (typeof raw !== 'string' || !URL.canParse(raw)) throw new Error('the hub address is not a URL')
  const url = new URL(raw)
  if (url.protocol !== 'http:' && url.protocol !== 'https:') {
    throw new Error('the hub address must use http or https')
  }
  if (url.hostname === '') throw new Error('the hub address must name a host')
  return raw
}

function validateAlias(raw: unknown): string {
  if (typeof raw !== 'string') throw new Error('the alias must be text')
  const alias = raw.trim()
  const length = [...alias].length
  if (length === 0) throw new Error('the alias is required')
  if (length > maximumAliasLength) {
    throw new Error(`the alias must be at most ${maximumAliasLength} characters`)
  }
  if (/\p{Cc}/u.test(alias)) throw new Error('the alias must not contain control characters')
  return alias
}

function validateColor(raw: unknown): ProfileColor {
  const color = profileColors.find((known) => known === raw)
  if (color === undefined) throw new Error(`the colour must be one of ${profileColors.join(', ')}`)
  return color
}

/**
 * Mints a host for a hub the operator is about to log in to. The reservation
 * is checked against the store and the other reservations but not written:
 * the profile exists only once its login succeeded and it is committed.
 */
export function reserveProfile(
  state: ProfileState,
  reserved: readonly Profile[],
  input: ProfileInput,
  random: (size: number) => Uint8Array,
): Profile {
  const host = `hub-${Buffer.from(random(4)).toString('hex')}`
  const candidate = { host, url: input.url, alias: input.alias, color: input.color }
  const checked = validateProfiles({
    active: null,
    profiles: [...state.profiles, ...reserved, candidate],
  })
  const profile = checked.profiles.at(-1)
  if (profile === undefined) throw new Error('the reserved profile is missing')
  return profile
}

/** Writes a reservation into the store; `active` changes only once the window shows it. */
export function addProfile(state: ProfileState, profile: Profile): ProfileState {
  return validateProfiles({ active: state.active, profiles: [...state.profiles, profile] })
}

/** An install from before profiles becomes the first profile, at the bootstrap origin. */
export function adoptProfile(state: ProfileState, input: ProfileInput): ProfileState {
  if (state.profiles.length > 0) throw new Error('a hub is adopted only while no profile exists')
  return validateProfiles({
    active: bootstrapHost,
    profiles: [{ host: bootstrapHost, url: input.url, alias: input.alias, color: input.color }],
  })
}

export function activateProfile(state: ProfileState, host: string): ProfileState {
  return validateProfiles({ active: host, profiles: state.profiles })
}

export function updateProfile(state: ProfileState, change: ProfileChange): ProfileState {
  const known = state.profiles.find((profile) => profile.host === change.host)
  if (known === undefined) throw new Error(`no profile ${change.host}`)
  return validateProfiles({
    active: state.active,
    profiles: state.profiles.map((profile) =>
      profile === known
        ? {
            ...profile,
            ...(change.alias === undefined ? {} : { alias: change.alias }),
            ...(change.color === undefined ? {} : { color: change.color }),
          }
        : profile,
    ),
  })
}

/** The active profile is removed only when it is the sole one; the window then has none. */
export function removeProfile(state: ProfileState, host: string): ProfileState {
  if (!state.profiles.some((profile) => profile.host === host))
    throw new Error(`no profile ${host}`)
  const sole = state.profiles.length === 1
  if (host === state.active && !sole)
    throw new Error('switch to another hub before removing this one')
  return validateProfiles({
    active: sole ? null : state.active,
    profiles: state.profiles.filter((profile) => profile.host !== host),
  })
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}
