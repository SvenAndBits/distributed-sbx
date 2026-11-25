import { Menu } from '@base-ui/react/menu'
import { Select } from '@base-ui/react/select'
import type { ReactNode } from 'react'
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'

import { ApiError, type HubClient } from '../api/client.ts'
import { connectGoogle } from '../api/google.ts'
import type {
  GoogleStatus,
  SandboxProbeAnswer,
  TopicView,
  VaultConfig,
  VaultIdentity,
  VaultProfile,
  VaultRegistry,
  VaultSecret,
  VaultSelection,
  VaultStatus,
} from '../api/types.ts'
import { Card } from '../ui/card.tsx'
import { when } from '../ui/format.ts'
import { Anchored, Details, HeldInDialog, IconButton, Modal, Switch } from '../ui/kit.tsx'
import { item, Surface } from '../ui/menu.tsx'
import { poll } from '../ui/poll.ts'
import { VaultGuide } from '../ui/vault-guide.tsx'
import { GoogleClientDialog } from './google-client-dialog.tsx'
import { useGoogleStatus } from './google-status.ts'

const REFRESH = 2000

export type VaultProbe = Pick<
  SandboxProbeAnswer,
  'integrations' | 'registryHosts' | 'registryDiscovery'
>

/**
 * Preserve explicit drafts only while the selected runtime identity still
 * exists. An injection is kept the same way a profile is: the operator chose it
 * by name, so a recheck may drop one the project has stopped declaring but must
 * never add one nobody selected.
 */
export function recheckedSelection(selection: VaultSelection, probe: VaultProbe): VaultSelection {
  const profiles = selection.profiles.filter(({ name, profile }) => {
    const declared = probe.integrations.profiles?.[name]
    return declared !== undefined && sameProfile(profile, declared)
  })
  const declared = declaredSecrets(probe.integrations)
  return {
    ...selection,
    enabled: selection.enabled && Object.keys(probe.integrations.profiles ?? {}).length > 0,
    profiles,
    registries: matchedRegistries(probe.integrations, probe.registryHosts),
    secrets: selection.secrets.flatMap((secret) => {
      const current = declared.find((candidate) => candidate.name === secret.name)
      return current && JSON.stringify(current) === JSON.stringify(secret) ? [current] : []
    }),
  }
}

/** A no-clone observation belongs to this exact hub/node/topic, never the guest. */
export function useTopicVaultProbe(api: HubClient, view: TopicView) {
  const scope = useMemo(
    () => ({
      api,
      nodeId: view.nodeId,
      topicId: view.topic.id,
      repo: String(view.projectId ?? 0),
      active: false,
      generation: 0,
    }),
    [api, view.nodeId, view.topic.id, view.projectId],
  )
  const [probe, setProbe] = useState<SandboxProbeAnswer>()
  const [failure, setFailure] = useState('')
  const [loading, setLoading] = useState(true)
  const refresh = useCallback(async () => {
    const generation = ++scope.generation
    setLoading(true)
    setFailure('')
    try {
      const answer = await scope.api.probeSandbox(scope.nodeId, scope.repo, false)
      // Defend replacement topics/hubs and newer rechecks from late replies.
      if (!scope.active || scope.generation !== generation) return
      if ('failure' in answer) {
        setProbe(undefined)
        setFailure(`${answer.failure.stage}: ${answer.failure.error}`)
      } else {
        setProbe(answer)
        if (answer.registryDiscovery === null)
          setFailure(
            answer.dir === ''
              ? 'Project checkout unavailable on the node.'
              : answer.reason ||
                  'Registry discovery unavailable in the node’s project configuration.',
          )
      }
    } catch (error) {
      if (!scope.active || scope.generation !== generation) return
      setProbe(undefined)
      setFailure(error instanceof Error ? error.message : 'Project configuration unavailable')
    } finally {
      if (scope.active && scope.generation === generation) setLoading(false)
    }
  }, [scope])
  useLayoutEffect(() => {
    scope.active = true
    setProbe(undefined)
    void refresh()
    return () => {
      scope.active = false
    }
  }, [scope, refresh])
  return {
    probe: scope.active ? probe : undefined,
    failure: scope.active ? failure : '',
    loading: !scope.active || loading,
    refresh,
  }
}

export function emptyVaultSelection(): VaultSelection {
  return { enabled: false, profiles: [], registries: [], secrets: [] }
}

/** The same runtime projection as vault.ApprovedGrants; no provisioning authority. */
function runtimeIdentity(identity: VaultIdentity) {
  return {
    serviceAccount: identity.serviceAccount,
    defaultProject: identity.defaultProject,
    create: false,
    bindings: [],
  }
}

/**
 * Docker Hub's other names, which the node, the hub and the guest all collapse
 * onto `docker.io` — the TypeScript half of `vault.CanonicalRegistryHost`, so
 * a mapping written under one of them matches a reference spelled with another.
 */
const dockerHubNames = [
  'docker.io',
  'index.docker.io',
  'registry-1.docker.io',
  'registry.hub.docker.com',
]

function normalizedHost(host: string): string {
  return host.toLowerCase().replace(/:0*(\d+)$/, ':$1')
}

/**
 * A registry authority only: a network destination keeps the name the operator
 * wrote, because that is the host the guest actually reaches.
 */
function canonicalRegistryHost(host: string): string {
  const authority = normalizedHost(host)
  const bare = authority.replace(/:443$/, '')
  return dockerHubNames.includes(bare) ? 'docker.io' : authority
}

export function profileSnapshot(profile: {
  gcp: VaultIdentity
  network: VaultProfile['network']
}): VaultProfile {
  return {
    gcp: runtimeIdentity(profile.gcp),
    network: { allow: [...new Set((profile.network.allow ?? []).map(normalizedHost))].sort() },
    terraform: { output: '' },
  }
}

