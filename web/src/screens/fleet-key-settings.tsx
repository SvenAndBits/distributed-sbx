import { Menu } from '@base-ui/react/menu'
import { useEffect, useId, useRef, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import type { FleetInventory, SSHKey } from '../api/types.ts'
import { copyText } from '../ui/copy.ts'
import { when } from '../ui/format.ts'
import { UploadIcon } from '../ui/icons.tsx'
import { Details, Field, IconButton, Input, Modal } from '../ui/kit.tsx'
import { gravely, item, Surface } from '../ui/menu.tsx'
import { Notice } from '../ui/notice.tsx'
import { Card, Row } from '../ui/settings-row.tsx'
import { addedFleetCredential, FleetLoading, isFleetRevisionConflict, useFleet } from './fleet.tsx'
import { SettingsHeading } from './settings-sections.tsx'

/** Fleet's public inventory is independent of sandbox SSH keys and Settings' refresh. */
export function FleetKeySettings({ api }: { api: HubClient }) {
  const publicKeyId = useId()
  const fleet = useFleet(api)
  const { inventory, failure, refresh } = fleet
  const [editing, setEditing] = useState<CredentialDraft>()
  const [viewing, setViewing] = useState<SSHKey>()
  const [copyFailure, setCopyFailure] = useState('')
  const opener = useRef<HTMLButtonElement | null>(null)
  const createControl = useRef<HTMLButtonElement | null>(null)
  const menus = useRef(new Map<string, HTMLButtonElement>())
  const live = useRef(true)
  useEffect(() => {
    live.current = true
    return () => {
      live.current = false
    }
  }, [])
  const copy = async (key: SSHKey) => {
    setCopyFailure('')
    try {
      await copyText(key.publicKey)
    } catch (error) {
      // Detached clipboard responses must not update another screen's feedback.
      if (live.current)
        setCopyFailure(
          `Could not copy public key: ${error instanceof Error ? error.message : 'Clipboard unavailable'}`,
        )
    }
  }
  const references = (key: SSHKey) =>
    inventory?.machines.filter((machine) => machine.credentialId === key.id) ?? []
  const blocked = fleet.busy || fleet.recovery || !!failure
  return (
    <section id="fleet-key-settings" className="grid scroll-mt-24 gap-3 border-t border-line pt-6">
      <SettingsHeading id="fleet-key-settings" />
      {fleet.recovery ? (
        <Notice severity="error" announce={!editing && !viewing}>
          <div className="flex items-start justify-between gap-3">
            <div className="grid gap-2">
              <span>Could not confirm the Fleet change. Reload Fleet before making changes.</span>
              {fleet.recoveryFailure && <span>{fleet.recoveryFailure}</span>}
            </div>
            <button
              type="button"
              className="btn shrink-0"
              disabled={fleet.recovering || fleet.busy || !!editing || !!viewing}
              onClick={() => {
                // Caller validation: recovery requires all inventory dialogs to be closed.
                if (!editing && !viewing) void fleet.recover()
              }}
            >
              {fleet.recovering ? 'Reloading…' : 'Reload Fleet'}
            </button>
          </div>
        </Notice>
      ) : failure ? (
        <Notice severity="error">
          {failure}{' '}
          <button type="button" className="btn btn-quiet" onClick={() => void refresh()}>
            Retry
          </button>
        </Notice>
      ) : null}
      {copyFailure && !viewing ? <Notice severity="error">{copyFailure}</Notice> : null}
      <Card>
        <Row
          line="Fleet"
          note={
            inventory
              ? `${inventory.credentials.length} ${inventory.credentials.length === 1 ? 'key' : 'keys'}`
              : undefined
          }
          actions={
            <div className="flex flex-wrap gap-2">
              {(['create', 'import'] as const).map((mode) => (
                <button
                  key={mode}
                  ref={mode === 'create' ? createControl : undefined}
                  type="button"
                  className={mode === 'create' ? 'btn btn-primary' : 'btn'}
                  disabled={!inventory || blocked}
                  onClick={() => {
                    // Caller validation: retained inventory cannot open a mutation during recovery.
                    if (inventory && !blocked) setEditing({ mode, snapshot: inventory })
                  }}
                >
                  {mode === 'create' ? 'Create SSH key' : 'Import SSH key'}
                </button>
              ))}
            </div>
          }
        />
        {inventory === undefined ? (
          failure ? null : (
            <div
              role="status"
              className="border-t border-line px-3 py-3"
              aria-label="Loading Fleet keys"
            >
              <FleetLoading />
            </div>
          )
        ) : (
          inventory.credentials.map((key) => {
            const machines = references(key)
            return (
              <Row
                key={key.id}
                sub
                role="group"
                aria-label={key.label}
                line={key.label}
                note={
                  <>
                    {key.algorithm} · {machines.length ? 'In use' : 'Unused'}
                    <br />
                    <span className="break-all">{key.fingerprint}</span>
                    {machines.length ? (
                      <span className="block">
                        {machines.map((machine) => (
                          <span className="block" key={machine.id}>
                            {machine.name}
                          </span>
                        ))}
                      </span>
                    ) : null}
                  </>
                }
                actions={
                  <Menu.Root modal={false}>
                    <Menu.Trigger
                      render={
                        <IconButton
                          label={`Actions for ${key.label}`}
                          tooltip={null}
                          ref={(element) => {
                            if (element) menus.current.set(key.id, element)
                            else menus.current.delete(key.id)
                          }}
                        >
                          ⋯
                        </IconButton>
                      }
                    />
                    <Surface width="w-48" finalFocus={viewing || editing ? false : undefined}>
                      <Menu.Item
                        className={item}
                        onClick={() => {
                          opener.current = menus.current.get(key.id) ?? null
                          setCopyFailure('')
                          setViewing(key)
                        }}
                      >
                        View public key
                      </Menu.Item>
                      <Menu.Item className={item} onClick={() => void copy(key)}>
                        Copy public key
                      </Menu.Item>
                      <Menu.Item
                        className={item}
                        disabled={blocked}
                        onClick={() => {
                          // Caller validation: recovery cannot open another mutation draft.
                          if (!blocked) {
                            opener.current = menus.current.get(key.id) ?? null
                            setEditing({ mode: 'rename', snapshot: inventory, key })
                          }
                        }}
                      >
                        Rename
                      </Menu.Item>
                      <Menu.Item
                        className={`${gravely} data-disabled:cursor-default data-disabled:opacity-45`}
                        disabled={blocked || machines.length > 0}
                        onClick={() => {
                          // Caller validation: only unreferenced keys can open a deletion draft.
                          if (!blocked && machines.length === 0) {
                            opener.current = menus.current.get(key.id) ?? null
                            setEditing({ mode: 'delete', snapshot: inventory, key })
                          }
                        }}
                      >
                        Delete key
                      </Menu.Item>
                    </Surface>
                  </Menu.Root>
                }
              />
            )
          })
        )}
      </Card>
      {editing ? (
        <CredentialEditor
          api={api}
          initial={editing}
          opener={editing.mode === 'rename' || editing.mode === 'delete' ? opener : undefined}
          busy={fleet.busy}
          blocked={fleet.recovery}
          write={fleet.write}
          onDeleted={() => {
            opener.current = createControl.current
          }}
          onClose={() => setEditing(undefined)}
        />
      ) : null}
      {viewing ? (
        <Modal
          title={viewing.label}
          subtitle={viewing.fingerprint}
          opener={opener}
          onCancel={() => setViewing(undefined)}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setViewing(undefined)}>
                Close
              </button>
              <button type="button" className="btn btn-primary" onClick={() => void copy(viewing)}>
                Copy public key
              </button>
            </>
          }
        >
          <Notice severity="error">{copyFailure}</Notice>
          <div className="grid gap-4">
            <Field control label="Public key">
              <Input
                multiline
                id={publicKeyId}
                aria-label="Public key"
                readOnly
                value={viewing.publicKey}
                // Four rows at the former label's 10px × 1.5 line height, without padding or border.
                className="min-h-[60px]"
              />
            </Field>
            <dl className="grid gap-2 font-mono text-xs">
              <div>
                <dt className="text-dim">Algorithm</dt>
                <dd>{viewing.algorithm}</dd>
              </div>
              <div>
                <dt className="text-dim">Created</dt>
                <dd>{when(viewing.createdAt)}</dd>
              </div>
              <div>
                <dt className="text-dim">Machines</dt>
                <dd>
                  {references(viewing).length ? (
                    <ul>
                      {references(viewing).map((machine) => (
                        <li key={machine.id}>{machine.name}</li>
                      ))}
                    </ul>
                  ) : (
                    '0 machines'
                  )}
                </dd>
              </div>
            </dl>
          </div>
        </Modal>
      ) : null}
    </section>
  )
}

