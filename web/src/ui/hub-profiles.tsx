import { Radio } from '@base-ui/react/radio'
import { RadioGroup } from '@base-ui/react/radio-group'
import { Tabs } from '@base-ui/react/tabs'
import { useEffect, useRef, useState } from 'react'

import { createClient } from '../api/client.ts'
import {
  type DesktopProfiles,
  desktopProfiles,
  type Profile,
  type ProfileColor,
  type ProfileState,
  transport,
} from '../api/desktop.ts'
import { normalise } from '../api/hub-url.ts'
import { DeleteIcon, PlusIcon, UsersIcon } from './icons.tsx'
import { Anchored, Field, IconButton, Input, Modal } from './kit.tsx'

/**
 * Desktop hub profiles: one tab per hub along the bottom of the header, the
 * active one joined to the page below it; a dialog to add, name, colour and
 * remove them. Logging in to a hub and creating its profile are one step.
 *
 * Every profile is its own `app://<host>` origin with its own storage and its
 * own cookies in the main process. Switching is a navigation the main process
 * makes; this file only asks for it.
 */

/** The longest alias, in characters after trimming. */
const ALIAS_LIMIT = 40

/** How long an alias edit waits for the next keystroke before it is written. */
const ALIAS_DEBOUNCE_MS = 300

/** The store, kept current: undefined until the first `list()` answers, and in a browser. */
export function useProfiles(): ProfileState | undefined {
  const [state, setState] = useState<ProfileState>()

  useEffect(() => {
    const profiles = desktopProfiles()
    if (profiles === undefined) return

    let current = true
    const stop = profiles.onChange((next) => {
      if (current) setState(next)
    })
    profiles
      .list()
      .then((listed) => {
        // A push that arrived first is newer than this answer.
        if (current) setState((pushed) => pushed ?? listed)
      })
      .catch((error: unknown) => {
        // The main process refuses to start on a store it cannot read, so a
        // failed list is a broken bridge. Nothing renders without the store.
        console.error('Could not list the hub profiles', error)
      })

    return () => {
      current = false
      stop()
    }
  }, [])

  return state
}

/** Why an alias is refused, or nothing. The main process checks the same rule. */
export function aliasProblem(alias: string): string | undefined {
  const trimmed = alias.trim()
  // Code points, as the main process counts them, not UTF-16 units.
  const length = [...trimmed].length
  if (length === 0 || length > ALIAS_LIMIT) {
    return `Alias must be 1–${ALIAS_LIMIT} characters`
  }
  if (/\p{Cc}/u.test(trimmed)) return 'Alias must not contain control characters'
  return undefined
}

function hostOf(url: string): string {
  return new URL(url).host
}

/**
 * What went wrong, in the main process's words. Electron wraps a rejected
 * IPC call as "Error invoking remote method 'desktop:…': Error: …", which
 * names the channel rather than the problem; only the problem is shown.
 */
function problemOf(error: unknown): string {
  const message = error instanceof Error ? error.message : String(error)
  return message.replace(/^Error invoking remote method '[^']*': (?:\w*Error: )?/, '')
}

const PROFILE_COLORS: ProfileColor[] = ['blue', 'violet', 'rose', 'sand']

/** The four profile colours as a radio group of swatches. */
function ProfileColorPicker({
  name,
  value,
  onChange,
}: {
  name: string
  value: ProfileColor
  onChange: (color: ProfileColor) => void
}) {
  return (
    <RadioGroup
      aria-label={name}
      value={value}
      onValueChange={(next) => onChange(next as ProfileColor)}
      className="flex flex-wrap gap-1.5"
    >
      {PROFILE_COLORS.map((color) => (
        <Radio.Root key={color} value={color} className="color-choice" data-color={color}>
          <span className="color-swatch" />
          <span className="sr-only">{color}</span>
        </Radio.Root>
      ))}
    </RadioGroup>
  )
}

function ColorDot({ color }: { color: ProfileColor }) {
  return (
    <span
      aria-hidden="true"
      className="size-2 shrink-0 rounded-full"
      style={{ background: `var(--color-category-${color})` }}
    />
  )
}

/**
 * The header's hubs. Each tab stands on the header's bottom edge; the active
 * one carries the page's surface and no bottom border, so it reads as the top
 * of the page rather than a button in a bar.
 *
 * Arrow keys move focus and never switch: a switch is a navigation, and
 * walking past a hub must not load it.
 */