function registrySnapshot(registry: {
  host: string
  gcp: VaultIdentity
  guest?: boolean
}): VaultRegistry {
  return {
    host: canonicalRegistryHost(registry.host),
    gcp: runtimeIdentity(registry.gcp),
    guest: registry.guest === true,
    terraform: { output: '' },
  }
}

function secretSnapshot(secret: {
  name: string
  gcp: VaultIdentity
  hosts: string[] | null
}): VaultSecret {
  return {
    name: secret.name,
    gcp: runtimeIdentity(secret.gcp),
    hosts: [...new Set((secret.hosts ?? []).map(normalizedHost))].sort(),
  }
}

export function sameProfile(a: VaultProfile, b: VaultProfile): boolean {
  return JSON.stringify(profileSnapshot(a)) === JSON.stringify(profileSnapshot(b))
}

/** Exact authority matching only; absent config and undetected hosts grant nothing. */
export function matchedRegistries(config: VaultConfig, hosts: string[] | null): VaultRegistry[] {
  const detected = new Set((hosts ?? []).map(canonicalRegistryHost))
  const matched = (config.registries ?? [])
    .filter((registry) => detected.has(canonicalRegistryHost(registry.host)))
    .map(registrySnapshot)
  return [...new Map(matched.map((registry) => [JSON.stringify(registry), registry])).values()]
}

/**
 * Every minted value the project declares, as an approval would pin it. There
 * is nothing to match against: a registry mapping only means something for a
 * host the node's scan found in the project, while a minted secret is the
 * project naming the value outright.
 */
export function declaredSecrets(config: VaultConfig): VaultSecret[] {
  const declared = (config.secrets ?? []).map(secretSnapshot)
  return [...new Map(declared.map((secret) => [secret.name, secret])).values()]
}

/** Reconstruct only current pins. Retired records are evidence, never selections. */
export function pinnedSelection(status: VaultStatus): VaultSelection {
  const grants = (status.grants ?? []).filter((grant) => !grant.retired)
  return {
    enabled: status.enabled,
    profiles: grants.flatMap((grant) =>
      grant.kind === 'agent' && grant.name !== undefined
        ? [{ name: grant.name, profile: profileSnapshot(grant) }]
        : [],
    ),
    registries: grants.flatMap((grant) =>
      grant.kind === 'build' && grant.host !== undefined
        ? [registrySnapshot({ host: grant.host, gcp: grant.gcp, guest: grant.guest })]
        : [],
    ),
    secrets: grants.flatMap((grant) =>
      grant.kind === 'secret' && grant.name !== undefined
        ? [secretSnapshot({ name: grant.name, gcp: grant.gcp, hosts: grant.network.allow })]
        : [],
    ),
  }
}

/** Group the displayed snapshots by literal project, never by service-account home project. */
export function groupProfiles<T extends { name: string; profile: VaultProfile }>(
  profiles: T[],
): { project: string | undefined; profiles: T[] }[] {
  const groups = new Map<string | undefined, T[]>()
  for (const entry of profiles) {
    const project = entry.profile.gcp.defaultProject || undefined
    const group = groups.get(project) ?? []
    group.push(entry)
    groups.set(project, group)
  }
  return [...groups]
    .sort(([a], [b]) => {
      if (a === undefined) return 1
      if (b === undefined) return -1
      return a.localeCompare(b)
    })
    .map(([project, entries]) => ({
      project,
      profiles: entries.sort((a, b) => a.name.localeCompare(b.name)),
    }))
}

/** Group injections the same way, so both lanes read as one project's list. */
export function groupSecrets(
  secrets: VaultSecret[],
): { project: string | undefined; secrets: VaultSecret[] }[] {
  return groupProfiles(
    secrets.map((secret) => ({
      name: secret.name,
      profile: { gcp: secret.gcp, network: { allow: [] }, terraform: { output: '' } },
      secret,
    })),
  ).map((group) => ({ project: group.project, secrets: group.profiles.map((row) => row.secret) }))
}

/**
 * What the two lanes offer: everything the project declares, plus anything this
 * topic already holds. A selection the project has stopped declaring is on the
 * screen because it is still approved, and the only way to withdraw it is to
 * see its box and clear it.
 */
export function pickerLanes(
  selection: VaultSelection,
  config: VaultConfig,
): { profiles: { name: string; profile: VaultProfile }[]; secrets: VaultSecret[] } {
  const declaredProfiles = Object.entries(config.profiles ?? {}).map(([name, profile]) => ({
    name,
    profile: profileSnapshot(profile),
  }))
  const profiles = [
    ...declaredProfiles,
    ...selection.profiles.filter(
      (pinned) => !declaredProfiles.some((candidate) => candidate.name === pinned.name),
    ),
  ].map((entry) => ({
    name: entry.name,
    // The approved snapshot wins: it is what the topic actually holds.
    profile:
      selection.profiles.find((pinned) => pinned.name === entry.name)?.profile ?? entry.profile,
  }))
  const declaredSecretRows = declaredSecrets(config)
  const secrets = [
    ...declaredSecretRows,
    ...selection.secrets.filter(
      (pinned) => !declaredSecretRows.some((candidate) => candidate.name === pinned.name),
    ),
  ].map((secret) => selection.secrets.find((pinned) => pinned.name === secret.name) ?? secret)
  return { profiles, secrets }
}

/** The value a lane's checkbox carries: its lane, and the name within it. */
export function pickKey(lane: 'profile' | 'secret', name: string): string {
  return `${lane}:${name}`
}

/** The picks a selection is currently showing, in the lanes' own order. */
export function pickedKeys(selection: VaultSelection): string[] {
  return [
    ...selection.profiles.map((profile) => pickKey('profile', profile.name)),
    ...selection.secrets.map((secret) => pickKey('secret', secret.name)),
  ]
}

/**
 * Apply what the picker answered. Presence is the approval on both lanes, so
 * the result carries exactly the checked rows, in the lanes' order, and a name
 * the lanes do not offer cannot be approved by a caller that invented it.
 */
