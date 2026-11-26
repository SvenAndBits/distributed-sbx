import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import type { FleetInventory, FleetPolicy, TopicFleetShares, TopicView } from '../api/types.ts'
import { Card } from '../ui/card.tsx'
import { Anchored, Modal, Switch } from '../ui/kit.tsx'
import { poll } from '../ui/poll.ts'
import { Select } from '../ui/select.tsx'
import {
  FleetAliases,
  FleetCheck,
  FleetLoading,
  fleetAddress,
  isFleetRevisionConflict,
  useFleet,
} from './fleet.tsx'
import { PolledFleetConnections } from './fleet-connections.tsx'

const REFRESH = 2000
const policies: { value: FleetPolicy; label: string }[] = [
  { value: 'deny', label: 'Deny' },
  { value: 'approval', label: 'Require approval' },
  { value: 'allow', label: 'Always allow' },
]

export function NewTopicFleet({
  api,
  nodeId,
  selected,
  onChange,
  disabled,
}: {
  api: HubClient
  nodeId: string
  selected: string[]
  onChange: (ids: string[]) => void
  disabled: boolean
}) {
  const fleet = useFleet(api)
  const [enabled, setEnabled] = useState(false)
  const [open, setOpen] = useState(false)
  const [draft, setDraft] = useState<string[]>([])
  const trigger = useRef<HTMLButtonElement>(null)
  const machines =
    fleet.inventory?.machines.filter((machine) => machine.nodeIds.includes(nodeId)) ?? []
  const selectedMachines = machines.filter((machine) => selected.includes(machine.id))
  return (
    <div className="grid gap-0.5">
      <Switch
        name="new-fleet"
        label="Fleet access"
        checked={enabled}
        disabled={disabled}
        onChange={(next) => {
          setEnabled(next)
          if (!next) {
            onChange([])
            setOpen(false)
          }
        }}
      />
      {enabled && (
        <div className="grid justify-items-start gap-0.5 pl-[2.375rem]">
          {fleet.failure ? (
            <span role="alert" className="text-xs text-bad-ink">
              {fleet.failure}
            </span>
          ) : !fleet.inventory ? (
            <FleetLoading />
          ) : (
            <div className="flex flex-wrap items-center gap-2 font-mono text-2xs text-dim">
              {selectedMachines.length === 0
                ? '0 machines'
                : selectedMachines.map((machine) => (
                    <span key={machine.id} className="flex flex-wrap items-center gap-2">
                      {machine.name}
                      <FleetAliases aliases={machine.aliases} />
                    </span>
                  ))}
            </div>
          )}
          <button
            ref={trigger}
            type="button"
            className="font-mono text-2xs text-link hover:underline"
            disabled={disabled || !fleet.inventory || !!fleet.failure}
            onClick={() => {
              setDraft(selected)
              setOpen(true)
            }}
          >
            Select machines
          </button>
          {fleet.failure && (
            <button type="button" className="btn" onClick={() => void fleet.refresh()}>
              Retry
            </button>
          )}
        </div>
      )}
      {open && (
        <Anchored
          anchor={trigger}
          title="Fleet machines"
          onCancel={() => setOpen(false)}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setOpen(false)}>
                Cancel
              </button>
              <button
                type="button"
                className="btn btn-primary"
                disabled={disabled || !!fleet.failure}
                onClick={() => {
                  onChange(
                    machines
                      .filter((machine) => draft.includes(machine.id))
                      .map((machine) => machine.id),
                  )
                  setOpen(false)
                }}
              >
                Apply
              </button>
            </>
          }
        >
          <div className="grid gap-1">
            {fleet.failure ? (
              <p role="alert" className="text-xs text-bad-ink">
                {fleet.failure}
              </p>
            ) : machines.length === 0 ? (
              <span className="font-mono text-2xs text-dim">0 machines</span>
            ) : (
              machines.map((machine) => (
                <div key={machine.id} className="flex flex-wrap items-center gap-2">
                  <FleetCheck
                    name={machine.name}
                    checked={draft.includes(machine.id)}
                    disabled={disabled}
                    onChange={(checked) =>
                      setDraft((current) =>
                        checked
                          ? [...current, machine.id]
                          : current.filter((id) => id !== machine.id),
                      )
                    }
                  />
                  <FleetAliases aliases={machine.aliases} />
                </div>
              ))
            )}
          </div>
        </Anchored>
      )}
    </div>
  )
}

