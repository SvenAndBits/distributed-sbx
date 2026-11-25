import { Menu } from '@base-ui/react/menu'
import { Switch } from '@base-ui/react/switch'
import {
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'

import type { HubClient } from '../api/client.ts'
import type { SandboxLogLevel } from '../api/protocol.ts'
import type {
  GithubState,
  HubSettingsStatus,
  NodeView,
  RegistryCredentialStatus,
} from '../api/types.ts'
import { Field, IconButton, Input, Modal } from '../ui/kit.tsx'
import { gravely, item, Surface, separator } from '../ui/menu.tsx'
import { Scrolled } from '../ui/scroll-area.tsx'
import { Select } from '../ui/select.tsx'
import { Card, Row, Saving } from '../ui/settings-row.tsx'
import { FleetKeySettings } from './fleet-key-settings.tsx'
import { FormatSettings } from './format-settings.tsx'
import { GoogleIntegration } from './google-integration.tsx'
import { HotkeySettings } from './hotkey-settings.tsx'
import { LinkGithub } from './link-github.tsx'
import { LinkGitlab } from './link-gitlab.tsx'
import { MCP_DOCS } from './mcp-screen.tsx'
import { PreviewSettings } from './preview-settings.tsx'
import { SandboxPathRow } from './sandbox-path-row.tsx'
import { type SettingSection, SettingsHeading, settingSections } from './settings-sections.tsx'
import { ShellListEditor } from './shell-list.tsx'
import { SSHSettings } from './ssh-settings.tsx'
import { StorageDefaults } from './storage-settings.tsx'

/**
 * Hub-wide policy in one place: the terminal shells the hub applies when it
 * opens a terminal, and the identities Sandbox
 * needs — GitHub connections, SSH identities and signing configuration,
 * and Docker credentials for pulling the default images.
 *
 * Secrets are write-only. This screen shows non-secret status — identities,
 * fingerprints, validation state — and never reads a token, key or value back.
 */
export function SettingsScreen({
  github,
  nodes,
  api,
  onChange,
}: {
  /** The account-wide link, polled by the hub screen, for the link control. */
  github: GithubState | undefined
  nodes: NodeView[]
  api: HubClient
  /** Refreshes the hub screen's own poll after a change lands. */
  onChange: () => Promise<unknown>
}) {
  const [settings, setSettings] = useState<HubSettingsStatus>()
  const [failure, setFailure] = useState<string>()
  const [savingRelay, setSavingRelay] = useState(false)
  const [activeSection, setActiveSection] = useState<SettingSection>(settingSections[0].id)
  const scope = useMemo(
    () => ({ api, id: crypto.randomUUID(), active: false, generation: 0, savingRelay: false }),
    [api],
  )

  const load = useCallback(async () => {
    const generation = ++scope.generation
    try {
      const status = await api.settings()
      // Defend the current hub and Relay mutation from older settings reads.
      if (!scope.active || generation !== scope.generation) return
      setSettings(status)
      setFailure(undefined)
      return status
    } catch (error) {
      if (!scope.active || generation !== scope.generation) return
      setFailure(error instanceof Error ? error.message : String(error))
    }
  }, [api, scope])

  useLayoutEffect(() => {
    scope.active = true
    setSettings(undefined)
    setFailure(undefined)
    setSavingRelay(false)
    void load()
    return () => {
      scope.active = false
      scope.generation++
    }
  }, [load, scope])

  const scroller = useRef<HTMLDivElement>(null)
  const selectSection = useCallback((id: SettingSection) => {
    const root = scroller.current
    const target = document.getElementById(id)
    if (root === null || target === null) return
    root.scrollTo({
      top:
        root.scrollTop + target.getBoundingClientRect().top - root.getBoundingClientRect().top - 96,
    })
    setActiveSection(id)
  }, [])
  useEffect(() => {
    const root = scroller.current
    if (root === null) return
    const sections = settingSections.map(({ id }) => document.getElementById(id))

    const track = () => {
      const top = root.getBoundingClientRect().top + 120
      const active = sections
        .filter((section) => section !== null && section.getBoundingClientRect().top <= top)
        .at(-1)
      setActiveSection((active?.id as SettingSection | undefined) ?? settingSections[0].id)
    }
    track()
    root.addEventListener('scroll', track, { passive: true })
    window.addEventListener('resize', track)
    return () => {
      root.removeEventListener('scroll', track)
      window.removeEventListener('resize', track)
    }
  }, [])

  // A setting change can affect another status — linking an account is what
  // lets the hub ask GitHub whether the signing key is registered — so every
  // write refreshes this screen and the hub screen's poll.
  const refresh = useCallback(() => Promise.all([load(), onChange()]), [load, onChange])

  return (
    <Scrolled
      render={<main aria-label="Settings" />}
      viewportRef={scroller}
      className="flex-1 bg-surface"
      remember={{ key: 'settings', ready: settings !== undefined }}
    >
      <div className="mx-auto grid max-w-5xl items-start gap-8 px-4 py-8 md:grid-cols-[10rem_minmax(0,1fr)] md:px-8">
        <nav
          aria-label="Settings sections"
          className="sticky top-0 z-10 -mx-4 flex gap-1 overflow-x-auto border-b border-line
            bg-surface px-4 py-3 md:top-6 md:mx-0 md:grid md:border-0 md:bg-transparent md:p-0"
        >
          {settingSections.map(({ id, label, group }, index) => (
            <div key={id} className="contents">
              {index === 0 || settingSections[index - 1]?.group !== group ? (
                <span className="hidden pt-3 font-mono text-2xs uppercase tracking-wider text-faint first:pt-0 md:block">
                  {group}
                </span>
              ) : null}
              <a
                href={`#${id}`}
                onClick={(event) => {
                  event.preventDefault()
                  selectSection(id)
                }}
                aria-current={activeSection === id ? 'location' : undefined}
                className="shrink-0 rounded-lg px-2.5 py-1.5 text-xs text-ink-3 hover:bg-paper
                  aria-[current=location]:bg-paper aria-[current=location]:text-ink"
              >
                {label}
              </a>
            </div>
          ))}
        </nav>

        <div className="grid max-w-2xl gap-8">
          <a
            href={MCP_DOCS}
            target="_blank"
            rel="noreferrer"
            className="justify-self-start text-xs text-link hover:underline"
          >
            MCP documentation
          </a>
          {failure ? (
            <p role="alert" className="text-xs text-bad-ink">
              {failure}
            </p>
          ) : null}

          <HotkeySettings />

          <FormatSettings />
          <PreviewSettings key={`file-previews-${scope.id}`} api={api} />

          <section
            id="terminal-settings"
            className="grid scroll-mt-24 gap-3 border-t border-line pt-6"
          >
            <SettingsHeading id="terminal-settings" />
            {settings === undefined ? (
              <p className="font-mono text-2xs text-dim">loading…</p>
            ) : (
              <ShellListEditor
                shells={settings.launch.shells}
                onSave={(shells) => api.setShells(shells)}
                onFailure={setFailure}
              />
            )}
          </section>

          <section
            id="relay-settings"
            className="grid scroll-mt-24 gap-3 border-t border-line pt-6"
          >
            <SettingsHeading id="relay-settings" />
            {settings === undefined ? (
              <Card>
                <Row
                  role="status"
                  line={
                    <span className="text-dim">
                      {failure ? 'Relay status unavailable' : 'Reading relay status…'}
                    </span>
                  }
                />
              </Card>
            ) : (
              <Card>
                <Row
                  role="status"
                  aria-label="Relay availability"
                  dot={settings.relay.origin === undefined ? 'idle' : 'running'}
                  line={settings.relay.origin ?? 'Not configured'}
                  note={
                    settings.relay.origin === undefined
                      ? undefined
                      : `ports on ${relayPattern(settings.relay.origin)}`
                  }
                />
                <Row
                  line={<label htmlFor="relay-rewrite">Rewrite Host header</label>}
                  note={
                    settings.relay.rewriteHost
                      ? 'rewritten to the upstream address'
                      : 'preserved as the public relay host'
                  }
                  actions={
                    <>
                      <Saving busy={savingRelay} />
                      <Switch.Root
                        id="relay-rewrite"
                        aria-label="Rewrite Host header"
                        aria-describedby="relay-rewrite-description"
                        checked={settings.relay.rewriteHost}
                        disabled={savingRelay}
                        onCheckedChange={(checked) => {
                          // Defend the caller from duplicate writes before the switch is disabled.
                          if (scope.savingRelay) return
                          scope.savingRelay = true
                          scope.generation++
                          setSavingRelay(true)
                          void api.setRelaySettings(checked).then(
                            (relay) => {
                              // A previous hub's write must not update the replacement screen.
                              if (!scope.active) return
                              scope.generation++
                              scope.savingRelay = false
                              setSettings((current) => current && { ...current, relay })
                              setFailure(undefined)
                              setSavingRelay(false)
                            },
                            (error: Error) => {
                              if (!scope.active) return
                              scope.savingRelay = false
                              setFailure(error.message)
                              setSavingRelay(false)
                            },
                          )
                        }}
                        className="relative h-5 w-9 shrink-0 rounded-full border border-line-2 bg-surface transition-colors
                          data-[checked]:border-accent data-[checked]:bg-accent data-[disabled]:opacity-50"
                      >
                        <Switch.Thumb
                          className="absolute top-0.5 left-0.5 size-3.5 rounded-full bg-ink-3 transition-transform
                            data-[checked]:translate-x-4 data-[checked]:bg-on-accent"
                        />
                      </Switch.Root>
                    </>
                  }
                />
                <p id="relay-rewrite-description" className="sr-only">
                  Off by default. Rewrite the Host header to the local upstream address instead of
                  preserving the public relay host. This default applies to new leases without an
                  explicit override; it does not enable Relay or change active leases.
                </p>
              </Card>
            )}
          </section>

          <section
            id="github-settings"
            className="grid scroll-mt-24 gap-3 border-t border-line pt-6"
          >
            <SettingsHeading id="github-settings" />
            <LinkGithub github={github} api={api} onChange={refresh} onFailure={setFailure} />
          </section>

          <section
            id="gitlab-settings"
            className="grid scroll-mt-24 gap-3 border-t border-line pt-6"
          >
            <SettingsHeading id="gitlab-settings" />
            <LinkGitlab key={scope.id} api={api} />
          </section>

          <FleetKeySettings key={`fleet-${scope.id}`} api={api} />

          <GoogleIntegration api={api} />

          <SSHSettings
            key={scope.id}
            api={api}
            status={settings?.ssh}
            reload={async () => (await load())?.ssh}
          />

          <section
            id="image-settings"
            className="grid scroll-mt-24 gap-3 border-t border-line pt-6"
          >
            <SettingsHeading id="image-settings" />
            <RegistryCredentials
              key={
                settings?.registries.map((entry) => `${entry.host}:${entry.username}`).join('|') ??
                ''
              }
              registries={settings?.registries}
              api={api}
              onChange={refresh}
            />
          </section>

          <StorageDefaults api={api} />

          <section
            id="diagnostics-settings"
            className="grid scroll-mt-24 gap-3 border-t border-line pt-6"
          >
            <SettingsHeading id="diagnostics-settings" />
            {settings === undefined ? (
              <p className="font-mono text-2xs text-dim">loading…</p>
            ) : (
              <SandboxDiagnostics
                initialLevel={settings.sandboxLogLevel}
                initialInstrumentation={settings.sandboxInstrumentation}
                nodes={nodes}
                api={api}
              />
            )}
          </section>
        </div>
      </div>
    </Scrolled>
  )
}

/** The origins the relay serves: one label per lease under its host. */
export function relayPattern(origin: string): string {
  const { protocol, host } = new URL(origin)
  return `${protocol}//*.${host}`
}

/**
 * Whether each node writes Sandbox runtime logs, at what level, and whether it
 * samples its sandboxes. Every control saves on change; under each switch that
 * is on, the nodes that have reported the matching directory are listed,
 * because the setting is the only place the path is stated.
 */
export function SandboxDiagnostics({
  initialLevel,
  initialInstrumentation,
  nodes,
  api,
}: {
  initialLevel: SandboxLogLevel
  initialInstrumentation: boolean
  nodes: NodeView[]
  api: Pick<HubClient, 'setSandboxLogLevel' | 'clearSandboxLogLevel' | 'setSandboxInstrumentation'>
}) {
  const [level, setLevel] = useState(initialLevel)
  const [instrumented, setInstrumented] = useState(initialInstrumentation)
  // Which control is writing, so that one write is reported once: the switch
  // and the level share a save and would otherwise both say it.
  const [saving, setSaving] = useState<'switch' | 'level' | 'instrumentation'>()
  const [failure, setFailure] = useState('')

  const settle = <T,>(write: Promise<T>, apply: (saved: T) => void, revert: () => void) => {
    setFailure('')
    void write.then(
      (saved) => {
        apply(saved)
        setSaving(undefined)
      },
      (error: Error) => {
        // A refused write puts the control back on what the hub still holds.
        revert()
        setSaving(undefined)
        setFailure(error.message)
      },
    )
  }

  const save = (next: SandboxLogLevel, control: 'switch' | 'level') => {
    const previous = level
    setLevel(next)
    setSaving(control)
    settle(
      next === 'off'
        ? api.clearSandboxLogLevel().then(() => 'off' as const)
        : api.setSandboxLogLevel(next),
      setLevel,
      () => setLevel(previous),
    )
  }

  const instrument = (next: boolean) => {
    setInstrumented(next)
    setSaving('instrumentation')
    settle(api.setSandboxInstrumentation(next), setInstrumented, () => setInstrumented(!next))
  }

  const enabled = level !== 'off'
  const logRoots = nodes.filter((node) => node.sandboxLogRoot !== '')
  const diagnosticsRoots = nodes.filter((node) => node.sandboxDiagnosticsRoot !== '')

  const busy = saving !== undefined

  return (
    <>
      <Card>
        <Row
          line="Logging"
          actions={
            <>
              <Saving busy={saving === 'switch'} />
              <DiagnosticsSwitch
                label="Enable sandbox logging"
                checked={enabled}
                disabled={busy}
                onChange={(checked) => save(checked ? 'debug' : 'off', 'switch')}
              />
            </>
          }
        />
        {enabled ? (
          <>
            <Row
              line={
                <span className="text-xs text-waiting-ink">
                  Nothing is sanitized. No encryption, no redaction.
                </span>
              }
              actions={
                <>
                  <Saving busy={saving === 'level'} />
                  <Select
                    label="Level"
                    items={LOG_LEVELS}
                    value={level}
                    disabled={busy}
                    onChange={(next) => save(next as SandboxLogLevel, 'level')}
                  />
                </>
              }
            />
            {logRoots.map((node) => (
              <SandboxPathRow key={node.id} node={node} path={node.sandboxLogRoot} />
            ))}
          </>
        ) : null}
        <Row
          line="Instrumentation"
          actions={
            <>
              <Saving busy={saving === 'instrumentation'} />
              <DiagnosticsSwitch
                label="Enable sandbox instrumentation"
                checked={instrumented}
                disabled={busy}
                onChange={instrument}
              />
            </>
          }
        />
        {instrumented
          ? diagnosticsRoots.map((node) => (
              <SandboxPathRow key={node.id} node={node} path={node.sandboxDiagnosticsRoot} />
            ))
          : null}
      </Card>
      {failure ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
    </>
  )
}

/** The on/off switch of one diagnostics row. */
function DiagnosticsSwitch({
  label,
  checked,
  disabled,
  onChange,
}: {
  label: string
  checked: boolean
  disabled: boolean
  onChange: (checked: boolean) => void
}) {
  return (
    <Switch.Root
      aria-label={label}
      checked={checked}
      disabled={disabled}
      onCheckedChange={onChange}
      className="relative h-5 w-9 shrink-0 rounded-full border border-line-2 bg-surface transition-colors
        data-[checked]:border-accent data-[checked]:bg-accent data-[disabled]:opacity-50"
    >
      <Switch.Thumb
        className="absolute top-0.5 left-0.5 size-3.5 rounded-full bg-ink-3 transition-transform
          data-[checked]:translate-x-4 data-[checked]:bg-on-accent"
      />
    </Switch.Root>
  )
}

const LOG_LEVELS = [
  { value: 'error', label: 'Error' },
  { value: 'warn', label: 'Warn' },
  { value: 'info', label: 'Info' },
  { value: 'debug', label: 'Debug' },
  { value: 'trace', label: 'Trace' },
]

/**
 * The tokens the hub pulls sandbox images with, one per registry host. A token
 * is write-only: it is replaced through the same dialog that adds one, because
 * the hub upserts and there is nothing to show of the stored one.
 */
export function RegistryCredentials({
  registries,
  api,
  onChange,
}: {
  registries: RegistryCredentialStatus[] | undefined
  api: Pick<HubClient, 'setRegistryCredential' | 'clearRegistryCredential'>
  onChange: () => Promise<unknown>
}) {
  const adding = useRef<HTMLButtonElement>(null)
  const [add, setAdd] = useState(false)
  // A refused removal is reported under this card rather than at the top of the
  // screen, which is several sections away by the time this one is on it.
  const [failure, setFailure] = useState('')

  if (registries === undefined)
    return (
      <Card>
        <Row line={<span className="text-dim">Asking the hub…</span>} />
      </Card>
    )

  return (
    <>
      <Card>
        <Row
          line={
            registries.length === 0
              ? 'No registry credential'
              : `${registries.length} ${registries.length === 1 ? 'registry' : 'registries'}`
          }
          actions={
            <button
              type="button"
              ref={adding}
              className={registries.length === 0 ? 'btn btn-primary' : 'btn'}
              onClick={() => setAdd(true)}
            >
              Add credential
            </button>
          }
        />
        {registries.map((entry) => (
          <CredentialRow
            key={entry.host}
            entry={entry}
            api={api}
            onChange={onChange}
            onFailure={setFailure}
          />
        ))}
        {add ? (
          <CredentialDialog
            stored={undefined}
            api={api}
            opener={adding}
            onCancel={() => setAdd(false)}
            onSaved={() => {
              setAdd(false)
              return onChange()
            }}
          />
        ) : null}
      </Card>
      {failure ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
    </>
  )
}

function CredentialRow({
  entry,
  api,
  onChange,
  onFailure,
}: {
  entry: RegistryCredentialStatus
  api: Pick<HubClient, 'setRegistryCredential' | 'clearRegistryCredential'>
  onChange: () => Promise<unknown>
  onFailure: (message: string) => void
}) {
  const trigger = useRef<HTMLButtonElement>(null)
  const [replacing, setReplacing] = useState(false)
  const [removing, setRemoving] = useState(false)

  return (
    <Row
      sub
      line={
        <>
          <span className="text-ink">{entry.host}</span> · {entry.username}
        </>
      }
      actions={
        <>
          <Saving busy={removing} />
          <Menu.Root modal={false}>
            <Menu.Trigger
              disabled={removing}
              render={
                <IconButton label={`Actions for ${entry.host}`} tooltip={null} ref={trigger}>
                  ⋯
                </IconButton>
              }
            />
            <Surface width="w-44" finalFocus={replacing ? false : trigger}>
              <Menu.Item className={item} onClick={() => setReplacing(true)}>
                Replace token
              </Menu.Item>
              <Menu.Separator className={separator} />
              <Menu.Item
                className={gravely}
                onClick={() => {
                  setRemoving(true)
                  onFailure('')
                  void api
                    .clearRegistryCredential(entry.host)
                    .then(() => onChange())
                    .catch((error: Error) => {
                      onFailure(error.message)
                      setRemoving(false)
                    })
                }}
              >
                Remove
              </Menu.Item>
            </Surface>
          </Menu.Root>
          {replacing ? (
            <CredentialDialog
              stored={entry}
              api={api}
              opener={trigger}
              onCancel={() => setReplacing(false)}
              onSaved={() => {
                setReplacing(false)
                return onChange()
              }}
            />
          ) : null}
        </>
      }
    />
  )
}

function CredentialDialog({
  stored,
  api,
  opener,
  onCancel,
  onSaved,
}: {
  /** The credential being replaced, or nothing when one is being added. */
  stored: RegistryCredentialStatus | undefined
  api: Pick<HubClient, 'setRegistryCredential'>
  opener: RefObject<HTMLButtonElement | null>
  onCancel: () => void
  onSaved: () => Promise<unknown>
}) {
  const [host, setHost] = useState(stored?.host ?? 'ghcr.io')
  const [username, setUsername] = useState(stored?.username ?? '')
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState('')
  const incomplete = host.trim() === '' || username.trim() === '' || token.trim() === ''

  return (
    <Modal
      title="Registry credential"
      subtitle={stored?.host}
      opener={opener}
      sealed={busy}
      onCancel={onCancel}
      footer={
        <>
          <button type="button" className="btn" disabled={busy} onClick={onCancel}>
            Cancel
          </button>
          <button
            type="button"
            className="btn btn-primary"
            disabled={busy || incomplete}
            onClick={() => {
              setBusy(true)
              setFailure('')
              void api
                .setRegistryCredential(host.trim(), username.trim(), token.trim())
                .then(() => onSaved())
                .catch((error: Error) => {
                  // The page's alert is behind this dialog's backdrop.
                  setFailure(error.message)
                  setBusy(false)
                })
            }}
          >
            Save credential
          </button>
        </>
      }
    >
      <Field control label="Registry host">
        <Input
          value={host}
          readOnly={stored !== undefined}
          onChange={(event) => setHost(event.target.value)}
          aria-label="Registry host"
          autoComplete="off"
        />
      </Field>
      <Field control label="Registry username">
        <Input
          value={username}
          onChange={(event) => setUsername(event.target.value)}
          aria-label="Registry username"
          autoComplete="username"
        />
      </Field>
      <Field control label="Personal access token">
        <Input
          type="password"
          value={token}
          onChange={(event) => setToken(event.target.value)}
          aria-label="Registry personal access token"
          autoComplete="new-password"
        />
      </Field>
      {failure ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
    </Modal>
  )
}