export function applyVaultPicks(
  selection: VaultSelection,
  config: VaultConfig,
  picks: string[],
): VaultSelection {
  const lanes = pickerLanes(selection, config)
  return {
    ...selection,
    profiles: lanes.profiles.filter((profile) => picks.includes(pickKey('profile', profile.name))),
    secrets: lanes.secrets.filter((secret) => picks.includes(pickKey('secret', secret.name))),
  }
}

/**
 * Only known, still-live broker issuance whose grant can no longer issue. Agent
 * profiles and injections both stop issuing when the master switch is off: they
 * are one integration.
 */
export function residualExpiry(
  status: VaultStatus,
  kinds: ('agent' | 'build' | 'secret')[],
  now: number,
): string | undefined {
  return (status.grants ?? [])
    .filter(
      (grant) =>
        kinds.includes(grant.kind) &&
        (grant.retired || status.archived || (grant.kind !== 'build' && !status.enabled)),
    )
    .map((grant) => grant.issuedUntil)
    .filter((expiry): expiry is string => expiry !== undefined && Date.parse(expiry) > now)
    .sort((a, b) => Date.parse(b) - Date.parse(a))[0]
}

function IdentityDetails({
  name,
  profile,
}: {
  name: string
  profile: { gcp: VaultIdentity; network?: VaultProfile['network'] }
}) {
  return (
    <Details
      about={name}
      title={name}
      code={[
        profile.gcp.serviceAccount,
        profile.gcp.defaultProject,
        ...(profile.network?.allow ?? []),
      ]
        .filter(Boolean)
        .join('\n')}
    />
  )
}

function PickerItem({
  lane,
  name,
  rows,
}: {
  lane: 'profile' | 'secret'
  name: string
  rows: string[]
}) {
  return (
    <Select.Item
      value={pickKey(lane, name)}
      className="grid cursor-pointer grid-cols-[1rem_1fr] items-start gap-2 rounded px-2 py-1.5 outline-none data-highlighted:bg-wash"
    >
      <span className="mt-0.5 flex size-3.5 items-center justify-center rounded border border-line-2">
        <Select.ItemIndicator className="text-accent">✓</Select.ItemIndicator>
      </span>
      <span className="min-w-0">
        <Select.ItemText className="block break-all font-mono text-xs text-ink-2">
          {name}
        </Select.ItemText>
        {rows.map((row) => (
          <span key={row} className="block break-all font-mono text-2xs text-faint">
            {row}
          </span>
        ))}
      </span>
    </Select.Item>
  )
}

/**
 * The one control both surfaces open: the service accounts this topic may
 * impersonate on the left, the injections it may hold on the right. Checking a
 * box is the approval — there is no switch on a row, and nothing else selects.
 */
function VaultPicker({
  config,
  selection,
  onChange,
  disabled,
  footer,
}: {
  config: VaultConfig
  selection: VaultSelection
  onChange: (selection: VaultSelection) => void
  disabled: boolean
  footer?: ReactNode
}) {
  const lanes = pickerLanes(selection, config)
  return (
    <Select.Root<string, true>
      multiple
      value={pickedKeys(selection)}
      disabled={disabled}
      items={[
        ...lanes.profiles.map((profile) => ({
          value: pickKey('profile', profile.name),
          label: profile.name,
        })),
        ...lanes.secrets.map((secret) => ({
          value: pickKey('secret', secret.name),
          label: secret.name,
        })),
      ]}
      onValueChange={(picks) => onChange(applyVaultPicks(selection, config, picks))}
    >
      {/*
        Under the lists the selection is already in, the way both surfaces show
        it: the names, their accounts and their hosts are read there, so the
        control beneath them only has to say what pressing it does.
      */}
      {/* A combobox takes no name from its contents, so the label is the
          visible text exactly — not a different sentence about it. */}
      <Select.Trigger
        aria-label="Change profiles &amp; injections…"
        className="mt-2 block cursor-pointer border-0 bg-transparent p-0 font-mono text-2xs
          text-link outline-none hover:underline focus-visible:ring-1 focus-visible:ring-accent
          disabled:cursor-default disabled:no-underline disabled:opacity-45"
      >
        Change profiles &amp; injections…
      </Select.Trigger>
      <Select.Portal>
        <Select.Positioner
          sideOffset={4}
          align="end"
          alignItemWithTrigger={false}
          className="z-[70]"
        >
          <Select.Popup className="grid max-h-96 w-[34rem] max-w-[calc(100vw-3rem)] grid-rows-[minmax(0,1fr)_auto] overflow-hidden rounded-lg border border-line bg-card p-1 shadow-lg outline-none">
            <HeldInDialog />
            {/* Side by side where there is room; stacked where there is not. */}
            <Select.List
              aria-label="Service accounts and injections"
              className="grid min-w-0 gap-3 overflow-y-auto sm:grid-cols-2"
            >
              <div className="grid min-w-0 content-start gap-1">
                {/* A lane's name is what the eye needs to tell the two apart;
                    a screen reader reads the group labels and the rows, and a
                    heading inside a listbox is not a thing it can place. */}
                <span role="presentation" className="px-2 py-1.5 font-mono text-2xs text-dim">
                  Service accounts
                </span>
                {groupProfiles(lanes.profiles).map((group) => (
                  <Select.Group key={JSON.stringify(['profiles', group.project])}>
                    <Select.GroupLabel className="px-2 py-1 font-mono text-2xs text-dim">
                      {group.project ?? 'No default project'}
                    </Select.GroupLabel>
                    {group.profiles.map(({ name, profile }) => (
                      <PickerItem
                        key={name}
                        lane="profile"
                        name={name}
                        rows={[profile.gcp.serviceAccount]}
                      />
                    ))}
                  </Select.Group>
                ))}
              </div>
              <div className="grid min-w-0 content-start gap-1">
                <span role="presentation" className="px-2 py-1.5 font-mono text-2xs text-dim">
                  Injections
                </span>
                {groupSecrets(lanes.secrets).map((group) => (
                  <Select.Group key={JSON.stringify(['secrets', group.project])}>
                    <Select.GroupLabel className="px-2 py-1 font-mono text-2xs text-dim">
                      {group.project ?? 'No default project'}
                    </Select.GroupLabel>
                    {group.secrets.map((secret) => (
                      <PickerItem
                        key={secret.name}
                        lane="secret"
                        name={secret.name}
                        rows={[secret.hosts.join(' '), secret.gcp.serviceAccount]}
                      />
                    ))}
                  </Select.Group>
                ))}
              </div>
            </Select.List>
            {footer === undefined ? null : (
              <div className="mt-1 flex border-t border-line p-2">{footer}</div>
            )}
          </Select.Popup>
        </Select.Positioner>
      </Select.Portal>
    </Select.Root>
  )
}