export function TopicFleet({
  api,
  view,
  restartPending = false,
}: {
  api: HubClient
  view: TopicView
  restartPending?: boolean
}) {
  const scope = useMemo(() => ({ api, key: crypto.randomUUID() }), [api])
  return (
    <TopicFleetContent
      key={`${scope.key}/${view.topic.id}`}
      api={scope.api}
      view={view}
      restartPending={restartPending}
    />
  )
}

function TopicFleetContent({
  api,
  view,
  restartPending,
}: {
  api: HubClient
  view: TopicView
  restartPending: boolean
}) {
  const fleet = useFleet(api)
  const [shares, setShares] = useState<TopicFleetShares>()
  const [failure, setFailure] = useState('')
  const [editing, setEditing] = useState<{ inventory: FleetInventory; shares: TopicFleetShares }>()
  const [busy, setBusy] = useState(false)
  const writing = useRef(false)
  const reads = useRef(0)
  const live = useRef(true)
  const refreshShares = useCallback(async () => {
    const read = ++reads.current
    try {
      const answer = await api.topicFleet(view.topic.id)
      // A superseded read cannot replace committed shares or another topic's facts.
      if (live.current && read === reads.current) {
        setShares(answer)
        setFailure('')
      }
    } catch (error) {
      if (live.current && read === reads.current)
        setFailure(error instanceof Error ? error.message : 'Could not load Fleet access')
    }
  }, [api, view.topic.id])
  useEffect(() => {
    live.current = true
    const stop = poll(async () => {
      if (writing.current) return
      await refreshShares()
    }, REFRESH)
    return () => {
      live.current = false
      reads.current++
      stop()
    }
  }, [refreshShares])
  const machines =
    fleet.inventory?.machines.filter((machine) => machine.nodeIds.includes(view.nodeId)) ?? []
  const selected = machines.filter((machine) =>
    shares?.shares.some((share) => share.machineId === machine.id && share.policy !== 'deny'),
  )
  const save = async (machineId: string, policy: FleetPolicy, revision: number) => {
    // Caller validation: one share mutation at a time, including before React rerenders.
    if (!live.current || writing.current) return undefined
    writing.current = true
    reads.current++
    setBusy(true)
    try {
      const answer = await api.shareFleetMachine(view.topic.id, machineId, revision, policy)
      if (!live.current) return undefined
      if (live.current) setShares(answer)
      await fleet.refresh()
      return answer
    } catch (error) {
      // A stale global Fleet revision must be re-read before another decision.
      if (live.current && isFleetRevisionConflict(error)) {
        await fleet.refresh()
        await refreshShares()
      }
      throw error
    } finally {
      writing.current = false
      if (live.current) setBusy(false)
    }
  }
  const error = fleet.failure || failure
  return (
    <>
      <Card
        className="topic-dashboard-fleet"
        name="Fleet"
        action={
          <button
            type="button"
            className="btn"
            disabled={!fleet.inventory || !shares || !!error || busy}
            onClick={() => {
              if (fleet.inventory && shares) setEditing({ inventory: fleet.inventory, shares })
            }}
          >
            {selected.length ? 'Manage' : 'Grant access'}
          </button>
        }
      >
        {error ? (
          <div className="flex items-center justify-between gap-3">
            <span role="alert" className="text-xs text-bad-ink">
              {error}
            </span>
            <button
              type="button"
              className="btn"
              onClick={() => {
                void fleet.refresh()
                void refreshShares()
              }}
            >
              Retry
            </button>
          </div>
        ) : !fleet.inventory || !shares ? (
          <FleetLoading />
        ) : selected.length === 0 ? (
          <span className="font-mono text-xs text-dim">0 machines</span>
        ) : (
          <div className="divide-y divide-line">
            {selected.map((machine) => (
              <div
                key={machine.id}
                className="flex flex-wrap items-center gap-3 py-2 first:pt-0 last:pb-0"
              >
                <span className="min-w-40 flex-1">
                  <span className="flex flex-wrap items-center gap-2 text-xs">
                    {machine.name}
                    <FleetAliases aliases={machine.aliases} />
                  </span>
                  <span className="font-mono text-2xs text-dim">
                    {machine.account}@{fleetAddress(machine)}
                  </span>
                </span>
                <span className="text-xs text-dim">
                  {
                    policies.find(
                      (policy) =>
                        policy.value ===
                        shares.shares.find((share) => share.machineId === machine.id)?.policy,
                    )?.label
                  }
                </span>
              </div>
            ))}
          </div>
        )}
        {restartPending ? <RestartPending /> : null}
        <PolledFleetConnections api={api} nodes={[]} topics={[view]} topicId={view.topic.id} />
      </Card>
      {editing && (
        <FleetAccess
          snapshot={editing}
          nodeId={view.nodeId}
          busy={busy}
          restartPending={restartPending}
          save={save}
          onClose={() => setEditing(undefined)}
        />
      )}
    </>
  )
}

