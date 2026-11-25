import type { NodeView, Project, ProjectMove } from '../api/types.ts'
import { ago } from '../ui/format.ts'
import { Notice } from '../ui/notice.tsx'
import { type MoveStep, moveNotice } from '../ui/project-moves.ts'

/**
 * The project-scoped notices: a repository GitHub moved, on the Projects
 * screen and on the project's own page. Not dismissable — each stands while
 * the move it is about is still to make, and goes when it is made.
 */
export function ProjectMoveNotices({
  moves,
  nodes,
  moving,
  onMove,
  onRetry,
  projects = [],
}: {
  moves: ProjectMove[]
  nodes: NodeView[]
  /** The moves this screen has asked for and not yet heard back about. */
  moving: string[]
  onMove: (from: string) => void
  onRetry: (from: string) => void
  projects?: Project[]
}) {
  if (moves.length === 0) return null

  return (
    <ul
      aria-label="Notices"
      className="grid gap-px overflow-hidden rounded-lg border border-line bg-line"
    >
      {moves.map((move) => {
        const notice = moveNotice(move, nodes, moving.includes(String(move.projectId)), projects)
        return (
          <li key={move.projectId} data-project-move={move.projectId}>
            <Notice announce={false} severity={notice.severity}>
              <p className="m-0 flex flex-wrap items-baseline gap-x-2">
                <span
                  className={`font-mono text-2xs ${notice.severity === 'error' ? '' : 'text-dim'}`}
                >
                  project · {move.provider}
                </span>
                <span className={notice.severity === 'error' ? '' : 'text-ink'}>
                  {notice.title}
                </span>
                <span className="font-mono text-2xs text-faint">
                  {ago(move.movedAt ?? move.detectedAt)}
                </span>
              </p>
              {notice.detail === undefined ? null : (
                <pre className="m-0 mt-1 font-mono text-2xs whitespace-pre-wrap break-all opacity-80">
                  {notice.detail}
                </pre>
              )}
              {notice.steps.length === 0 ? null : <Steps steps={notice.steps} />}
              {notice.action === undefined ? null : (
                <div className="mt-2 flex gap-2">
                  <button
                    type="button"
                    className="btn"
                    disabled={notice.action === 'moving' || notice.action === 'retrying'}
                    onClick={() =>
                      notice.action === 'retry'
                        ? onRetry(String(move.projectId))
                        : onMove(String(move.projectId))
                    }
                  >
                    {LABELS[notice.action]}
                  </button>
                </div>
              )}
            </Notice>
          </li>
        )
      })}
    </ul>
  )
}

const LABELS = {
  move: 'Move',
  moving: 'Moving…',
  retry: 'Try again',
  retrying: 'Trying again…',
} as const

function Steps({ steps }: { steps: MoveStep[] }) {
  return (
    <ul
      aria-label="Move progress"
      className="m-0 mt-1.5 grid list-none grid-cols-[auto_auto_1fr] items-center gap-x-3 gap-y-0.5
        p-0 font-mono text-2xs"
    >
      {steps.map((step) => (
        <li key={step.who} className="contents" data-move-step={step.state}>
          <span className="flex items-center gap-2 text-ink-2">
            {step.connected === undefined ? null : (
              <span
                aria-hidden="true"
                className={`size-1.5 shrink-0 rounded-full ${step.connected ? 'bg-running' : 'bg-idle'}`}
              />
            )}
            {step.who}
          </span>
          <span className="text-faint">{step.what}</span>
          <span>
            <StepState state={step.state} />
          </span>
        </li>
      ))}
    </ul>
  )
}

function StepState({ state }: { state: MoveStep['state'] }) {
  switch (state) {
    case 'done':
      return <span className="text-running">✓</span>
    case 'offline':
      return <span className="text-waiting-ink">offline</span>
    case 'kept':
      return <span className="text-waiting-ink">credential in url</span>
    default:
      return (
        <span
          role="img"
          aria-label={state === 'running' ? 'in progress' : 'waiting'}
          className="op-segment inline-block w-14 align-middle"
          data-step-state={state === 'running' ? 'running' : undefined}
        />
      )
  }
}