/**
 * What this topic may mint, and the control that changes it: one rendering, on
 * the topic's card and in the new topic dialog alike. `off` is the master
 * switch being off — what it would mint is still what it would mint, so the
 * lists stand, faint, and the trigger cannot be pressed.
 */
export function VaultSelected({
  config,
  selection,
  onChange,
  disabled,
  off = false,
  footer,
}: {
  config: VaultConfig | undefined
  selection: VaultSelection
  onChange: (selection: VaultSelection) => void
  disabled: boolean
  off?: boolean
  footer?: ReactNode
}) {
  return (
    <div className={`grid w-full min-w-0 justify-items-start gap-0.5 ${off ? 'opacity-45' : ''}`}>
      {selection.profiles.length === 0 ? (
        <p className="font-mono text-2xs text-dim">No profiles selected</p>
      ) : (
        <ul aria-label="Selected GCP profiles" className="grid w-full">
          {selection.profiles.map(({ name, profile }) => (
            <li key={name} className="flex min-w-0 items-baseline gap-2">
              <span className="shrink-0 font-mono text-2xs text-ink-2">{name}</span>
              <span className="min-w-0 truncate font-mono text-2xs text-faint">
                {profile.gcp.serviceAccount}
              </span>
            </li>
          ))}
        </ul>
      )}
      {selection.secrets.length === 0 ? null : (
        <div className="mt-2 w-full border-t border-line pt-2">
          <ul aria-label="Selected injections" className="grid w-full gap-1">
            {selection.secrets.map((secret) => (
              <li key={secret.name} className="grid min-w-0 gap-0.5">
                <span className="font-mono text-2xs leading-relaxed">
                  <span className="text-ink-2">{secret.name}</span>
                  <span className="mx-0.5 text-faint">→</span>
                  <span className="break-all text-faint">{secret.hosts.join(' ')}</span>
                </span>
                {/* The account wraps rather than truncating: which account the
                    hub impersonates is the row's fact, and half of one names
                    nothing. */}
                <span className="break-all font-mono text-2xs text-faint">
                  {secret.gcp.serviceAccount}
                </span>
              </li>
            ))}
          </ul>
        </div>
      )}
      <VaultPicker
        config={config ?? { profiles: null, registries: null, secrets: null }}
        selection={selection}
        onChange={onChange}
        disabled={disabled}
        footer={footer}
      />
    </div>
  )
}

interface TopicGoogleLogin {
  controller: AbortController
  finalizing: boolean
}

interface TopicGoogleScope {
  api: HubClient
  login: TopicGoogleLogin | null
}

/**
 * The view owns observation and cancellation; the original hub owns a started
 * commit. `watching` is false where nothing on the screen can use a Google
 * credential — an ad-hoc topic's dashboard — so that screen does not ask the hub
 * about one every two seconds for as long as it is open.
 */
export function useTopicGoogleAccess(api: HubClient, watching = true) {
  const {
    status,
    redirect,
    failure: readFailure,
    refresh,
    accept,
    invalidate,
  } = useGoogleStatus(api)
  const [failure, setFailure] = useState('')
  const [busy, setBusy] = useState(false)
  const [finalizing, setFinalizing] = useState(false)
  const scope = useRef<TopicGoogleScope | null>(null)
  useLayoutEffect(() => {
    const current: TopicGoogleScope = { api, login: null }
    scope.current = current
    setFailure('')
    setBusy(false)
    setFinalizing(false)
    if (!watching)
      return () => {
        if (scope.current === current) scope.current = null
      }
    let first = true
    const stop = poll(async () => {
      // The shared hook owns the initial read; subsequent observations wait for login.
      if (first) {
        first = false
        return
      }
      // A pending login owns Google status; a pre-login poll cannot overwrite its outcome.
      if (current.login !== null) return
      await refresh()
    }, REFRESH)
    return () => {
      stop()
      // A hub switch/unmount detaches this observer, but never cancels a started commit.
      if (scope.current === current) scope.current = null
      if (current.login && !current.login.finalizing) current.login.controller.abort()
      current.login = null
    }
  }, [api, refresh, watching])
  const reconnect = () => {
    const current = scope.current
    // The caller needs a prepared callback so the popup opens within the click gesture.
    if (redirect === '' || current?.api !== api || current.login !== null) return
    const operation: TopicGoogleLogin = { controller: new AbortController(), finalizing: false }
    current.login = operation
    invalidate()
    const owns = () => scope.current === current && current.login === operation
    setBusy(true)
    setFailure('')
    void connectGoogle(api, redirect, operation.controller.signal, () => {
      // Fence the commit notification just like its response: neither belongs to another hub.
      if (!owns()) return
      operation.finalizing = true
      setFinalizing(true)
    })
      .then((answer) => {
        if (owns()) accept(answer)
      })
      .catch((error: Error) => {
        if (owns()) setFailure(error.message)
      })
      .finally(() => {
        // An old finalizer must not release a newer login's controls.
        if (!owns()) return
        current.login = null
        setBusy(false)
        setFinalizing(false)
      })
  }
  const cancel = (): boolean => {
    const current = scope.current
    // Cancellation is refused synchronously at the commit boundary, before React paints it.
    if (current?.api !== api || current.login?.finalizing) return false
    const operation = current.login
    current.login = null
    operation?.controller.abort()
    setBusy(false)
    setFinalizing(false)
    return true
  }
  const sameHub = scope.current?.api === api
  return {
    api,
    accept,
    refresh,
    status: sameHub ? status : undefined,
    failure: sameHub ? failure || readFailure : '',
    busy: sameHub && busy,
    finalizing: sameHub && finalizing,
    reconnect,
    cancel,
    canConnect:
      sameHub && redirect !== '' && status?.configured === true && status.secretsAvailable && !busy,
  }
}