function FleetAccess({
  snapshot,
  nodeId,
  busy,
  restartPending,
  save,
  onClose,
}: {
  snapshot: { inventory: FleetInventory; shares: TopicFleetShares }
  nodeId: string
  busy: boolean
  restartPending: boolean
  save: (
    machineId: string,
    policy: FleetPolicy,
    revision: number,
  ) => Promise<TopicFleetShares | undefined>
  onClose: () => void
}) {
  const [revision, setRevision] = useState(snapshot.inventory.revision)
  const [shares, setShares] = useState(snapshot.shares)
  const [failure, setFailure] = useState('')
  const [conflict, setConflict] = useState(false)
  const machines = snapshot.inventory.machines.filter((machine) => machine.nodeIds.includes(nodeId))
  const change = async (machineId: string, policy: FleetPolicy) => {
    setFailure('')
    try {
      const answer = await save(machineId, policy, revision)
      if (answer) {
        setShares(answer)
        setRevision(answer.revision)
      }
    } catch (error) {
      setConflict(isFleetRevisionConflict(error))
      setFailure(error instanceof Error ? error.message : 'Could not save Fleet access')
    }
  }
  return (
    <Modal
      title="Fleet access"
      sealed={busy}
      onCancel={onClose}
      footer={
        <button type="button" className="btn btn-primary" disabled={busy} onClick={onClose}>
          Close
        </button>
      }
    >
      <div className="grid gap-1">
        {machines.length === 0 ? (
          <span className="font-mono text-xs text-dim">0 machines</span>
        ) : (
          machines.map((machine) => (
            <div key={machine.id} className="flex items-center justify-between gap-3 py-2 text-xs">
              <span>{machine.name}</span>
              <Select
                label={`${machine.name} topic access`}
                items={policies}
                value={
                  shares.shares.find((share) => share.machineId === machine.id)?.policy ?? 'deny'
                }
                disabled={busy || conflict}
                onChange={(policy) => void change(machine.id, policy)}
              />
            </div>
          ))
        )}
      </div>
      {restartPending ? <RestartPending /> : null}
      {busy && (
        <span role="status" className="font-mono text-2xs text-dim">
          Saving…
        </span>
      )}
      {failure && (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
          {conflict ? '. Close and reopen to review the latest Fleet access.' : ''}
        </p>
      )}
    </Modal>
  )
}

function RestartPending() {
  return (
    <p role="status" className="mt-2 font-mono text-2xs text-waiting-ink">
      Network changes pending · restart to apply
    </p>
  )
}
