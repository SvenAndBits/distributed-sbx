import { Checkbox } from '@base-ui/react/checkbox'
import { useCallback, useEffect, useRef, useState } from 'react'
import { ApiError, type HubClient } from '../api/client.ts'
import type { FleetInventory, FleetMachineSettings } from '../api/types.ts'
import { poll } from '../ui/poll.ts'
import { Skeleton } from '../ui/skeleton.tsx'

const REFRESH = 2000

/** A successful HTTP write whose inventory cannot identify the committed credential. */
export class FleetUncertainResult extends Error {
  constructor() {
    super('Could not confirm the Fleet credential')
    this.name = 'FleetUncertainResult'
  }
}

/** Confirm the single requested credential transaction before installing its inventory. */
export function addedFleetCredential(
  before: FleetInventory,
  result: FleetInventory,
  label: string,
) {
  const oldIds = new Set(before.credentials.map((key) => key.id))
  const returnedIds = new Set(result.credentials.map((key) => key.id))
  const added = result.credentials.filter((key) => !oldIds.has(key.id))
  const credential = added[0]
  // Response validation: an inconsistent success cannot authorize follow-up mutations.
  if (
    result.revision !== before.revision + 1 ||
    result.credentials.length !== oldIds.size + 1 ||
    returnedIds.size !== result.credentials.length ||
    !before.credentials.every((key) => returnedIds.has(key.id)) ||
    added.length !== 1 ||
    !credential ||
    credential.label !== label ||
    JSON.stringify(result.machines) !== JSON.stringify(before.machines)
  ) {
    throw new FleetUncertainResult()
  }
  return credential
}

/** Duplicate input is editable; only a stale revision requires a fresh draft. */
export function isFleetRevisionConflict(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status === 409 &&
    typeof error.detail === 'object' &&
    error.detail !== null &&
    'conflict' in error.detail &&
    error.detail.conflict === 'revision'
  )
}

export function fleetAddress(machine: Pick<FleetMachineSettings, 'endpoint' | 'port'>) {
  const endpoint = machine.endpoint.includes(':') ? `[${machine.endpoint}]` : machine.endpoint
  return `${endpoint}:${machine.port}`
}

/** Public inventory only. Writes exclude polls until their returned revision is installed. */
export function useFleet(api: HubClient) {
  const [inventory, setInventory] = useState<FleetInventory>()
  const [failure, setFailure] = useState('')
  const [busy, setBusy] = useState(false)
  const [recovery, setRecovery] = useState(false)
  const [recovering, setRecovering] = useState(false)
  const [recoveryFailure, setRecoveryFailure] = useState('')
  const blocked = useRef(false)
  const pending = useRef(false)
  const generation = useRef(0)
  const live = useRef(true)
  const load = useCallback(
    async (recoveringRead: boolean) => {
      const read = ++generation.current
      try {
        const answer = await api.fleet()
        // Detached or superseded observations cannot replace a committed write.
        if (live.current && read === generation.current && blocked.current === recoveringRead) {
          setInventory(answer)
          setFailure('')
          if (recoveringRead) {
            blocked.current = false
            setRecovery(false)
            setRecoveryFailure('')
          }
          return answer
        }
        return undefined
      } catch (error) {
        if (live.current && read === generation.current) {
          const message = error instanceof Error ? error.message : 'Could not load Fleet'
          if (recoveringRead) setRecoveryFailure(message)
          else if (!blocked.current) setFailure(message)
        }
        return undefined
      }
    },
    [api],
  )
  const refresh = useCallback(async () => {
    // Caller validation: ordinary reads cannot unlock recovery or race an inventory mutation.
    if (!live.current || blocked.current || pending.current) return undefined
    return load(false)
  }, [load])
  useEffect(() => {
    live.current = true
    const stop = poll(async () => {
      if (!pending.current && !blocked.current) await refresh()
    }, REFRESH)
    return () => {
      live.current = false
      generation.current++
      stop()
    }
  }, [refresh])
  const write = async (operation: () => Promise<FleetInventory>) => {
    // Caller validation: detached, duplicate and unconfirmed writes cannot start another mutation.
    if (!live.current || pending.current || blocked.current) return undefined
    pending.current = true
    generation.current++
    setBusy(true)
    try {
      const answer = await operation()
      // An import may commit after detachment, but must not authorize a follow-up save.
      if (!live.current) return undefined
      setInventory(answer)
      setFailure('')
      return answer
    } catch (error) {
      if (live.current) {
        // Caller validation: only an explicit HTTP 4xx proves a write was refused.
        if (!(error instanceof ApiError && error.status >= 400 && error.status < 500)) {
          blocked.current = true
          generation.current++
          setRecovery(true)
          setRecoveryFailure('')
        } else if (isFleetRevisionConflict(error)) {
          // Stale edits must be reviewed, not silently replayed with a newer revision.
          await load(false)
        }
      }
      throw error
    } finally {
      pending.current = false
      if (live.current) setBusy(false)
    }
  }
  const recover = async () => {
    // Caller validation: only an explicit, serialized reload can confirm an uncertain write.
    if (!live.current || !blocked.current || pending.current) return undefined
    pending.current = true
    setRecovering(true)
    setRecoveryFailure('')
    try {
      return await load(true)
    } finally {
      pending.current = false
      if (live.current) setRecovering(false)
    }
  }
  return {
    inventory,
    failure,
    busy,
    recovery,
    recovering,
    recoveryFailure,
    refresh,
    write,
    recover,
  }
}

export function FleetLoading() {
  return (
    <div aria-busy="true" className="grid gap-3">
      <Skeleton className="h-4 w-52" />
      <Skeleton className="h-4 w-40" />
    </div>
  )
}

export function FleetAliases({ aliases }: { aliases: string[] }) {
  return aliases.map((alias) => (
    <span
      key={alias}
      className="min-w-0 max-w-full rounded border border-line bg-surface px-1.5 py-0.5 font-mono text-2xs text-ink-3 [overflow-wrap:anywhere]"
    >
      {alias}
    </span>
  ))
}

export function FleetCheck({
  name,
  checked,
  disabled,
  onChange,
}: {
  name: string
  checked: boolean
  disabled?: boolean
  onChange: (checked: boolean) => void
}) {
  return (
    <Checkbox.Root
      aria-label={name}
      checked={checked}
      disabled={disabled}
      onCheckedChange={onChange}
      className="group flex cursor-pointer items-center gap-2 rounded px-2 py-2 text-xs hover:bg-wash"
    >
      <span className="flex size-4 shrink-0 items-center justify-center rounded border border-line-2 group-data-checked:border-accent group-data-checked:bg-accent group-data-checked:text-on-accent">
        <Checkbox.Indicator>✓</Checkbox.Indicator>
      </span>
      {name}
    </Checkbox.Root>
  )
}