/** Whether Google authorization is in place for the broker to mint with. */
export function googleReady(status: GoogleStatus | undefined): boolean {
  return status?.connected === true && !status.reconnectRequired && status.secretsAvailable
}

function GoogleAccess({ access }: { access: ReturnType<typeof useTopicGoogleAccess> }) {
  const [configure, setConfigure] = useState(false)
  const [storage, setStorage] = useState(false)
  const opener = useRef<HTMLButtonElement>(null)
  const details = useRef<HTMLButtonElement>(null)
  // biome-ignore lint/correctness/useExhaustiveDependencies: hub replacement discards the OAuth page and storage popover.
  useLayoutEffect(() => {
    setConfigure(false)
    setStorage(false)
  }, [access.api])
  // Storage found again closes the popover, so a later loss does not reopen it unasked.
  const secretsAvailable = access.status?.secretsAvailable
  useEffect(() => {
    if (secretsAvailable === true) setStorage(false)
  }, [secretsAvailable])
  return (
    <>
      {access.status === undefined && access.failure === '' ? (
        <span aria-busy="true" className="font-mono text-2xs text-faint">
          Reading Google status…
        </span>
      ) : null}
      {access.status !== undefined && !googleReady(access.status) ? (
        <div className="flex flex-wrap items-center justify-between gap-2 font-mono text-2xs text-waiting-ink">
          <span>
            {!access.status.secretsAvailable
              ? 'Google credentials unavailable'
              : !access.status.configured
                ? 'Google OAuth client not configured'
                : access.status.reconnectRequired
                  ? 'Reconnect required'
                  : 'Google authorization required'}
          </span>
          {access.status.secretsAvailable ? (
            <button
              type="button"
              ref={opener}
              className="text-link hover:underline disabled:opacity-45"
              disabled={access.busy || (access.status.configured && !access.canConnect)}
              onClick={() => (access.status?.configured ? access.reconnect() : setConfigure(true))}
            >
              {access.finalizing
                ? 'Finishing connection'
                : access.busy
                  ? 'Connecting…'
                  : !access.status.configured
                    ? 'Configure OAuth client'
                    : access.status.reconnectRequired
                      ? 'Reconnect Google'
                      : 'Connect Google'}
            </button>
          ) : (
            <button
              type="button"
              ref={details}
              className="text-link hover:underline"
              onClick={() => setStorage(true)}
            >
              View details
            </button>
          )}
        </div>
      ) : null}
      {access.failure !== '' ? (
        <p role="alert" className="text-xs text-bad-ink">
          {access.failure}
          <button
            type="button"
            className="ml-2 text-link"
            onClick={() => void access.refresh()}
            disabled={access.busy}
          >
            Retry
          </button>
        </p>
      ) : null}
      {configure ? (
        <GoogleClientDialog
          api={access.api}
          opener={opener}
          onCancel={() => setConfigure(false)}
          onSaved={(status) => {
            access.accept(status)
            setConfigure(false)
          }}
        />
      ) : null}
      {/* Hidden in the render where the storage is found again, before the effect above closes it. */}
      {storage && secretsAvailable === false ? (
        <Anchored
          anchor={details}
          title="Google credential storage"
          onCancel={() => setStorage(false)}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setStorage(false)}>
                Close
              </button>
              <button type="button" className="btn" onClick={() => void access.refresh()}>
                Recheck storage
              </button>
            </>
          }
        >
          <p role="alert" className="text-xs text-bad-ink">
            Restore hubd’s credential storage: check the hubd service logs and its configured
            credential backend, then restart hubd.
          </p>
          {access.failure ? (
            <p role="alert" className="text-xs text-bad-ink">
              {access.failure}
            </p>
          ) : null}
        </Anchored>
      ) : null}
    </>
  )
}

function RegistryRows({ registries }: { registries: VaultRegistry[] }) {
  return (
    <ul className="divide-y divide-line">
      {registries.map((registry) => (
        <li
          key={JSON.stringify(registry)}
          className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 py-1"
        >
          <span className="min-w-0 flex-1 truncate font-mono text-xs text-ink-2">
            {registry.host}
          </span>
          <span className="font-mono text-2xs text-faint">GCP</span>
          <IdentityDetails name={registry.host} profile={registry} />
          {/* Its own line under the host: the pill would otherwise take the
              width a long registry host needs. */}
          {registry.guest ? (
            <span className="basis-full">
              <span className="inline-block rounded-full border border-line-2 bg-wash px-1.5 font-mono text-2xs text-ink-2">
                guest pulls
              </span>
            </span>
          ) : null}
        </li>
      ))}
    </ul>
  )
}

/**
 * The detected authority a reference names, or none.
 *
 * The rule: attribute a correction only to an authority the reference states
 * outright and the node also detected — the first path component, when it has
 * a dot or a colon or is localhost, which is `projectimage.RegistryHost`'s
 * test. Docker Hub's implicit form is not stated, and a component the scanner
 * could not expand is not known, so neither names a row and their correction
 * goes under the facts instead.
 */
function referenceHost(reference: string | undefined): string | undefined {
  const [first = '', ...path] = (reference ?? '').split('/')
  if (path.length === 0 || first.includes('$')) return undefined
  return first.includes('.') || first.includes(':') || first === 'localhost'
    ? canonicalRegistryHost(first)
    : undefined
}

