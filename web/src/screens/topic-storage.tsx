import { Collapsible } from '@base-ui/react/collapsible'
import { Menu } from '@base-ui/react/menu'
import { useEffect, useMemo, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import type {
  SandboxDiskObservation,
  SandboxStorageCapacities,
  TopicLifecycle,
} from '../api/protocol.ts'
import type { TopicSandboxStorage, TopicView } from '../api/types.ts'
import { Card } from '../ui/card.tsx'
import { number } from '../ui/format.ts'
import { IconButton, Modal, Switch } from '../ui/kit.tsx'
import { gravely, item, Surface, separator } from '../ui/menu.tsx'
import { poll } from '../ui/poll.ts'
import { storageOperation } from './operation-progress.tsx'
import {
  CapacityFields,
  capacitiesValid,
  capacityFloor,
  DISKS,
  GIB,
  MIB,
} from './storage-controls.tsx'

const REFRESH = 2000
type Action = 'grow' | 'purge' | 'force'

export function storageBytes(value: number | undefined): string {
  // An absent measurement is not an empty disk.
  if (value === undefined) return 'Unknown'
  if (value >= GIB) return `${number(value / GIB, 0, 2)} GiB`
  if (value >= MIB) return `${number(value / MIB, 0, 2)} MiB`
  return `${number(value)} B`
}

/**
 * How full a disk is, in one figure: the unit is said once when both sides
 * share it, because "18.66 GiB / 32 GiB" is a row that truncates its own name.
 */
export function diskUsage(used: number | undefined, capacity: number | undefined): string {
  const left = storageBytes(used)
  const right = storageBytes(capacity)
  const unit = right.split(' ')[1]
  const short =
    unit !== undefined && left.endsWith(` ${unit}`) ? left.slice(0, -unit.length - 1) : left

  return `${short} / ${right}`
}

/**
 * The topic's storage reading, its writes, and the dialog that confirms one.
 *
 * The dashboard owns this rather than either card, because three things read
 * the same report: the Docker card's switch, the Storage card's disks and the
 * status card's conditions. Two polls would disagree with each other for two
 * seconds at a time, and the status card would name a condition the card
 * beside it had already stopped showing.
 */
export function useTopicStorage(
  api: HubClient,
  view: TopicView,
  lifecycle: TopicLifecycle | undefined,
  onChange: () => Promise<unknown>,
) {
  const [report, setReport] = useState<TopicSandboxStorage>()
  const [readError, setReadError] = useState('')
  const [failure, setFailure] = useState('')
  const [busy, setBusy] = useState(false)
  const [action, setAction] = useState<{ kind: Action; report: TopicSandboxStorage }>()
  const topicId = view.topic.id
  const scope = useMemo(
    () => ({ api, topicId, active: false, generation: 0, mutating: false }),
    [api, topicId],
  )

  useEffect(() => {
    scope.active = true
    setReport(undefined)
    setReadError('')
    setFailure('')
    setBusy(false)
    setAction(undefined)
    const stop = poll(async () => {
      // The caller's mutation owns the reading until its refresh completes.
      if (scope.mutating) return
      const read = scope.generation
      try {
        const answer = await api.topicSandboxStorage(topicId)
        // Defend the current mutation from a read started before it.
        if (!scope.active || read !== scope.generation) return
        setReport(answer)
        setReadError('')
      } catch (error) {
        if (scope.active && read === scope.generation)
          setReadError(error instanceof Error ? error.message : String(error))
      }
    }, REFRESH)
    return () => {
      scope.active = false
      stop()
    }
  }, [api, topicId, scope])

  const change = async (run: () => Promise<unknown>) => {
    scope.generation++
    scope.mutating = true
    setBusy(true)
    setFailure('')
    try {
      await run()
      const answer = await api.topicSandboxStorage(topicId)
      // Defend the selected hub/topic from a previous selection's completion.
      if (!scope.active) return
      setReport(answer)
      setReadError('')
      setAction(undefined)
      await onChange()
    } catch (error) {
      if (scope.active) setFailure(error instanceof Error ? error.message : String(error))
    } finally {
      scope.generation++
      scope.mutating = false
      if (scope.active) setBusy(false)
    }
  }

  const operation = lifecycle?.operation
  const pending = operation?.status === 'accepted' || operation?.status === 'running'
  // Storage and lifecycle are independently polled. Never confirm an action
  // using storage from before the lifecycle transition currently on screen.
  const unavailable =
    busy || report === undefined || pending || report.revision !== lifecycle?.revision

  return {
    api,
    topicId,
    report,
    readError,
    failure,
    busy,
    unavailable,
    pending,
    operation,
    observation: report?.observation,
    stale: report?.stale === true || view.nodeAway === true || readError !== '',
    nodeAway: view.nodeAway === true,
    action,
    ask: (kind: Action) => {
      // The confirmation pins the disk/settings revision the operator saw.
      if (report === undefined) return
      setFailure('')
      setAction({ kind, report })
    },
    close: () => setAction(undefined),
    change,
  }
}

export type TopicStorageState = ReturnType<typeof useTopicStorage>

/**
 * Docker, as a thing that is on or off: the switch is the card's title and the
 * menu holds what else can be done to it.
 *
 * Nothing else is on it. Engine health, a restart owed and a failed cleanup are
 * conditions of the Sandbox, and the status card is where every one of them is
 * read — a card per condition is how an operator ends up reading four cards to
 * learn one thing.
 */
export function TopicDocker({ storage }: { storage: TopicStorageState }) {
  const { api, topicId, report, unavailable, operation, nodeAway } = storage
  return (
    <Card
      className="topic-dashboard-docker"
      name="Docker"
      title={
        <Switch
          label="Docker"
          checked={report?.desired.enabled === true}
          disabled={unavailable}
          onChange={(enabled) => {
            if (report === undefined) return
            void storage.change(() =>
              api.setTopicSandboxStorage(topicId, {
                expectedRevision: report.revision,
                enabled,
              }),
            )
          }}
        />
      }
      action={
        <Menu.Root modal={false}>
          <Menu.Trigger
            nativeButton
            render={
              <IconButton label="Docker actions" tooltip={null}>
                ⋯
              </IconButton>
            }
          />
          <Surface width="w-52">
            {/*
              Offered whatever the state, so the menu has one shape, and live
              only where it is meaningful: a force stop is what recovers a
              cleanup the node reported as failed.
            */}
            <Menu.Item
              className={gravely}
              disabled={operation?.status !== 'failed' || unavailable || nodeAway}
              onClick={() => storage.ask('force')}
            >
              Force stop…
            </Menu.Item>
            <Menu.Item
              className={gravely}
              disabled={unavailable || nodeAway}
              onClick={() => storage.ask('purge')}
            >
              Delete Docker data…
            </Menu.Item>
          </Surface>
        </Menu.Root>
      }
    />
  )
}

/**
 * The topic's three disks, and the dialog every storage action confirms in.
 *
 * The dialog is rendered here rather than beside whichever menu opened it:
 * both cards ask the same three questions, and one modal in two places is two
 * places for its state to drift.
 */
export function TopicStorage({ storage }: { storage: TopicStorageState }) {
  const { api, topicId, report, readError, failure, busy, unavailable, operation } = storage
  const cleanup = storageOperation(operation?.kind)
  return (
    <Card
      className="topic-dashboard-storage"
      name="Storage"
      action={
        <Menu.Root modal={false}>
          <Menu.Trigger
            nativeButton
            render={
              <IconButton label="Storage actions" tooltip={null}>
                ⋯
              </IconButton>
            }
          />
          <Surface width="w-52">
            <Menu.Item className={item} disabled={unavailable} onClick={() => storage.ask('grow')}>
              Grow capacities…
            </Menu.Item>
            <Menu.Separator className={separator} />
            <Menu.Item
              className={gravely}
              disabled={unavailable || storage.nodeAway}
              onClick={() => storage.ask('purge')}
            >
              Delete Docker data…
            </Menu.Item>
          </Surface>
        </Menu.Root>
      }
    >
      {readError ? (
        <p role="alert" className="mb-2 text-xs text-bad-ink">
          {readError}
        </p>
      ) : null}
      {failure && storage.action === undefined ? (
        <p role="alert" className="mb-2 text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
      <div className="grid gap-1">
        {DISKS.map(([key, label, disk]) => (
          <Disk
            key={key}
            label={label}
            capacity={report?.desired.capacities[key]}
            applied={report?.applied?.capacities[key]}
            observation={storage.observation?.[disk]}
          />
        ))}
      </div>
      {storage.observation?.workingSeed?.reason ? (
        <dl className="mt-3 grid gap-1 text-xs">
          <dt className="text-dim">Working seed</dt>
          <dd className="text-bad-ink [overflow-wrap:anywhere]">
            {storage.observation.workingSeed.reason}
          </dd>
        </dl>
      ) : null}
      {cleanup && operation ? (
        <div role="status" className="mt-3 grid gap-1 text-xs">
          <p>
            {cleanup} · {operation.status}
          </p>
          {operation.failure ? <p className="text-bad-ink">{operation.failure.message}</p> : null}
        </div>
      ) : null}
      {/*
        The way out of a cleanup that failed. The way out of one still running
        is on the screen that reports it: while an operation is accepted or
        running the topic shows that operation and not these cards.
      */}
      {operation?.status === 'failed' && operation.kind === 'suspend' && report ? (
        <button
          type="button"
          className="btn mt-3"
          disabled={unavailable || storage.nodeAway}
          onClick={() => void storage.change(() => api.suspendSandbox(topicId, report.revision))}
        >
          Retry cleanup
        </button>
      ) : null}
      {storage.action ? (
        <StorageAction
          action={storage.action.kind}
          report={storage.action.report}
          busy={busy}
          failure={failure}
          close={storage.close}
          submit={(capacities) => {
            const pinned = storage.action
            if (pinned === undefined) return
            void storage.change(() => {
              const expectedRevision = pinned.report.revision
              switch (pinned.kind) {
                case 'grow':
                  return api.setTopicSandboxStorage(topicId, { expectedRevision, capacities })
                case 'purge':
                  return api.deleteDockerData(topicId, expectedRevision)
                case 'force':
                  return api.forceStopSandbox(topicId, expectedRevision)
              }
            })
          }}
        />
      ) : null}
    </Card>
  )
}

/**
 * One disk: its name, how full it is, and — when the operator opens it — the
 * five figures behind that. Collapsed by default and not remembered: fifteen
 * numbers is what this card used to be, and the one an operator comes for is
 * whether a disk is filling up.
 */
function Disk({
  label,
  capacity,
  applied,
  observation,
}: {
  label: string
  capacity?: number
  applied?: number
  observation?: SandboxDiskObservation
}) {
  const [open, setOpen] = useState(false)
  const used = observation?.guestUsedBytes
  const share =
    used === undefined || capacity === undefined || capacity <= 0
      ? 0
      : Math.min(100, (used / capacity) * 100)
  return (
    <Collapsible.Root
      open={open}
      onOpenChange={setOpen}
      render={<section aria-label={label} className="min-w-0" />}
    >
      <div className="flex min-w-0 items-center gap-2">
        <Collapsible.Trigger
          nativeButton
          render={
            <button
              type="button"
              aria-label={`${open ? 'Collapse' : 'Expand'} ${label}`}
              className="shrink-0 cursor-pointer rounded border-0 bg-transparent px-0.5 font-mono
                text-2xs text-dim hover:text-ink"
            >
              {open ? '▾' : '▸'}
            </button>
          }
        />
        <span className="min-w-0 flex-1 truncate text-xs">{label}</span>
        {/*
          A reading rather than a decoration, so an absent one is not drawn as a
          full disk: with no measurement the track stays empty and the figure
          beside it says Unknown.
        */}
        <span
          aria-hidden="true"
          className="h-1.5 w-12 shrink-0 overflow-hidden rounded-full bg-wash"
        >
          <span
            className="block h-full rounded-full bg-accent"
            style={{ width: `${used === undefined ? 0 : share}%` }}
          />
        </span>
        <span className="shrink-0 font-mono text-2xs text-dim">{diskUsage(used, capacity)}</span>
      </div>
      <Collapsible.Panel>
        <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 py-2 pl-5 font-mono text-2xs">
          <dt>Configured capacity</dt>
          <dd>{storageBytes(capacity)}</dd>
          <dt>Applied capacity</dt>
          <dd>{storageBytes(applied)}</dd>
          <dt>Guest used</dt>
          <dd>{storageBytes(observation?.guestUsedBytes)}</dd>
          <dt>Host allocation</dt>
          <dd>{storageBytes(observation?.hostAllocatedBytes)}</dd>
          <dt>Reclaimable</dt>
          <dd>{storageBytes(observation?.reclaimableBytes)}</dd>
          {observation?.needsRecovery ? (
            <>
              <dt>Needs recovery</dt>
              <dd className="text-bad-ink">An unclean stop left this disk’s journal unreplayed</dd>
            </>
          ) : null}
          {observation?.unavailable ? (
            <>
              <dt>Unavailable</dt>
              <dd className="text-dim">{observation.unavailable}</dd>
            </>
          ) : null}
        </dl>
      </Collapsible.Panel>
    </Collapsible.Root>
  )
}

function StorageAction({
  action,
  report,
  busy,
  failure,
  close,
  submit,
}: {
  action: Action
  report: TopicSandboxStorage
  busy: boolean
  failure: string
  close: () => void
  submit: (capacities?: SandboxStorageCapacities) => void
}) {
  const [capacities, setCapacities] = useState(report.desired.capacities)
  const floor = capacityFloor(report.desired.capacities, report.applied?.capacities)
  const valid = action !== 'grow' || capacitiesValid(capacities, floor)
  const title =
    action === 'grow'
      ? 'Grow capacities'
      : action === 'purge'
        ? 'Delete Docker data?'
        : 'Force stop Sandbox?'
  return (
    <Modal
      title={title}
      onCancel={close}
      insists={action !== 'grow'}
      sealed={busy}
      footer={
        <>
          <button type="button" className="btn" disabled={busy} onClick={close}>
            Cancel
          </button>
          <button
            type="submit"
            form="storage-action"
            className={action === 'grow' ? 'btn btn-primary' : 'btn btn-danger'}
            disabled={busy || !valid}
          >
            {action === 'grow'
              ? 'Save capacities'
              : action === 'purge'
                ? 'Delete Docker data'
                : 'Force stop'}
          </button>
        </>
      }
    >
      <form
        id="storage-action"
        onSubmit={(event) => {
          event.preventDefault()
          submit(action === 'grow' ? capacities : undefined)
        }}
        className="grid gap-3"
      >
        {action === 'grow' ? (
          <CapacityFields
            value={capacities}
            minimum={floor}
            applied={report.applied?.capacities}
            onChange={setCapacities}
            disabled={busy}
          />
        ) : (
          <p className="text-xs text-dim">
            {action === 'purge'
              ? 'Stop the whole Sandbox and interrupt all agents and terminals. Permanently delete all Docker volumes, images, containers and caches. Root files and conversations remain. The Sandbox stays stopped.'
              : 'Interrupt all agents and terminals and forcibly stop the whole Sandbox. This records an unclean shutdown; application-consistent data is not guaranteed. Disks remain intact.'}
          </p>
        )}
        {failure ? (
          <p role="alert" className="text-xs text-bad-ink">
            {failure}
          </p>
        ) : null}
      </form>
    </Modal>
  )
}