export function HubTabs({ state }: { state: ProfileState }) {
  const profiles = desktopProfiles()
  const [managing, setManaging] = useState(false)
  const [adding, setAdding] = useState(false)
  const [failure, setFailure] = useState<string>()

  if (profiles === undefined) return null

  return (
    <>
      <Tabs.Root
        value={state.active}
        onValueChange={(next) => {
          if (typeof next !== 'string' || next === state.active) return
          setFailure(undefined)
          profiles.switch(next).catch((error: unknown) => setFailure(problemOf(error)))
        }}
        className="flex min-w-0 items-end gap-1 self-stretch"
      >
        <Tabs.List
          aria-label="Hubs"
          activateOnFocus={false}
          className="flex min-w-0 items-end gap-1 self-stretch"
        >
          {state.profiles.map((profile) => (
            <Tabs.Tab
              key={profile.host}
              value={profile.host}
              title={hostOf(profile.url)}
              className="-mb-px flex h-9 max-w-40 min-w-0 cursor-pointer items-center gap-2
                rounded-t-lg border border-transparent bg-transparent px-3 text-sm text-dim
                hover:bg-wash hover:text-ink aria-selected:border-line aria-selected:border-b-paper
                aria-selected:bg-paper aria-selected:text-ink"
            >
              <ColorDot color={profile.color} />
              <span className="min-w-0 truncate">{profile.alias}</span>
            </Tabs.Tab>
          ))}
        </Tabs.List>
        <span className="flex h-9 items-center pl-1">
          <IconButton label="Manage hubs" onClick={() => setManaging(true)}>
            <UsersIcon />
          </IconButton>
        </span>
      </Tabs.Root>
      {failure ? (
        <span role="alert" className="max-w-60 truncate text-xs text-bad-ink" title={failure}>
          {failure}
        </span>
      ) : null}
      {managing && !adding ? (
        <ManageHubs
          state={state}
          onAdd={() => setAdding(true)}
          onCancel={() => setManaging(false)}
        />
      ) : null}
      {adding ? (
        <AddHubDialog
          taken={state.profiles}
          onAdded={() => {
            setAdding(false)
            setManaging(false)
          }}
          onCancel={() => setAdding(false)}
        />
      ) : null}
    </>
  )
}

/** The dialog: every hub a row, each editable in place, and a row to add one. */
export function ManageHubs({
  state,
  onAdd,
  onCancel,
}: {
  state: ProfileState
  onAdd: () => void
  onCancel: () => void
}) {
  const profiles = desktopProfiles()
  if (profiles === undefined) return null

  const sole = state.profiles.length === 1

  return (
    <Modal
      title="Hubs"
      onCancel={onCancel}
      footer={
        <button type="button" className="btn btn-primary" onClick={onCancel}>
          Done
        </button>
      }
    >
      <ul className="grid gap-3">
        {state.profiles.map((profile) => (
          <HubRow
            key={profile.host}
            profiles={profiles}
            profile={profile}
            current={profile.host === state.active}
            sole={sole}
          />
        ))}
        <li>
          <button
            type="button"
            className="btn w-full justify-center border-dashed bg-transparent"
            onClick={onAdd}
          >
            <PlusIcon />
            Add hub
          </button>
        </li>
      </ul>
    </Modal>
  )
}

/**
 * One hub in the dialog. The alias is written once typing pauses, the colour
 * at once; a refused write is said under the row.
 */
