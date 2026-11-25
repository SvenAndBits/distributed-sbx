import { Menu } from '@base-ui/react/menu'
import { Tabs } from '@base-ui/react/tabs'
import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { ApiError, type HubClient } from '../api/client.ts'
import type {
  FleetInventory,
  FleetMachine,
  FleetMachineSettings,
  NodeView,
  TopicView,
} from '../api/types.ts'
import { canCopy, copyText } from '../ui/copy.ts'
import { HostIcon, UploadIcon } from '../ui/icons.tsx'
import { Details, Field, Input, Modal, NumberInput } from '../ui/kit.tsx'
import { machineName } from '../ui/machines.ts'
import { gravely, item, Surface } from '../ui/menu.tsx'
import { Notice } from '../ui/notice.tsx'
import { Scrolled } from '../ui/scroll-area.tsx'
import { Select } from '../ui/select.tsx'
import {
  addedFleetCredential,
  FleetCheck,
  FleetLoading,
  fleetAddress,
  isFleetRevisionConflict,
  useFleet,
} from './fleet.tsx'
import { formatFleetAliases, parseFleetAliases } from './fleet-aliases.ts'
import { PolledFleetConnections } from './fleet-connections.tsx'

function readMachineId() {
  return window.location.hash.startsWith('#fleet?')
    ? (new URLSearchParams(window.location.hash.split('?')[1]).get('machineId') ?? '')
    : ''
}

export function FleetScreen({
  api,
  nodes,
  topics = [],
}: {
  api: HubClient
  nodes: NodeView[]
  topics?: TopicView[]
}) {
  const scope = useMemo(() => ({ api, key: crypto.randomUUID() }), [api])
  return <FleetScreenContent key={scope.key} api={scope.api} nodes={nodes} topics={topics} />
}