/** A correction, carried by the detected row its reference names when it names one. */
export interface RegistryCorrection {
  host?: string
  text: string
}

/** Only a warning the operator can act on; the rest is how the scanner works. */
export function registryCorrections(probe: VaultProbe | undefined): RegistryCorrection[] {
  const detected = new Set((probe?.registryHosts ?? []).map(normalizedHost))
  return (probe?.registryDiscovery?.diagnostics ?? []).flatMap((issue) => {
    if (issue.severity !== 'warning' || !issue.remediation) return []
    const host = referenceHost(issue.reference)
    return [{ host: host && detected.has(host) ? host : undefined, text: issue.remediation }]
  })
}

export function buildRemediations(probe: VaultProbe | undefined): string[] {
  return registryCorrections(probe).map((correction) => correction.text)
}

export interface RegistryReading {
  host: string
  serviceAccount?: string
  corrections: string[]
}

/** Every authority the node's scan named, with the mapping the config gives it. */
export function registryReadings(probe: VaultProbe): RegistryReading[] {
  const mappings = matchedRegistries(probe.integrations, probe.registryHosts)
  const corrections = registryCorrections(probe)
  const seen = new Set<string>()
  return (probe.registryHosts ?? []).flatMap((reported) => {
    const host = normalizedHost(reported)
    if (seen.has(host)) return []
    seen.add(host)
    return [
      {
        host: reported,
        serviceAccount: mappings.find((registry) => registry.host === host)?.gcp.serviceAccount,
        corrections: [
          ...new Set(
            corrections.flatMap((correction) =>
              correction.host === host ? [correction.text] : [],
            ),
          ),
        ],
      },
    ]
  })
}