function HubRow({
  profiles,
  profile,
  current,
  sole,
}: {
  profiles: DesktopProfiles
  profile: Profile
  current: boolean
  sole: boolean
}) {
  const [alias, setAlias] = useState(profile.alias)
  const [color, setColor] = useState(profile.color)
  const [problem, setProblem] = useState<string>()
  const pending = useRef<{ alias: string; timer: ReturnType<typeof setTimeout> }>(undefined)

  const update = (change: { alias?: string; color?: ProfileColor }) => {
    profiles
      .update({ host: profile.host, ...change })
      .then(() => setProblem(undefined))
      .catch((error: unknown) => setProblem(problemOf(error)))
  }

  const writeAlias = (next: string) => {
    pending.current = undefined
    const refused = aliasProblem(next)
    if (refused !== undefined) {
      setProblem(refused)
      return
    }
    if (next.trim() !== profile.alias) update({ alias: next.trim() })
  }

  // Closing the dialog inside the debounce still writes what was typed.
  const flush = useRef(writeAlias)
  flush.current = writeAlias
  useEffect(
    () => () => {
      const waiting = pending.current
      if (waiting === undefined) return
      clearTimeout(waiting.timer)
      flush.current(waiting.alias)
    },
    [],
  )

  return (
    <li
      className="grid grid-cols-[auto_1fr_auto] items-center gap-x-4 rounded-lg border border-line
        bg-surface px-3 py-2.5"
    >
      <ProfileColorPicker
        name={`Colour for ${profile.alias}`}
        value={color}
        onChange={(next) => {
          setColor(next)
          if (next !== profile.color) update({ color: next })
        }}
      />
      <Field control label="Alias" className="[&_label]:sr-only">
        <Input
          aria-label={`Alias for ${profile.alias}`}
          value={alias}
          placeholder="Alias"
          onChange={(event) => {
            const next = event.target.value
            setAlias(next)
            if (pending.current !== undefined) clearTimeout(pending.current.timer)
            pending.current = {
              alias: next,
              timer: setTimeout(() => writeAlias(next), ALIAS_DEBOUNCE_MS),
            }
          }}
        />
        <span className="flex items-center gap-1.5 font-mono text-2xs tracking-normal text-faint normal-case">
          {current ? <span className="dot" data-choice="running" /> : null}
          {hostOf(profile.url)}
        </span>
      </Field>
      {current && !sole ? (
        <IconButton
          label={`Remove ${profile.alias}`}
          tooltip="Switch to another hub first"
          disabled
        >
          <DeleteIcon />
        </IconButton>
      ) : (
        <RemoveHub profiles={profiles} profile={profile} />
      )}
      {problem ? (
        <p role="alert" className="col-span-full pt-1 text-xs text-bad-ink">
          {problem}
        </p>
      ) : null}
    </li>
  )
}

/**
 * The question a trash button asks before it acts, anchored to the button
 * itself. Remove logs out of the hub first, with that profile's cookies; when
 * the hub does not answer, the same popover says so and offers to remove
 * without it.
 */
export function RemoveHub({ profiles, profile }: { profiles: DesktopProfiles; profile: Profile }) {
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState<{ stage: 'logout' | 'remove'; message: string }>()
  const trigger = useRef<HTMLButtonElement>(null)

  const remove = async () => {
    try {
      await profiles.remove(profile.host)
      setOpen(false)
    } catch (error) {
      setFailure({
        stage: 'remove',
        message: `Could not remove ${profile.alias}: ${problemOf(error)}`,
      })
    }
  }

  const logOutAndRemove = async () => {
    setBusy(true)
    setFailure(undefined)
    try {
      await createClient(profile.url, { send: transport(profile.host) }).logOut()
    } catch (error) {
      setFailure({
        stage: 'logout',
        message: `Could not log out of ${hostOf(profile.url)}: ${problemOf(error)}`,
      })
      setBusy(false)
      return
    }
    await remove()
    setBusy(false)
  }

  const anyway = async () => {
    setBusy(true)
    setFailure(undefined)
    await remove()
    setBusy(false)
  }

  return (
    <>
      <IconButton
        ref={trigger}
        label={`Remove ${profile.alias}`}
        aria-haspopup="dialog"
        aria-expanded={open}
        onClick={() => {
          setFailure(undefined)
          setOpen(true)
        }}
      >
        <DeleteIcon />
      </IconButton>
      {open ? (
        <Anchored
          anchor={trigger}
          title={`Remove ${profile.alias}?`}
          busy={busy}
          onCancel={() => setOpen(false)}
          footer={
            <>
              <button type="button" className="btn" disabled={busy} onClick={() => setOpen(false)}>
                Keep
              </button>
              {failure?.stage === 'logout' ? (
                <button
                  type="button"
                  className="btn btn-danger"
                  disabled={busy}
                  onClick={() => void anyway()}
                >
                  Remove anyway
                </button>
              ) : (
                <button
                  type="button"
                  className="btn btn-danger"
                  disabled={busy}
                  onClick={() => void logOutAndRemove()}
                >
                  Remove
                </button>
              )}
            </>
          }
        >
          <p className="text-xs text-dim">
            Logs out of {hostOf(profile.url)} and deletes its login and settings from this app.
          </p>
          {failure ? (
            <p role="alert" className="text-xs text-bad-ink">
              {failure.message}
            </p>
          ) : null}
        </Anchored>
      ) : null}
    </>
  )
}