function FleetScreenContent({
  api,
  nodes,
  topics,
}: {
  api: HubClient
  nodes: NodeView[]
  topics: TopicView[]
}) {
  const fleet = useFleet(api)
  const [machineId, setMachineId] = useState(readMachineId)
  const heading = useRef<HTMLHeadingElement>(null)
  const cardButtons = useRef(new Map<string, HTMLButtonElement>())
  const lastOpened = useRef('')
  const navigate = (id: string) => {
    window.history.pushState(null, '', id ? `#fleet?machineId=${encodeURIComponent(id)}` : '#fleet')
    setMachineId(id)
  }
  useEffect(() => {
    const changed = () => setMachineId(readMachineId())
    window.addEventListener('hashchange', changed)
    window.addEventListener('popstate', changed)
    return () => {
      window.removeEventListener('hashchange', changed)
      window.removeEventListener('popstate', changed)
    }
  }, [])
  const selected = fleet.inventory?.machines.find((machine) => machine.id === machineId)
  const selectedId = selected?.id
  useEffect(() => {
    if (selectedId) {
      lastOpened.current = selectedId
      heading.current?.focus()
    } else if (!machineId && lastOpened.current) {
      cardButtons.current.get(lastOpened.current)?.focus()
    }
  }, [machineId, selectedId])
  const [editing, setEditing] = useState<{ machine?: FleetMachine; snapshot: FleetInventory }>()
  const [removing, setRemoving] = useState<{ machine: FleetMachine; revision: number }>()
  const [failure, setFailure] = useState('')
  const [conflict, setConflict] = useState(false)
  const inventoryBlocked = fleet.recovery || fleet.busy || !!fleet.failure
  const open = () => {
    setFailure('')
    setConflict(false)
  }
  const editMachine = (machine: FleetMachine) => {
    // Caller validation: recovery blocks reopening from retained inventory.
    if (inventoryBlocked || !fleet.inventory) return
    open()
    setEditing({ machine, snapshot: fleet.inventory })
  }
  const removeMachine = (machine: FleetMachine) => {
    // Caller validation: recovery blocks confirmations from retained inventory.
    if (inventoryBlocked || !fleet.inventory) return
    open()
    setRemoving({ machine, revision: fleet.inventory.revision })
  }
  const remove = async () => {
    // Caller validation: a blocked or stale confirmation cannot start another write.
    if (!removing || inventoryBlocked || conflict) return
    try {
      const result = await fleet.write(() =>
        api.deleteFleetMachine(removing.machine.id, removing.revision),
      )
      if (result) {
        setRemoving(undefined)
        if (machineId === removing.machine.id) navigate('')
      }
    } catch (error) {
      setConflict(isFleetRevisionConflict(error))
      setFailure(error instanceof Error ? error.message : 'Could not remove machine')
    }
  }
  return (
    <Scrolled
      render={<main aria-label={selected ? `${selected.name} machine` : 'Fleet management'} />}
      className="flex-1 bg-surface"
      content={`mx-auto grid w-full ${machineId ? 'max-w-3xl' : 'max-w-5xl'} gap-3 px-8 py-8`}
    >
      {!machineId && (
        <header className="mb-1 flex items-center justify-end">
          <button
            type="button"
            className="btn btn-primary"
            disabled={!fleet.inventory || inventoryBlocked}
            onClick={() => {
              // Caller validation: recovery requires a fresh inventory before opening a draft.
              if (inventoryBlocked) return
              open()
              if (fleet.inventory) setEditing({ snapshot: fleet.inventory })
            }}
          >
            Add machine
          </button>
        </header>
      )}
      {!machineId && <PolledFleetConnections api={api} nodes={nodes} topics={topics} />}
      {!!machineId && (
        <header className="flex flex-wrap items-center gap-3">
          <button type="button" className="btn" onClick={() => navigate('')}>
            ← Fleet
          </button>
          <h1
            ref={heading}
            tabIndex={-1}
            className="min-w-0 flex-1 font-mono text-lg font-medium [overflow-wrap:anywhere]"
          >
            {selected?.name ?? (fleet.inventory ? 'Machine not found' : '')}
          </h1>
          {selected && (
            <>
              <button
                type="button"
                className="btn"
                aria-label={`Edit ${selected.name}`}
                disabled={inventoryBlocked}
                onClick={() => editMachine(selected)}
              >
                Edit…
              </button>
              <button
                type="button"
                className="btn btn-danger"
                aria-label={`Remove ${selected.name}`}
                disabled={inventoryBlocked}
                onClick={() => removeMachine(selected)}
              >
                Remove…
              </button>
            </>
          )}
        </header>
      )}
      {fleet.recovery && (
        <Notice severity="error" className="rounded-lg" announce={!editing && !removing}>
          <div className="flex items-start justify-between gap-3">
            <div className="grid gap-2">
              <span>Could not confirm the Fleet change. Reload Fleet before making changes.</span>
              {fleet.recoveryFailure && <span>{fleet.recoveryFailure}</span>}
            </div>
            <button
              type="button"
              className="btn shrink-0"
              disabled={fleet.recovering || fleet.busy || !!editing || !!removing}
              onClick={() => {
                // Caller validation: no inventory dialog may retain a draft during recovery.
                if (!editing && !removing) void fleet.recover()
              }}
            >
              {fleet.recovering ? 'Reloading…' : 'Retry'}
            </button>
          </div>
        </Notice>
      )}
      {fleet.failure && !fleet.recovery ? (
        <div className="flex items-center justify-between rounded-xl border border-line bg-card p-4">
          <span role="alert" className="text-xs text-bad-ink">
            {fleet.failure}
          </span>
          <button type="button" className="btn" onClick={() => void fleet.refresh()}>
            Retry
          </button>
        </div>
      ) : !fleet.inventory ? (
        <FleetLoading />
      ) : machineId ? (
        selected && (
          <>
            <MachineAliases machine={selected} />
            {selected.description && (
              <p className="text-xs text-ink-2 [overflow-wrap:anywhere]">{selected.description}</p>
            )}
            <div className="divide-y divide-line rounded-xl border border-line bg-card shadow-sm">
              <section aria-label="Connection" className="grid gap-2 p-4">
                <h2 className="text-sm font-medium">Connection</h2>
                <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-2 font-mono text-xs">
                  <dt className="text-dim">address</dt>
                  <dd className="break-all">{fleetAddress(selected)}</dd>
                  <dt className="text-dim">account</dt>
                  <dd>{selected.account}</dd>
                  <dt className="text-dim">SSH key</dt>
                  <dd>
                    {
                      fleet.inventory.credentials.find((key) => key.id === selected.credentialId)
                        ?.label
                    }
                  </dd>
                  <dt className="text-dim">host key</dt>
                  <dd className="break-all">{selected.hostKey}</dd>
                </dl>
              </section>
              <section aria-label="Linked nodes" className="grid gap-2 p-4">
                <h2 className="text-sm font-medium">Linked nodes</h2>
                <MachineNodes machine={selected} nodes={nodes} detailed />
              </section>
            </div>
          </>
        )
      ) : fleet.inventory.machines.length === 0 ? (
        <div className="flex flex-col items-center gap-1.5 py-5 text-center">
          <span aria-hidden="true" className="text-faint [&_svg]:size-6">
            <HostIcon />
          </span>
          <p className="text-xs text-dim">No machines</p>
        </div>
      ) : (
        <ul
          aria-label="Fleet machines"
          className="grid grid-cols-1 gap-3 sm:grid-cols-2 md:grid-cols-3"
        >
          {fleet.inventory.machines.map((machine) => (
            <li
              key={machine.id}
              aria-label={machine.name}
              className="relative min-w-0 rounded-xl border border-line bg-card p-3"
            >
              <button
                type="button"
                aria-label={`Open ${machine.name}`}
                ref={(button) => {
                  if (button) cardButtons.current.set(machine.id, button)
                  else cardButtons.current.delete(machine.id)
                }}
                onClick={() => navigate(machine.id)}
                className="grid h-full w-full min-w-0 cursor-pointer content-start gap-3 rounded border-0 bg-transparent p-0 pr-8 text-left focus-visible:outline-2 focus-visible:outline-accent"
              >
                <span className="truncate font-mono text-sm font-medium text-ink">
                  {machine.name}
                </span>
                <MachineAliases machine={machine} />
                {machine.description && (
                  <span className="text-xs text-ink-2 [overflow-wrap:anywhere]">
                    {machine.description}
                  </span>
                )}
                <span className="break-all font-mono text-2xs text-dim">
                  {machine.account}@{fleetAddress(machine)}
                </span>
                <MachineNodes machine={machine} nodes={nodes} />
              </button>
              <div className="absolute top-2 right-2 flex items-center gap-1.5">
                <Menu.Root modal={false}>
                  <Menu.Trigger
                    aria-label={`Actions for ${machine.name}`}
                    disabled={inventoryBlocked}
                    className="grid size-6 shrink-0 cursor-pointer place-items-center rounded border-0 bg-transparent text-dim hover:bg-wash hover:text-ink disabled:opacity-50"
                  >
                    ⋯
                  </Menu.Trigger>
                  <Surface width="w-36">
                    <Menu.Item
                      className={item}
                      aria-label={`Edit ${machine.name}`}
                      onClick={() => editMachine(machine)}
                    >
                      Edit…
                    </Menu.Item>
                    <Menu.Item
                      className={gravely}
                      aria-label={`Remove ${machine.name}`}
                      onClick={() => removeMachine(machine)}
                    >
                      Remove…
                    </Menu.Item>
                  </Surface>
                </Menu.Root>
              </div>
            </li>
          ))}
        </ul>
      )}
      {editing && (
        <MachineEditor
          api={api}
          nodes={nodes}
          initial={editing}
          busy={fleet.busy}
          blocked={fleet.recovery}
          write={fleet.write}
          onClose={() => setEditing(undefined)}
        />
      )}
      {removing && (
        <Modal
          title="Remove machine"
          subtitle={removing.machine.name}
          insists
          sealed={fleet.busy}
          onCancel={() => setRemoving(undefined)}
          footer={
            <>
              <button
                type="button"
                className="btn"
                disabled={fleet.busy}
                onClick={() => setRemoving(undefined)}
              >
                Cancel
              </button>
              <button
                type="button"
                className="btn btn-danger"
                disabled={fleet.busy || conflict || fleet.recovery}
                onClick={() => void remove()}
              >
                {fleet.busy ? 'Removing…' : 'Remove'}
              </button>
            </>
          }
        >
          <span className="font-mono text-xs">
            {removing.machine.account}@{fleetAddress(removing.machine)}
          </span>
          {fleet.recovery ? (
            <Notice severity="error" className="mt-4 rounded-lg">
              Could not confirm the Fleet change. Cancel this dialog and reload Fleet before making
              changes.
            </Notice>
          ) : (
            failure && (
              <Notice severity="error" className="mt-4 rounded-lg">
                {failure}
                {conflict ? '. Close and reopen to review the latest Fleet.' : ''}
              </Notice>
            )
          )}
        </Modal>
      )}
    </Scrolled>
  )
}

