import { Popover } from '@base-ui/react/popover'
import { useRef, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import type { SandboxHealth } from '../api/protocol.ts'
import { StopIcon, WarningIcon } from '../ui/icons.tsx'
import { HeldInDialog } from '../ui/kit.tsx'
import { type Landing, useLanding } from '../ui/landing.ts'
import { OperationSteps } from './operation-progress.tsx'

export function healthLabel(status: string | undefined): string {
  switch (status) {
    case 'healthy':
      return 'Healthy'
    case 'limited':
      return 'Limited'
    case 'critical':
      return 'Critical issue'
    case 'preparing':
      return 'Preparing'
    case 'stopped':
      return 'Stopped'
    default:
      return 'Checking'
  }
}

function HealthIcon({ status }: { status: string | undefined }) {
  if (status === 'critical') return <StopIcon />
  if (status === 'limited') return <WarningIcon />
  return <span className="dot" data-state={status === 'healthy' ? 'healthy' : undefined} />
}

function color(status: string | undefined): string {
  return status === 'critical'
    ? 'text-bad-ink'
    : status === 'limited'
      ? 'text-waiting-ink'
      : status === 'healthy'
        ? 'text-done'
        : 'text-dim'
}

/** The fleet and dashboard share the hub's answer, including unselected topics. */
export function SandboxHealthBadge({
  health,
  onGo,
}: {
  health: SandboxHealth | undefined
  onGo: (key: string) => void
}) {
  const [open, setOpen] = useState(false)
  const handingOff = useRef(false)
  const trigger = useRef<HTMLButtonElement>(null)
  if (!health || health.issues.length === 0) return null
  const label = `Sandbox ${health.status}: ${health.issues.length} ${health.issues.length === 1 ? 'issue' : 'issues'}`
  return (
    <Popover.Root
      open={open}
      onOpenChange={(next) => {
        handingOff.current = false
        setOpen(next)
      }}
    >
      <Popover.Trigger
        ref={trigger}
        aria-label={label}
        className={`grid shrink-0 cursor-pointer grid-flow-col items-center gap-1 rounded border-0 bg-transparent px-0.5 font-mono text-2xs outline-none hover:bg-wash-2 focus-visible:ring-1 focus-visible:ring-accent ${color(health.status)}`}
      >
        <HealthIcon status={health.status} />
        {health.issues.length}
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Positioner sideOffset={4} align="end" className="z-40">
          <Popover.Popup
            finalFocus={() => (handingOff.current ? false : trigger.current)}
            className="grid w-72 max-w-[calc(100vw-2rem)] gap-0.5 rounded-lg border border-line bg-card p-1.5 text-xs shadow-lg outline-none"
          >
            <HeldInDialog />
            <Popover.Title className={`px-1.5 pt-1 pb-0.5 font-medium ${color(health.status)}`}>
              {label}
            </Popover.Title>
            {health.issues.map((issue) => (
              <button
                key={issue.key}
                type="button"
                className="grid w-full cursor-pointer gap-px rounded-md border-0 bg-transparent p-1.5 text-left outline-none hover:bg-wash focus-visible:ring-1 focus-visible:ring-accent"
                onClick={() => {
                  handingOff.current = true
                  setOpen(false)
                  onGo(`health:${issue.key}`)
                }}
              >
                <span
                  className={`font-mono text-2xs ${issue.severity === 'critical' ? 'text-bad-ink' : 'text-waiting-ink'}`}
                >
                  {issue.source}
                </span>
                <span className="text-ink">{issue.message}</span>
              </button>
            ))}
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  )
}

export function SandboxHealthStatus({
  health,
  topicId,
  api,
  onChange,
  landing,
  onLanded,
}: {
  health: SandboxHealth | undefined
  topicId: string
  api: Pick<HubClient, 'retryGuestRelay'>
  onChange: () => Promise<unknown>
  landing: Landing | undefined
  onLanded: () => void
}) {
  const [acting, setActing] = useState(false)
  const [acceptedRevision, setAcceptedRevision] = useState<number>()
  const [failure, setFailure] = useState('')
  const land = useLanding(landing, onLanded)
  const issues = health?.issues ?? []
  const pending =
    acting ||
    health?.relayWorking === true ||
    (acceptedRevision !== undefined && (health === undefined || health.revision < acceptedRevision))
  const relayIssue = issues.some((issue) => issue.key === 'relay')
  const retry = async () => {
    // The operator cannot repeat a retry while its accepted revision is still in flight.
    if (!health?.relayRetryable || pending) return
    setActing(true)
    setFailure('')
    try {
      const accepted = await api.retryGuestRelay(topicId, health.revision)
      setAcceptedRevision(accepted.revision)
      await onChange()
    } catch (error) {
      setFailure((error as Error).message)
    } finally {
      setActing(false)
    }
  }
  const missingLanding =
    landing?.id.startsWith('health:') &&
    !issues.some((issue) => landing.id === `health:${issue.key}`)
  return (
    <div data-sandbox-health={health?.status ?? 'checking'} ref={missingLanding ? land : undefined}>
      <div className="flex flex-wrap items-center justify-between gap-2" data-health-status-row="">
        <div className={`flex items-center gap-2 font-mono text-sm ${color(health?.status)}`}>
          <HealthIcon status={health?.status} />
          <span>{healthLabel(health?.status)}</span>
        </div>
        {relayIssue ? (
          <button
            type="button"
            className="btn"
            disabled={!health?.relayRetryable || pending}
            onClick={() => void retry()}
          >
            Retry relay
          </button>
        ) : null}
      </div>
      {issues.length ? (
        <ul className="mt-3">
          {issues.map((issue) => (
            <li
              key={issue.key}
              data-health-issue={issue.key}
              ref={landing?.id === `health:${issue.key}` ? land : undefined}
              className="border-t border-line py-3 outline-none focus-visible:ring-1 focus-visible:ring-accent"
            >
              <div className="grid gap-1 text-xs">
                <span
                  className={`font-mono text-2xs ${issue.severity === 'critical' ? 'text-bad-ink' : 'text-waiting-ink'}`}
                >
                  {issue.source}
                </span>
                <span className="text-ink-2">{issue.message}</span>
              </div>
            </li>
          ))}
        </ul>
      ) : null}
      {pending ? (
        <div className="mt-3 border-t border-line pt-3">
          <OperationSteps
            label="Relay progress"
            steps={['Relay']}
            preparation={{
              topicId,
              status: 'preparing',
              phase: 'Relay',
              detail: 'Re-arming relay',
              output: '',
              failure: '',
              kind: 'rearm-relay',
            }}
          />
        </div>
      ) : null}
      {failure ? (
        <p role="alert" className="mt-2 text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
    </div>
  )
}