/**
 * Logging in to a hub and creating its profile, as one form. The main process
 * reserves a host first and refuses a hub or alias that is already added; the
 * login runs with the reserved host's cookies; the profile is written only once
 * the hub has accepted the password, and writing it switches to it. A failed
 * login removes the reservation; a failed commit removes it in the main process.
 */
export function AddHubForm({
  taken,
  initialAddress = '',
  initialFailure,
  onAdded,
}: {
  taken: Profile[]
  initialAddress?: string
  initialFailure?: string
  onAdded?: () => void
}) {
  const [address, setAddress] = useState(initialAddress)
  const [alias, setAlias] = useState('')
  const [color, setColor] = useState<ProfileColor>(
    () => PROFILE_COLORS.find((c) => !taken.some((p) => p.color === c)) ?? 'blue',
  )
  const [password, setPassword] = useState('')
  const [failure, setFailure] = useState(initialFailure)
  const [busy, setBusy] = useState(false)

  const connect = async () => {
    const profiles = desktopProfiles()
    if (profiles === undefined) throw new Error('the desktop profile bridge is missing')
    const url = normalise(address)
    const refused = aliasProblem(alias)
    if (refused !== undefined) throw new Error(refused)
    const reserved = await profiles.reserve({ url, alias: alias.trim(), color })
    try {
      await createClient(reserved.url, { send: transport(reserved.host) }).logIn(password)
    } catch (error) {
      // A failed login leaves no profile: removing the reservation has the
      // main process clear the cookies the login may have stored.
      await profiles.remove(reserved.host).catch((released: unknown) => {
        throw new Error(
          `${problemOf(error)}; could not release the reservation: ${problemOf(released)}`,
        )
      })
      throw error
    }
    // A failed commit undoes itself in the main process: the window goes back
    // to where it was, the store to what it was, and the login's cookies go.
    await profiles.commit(reserved.host)
  }

  return (
    <form
      className="grid gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        setBusy(true)
        setFailure(undefined)
        connect()
          .then(() => onAdded?.())
          .catch((error: unknown) => setFailure(problemOf(error)))
          .finally(() => setBusy(false))
      }}
    >
      <Field control label="Hub address">
        <Input
          aria-label="Hub address"
          value={address}
          onChange={(event) => setAddress(event.target.value)}
          placeholder="https://hub.example"
          autoComplete="url"
          // Autocorrect on a URL turns a hostname into a sentence.
          autoCapitalize="off"
          autoCorrect="off"
          spellCheck={false}
        />
      </Field>
      <div className="grid grid-cols-[1fr_auto] items-end gap-3">
        <Field control label="Alias">
          <Input
            aria-label="Alias"
            value={alias}
            onChange={(event) => setAlias(event.target.value)}
            placeholder="Alias"
          />
        </Field>
        <div className="pb-1.5">
          <ProfileColorPicker name="Colour" value={color} onChange={setColor} />
        </div>
      </div>
      <Field control label="Password">
        <Input
          aria-label="Password"
          type="password"
          value={password}
          onChange={(event) => setPassword(event.target.value)}
          placeholder="Password"
          autoComplete="current-password"
        />
      </Field>
      <button
        type="submit"
        className="btn btn-primary w-full justify-center"
        disabled={busy || address.trim() === '' || alias.trim() === '' || password === ''}
      >
        Connect
      </button>
      {failure ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
    </form>
  )
}

/** The whole page, when there is no hub yet. */
export function AddHubScreen({
  initialAddress,
  initialFailure,
}: {
  initialAddress?: string
  initialFailure?: string
}) {
  return (
    <main className="grid min-h-dvh place-items-center px-6 py-12">
      <div className="grid w-full max-w-sm gap-4 rounded-xl border border-line bg-card p-6">
        <h1 className="text-lg font-semibold tracking-tight">Distributed</h1>
        <AddHubForm taken={[]} initialAddress={initialAddress} initialFailure={initialFailure} />
      </div>
    </main>
  )
}

/** The same form from the manage dialog, when there already are hubs. */
export function AddHubDialog({
  taken,
  onAdded,
  onCancel,
}: {
  taken: Profile[]
  onAdded: () => void
  onCancel: () => void
}) {
  return (
    <Modal
      title="Add hub"
      onCancel={onCancel}
      footer={
        <button type="button" className="btn" onClick={onCancel}>
          Cancel
        </button>
      }
    >
      <AddHubForm taken={taken} onAdded={onAdded} />
    </Modal>
  )
}