function MachineAliases({ machine }: { machine: FleetMachine }) {
  return (
    machine.aliases.length > 0 && (
      <span className="flex flex-wrap gap-1">
        {machine.aliases.map((alias) => (
          <span
            key={alias}
            className="min-w-0 max-w-full rounded border border-line px-1.5 py-0.5 font-mono text-2xs text-dim [overflow-wrap:anywhere]"
          >
            {alias}
          </span>
        ))}
      </span>
    )
  )
}

function MachineNodes({
  machine,
  nodes,
  detailed = false,
}: {
  machine: FleetMachine
  nodes: NodeView[]
  detailed?: boolean
}) {
  return (
    <span className={`grid ${detailed ? 'gap-2' : 'gap-1'}`}>
      {machine.nodeIds.length ? (
        machine.nodeIds.map((id) => {
          const node = nodes.find((node) => node.id === id)
          return (
            <span key={id} className="flex items-center gap-2 text-xs text-ink-2">
              <span className="dot" data-connected={node?.connected ?? false} />
              <span>{node ? machineName(node) : id}</span>
              <span className={detailed ? 'ml-auto text-dim' : 'sr-only'}>
                {node?.connected ? 'Connected' : 'Disconnected'}
              </span>
            </span>
          )
        })
      ) : (
        <span className="flex items-center gap-2 text-xs text-dim">
          <span className="dot" />
          no node
        </span>
      )}
    </span>
  )
}

