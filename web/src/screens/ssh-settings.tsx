import { Menu } from '@base-ui/react/menu'
import { Tabs } from '@base-ui/react/tabs'
import { type RefObject, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { flushSync } from 'react-dom'
import { ApiError, type HubClient } from '../api/client.ts'
import type {
  SSHSettings as Configuration,
  SSHHostScan,
  SSHKey,
  SSHKeyImport,
  SSHRegistration,
  SSHSettingsStatus,
} from '../api/types.ts'
import { when } from '../ui/format.ts'
import { Field, IconButton, Input, Modal } from '../ui/kit.tsx'
import { gravely, item, Surface, separator } from '../ui/menu.tsx'
import { Select } from '../ui/select.tsx'
import { Card, Row, Saving } from '../ui/settings-row.tsx'
import { TAB } from '../ui/tab.ts'
import { SettingsHeading } from './settings-sections.tsx'

/** The part of the hub client this section is made of. */
export type SSHApi = Pick<
  HubClient,
  'importSSHKey' | 'deleteSSHKey' | 'setSSHSettings' | 'scanSSHHost'
>

type Editing = {
  snapshot: SSHSettingsStatus
  opener: RefObject<HTMLElement | null>
} & (
  | { kind: 'import' | 'committer' | 'host' }
  | { kind: 'delete'; key: SSHKey }
  | { kind: 'view'; key: SSHKey }
)

const registrationLabel: Record<SSHRegistration, string> = {
  registered: 'registered',
  'not-registered': 'not registered',
  unknown: 'unknown',
}

/**
 * SSH keys and signing, as three cards.
 *
 * The first says what the sandboxes use: which key answers GitHub, which key
 * signs commits, and as whom. The two choices are inline and save on change;
 * the committer has a dialog. The second lists the keys, each with its GitHub
 * registration and a `⋯` for the public key and deletion, and imports new
 * ones. The third lists the trusted hosts — GitHub's bundled ones, then the
 * operator's — and adds one at a time.
 *
 * Every write goes out at the revision the screen was last read at: the hub
 * refuses a stale one, and the refusal is shown where the change was made —
 * in the dialog, or on the section — while the fresh status is read.
 *
 * Mounted per authenticated hub by SettingsScreen; drafts retain the revision
 * they opened on.
 */
export function SSHSettings({
  api,
  status,
  reload,
}: {
  api: SSHApi
  status: SSHSettingsStatus | undefined
  reload: () => Promise<SSHSettingsStatus | undefined>
}) {
  const [editing, setEditing] = useState<Editing>()
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState('')
  const [conflict, setConflict] = useState(false)
  const [needsRefresh, setNeedsRefresh] = useState(false)
  // Whether the Add host dialog has anything to add: ticked or typed.
  const [hostLines, setHostLines] = useState(0)
  // Which inline control's write is out, so its own Saving says so.
  const [saving, setSaving] = useState<string>()
  const live = useRef(false)
  const pending = useRef(false)
  const reads = useRef(0)
  const importButton = useRef<HTMLButtonElement>(null)
  const retryButton = useRef<HTMLButtonElement>(null)
  const committerButton = useRef<HTMLButtonElement>(null)
  const addHostButton = useRef<HTMLButtonElement>(null)
  // Each key row's `⋯`, so a dialog raised from it can hand the keyboard back.
  const keyMenus = useRef(new Map<string, HTMLButtonElement>())
  useLayoutEffect(() => {
    live.current = true
    return () => {
      live.current = false
      reads.current++
    }
  }, [])

  const refresh = async () => {
    const generation = ++reads.current
    try {
      const fresh = await reload()
      // An older read or detached observer never changes the current controls.
      if (!live.current || generation !== reads.current) return
      setNeedsRefresh(fresh === undefined)
      if (fresh !== undefined && !editing) setFailure('')
    } catch (error) {
      if (!live.current || generation !== reads.current) return
      setNeedsRefresh(true)
      setFailure(error instanceof Error ? error.message : 'SSH status could not be read')
    }
  }
  const mutate = async (write: () => Promise<void>, committed?: () => void, control?: string) => {
    // Defend the caller from duplicate submissions before React disables the controls.
    if (pending.current || conflict || needsRefresh) return
    pending.current = true
    reads.current++
    setBusy(true)
    setSaving(control)
    setFailure('')
    let completed = false
    try {
      await write()
      if (!live.current) return
      // Clear private inputs on commit, even if reading public status subsequently fails.
      committed?.()
      await refresh()
      completed = true
    } catch (error) {
      if (!live.current) return
      if (error instanceof ApiError && error.status === 409 && control === undefined) {
        // A dialog's draft is stale: the caller must review fresh keys/defaults;
        // never replay a stale change.
        setConflict(true)
        setFailure(`${error.message}. Close and reopen to review the latest SSH settings.`)
        await refresh()
      } else if (error instanceof ApiError && error.status === 409) {
        // An inline control has no draft to review: the fresh status is read
        // and the control shows it. The read clears the failure line, so the
        // message goes up after it.
        await refresh()
        setFailure(`${error.message}. The latest SSH settings are shown.`)
      } else {
        setFailure(error instanceof Error ? error.message : 'SSH settings could not be saved')
      }
    } finally {
      pending.current = false
      if (live.current) {
        setSaving(undefined)
        if (completed) {
          // Base UI restores focus during dialog removal. Commit the refreshed
          // controls first so it sees an enabled opener (or Retry on read failure).
          flushSync(() => setBusy(false))
          // That commit may also apply a pending hub replacement.
          if (live.current) setEditing(undefined)
        } else {
          setBusy(false)
        }
      }
    }
  }
  const open = (next: Editing) => {
    setFailure('')
    setConflict(false)
    setEditing(next)
  }
  const close = () => {
    // A committed mutation cannot be cancelled by dismissing its modal.
    if (pending.current) return
    setEditing(undefined)
    setConflict(false)
    setFailure('')
  }
  /** Writes the settings as they stand with one part replaced. */
  const configure = (
    snapshot: SSHSettingsStatus,
    patch: Partial<Configuration>,
    control?: string,
  ) =>
    mutate(
      () => api.setSSHSettings(snapshot.revision, { ...configuration(snapshot), ...patch }),
      undefined,
      control,
    )

  const disabled = busy || needsRefresh || status === undefined
  const keyChoices = (empty: string) => [
    { value: '', label: empty },
    ...(status?.keys ?? []).map((key) => ({ value: key.id, label: key.label })),
  ]
  const committer =
    status === undefined
      ? undefined
      : status.committerName && status.committerEmail
        ? `${status.committerName} <${status.committerEmail}>`
        : status.committerName || status.committerEmail || undefined
  const hosts = status === undefined ? undefined : trustedHosts(status)

  return (
    <section
      id="ssh-settings"
      aria-label="SSH keys and signing"
      className="grid scroll-mt-24 gap-3 border-t border-line pt-6"
    >
      <SettingsHeading id="ssh-settings" />
      {needsRefresh ? (
        <Card>
          <Row
            role="alert"
            dot="bad"
            line="SSH status unavailable"
            note={failure}
            noteTone="bad"
            actions={
              <button
                ref={retryButton}
                type="button"
                className="btn"
                disabled={busy}
                onClick={() => void refresh()}
              >
                Retry
              </button>
            }
          />
        </Card>
      ) : null}
      {failure && !editing && !needsRefresh ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
      {status === undefined ? (
        needsRefresh ? null : (
          <Card>
            <Row line={<span className="text-dim">Loading…</span>} />
          </Card>
        )
      ) : (
        <>
          <Card>
            <Row
              line="GitHub authentication"
              actions={
                <>
                  <Saving busy={saving === 'auth'} />
                  <Select
                    label="GitHub authentication key"
                    items={keyChoices('Agent discovery')}
                    value={status.authenticationKeyId}
                    disabled={disabled}
                    onChange={(id) => void configure(status, { authenticationKeyId: id }, 'auth')}
                  />
                </>
              }
            />
            <Row
              line="Commit signing"
              actions={
                <>
                  <Saving busy={saving === 'sign'} />
                  <Select
                    label="Commit signing key"
                    items={keyChoices('Unsigned')}
                    value={status.signingKeyId}
                    disabled={disabled}
                    onChange={(id) => {
                      // A signer without a committer is a write the hub refuses;
                      // say so here, and the choice stays where it was.
                      if (
                        id !== '' &&
                        (!status.committerName.trim() || !status.committerEmail.trim())
                      ) {
                        setFailure(
                          'Set the committer name and email before choosing a signing key.',
                        )
                        return
                      }
                      void configure(status, { signingKeyId: id }, 'sign')
                    }}
                  />
                </>
              }
            />
            <Row
              line="Committer"
              note={committer ?? 'not set'}
              actions={
                <button
                  ref={committerButton}
                  type="button"
                  className="btn"
                  aria-label="Edit committer"
                  disabled={disabled}
                  onClick={() =>
                    open({ kind: 'committer', snapshot: status, opener: committerButton })
                  }
                >
                  Edit
                </button>
              }
            />
          </Card>

          <Card>
            <Row
              line={
                status.keys.length === 0
                  ? 'No SSH keys'
                  : `${status.keys.length} ${status.keys.length === 1 ? 'key' : 'keys'}`
              }
              actions={
                <button
                  ref={importButton}
                  type="button"
                  className={status.keys.length === 0 ? 'btn btn-primary' : 'btn'}
                  disabled={disabled}
                  onClick={() => open({ kind: 'import', snapshot: status, opener: importButton })}
                >
                  Import SSH key
                </button>
              }
            />
            <ul
              className={`m-0 list-none p-0 ${status.keys.length === 0 ? '' : 'border-t border-line'}`}
            >
              {status.keys.map((key) => {
                const registration = status.registration[key.id] ?? {
                  authentication: 'unknown',
                  signing: 'unknown',
                }
                const inUse =
                  key.id === status.authenticationKeyId || key.id === status.signingKeyId
                const dot =
                  registration.authentication === 'registered' ||
                  registration.signing === 'registered'
                    ? 'running'
                    : registration.authentication === 'not-registered' ||
                        registration.signing === 'not-registered'
                      ? 'waiting'
                      : undefined
                return (
                  <Row
                    key={key.id}
                    sub
                    role="listitem"
                    aria-label={key.label}
                    dot={dot}
                    line={
                      <>
                        <span className="text-ink">{key.label}</span>{' '}
                        <span className="text-dim">{key.algorithm}</span>
                        {inUse ? <span className="text-faint"> · in use</span> : null}
                      </>
                    }
                    note={
                      <>
                        GitHub auth {registrationLabel[registration.authentication]} · signing{' '}
                        {registrationLabel[registration.signing]}
                        <br />
                        {key.fingerprint}
                      </>
                    }
                    actions={
                      <Menu.Root modal={false}>
                        <Menu.Trigger
                          disabled={disabled}
                          render={
                            <IconButton
                              label={`Actions for ${key.label}`}
                              tooltip={null}
                              ref={(element) => {
                                if (element) keyMenus.current.set(key.id, element)
                                else keyMenus.current.delete(key.id)
                              }}
                            >
                              ⋯
                            </IconButton>
                          }
                        />
                        <Surface
                          width="w-48"
                          finalFocus={
                            editing ? false : { current: keyMenus.current.get(key.id) ?? null }
                          }
                        >
                          <Menu.Item
                            className={item}
                            onClick={() => {
                              void navigator.clipboard
                                .writeText(key.publicKey)
                                .catch((error: Error) => {
                                  if (live.current) setFailure(error.message)
                                })
                            }}
                          >
                            Copy public key
                          </Menu.Item>
                          <Menu.Item
                            className={item}
                            onClick={() =>
                              open({
                                kind: 'view',
                                key,
                                snapshot: status,
                                opener: { current: keyMenus.current.get(key.id) ?? null },
                              })
                            }
                          >
                            View public key
                          </Menu.Item>
                          <Menu.Separator className={separator} />
                          {/* hubd refuses to delete a selected key; the item says so by staying shut. */}
                          <Menu.Item
                            className={gravely}
                            disabled={inUse}
                            onClick={() =>
                              open({
                                kind: 'delete',
                                key,
                                snapshot: status,
                                opener: { current: keyMenus.current.get(key.id) ?? null },
                              })
                            }
                          >
                            Delete key
                          </Menu.Item>
                        </Surface>
                      </Menu.Root>
                    }
                  />
                )
              })}
            </ul>
          </Card>

          {hosts === undefined ? null : (
            <Card>
              <Row
                line="Trusted hosts"
                note={`${hosts.bundled.length} built in · ${hosts.added.length} added`}
                actions={
                  <button
                    ref={addHostButton}
                    type="button"
                    className="btn"
                    disabled={disabled}
                    onClick={() => open({ kind: 'host', snapshot: status, opener: addHostButton })}
                  >
                    Add host
                  </button>
                }
              />
              <ul className="m-0 list-none border-t border-line p-0">
                {keyed(hosts.bundled).map(([key, line]) => (
                  <HostRow key={key} line={line} builtIn />
                ))}
                {keyed(hosts.added).map(([key, line]) => (
                  <HostRow
                    key={key}
                    line={line}
                    saving={saving === `host:${line}`}
                    disabled={disabled}
                    onRemove={() =>
                      void configure(
                        status,
                        { additionalKnownHosts: withoutLine(status.additionalKnownHosts, line) },
                        `host:${line}`,
                      )
                    }
                  />
                ))}
              </ul>
            </Card>
          )}
        </>
      )}
      {editing ? (
        <Modal
          title={
            {
              import: 'Import SSH key',
              committer: 'Committer',
              host: 'Trusted host',
              delete: 'Delete SSH key?',
              view: editing.kind === 'view' ? editing.key.label : '',
            }[editing.kind]
          }
          subtitle={
            editing.kind === 'delete' || editing.kind === 'view'
              ? editing.key.fingerprint
              : undefined
          }
          insists={editing.kind === 'delete'}
          sealed={busy}
          opener={() => {
            const target = editing.opener.current
            // Cancellation returns to the surviving control; removal needs the
            // stable import control.
            if (target instanceof HTMLButtonElement && target.isConnected && !target.disabled)
              return target
            if (!target?.isConnected && importButton.current && !importButton.current.disabled)
              return importButton.current
            // A failed status refresh disables mutations; its recovery control remains usable.
            return retryButton.current
          }}
          onCancel={close}
          footer={
            <>
              <button type="button" className="btn" disabled={busy} onClick={close}>
                {editing.kind === 'view' ? 'Close' : 'Cancel'}
              </button>
              {editing.kind === 'delete' ? (
                <button
                  type="button"
                  className="btn btn-danger"
                  disabled={busy || conflict || needsRefresh}
                  onClick={() =>
                    void mutate(() => api.deleteSSHKey(editing.key.id, editing.snapshot.revision))
                  }
                >
                  Delete
                </button>
              ) : editing.kind === 'view' ? (
                <button
                  type="button"
                  className="btn btn-primary"
                  onClick={() => {
                    void navigator.clipboard
                      .writeText(editing.key.publicKey)
                      .catch((error: Error) => {
                        if (live.current) setFailure(error.message)
                      })
                  }}
                >
                  Copy public key
                </button>
              ) : (
                <button
                  type="submit"
                  form={`ssh-${editing.kind}`}
                  className="btn btn-primary"
                  disabled={
                    busy || conflict || needsRefresh || (editing.kind === 'host' && hostLines === 0)
                  }
                >
                  {{ import: 'Import', committer: 'Save', host: 'Add' }[editing.kind]}
                </button>
              )}
            </>
          }
        >
          {failure ? (
            <p role="alert" className="text-xs text-bad-ink">
              {failure}
            </p>
          ) : null}
          {editing.kind === 'import' ? (
            <SSHImport
              disabled={busy || conflict || needsRefresh}
              submit={(fields, clear) =>
                void mutate(
                  () => api.importSSHKey({ revision: editing.snapshot.revision, ...fields }),
                  clear,
                )
              }
            />
          ) : editing.kind === 'committer' ? (
            <CommitterForm
              initial={editing.snapshot}
              disabled={busy || conflict || needsRefresh}
              submit={(fields) => void configure(editing.snapshot, fields)}
            />
          ) : editing.kind === 'host' ? (
            <HostForm
              disabled={busy || conflict || needsRefresh}
              scan={(host) => api.scanSSHHost(host)}
              onLines={setHostLines}
              submit={(lines) =>
                void configure(editing.snapshot, {
                  additionalKnownHosts: lines.reduce(
                    withLine,
                    editing.snapshot.additionalKnownHosts,
                  ),
                })
              }
            />
          ) : editing.kind === 'view' ? (
            <>
              <pre className="m-0 whitespace-pre-wrap break-all rounded-md bg-paper p-2 font-mono text-2xs text-ink-2">
                {editing.key.publicKey}
              </pre>
              <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 text-xs">
                <dt className="text-dim">Created</dt>
                <dd>{when(editing.key.createdAt)}</dd>
                <dt className="text-dim">GitHub authentication</dt>
                <dd>
                  {
                    registrationLabel[
                      editing.snapshot.registration[editing.key.id]?.authentication ?? 'unknown'
                    ]
                  }
                </dd>
                <dt className="text-dim">GitHub signing</dt>
                <dd>
                  {
                    registrationLabel[
                      editing.snapshot.registration[editing.key.id]?.signing ?? 'unknown'
                    ]
                  }
                </dd>
              </dl>
            </>
          ) : (
            <p className="text-xs text-dim">Subsequent SSH agent requests cannot use this key.</p>
          )}
        </Modal>
      ) : null}
    </section>
  )
}

/**
 * One trusted host: the pattern, the key type, and the key in the faint line.
 * A comment line — the operator's own, since bundled comments are not listed
 * — is shown as it is, and can go the way a host can.
 */
function HostRow({
  line,
  builtIn = false,
  saving = false,
  disabled = false,
  onRemove,
}: {
  line: string
  builtIn?: boolean
  saving?: boolean
  disabled?: boolean
  /** Absent on a built-in line, which is the repository's to change. */
  onRemove?: () => void
}) {
  const comment = line.trim().startsWith('#')
  const [host, type, ...rest] = line.trim().split(/\s+/)
  const name = comment ? line.trim() : host
  return (
    <Row
      sub
      role="listitem"
      aria-label={name}
      line={
        comment ? (
          <span className="text-dim">{line.trim()}</span>
        ) : (
          <>
            <span className="text-ink">{host}</span> <span className="text-dim">{type}</span>
            {builtIn ? <span className="text-faint"> · built in</span> : null}
          </>
        )
      }
      note={comment ? undefined : <span className="break-all">{rest.join(' ')}</span>}
      actions={
        onRemove === undefined ? undefined : (
          <>
            <Saving busy={saving} />
            <IconButton
              label={`Remove ${name}`}
              tooltip={null}
              disabled={disabled}
              onClick={onRemove}
            >
              ✕
            </IconButton>
          </>
        )
      }
    />
  )
}

/**
 * The trusted hosts as the hub composes them: GitHub's bundled lines first,
 * then the operator's `additionalKnownHosts` verbatim. The bundled part is what
 * is left of `knownHosts` once the additions are taken off its end, so the
 * split never guesses.
 */
export function trustedHosts(
  status: Pick<SSHSettingsStatus, 'knownHosts' | 'additionalKnownHosts'>,
) {
  // hubd's KnownHosts is BundledKnownHosts() + AdditionalKnownHosts, verbatim,
  // so the additions are always the end of it.
  const added = status.additionalKnownHosts
  const bundled =
    added === ''
      ? status.knownHosts
      : status.knownHosts.slice(0, status.knownHosts.lastIndexOf(added))
  const lines = (text: string) => text.split('\n').filter((line) => line.trim() !== '')
  // The bundle's comments say where it came from; that is the repository's
  // business, not a host. The operator's comments are theirs to see and drop.
  return {
    bundled: lines(bundled).filter((line) => !line.trim().startsWith('#')),
    added: lines(added),
  }
}

/** Lines with a key each: the line itself, numbered when it repeats. */
function keyed(lines: string[]): [string, string][] {
  const seen = new Map<string, number>()
  return lines.map((line) => {
    const times = seen.get(line) ?? 0
    seen.set(line, times + 1)
    return [times === 0 ? line : `${line}#${times}`, line]
  })
}

/** The additions with one line taken out: the first that matches, exactly. */
export function withoutLine(additional: string, line: string): string {
  const lines = additional.split('\n')
  const at = lines.indexOf(line)
  if (at >= 0) lines.splice(at, 1)
  return lines.filter((candidate) => candidate.trim() !== '').join('\n')
}

/** The additions with one line appended. */
export function withLine(additional: string, line: string): string {
  const kept = additional.split('\n').filter((candidate) => candidate.trim() !== '')
  return [...kept, line.trim()].join('\n')
}

function SSHImport({
  disabled,
  submit,
}: {
  disabled: boolean
  submit: (fields: Omit<SSHKeyImport, 'revision'>, clear: () => void) => void
}) {
  // Secret input lives only in this mounted form, never in shared or persisted state.
  const label = useRef<HTMLInputElement>(null)
  const privateKey = useRef<HTMLTextAreaElement>(null)
  const passphrase = useRef<HTMLInputElement>(null)
  const file = useRef<HTMLInputElement>(null)
  const [fileName, setFileName] = useState('')
  return (
    <form
      id="ssh-import"
      className="grid gap-3"
      onSubmit={(event) => {
        event.preventDefault()
        if (!disabled)
          submit(
            {
              label: label.current?.value ?? '',
              privateKey: privateKey.current?.value ?? '',
              passphrase: passphrase.current?.value ?? '',
            },
            () => {
              if (privateKey.current) privateKey.current.value = ''
              if (passphrase.current) passphrase.current.value = ''
              if (file.current) file.current.value = ''
              setFileName('')
            },
          )
      }}
    >
      <Field control label="Label">
        <Input ref={label} required disabled={disabled} autoComplete="off" />
      </Field>
      <Field label="OpenSSH private key">
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            className="btn"
            disabled={disabled}
            onClick={() => file.current?.click()}
          >
            Choose file
          </button>
          <span className="font-mono text-2xs tracking-normal text-dim normal-case">
            {fileName}
          </span>
          <input
            ref={file}
            type="file"
            hidden
            aria-label="OpenSSH private key file"
            onChange={(event) => {
              const chosen = event.target.files?.[0]
              if (!chosen) return
              // Read here and nowhere else: the bytes go into the field the
              // operator can see and clear, not into state.
              void chosen.text().then(
                (text) => {
                  if (privateKey.current) privateKey.current.value = text
                  if (label.current && label.current.value === '')
                    label.current.value = chosen.name.replace(/\.\w+$/, '')
                  setFileName(chosen.name)
                },
                (error: Error) => setFileName(`${chosen.name}: ${error.message}`),
              )
            }}
          />
        </div>
        <Input
          multiline
          ref={privateKey}
          required
          disabled={disabled}
          autoComplete="off"
          spellCheck={false}
          aria-label="OpenSSH private key"
          className="min-h-36"
        />
      </Field>
      <Field control label="Passphrase">
        <Input ref={passphrase} type="password" disabled={disabled} autoComplete="new-password" />
      </Field>
    </form>
  )
}

/**
 * The five settings as the hub holds them, and nothing else the status
 * carries. A committer is kept whether or not a signer is chosen — it can be
 * set first, and the hub accepts partial or empty identity while unsigned.
 * Choosing Unsigned changes only the signer.
 */
export function configuration(status: Configuration): Configuration {
  return {
    authenticationKeyId: status.authenticationKeyId,
    signingKeyId: status.signingKeyId,
    committerName: status.committerName.trim(),
    committerEmail: status.committerEmail.trim(),
    additionalKnownHosts: status.additionalKnownHosts,
  }
}

function CommitterForm({
  initial,
  disabled,
  submit,
}: {
  initial: SSHSettingsStatus
  disabled: boolean
  submit: (fields: Pick<Configuration, 'committerName' | 'committerEmail'>) => void
}) {
  const [name, setName] = useState(initial.committerName)
  const [email, setEmail] = useState(initial.committerEmail)
  return (
    <form
      id="ssh-committer"
      className="grid gap-3"
      onSubmit={(event) => {
        event.preventDefault()
        if (!disabled) submit({ committerName: name.trim(), committerEmail: email.trim() })
      }}
    >
      <Field control label="Committer name">
        <Input
          required={initial.signingKeyId !== ''}
          disabled={disabled}
          value={name}
          autoComplete="off"
          onChange={(event) => setName(event.target.value)}
        />
      </Field>
      <Field control label="Committer email">
        <Input
          type="email"
          required={initial.signingKeyId !== ''}
          disabled={disabled}
          value={email}
          autoComplete="off"
          onChange={(event) => setEmail(event.target.value)}
        />
      </Field>
    </form>
  )
}

/**
 * A trusted host, two ways: scanned — the hub dials the host and lists what
 * it offered, the operator ticks the keys whose fingerprints match what the
 * host's owner publishes — or pasted as one known_hosts line. The footer's
 * Add takes either; it is armed while something is ticked or typed, which
 * the form reports through `onLines`.
 */
function HostForm({
  disabled,
  scan,
  onLines,
  submit,
}: {
  disabled: boolean
  scan: (host: string) => Promise<SSHHostScan>
  /** How many lines Add would write right now. */
  onLines: (count: number) => void
  submit: (lines: string[]) => void
}) {
  const lineId = useId()
  const [way, setWay] = useState<'scan' | 'paste'>('scan')
  const [host, setHost] = useState('')
  const [scanning, setScanning] = useState(false)
  const [found, setFound] = useState<SSHHostScan>()
  const [chosen, setChosen] = useState<Set<string>>(new Set())
  const [refused, setRefused] = useState('')
  const [line, setLine] = useState('')
  const lines = way === 'scan' ? [...chosen] : line.trim() === '' ? [] : [line]
  useEffect(() => onLines(lines.length), [lines.length, onLines])
  const run = () => {
    if (scanning || host.trim() === '') return
    setScanning(true)
    setRefused('')
    setFound(undefined)
    setChosen(new Set())
    void scan(host.trim()).then(
      (answer) => {
        setFound(answer)
        // RSA is what a host has kept for old clients; the others are what
        // it is asked for today.
        setChosen(
          new Set(answer.keys.filter((key) => key.type !== 'ssh-rsa').map((key) => key.line)),
        )
        setScanning(false)
      },
      (error: Error) => {
        setRefused(error.message)
        setScanning(false)
      },
    )
  }
  return (
    <form
      id="ssh-host"
      className="grid gap-3"
      onSubmit={(event) => {
        event.preventDefault()
        if (!disabled && lines.length > 0) submit(lines)
      }}
    >
      <Tabs.Root
        value={way}
        onValueChange={(next) => setWay(next as 'scan' | 'paste')}
        className="grid gap-3"
      >
        <Tabs.List aria-label="Ways to add a host" className="flex gap-1 border-b border-line">
          {(
            [
              ['scan', 'Scan'],
              ['paste', 'Paste'],
            ] as const
          ).map(([value, label]) => (
            <Tabs.Tab key={value} value={value} className={TAB}>
              {label}
            </Tabs.Tab>
          ))}
        </Tabs.List>
        <Tabs.Panel value="scan" className="grid gap-3">
          <Field control label="Host">
            <div className="flex gap-2">
              <Input
                aria-label="Host"
                value={host}
                disabled={disabled || scanning}
                autoComplete="off"
                placeholder="git.example.com"
                onChange={(event) => {
                  // A scan is of one host; what was found is not what the
                  // next name will offer.
                  setHost(event.target.value)
                  setFound(undefined)
                  setChosen(new Set())
                  setRefused('')
                }}
                onKeyDown={(event) => {
                  if (event.key === 'Enter') {
                    event.preventDefault()
                    run()
                  }
                }}
              />
              <button
                type="button"
                className="btn"
                disabled={disabled || scanning || host.trim() === ''}
                onClick={run}
              >
                Scan
              </button>
            </div>
          </Field>
          {scanning ? (
            <p role="status" className="font-mono text-2xs text-dim">
              Scanning {host.trim()}…
            </p>
          ) : null}
          {refused ? (
            <p role="alert" className="text-xs text-bad-ink">
              {refused}
            </p>
          ) : null}
          {found === undefined ? null : (
            <ul className="m-0 grid list-none gap-2 p-0" aria-label={`Host keys of ${found.host}`}>
              {found.keys.map((key) => (
                <li key={key.line}>
                  <label className="flex cursor-pointer items-start gap-2 rounded-lg border border-line px-3 py-2">
                    <input
                      type="checkbox"
                      className="mt-0.5 accent-accent"
                      checked={chosen.has(key.line)}
                      disabled={disabled}
                      onChange={(event) =>
                        setChosen((current) => {
                          const next = new Set(current)
                          if (event.target.checked) next.add(key.line)
                          else next.delete(key.line)
                          return next
                        })
                      }
                    />
                    <span className="min-w-0 font-mono">
                      <span className="block text-xs text-ink">{key.type}</span>
                      <span className="block break-all text-2xs text-faint">{key.fingerprint}</span>
                    </span>
                  </label>
                </li>
              ))}
            </ul>
          )}
        </Tabs.Panel>
        <Tabs.Panel value="paste">
          <Field control label="known_hosts line">
            <Input
              multiline
              id={lineId}
              required
              disabled={disabled}
              value={line}
              spellCheck={false}
              placeholder="git.example.com ssh-ed25519 AAAA…"
              className="min-h-24"
              onChange={(event) => setLine(event.target.value)}
            />
          </Field>
        </Tabs.Panel>
      </Tabs.Root>
    </form>
  )
}