// Matches sshkeys.MaxPrivateKeyBytes; hubd remains the import authority.
const maxPrivateKeyBytes = 64 * 1024

type CredentialDraft =
  | { mode: 'create' | 'import'; snapshot: FleetInventory }
  | { mode: 'rename' | 'delete'; snapshot: FleetInventory; key: SSHKey }

function CredentialEditor({
  api,
  initial,
  opener,
  busy,
  blocked,
  write,
  onDeleted,
  onClose,
}: {
  api: HubClient
  initial: CredentialDraft
  opener?: React.RefObject<HTMLButtonElement | null>
  busy: boolean
  blocked: boolean
  write: ReturnType<typeof useFleet>['write']
  onDeleted: () => void
  onClose: () => void
}) {
  const form = useId()
  const [label, setLabel] = useState('key' in initial ? initial.key.label : '')
  const [failure, setFailure] = useState('')
  const [conflict, setConflict] = useState(false)
  const [reading, setReading] = useState(false)
  const [hasPrivateKey, setHasPrivateKey] = useState(false)
  const [fileName, setFileName] = useState('')
  const privateKey = useRef<HTMLTextAreaElement>(null)
  const passphrase = useRef<HTMLInputElement>(null)
  const file = useRef<HTMLInputElement>(null)
  const submitting = useRef(false)
  const disabled = busy || blocked || conflict || reading
  const importing = initial.mode === 'import'
  const renaming = initial.mode === 'rename'
  const deleting = initial.mode === 'delete'
  const clearSecrets = () => {
    if (privateKey.current) privateKey.current.value = ''
    if (passphrase.current) passphrase.current.value = ''
    if (file.current) file.current.value = ''
  }
  useEffect(() => {
    const keyInput = privateKey.current
    const passwordInput = passphrase.current
    const fileInput = file.current
    return () => {
      if (keyInput) keyInput.value = ''
      if (passwordInput) passwordInput.value = ''
      if (fileInput) fileInput.value = ''
    }
  }, [])
  const close = () => {
    clearSecrets()
    onClose()
  }
  const save = async () => {
    // Caller validation: stale, uncertain and duplicate submissions cannot replay a draft.
    if (disabled || submitting.current || !label.trim() || (importing && !hasPrivateKey)) return
    submitting.current = true
    setFailure('')
    const normalizedLabel = label.trim()
    try {
      const result = await write(async () => {
        const result =
          initial.mode === 'delete'
            ? await api.deleteFleetCredential(initial.key.id, initial.snapshot.revision)
            : initial.mode === 'rename'
              ? await api.renameFleetCredential(initial.key.id, {
                  revision: initial.snapshot.revision,
                  label: normalizedLabel,
                })
              : importing
                ? await api.importFleetCredential({
                    revision: initial.snapshot.revision,
                    label: normalizedLabel,
                    privateKey: privateKey.current?.value ?? '',
                    passphrase: passphrase.current?.value ?? '',
                  })
                : await api.generateFleetCredential({
                    revision: initial.snapshot.revision,
                    label: normalizedLabel,
                  })
        if (initial.mode === 'delete') {
          // Caller validation: an inconsistent success must not confirm deletion or unlock writes.
          if (
            result.revision !== initial.snapshot.revision + 1 ||
            JSON.stringify(result.credentials) !==
              JSON.stringify(
                initial.snapshot.credentials.filter((key) => key.id !== initial.key.id),
              ) ||
            JSON.stringify(result.machines) !== JSON.stringify(initial.snapshot.machines)
          )
            throw new Error('Could not confirm the deleted Fleet key')
        } else if (initial.mode === 'rename') {
          // Caller validation: an inconsistent success must retain uncertain-write recovery.
          const renamed = result.credentials.find((key) => key.id === initial.key.id)
          if (
            !renamed ||
            renamed.label !== normalizedLabel ||
            result.revision !== initial.snapshot.revision + 1 ||
            result.credentials.length !== initial.snapshot.credentials.length ||
            !initial.snapshot.credentials.every((key) => {
              const returned = result.credentials.find((candidate) => candidate.id === key.id)
              return (
                JSON.stringify(returned) ===
                JSON.stringify(key.id === initial.key.id ? { ...key, label: normalizedLabel } : key)
              )
            }) ||
            JSON.stringify(result.machines) !== JSON.stringify(initial.snapshot.machines)
          )
            throw new Error('Could not confirm the renamed Fleet key')
        } else addedFleetCredential(initial.snapshot, result, normalizedLabel)
        return result
      })
      // Caller validation: detached or blocked writes cannot confirm a form submission.
      if (result) {
        if (deleting) onDeleted()
        close()
      }
    } catch (error) {
      setConflict(isFleetRevisionConflict(error))
      setFailure(
        error instanceof Error
          ? error.message
          : deleting
            ? 'Could not delete Fleet key'
            : 'Could not save Fleet key',
      )
    } finally {
      submitting.current = false
    }
  }
  return (
    <Modal
      title={
        deleting
          ? 'Delete SSH key'
          : renaming
            ? 'Rename SSH key'
            : importing
              ? 'Import SSH key'
              : 'Create SSH key'
      }
      opener={opener}
      sealed={busy || reading}
      onCancel={close}
      footer={
        <>
          <button type="button" className="btn" disabled={busy || reading} onClick={close}>
            {blocked ? 'Close' : 'Cancel'}
          </button>
          <button
            type="submit"
            form={form}
            className={deleting ? 'btn btn-danger' : 'btn btn-primary'}
            disabled={disabled || !label.trim() || (importing && !hasPrivateKey)}
          >
            {deleting
              ? busy
                ? 'Deleting…'
                : 'Delete key'
              : renaming
                ? busy
                  ? 'Saving…'
                  : 'Save'
                : busy
                  ? importing
                    ? 'Importing…'
                    : 'Creating…'
                  : importing
                    ? 'Import key'
                    : 'Create key'}
          </button>
        </>
      }
    >
      {blocked ? (
        <Notice severity="error" className="mb-4">
          Could not confirm the Fleet change. Close this dialog and reload Fleet before making
          changes.
        </Notice>
      ) : failure ? (
        <Notice severity="error" className="mb-4">
          {failure}
          {conflict ? '. Close and reopen to review the latest Fleet.' : ''}
        </Notice>
      ) : null}
      <form
        id={form}
        onSubmit={(event) => {
          event.preventDefault()
          void save()
        }}
      >
        <fieldset disabled={disabled} className="grid gap-4">
          {initial.mode === 'delete' ? (
            <div className="grid gap-2">
              <span>{initial.key.label}</span>
              <span className="break-all font-mono text-xs text-dim">
                {initial.key.fingerprint}
              </span>
              <span className="font-mono text-xs">0 machines</span>
            </div>
          ) : (
            <Field control label="Key name">
              <Input
                aria-label="Key name"
                required
                value={label}
                onChange={(event) => setLabel(event.target.value)}
              />
            </Field>
          )}
          {importing ? (
            <>
              <Field label="Key file">
                <div className="flex items-center gap-3 rounded-lg border border-line bg-paper p-2 pl-3">
                  <span aria-hidden="true" className="text-ink-3">
                    <UploadIcon />
                  </span>
                  <span
                    className={`min-w-0 flex-1 truncate text-xs ${fileName ? 'font-mono tracking-normal text-ink normal-case' : 'text-dim'}`}
                    title={fileName || undefined}
                    aria-live="polite"
                  >
                    {reading ? 'Reading…' : fileName || 'Key file'}
                  </span>
                  <button
                    type="button"
                    className="btn shrink-0"
                    disabled={disabled}
                    onClick={() => file.current?.click()}
                  >
                    {fileName ? 'Replace' : 'Choose file'}
                  </button>
                </div>
                <input
                  ref={file}
                  hidden
                  type="file"
                  aria-label="Key file"
                  onChange={(event) => {
                    const chosen = event.target.files?.[0]
                    event.target.value = ''
                    // Caller validation: canceling file selection preserves the draft.
                    if (!chosen) return
                    // Caller validation: reject oversized files before reading private material.
                    if (chosen.size > maxPrivateKeyBytes) {
                      setFailure('Key file must be 64 KiB or smaller')
                      return
                    }
                    setReading(true)
                    setFailure('')
                    void chosen
                      .text()
                      .then(
                        (text) => {
                          // Secret lifecycle: detached forms cannot receive a late file read.
                          if (!privateKey.current) return
                          privateKey.current.value = text
                          setHasPrivateKey(!!text.trim())
                          setFileName(chosen.name)
                        },
                        (error: unknown) => {
                          setFailure(
                            `Could not read key file: ${error instanceof Error ? error.message : 'read failed'}`,
                          )
                        },
                      )
                      .finally(() => setReading(false))
                  }}
                />
              </Field>
              <Field control label="SSH private key">
                <Input
                  multiline
                  ref={privateKey}
                  aria-label="SSH private key"
                  autoComplete="off"
                  spellCheck={false}
                  // Five rows at 11px × 1.55, plus 16px padding and 2px border.
                  className="min-h-[103.25px]"
                  onChange={(event) => {
                    setHasPrivateKey(!!event.target.value.trim())
                    setFileName('')
                  }}
                />
              </Field>
              <Field control label="Passphrase">
                <Input
                  ref={passphrase}
                  aria-label="Passphrase"
                  type="password"
                  autoComplete="new-password"
                />
              </Field>
            </>
          ) : !renaming && !deleting ? (
            <div className="flex items-center gap-2 font-mono text-xs">
              Ed25519
              <Details about="Key generation" title="Generate in hubd">
                hubd generates and encrypts the private key. Only its public key is returned.
              </Details>
            </div>
          ) : null}
        </fieldset>
      </form>
    </Modal>
  )
}