export function NewTopicVault({
  access,
  probe,
  selection,
  onChange,
  onCredentialBlocked,
  disabled,
  loading = false,
  failure = '',
}: {
  access: ReturnType<typeof useTopicGoogleAccess>
  probe?: VaultProbe
  selection: VaultSelection
  onChange: (selection: VaultSelection) => void
  onCredentialBlocked: (blocked: boolean) => void
  disabled: boolean
  loading?: boolean
  failure?: string
}) {
  const empty = probe !== undefined && Object.keys(probe.integrations.profiles ?? {}).length === 0
  const required = selection.registries.length > 0
  // Both are minted from the linked human's Google authorization, so either
  // one selected is a topic that cannot be created without it.
  const needsGoogle = required || selection.secrets.length > 0
  const read = loading || failure ? undefined : probe
  const detected = read?.registryDiscovery ? new Set(read.registryHosts).size : undefined
  const remediations = buildRemediations(read)
  useEffect(() => {
    onCredentialBlocked(needsGoogle && !googleReady(access.status))
    return () => onCredentialBlocked(false)
  }, [access.status, onCredentialBlocked, needsGoogle])

  return (
    <>
      <div className="grid gap-0.5">
        <Switch
          name="gcp-auth"
          label="GCP auth integration"
          checked={selection.enabled}
          disabled={disabled || loading || probe === undefined || empty}
          onChange={(enabled) => onChange({ ...selection, enabled })}
        />
        {/*
          Indented to the switch's label: what this row turns on, under it —
          and only while it is on. A row that is off is the switch alone; what
          it would mint with is not a fact about this topic until then. The
          three lines that say why the switch cannot be moved stand either way.
        */}
        <div className="grid justify-items-start gap-0.5 pl-[2.375rem]">
          {loading ? (
            <span aria-busy="true" className="font-mono text-2xs text-faint">
              Reading configuration…
            </span>
          ) : empty ? (
            <>
              <span className="font-mono text-2xs text-dim">No profiles configured</span>
              <VaultGuide />
            </>
          ) : probe === undefined ? (
            <span className="font-mono text-2xs text-dim">Configuration unavailable</span>
          ) : selection.enabled ? (
            <VaultSelected
              config={probe.integrations}
              selection={selection}
              onChange={onChange}
              disabled={disabled}
            />
          ) : null}
        </div>
      </div>
      {failure ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
      <div className="grid gap-0.5">
        <div className="flex min-w-0 items-center justify-between gap-2">
          {/* The detected mappings decide this, so it is shown and never operated here. */}
          <Switch
            name="build"
            label="Build integration"
            checked={required}
            disabled
            onChange={() => {}}
          />
          {/* What the row counts, on the row: a line of its own under the
              label is one more line down a column that is already long. */}
          {required && detected !== undefined ? (
            <span className="shrink-0 font-mono text-2xs text-faint">
              {detected} {detected === 1 ? 'registry' : 'registries'}
            </span>
          ) : null}
        </div>
        {remediations.map((remediation) => (
          <p key={remediation} className="pl-[2.375rem] font-mono text-2xs text-waiting-ink">
            {remediation}
          </p>
        ))}
      </div>
      {needsGoogle || selection.enabled ? <GoogleAccess access={access} /> : null}
    </>
  )
}

/**
 * What the integration cards have for the Sandbox status card, which is where
 * every condition on this screen is read. The cards themselves show neither.
 */
export interface TopicVaultConditions {
  /** Something is selected that only a Google authorization can serve. */
  googleSelected: boolean
  /** Registry discovery warnings the operator can act on, in the project. */
  buildWarnings: string[]
}

/** Keyed by topic at the caller: in-flight operations can never paint another topic. */
export function TopicVault({
  api,
  view,
  access,
  onConditions,
}: {
  api: HubClient
  view: TopicView
  access: ReturnType<typeof useTopicGoogleAccess>
  onConditions: (conditions: TopicVaultConditions) => void
}) {
  // A new authenticated client or topic owns a fresh editor and all of its observations.
  const scope = useMemo(() => ({ api, key: crypto.randomUUID() }), [api])
  return (
    <TopicVaultContent
      key={`${scope.key}/${view.nodeId}/${view.topic.id}/${view.topic.repo}`}
      api={scope.api}
      view={view}
      access={access}
      onConditions={onConditions}
    />
  )
}

function TopicVaultContent({
  api,
  view,
  access,
  onConditions,
}: {
  api: HubClient
  view: TopicView
  access: ReturnType<typeof useTopicGoogleAccess>
  onConditions: (conditions: TopicVaultConditions) => void
}) {
  const [status, setStatus] = useState<VaultStatus>()
  const [failure, setFailure] = useState('')
  const [readFailure, setReadFailure] = useState('')
  const [now, setNow] = useState(Date.now)
  const [busy, setBusy] = useState(false)
  const [editing, setEditing] = useState(false)
  // The dialog opens on this topic's approvals, never on the message left by
  // whatever failed before it: only a save made here may alarm it.
  const open = () => {
    setFailure('')
    setEditing(true)
  }
  const writing = useRef(false)
  const discovery = useTopicVaultProbe(api, view)
  useEffect(() => {
    let live = true
    const stop = poll(async () => {
      setNow(Date.now())
      // The caller's revisioned write owns status until its response arrives.
      if (writing.current) return
      try {
        const answer = await api.topicVault(view.topic.id)
        if (live && !writing.current) {
          setStatus((current) =>
            current === undefined || answer.revision >= current.revision ? answer : current,
          )
          setReadFailure('')
        }
      } catch (error) {
        if (live)
          setReadFailure(error instanceof Error ? error.message : 'Topic integrations unavailable')
      }
    }, REFRESH)
    return () => {
      live = false
      stop()
    }
  }, [api, view.topic.id])

  const save = async (revision: number, selection: VaultSelection): Promise<boolean> => {
    writing.current = true
    setBusy(true)
    setFailure('')
    try {
      setStatus(await api.setTopicVault(view.topic.id, revision, selection))
      return true
    } catch (error) {
      let message = error instanceof Error ? error.message : 'Saving integrations failed'
      // The caller's stale approval must be reviewed against fresh pins, never replayed.
      if (error instanceof ApiError && error.status === 409) {
        message = 'Approvals changed elsewhere. Review the latest approvals before approving again.'
        try {
          setStatus(await api.topicVault(view.topic.id))
        } catch (refreshError) {
          message += ` ${refreshError instanceof Error ? refreshError.message : 'Reading latest approvals failed'}`
        }
      }
      setFailure(message)
      return false
    } finally {
      writing.current = false
      setBusy(false)
    }
  }
  const selection = status ? pinnedSelection(status) : emptyVaultSelection()
  const disabled = busy || status === undefined
  // The status card carries every condition on this screen, so these cards
  // report what they have rather than saying it themselves.
  const googleSelected =
    (selection.enabled && (selection.profiles.length > 0 || selection.secrets.length > 0)) ||
    selection.registries.length > 0
  // The node's answer, or nothing while it is being read or after it failed.
  const read = discovery.loading || discovery.failure ? undefined : discovery.probe
  // What the picker offers holds on through a recheck: the lanes emptying and
  // filling again under an open dropdown is the reading's progress, not the
  // project's. A failed reading does empty them — what the node last said is
  // no longer something this screen can stand behind — and the approved rows
  // are still there to be cleared either way.
  const declared = discovery.failure ? undefined : discovery.probe?.integrations
  const buildWarnings = buildRemediations(read)
  // Joined rather than the array itself: a fresh array every poll would report
  // the same warnings to the dashboard two seconds apart, forever.
  const warningKey = buildWarnings.join('\n')
  useEffect(() => {
    onConditions({ googleSelected, buildWarnings: warningKey === '' ? [] : warningKey.split('\n') })
    return () => onConditions({ googleSelected: false, buildWarnings: [] })
  }, [googleSelected, warningKey, onConditions])
  // One line for the integration: an agent profile and an injection are minted
  // under the same switch, so what is still live under it is one fact.
  const agentExpiry = status ? residualExpiry(status, ['agent', 'secret'], now) : undefined
  const buildExpiry = status ? residualExpiry(status, ['build'], now) : undefined
  return (
    <>
      <Card
        className="topic-dashboard-vault"
        name="GCP auth integration"
        title={
          <Switch
            label="GCP auth integration"
            checked={selection.enabled}
            disabled={disabled}
            onChange={(enabled) => {
              if (status) void save(status.revision, { ...selection, enabled })
            }}
          />
        }
        action={
          <Menu.Root modal={false}>
            <Menu.Trigger
              nativeButton
              render={
                <IconButton label="GCP integration actions" tooltip={null}>
                  ⋯
                </IconButton>
              }
            />
            <Surface width="w-44">
              <Menu.Item className={item} disabled={!access.canConnect} onClick={access.reconnect}>
                Reconnect Google
              </Menu.Item>
            </Surface>
          </Menu.Root>
        }
      >
        {status === undefined ? (
          <p aria-busy="true" className="font-mono text-2xs text-faint">
            Reading approvals…
          </p>
        ) : null}
        {/*
          Every check is a save of its own: choosing which identities and which
          injections this topic may mint is the thing an operator comes to this
          card to do, and a Save step between the box and the approval is one
          more thing to forget.
        */}
        <VaultSelected
          config={declared}
          selection={selection}
          off={!selection.enabled}
          disabled={disabled || !selection.enabled}
          onChange={(next) => {
            if (status) void save(status.revision, next)
          }}
          footer={
            <button
              type="button"
              className="cursor-pointer border-0 bg-transparent p-0 font-mono text-2xs text-link
                hover:underline disabled:cursor-default disabled:no-underline disabled:opacity-45"
              disabled={discovery.loading}
              onClick={() => void discovery.refresh()}
            >
              Recheck configuration
            </button>
          }
        />
        {status?.archived ? (
          <p className="mt-2 font-mono text-2xs text-faint">Archived · issuance suspended</p>
        ) : null}
        {status?.networkPending ? (
          <p role="status" className="mt-2 font-mono text-2xs text-waiting-ink">
            Network changes pending · restart to apply
          </p>
        ) : null}
        {agentExpiry ? <Residual expiry={agentExpiry} /> : null}
        {failure !== '' || readFailure !== '' ? (
          <p role="alert" className="mt-2 text-xs text-bad-ink">
            {failure || readFailure}
          </p>
        ) : null}
      </Card>
      <Card
        className="topic-dashboard-vault-build"
        name="Build integration"
        title={
          <Switch
            label="Build integration"
            checked={selection.registries.length > 0}
            disabled={disabled}
            onChange={(wanted) => {
              if (!status) return
              // Off withdraws the lot. On approves what the project
              // configuration maps right now and opens the dialog on that
              // reading — and when the reading has nothing to approve, the
              // dialog is all there is: it says what the node answered.
              if (!wanted) {
                void save(status.revision, { ...selection, registries: [] })
                return
              }
              open()
              const detected = read ? matchedRegistries(read.integrations, read.registryHosts) : []
              if (detected.length > 0)
                void save(status.revision, { ...selection, registries: detected })
            }}
          />
        }
        action={
          <Menu.Root modal={false}>
            <Menu.Trigger
              nativeButton
              render={
                <IconButton label="Build integration actions" tooltip={null}>
                  ⋯
                </IconButton>
              }
            />
            <Surface width="w-52">
              <Menu.Item className={item} onClick={() => open()}>
                Details…
              </Menu.Item>
              <Menu.Item
                className={item}
                disabled={discovery.loading}
                onClick={() => void discovery.refresh()}
              >
                Recheck configuration
              </Menu.Item>
            </Surface>
          </Menu.Root>
        }
      >
        <RegistryRows registries={selection.registries} />
        {buildWarnings.length > 0 ? (
          <ul className="mt-2 grid gap-1 text-xs text-waiting-ink">
            {buildWarnings.map((warning) => (
              <li key={warning}>{warning}</li>
            ))}
          </ul>
        ) : null}
        {buildExpiry ? <Residual expiry={buildExpiry} /> : null}
      </Card>
      {editing ? (
        <BuildIntegrationDialog
          discovery={discovery}
          approvals={status !== undefined}
          approvalFailure={failure || readFailure}
          onClose={() => setEditing(false)}
        />
      ) : null}
    </>
  )
}

function Residual({ expiry }: { expiry: string }) {
  return (
    <p className="mt-2 font-mono text-2xs text-waiting-ink">
      Broker-issued tokens may remain valid until {when(expiry)}.
    </p>
  )
}

function BuildIntegrationDialog({
  discovery,
  approvals,
  approvalFailure,
  onClose,
}: {
  discovery: ReturnType<typeof useTopicVaultProbe>
  /** Whether the hub has answered with this topic's approvals at all. */
  approvals: boolean
  /** What the hub said instead — a read failure, or a refused approval. */
  approvalFailure: string
  onClose: () => void
}) {
  const { probe, loading, failure, refresh } = discovery
  const read = loading || failure !== '' ? undefined : probe
  const discovered = read?.registryDiscovery
  const rows = read ? registryReadings(read) : []
  const notes = [
    ...new Set(
      registryCorrections(read).flatMap((correction) =>
        correction.host === undefined ? [correction.text] : [],
      ),
    ),
  ]
  return (
    <Modal
      title="Build integration"
      onCancel={onClose}
      footer={
        <>
          <button type="button" className="btn" disabled={loading} onClick={() => void refresh()}>
            Recheck configuration
          </button>
          <button type="button" className="btn btn-primary" onClick={onClose}>
            Close
          </button>
        </>
      }
    >
      {loading ? (
        <p aria-busy="true" className="font-mono text-2xs text-faint">
          Reading node project configuration…
        </p>
      ) : failure !== '' ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
      {approvalFailure !== '' ? (
        <p role="alert" className="text-xs text-bad-ink">
          {approvalFailure}
        </p>
      ) : approvals ? null : (
        <p aria-busy="true" className="font-mono text-2xs text-faint">
          Reading approvals…
        </p>
      )}
      {discovered ? (
        <dl className="grid grid-cols-[auto_1fr] gap-x-5 gap-y-2 font-mono text-xs">
          <dt className="text-dim">Observation</dt>
          <dd>Node project checkout</dd>
          <dt className="text-dim">Source</dt>
          <dd>
            {discovered.mode === 'image'
              ? 'Configured image'
              : discovered.mode === 'combined'
                ? 'Configured image and Dockerfile'
                : 'Dockerfile'}
          </dd>
          {discovered.image ? (
            <>
              <dt className="text-dim">Image</dt>
              <dd className="break-all">{discovered.image}</dd>
            </>
          ) : null}
          {discovered.dockerfile ? (
            <>
              <dt className="text-dim">Dockerfile</dt>
              <dd className="break-all">{discovered.dockerfile}</dd>
            </>
          ) : null}
          <dt className="text-dim">Discovery</dt>
          <dd>{discovered.mode === 'image' ? 'Image reference' : 'Static image references'}</dd>
        </dl>
      ) : null}
      {notes.length === 0 ? null : (
        <div className="grid gap-1">
          {notes.map((note) => (
            <p key={note} className="font-mono text-2xs text-waiting-ink">
              {note}
            </p>
          ))}
        </div>
      )}
      <ul className="divide-y divide-line">
        {rows.map((row) => (
          <li key={row.host} className="grid gap-1 py-1.5">
            <div className="flex min-w-0 items-baseline gap-2">
              <span className="min-w-0 break-all font-mono text-xs text-ink-2">{row.host}</span>
              <span
                className={`ml-auto break-all text-right font-mono text-2xs ${
                  row.serviceAccount === undefined ? 'text-waiting-ink' : 'text-faint'
                }`}
              >
                {row.serviceAccount ?? 'No mapping'}
              </span>
            </div>
            {row.corrections.map((correction) => (
              <p key={correction} className="font-mono text-2xs text-waiting-ink">
                {correction}
              </p>
            ))}
          </li>
        ))}
      </ul>
    </Modal>
  )
}