// Matches sshkeys.MaxPrivateKeyBytes; the server remains the import authority.
const maxPrivateKeyBytes = 64 * 1024
const copiedFeedbackMs = 2000
type KeyMode = 'create' | 'import' | 'existing'

function MachineEditor({
  api,
  nodes,
  initial,
  busy,
  blocked,
  write,
  onClose,
}: {
  api: HubClient
  nodes: NodeView[]
  initial: { machine?: FleetMachine; snapshot: FleetInventory }
  busy: boolean
  blocked: boolean
  write: (operation: () => Promise<FleetInventory>) => Promise<FleetInventory | undefined>
  onClose: () => void
}) {
  const form = useId()
  const [inventory, setInventory] = useState(initial.snapshot)
  const [draft, setDraft] = useState<FleetMachineSettings>({
    name: initial.machine?.name ?? '',
    aliases: initial.machine?.aliases ?? [],
    description: initial.machine?.description ?? '',
    endpoint: initial.machine?.endpoint ?? '',
    port: initial.machine?.port ?? 22,
    account: initial.machine?.account ?? '',
    credentialId: initial.machine?.credentialId ?? '',
    hostKey: initial.machine?.hostKey ?? '',
    nodeIds: initial.machine?.nodeIds ?? [],
  })
  const [aliases, setAliases] = useState(formatFleetAliases(initial.machine?.aliases ?? []))
  const [aliasesFailure, setAliasesFailure] = useState('')
  const [failure, setFailure] = useState('')
  const [conflict, setConflict] = useState(false)
  const [reading, setReading] = useState(false)
  const [saving, setSaving] = useState(false)
  const submitting = useRef(false)
  const privateKey = useRef<HTMLTextAreaElement>(null)
  const passphrase = useRef<HTMLInputElement>(null)
  const file = useRef<HTMLInputElement>(null)
  const [mode, setMode] = useState<KeyMode>(initial.machine ? 'existing' : 'create')
  const [labels, setLabels] = useState<{ create?: string; import?: string }>({})
  const [committed, setCommitted] = useState({ create: '', import: '' })
  const [fileName, setFileName] = useState('')
  const [hasPrivateKey, setHasPrivateKey] = useState(false)
  const [action, setAction] = useState<KeyMode>()
  const [copied, setCopied] = useState('')
  const disabled = busy || blocked || conflict || reading || saving
  const selectedId = mode === 'existing' ? draft.credentialId : committed[mode]
  const selected = inventory.credentials.find((credential) => credential.id === selectedId)
  const label = mode === 'existing' ? '' : (labels[mode] ?? draft.name)
  const clearSecrets = () => {
    if (privateKey.current) privateKey.current.value = ''
    if (passphrase.current) passphrase.current.value = ''
    if (file.current) file.current.value = ''
    setFileName('')
    setHasPrivateKey(false)
  }
  useEffect(() => {
    // Secret lifecycle: only Import mounts secret fields to clear on exit or unmount.
    if (mode !== 'import') return
    const keyInput = privateKey.current
    const passwordInput = passphrase.current
    const fileInput = file.current
    return () => {
      if (keyInput) keyInput.value = ''
      if (passwordInput) passwordInput.value = ''
      if (fileInput) fileInput.value = ''
    }
  }, [mode])
  useEffect(() => {
    if (!copied) return
    const timeout = window.setTimeout(() => setCopied(''), copiedFeedbackMs)
    return () => window.clearTimeout(timeout)
  }, [copied])
  const persistCredential = async () => {
    // Caller validation: credential actions are explicit, serialized and independent of machine fields.
    if (
      disabled ||
      submitting.current ||
      mode === 'existing' ||
      selected ||
      !label.trim() ||
      (mode === 'import' && !hasPrivateKey)
    )
      return
    submitting.current = true
    setSaving(true)
    setAction(mode)
    setFailure('')
    const submittedMode = mode
    const normalizedLabel = label.trim()
    let committedId = ''
    try {
      const result = await write(async () => {
        const result =
          submittedMode === 'create'
            ? await api.generateFleetCredential({
                revision: inventory.revision,
                label: normalizedLabel,
              })
            : await api.importFleetCredential({
                revision: inventory.revision,
                label: normalizedLabel,
                privateKey: privateKey.current?.value ?? '',
                passphrase: passphrase.current?.value ?? '',
              })
        committedId = addedFleetCredential(inventory, result, normalizedLabel).id
        return result
      })
      // Caller validation: detached or blocked writes never authorize a second operation.
      if (!result) return
      setInventory(result)
      setCommitted((current) => ({ ...current, [submittedMode]: committedId }))
      if (submittedMode === 'import') clearSecrets()
    } catch (error) {
      setConflict(isFleetRevisionConflict(error))
      setFailure(error instanceof Error ? error.message : 'Could not save Fleet key')
    } finally {
      submitting.current = false
      setSaving(false)
      setAction(undefined)
    }
  }
  const save = async () => {
    // Caller validation: only the active tab's committed key permits machine submission.
    if (disabled || submitting.current || !selected) return
    let parsedAliases: string[]
    try {
      parsedAliases = parseFleetAliases(aliases)
    } catch (error) {
      setAliasesFailure(error instanceof Error ? error.message : 'Could not read aliases')
      return
    }
    submitting.current = true
    setSaving(true)
    setFailure('')
    setAliasesFailure('')
    try {
      const result = await write(() =>
        api.saveFleetMachine(initial.machine?.id, inventory.revision, {
          ...draft,
          aliases: parsedAliases,
          credentialId: selected.id,
        }),
      )
      if (result) onClose()
    } catch (error) {
      setConflict(isFleetRevisionConflict(error))
      // Caller validation: label collisions belong to the aliases control, not revision recovery.
      if (
        error instanceof ApiError &&
        error.status === 409 &&
        error.message.startsWith('fleet machine label collision:')
      )
        setAliasesFailure(error.message)
      else setFailure(error instanceof Error ? error.message : 'Could not save machine')
    } finally {
      submitting.current = false
      setSaving(false)
    }
  }
  return (
    <Modal
      title={initial.machine ? 'Edit machine' : 'Add machine'}
      sealed={busy || reading || saving}
      onCancel={onClose}
      footer={
        <>
          <button
            type="button"
            className="btn"
            disabled={busy || reading || saving}
            onClick={onClose}
          >
            {blocked ? 'Close' : 'Cancel'}
          </button>
          <button
            type="submit"
            form={form}
            className="btn btn-primary"
            disabled={disabled || !selected}
          >
            {saving && !action ? 'Saving…' : initial.machine ? 'Save' : 'Add machine'}
          </button>
        </>
      }
    >
      {blocked && (
        <Notice severity="error" className="mb-4 rounded-lg">
          Could not confirm the Fleet change. Close this editor and reload Fleet before making
          changes.
        </Notice>
      )}
      <form
        id={form}
        className="grid gap-4"
        onSubmit={(event) => {
          event.preventDefault()
          void save()
        }}
      >
        <fieldset disabled={disabled} className="grid gap-4">
          <Field control label="Machine name">
            <Input
              aria-label="Machine name"
              required
              value={draft.name}
              onChange={(event) => setDraft({ ...draft, name: event.target.value })}
            />
          </Field>
          <Field
            control
            label="Aliases"
            helper={aliasesFailure || undefined}
            wrong={!!aliasesFailure}
          >
            <Input
              aria-label="Aliases"
              placeholder="Aliases"
              value={aliases}
              onChange={(event) => {
                setAliases(event.target.value)
                setAliasesFailure('')
              }}
            />
          </Field>
          <Input
            aria-label="Description"
            placeholder="Description"
            value={draft.description}
            onChange={(event) => setDraft({ ...draft, description: event.target.value })}
          />
          <div className="grid grid-cols-[1fr_11rem] gap-3">
            <Field control label="SSH host">
              <Input
                aria-label="SSH host"
                required
                value={draft.endpoint}
                onChange={(event) => setDraft({ ...draft, endpoint: event.target.value })}
              />
            </Field>
            <Field control label="Port">
              <NumberInput
                label="Port"
                aria-label="Port"
                required
                min={1}
                max={65535}
                value={Number.isFinite(draft.port) ? draft.port : null}
                onValueChange={(value) => setDraft({ ...draft, port: value ?? Number.NaN })}
              />
            </Field>
          </div>
          <Field control label="SSH account">
            <Input
              aria-label="SSH account"
              required
              value={draft.account}
              onChange={(event) => setDraft({ ...draft, account: event.target.value })}
            />
          </Field>
          <section aria-label="SSH key" className="grid gap-3 rounded-xl border border-line p-3">
            <h2 className="m-0 text-sm font-medium">SSH key</h2>
            <Tabs.Root
              value={mode}
              className="grid gap-3"
              onValueChange={(value) => {
                // Caller validation: a file read or write owns its current tab until settled.
                if (disabled || submitting.current) return
                if (mode === 'import') clearSecrets()
                setMode(value as KeyMode)
                setCopied('')
                setFailure('')
              }}
            >
              <Tabs.List aria-label="SSH key source" className="flex gap-1 border-b border-line">
                {(['create', 'import', 'existing'] as const).map((value) => (
                  <Tabs.Tab
                    key={value}
                    value={value}
                    disabled={disabled}
                    className="border-b-2 border-transparent px-3 py-2 text-xs text-ink-3 hover:text-ink data-[active]:border-accent data-[active]:text-ink"
                  >
                    {value === 'create' ? 'Create' : value === 'import' ? 'Import' : 'Existing'}
                  </Tabs.Tab>
                ))}
              </Tabs.List>
              {(['create', 'import'] as const).map((tab) => (
                <Tabs.Panel key={tab} value={tab} className="grid gap-3">
                  {mode === tab && (
                    <>
                      <Field control label="Key name">
                        <Input
                          aria-label="Key name"
                          value={selected?.label ?? label}
                          readOnly={!!selected}
                          onChange={(event) =>
                            setLabels((current) => ({ ...current, [tab]: event.target.value }))
                          }
                        />
                      </Field>
                      {tab === 'import' && !selected && (
                        <>
                          <Field
                            label="Key file"
                            labelExtra={
                              <Details about="Key file" title="Import a private key">
                                Choose an SSH private-key file, such as id_ed25519, not its .pub
                                file. Its contents fill SSH private key. Choosing a file and pasting
                                are alternatives for one key.
                              </Details>
                            }
                          >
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
                              aria-label="Key file"
                              type="file"
                              disabled={disabled}
                              onChange={(event) => {
                                const chosen = event.target.files?.[0]
                                event.target.value = ''
                                // Caller validation: canceling file selection preserves the existing draft.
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
                                      // Caller validation: a detached editor must not receive a late secret draft.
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
                          <Field
                            control
                            label="SSH private key"
                            labelExtra={
                              <Details about="SSH private key" title="Paste or choose a file">
                                Paste the complete private key, including its BEGIN and END lines,
                                or choose a file above. Both supply the same input. Enter the
                                optional passphrase if the key is encrypted. hubd stores the
                                imported private key encrypted. Install its public key in the target
                                account's authorized_keys.
                              </Details>
                            }
                          >
                            <Input
                              multiline
                              ref={privateKey}
                              aria-label="SSH private key"
                              autoComplete="off"
                              spellCheck={false}
                              // Three rows at 11px × 1.55, plus 16px padding and 2px border.
                              className="min-h-[69.15px]"
                              onChange={(event) => {
                                setHasPrivateKey(!!event.target.value.trim())
                                setFileName('')
                                if (file.current) file.current.value = ''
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
                      )}
                      {!selected && (
                        <div>
                          <button
                            type="button"
                            className="btn"
                            disabled={
                              disabled || !label.trim() || (tab === 'import' && !hasPrivateKey)
                            }
                            onClick={() => void persistCredential()}
                          >
                            {action === 'create'
                              ? 'Creating…'
                              : action === 'import'
                                ? 'Importing…'
                                : tab === 'create'
                                  ? 'Create key'
                                  : 'Import key'}
                          </button>
                        </div>
                      )}
                    </>
                  )}
                </Tabs.Panel>
              ))}
              <Tabs.Panel value="existing" className="grid gap-3">
                <Select
                  label="SSH key"
                  disabled={disabled || inventory.credentials.length === 0}
                  className="w-full"
                  value={draft.credentialId}
                  items={[
                    { value: '', label: inventory.credentials.length ? 'Select key' : 'No keys' },
                    ...inventory.credentials.map((key) => ({ value: key.id, label: key.label })),
                  ]}
                  onChange={(credentialId) => {
                    setDraft({ ...draft, credentialId })
                    setCopied('')
                  }}
                />
              </Tabs.Panel>
            </Tabs.Root>
            {selected && (
              <>
                <Field control label="Public key">
                  <Input
                    multiline
                    aria-label="Public key"
                    readOnly
                    // Three rows at 11px × 1.55, plus 16px padding and 2px border.
                    className="min-h-[69.15px]"
                    value={selected.publicKey}
                  />
                </Field>
                {canCopy() && (
                  <div>
                    <button
                      type="button"
                      className="btn"
                      disabled={disabled}
                      onClick={() => {
                        void copyText(selected.publicKey).then(
                          () => setCopied(selected.id),
                          (error: unknown) => {
                            setFailure(
                              `Could not copy public key: ${error instanceof Error ? error.message : 'clipboard access failed'}`,
                            )
                          },
                        )
                      }}
                    >
                      {copied === selected.id ? 'Copied' : 'Copy public key'}
                    </button>
                  </div>
                )}
              </>
            )}
          </section>
          <Field
            control
            label="SSH host key"
            labelExtra={
              <Details
                about="SSH host key"
                title="Verify the machine’s SSH identity"
                commands={[
                  {
                    where: 'On the machine, through a trusted console',
                    run: 'cat /etc/ssh/ssh_host_ed25519_key.pub',
                  },
                  {
                    where: 'On your computer — scan, then verify',
                    run: `ssh-keyscan -p 22 -t ed25519 example.com | awk '{print $2 " " $3}'`,
                  },
                ]}
              >
                The host key identifies the SSH server, not your login key. Paste one complete
                public key (ssh-ed25519 …), not a SHA256 fingerprint, login public key or full
                known_hosts row. Prefer the trusted-console command. A network scan does not
                authenticate the server: compare its key with a trusted console or administrator
                before saving. Replace example.com and 22 with the SSH host and port.
              </Details>
            }
          >
            <Input
              multiline
              aria-label="SSH host key"
              required
              // Two rows at 11px × 1.55, plus 16px padding and 2px border.
              className="min-h-[52.1px]"
              placeholder="ssh-ed25519 …"
              value={draft.hostKey}
              onChange={(event) => setDraft({ ...draft, hostKey: event.target.value })}
            />
          </Field>
          <Field label="Eligible nodes">
            <div className="grid gap-1">
              {nodes.map((node) => (
                <FleetCheck
                  key={node.id}
                  name={machineName(node)}
                  disabled={disabled}
                  checked={draft.nodeIds.includes(node.id)}
                  onChange={(checked) =>
                    setDraft({
                      ...draft,
                      nodeIds: checked
                        ? [...draft.nodeIds, node.id]
                        : draft.nodeIds.filter((id) => id !== node.id),
                    })
                  }
                />
              ))}
            </div>
          </Field>
        </fieldset>
        {failure && !blocked && (
          <Notice severity="error" className="rounded-lg">
            {failure}
            {conflict ? '. Close and reopen to review the latest Fleet.' : ''}
          </Notice>
        )}
      </form>
    </Modal>
  )
}
