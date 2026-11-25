import type { ReactNode } from 'react'

import type { GithubState, GitlabState } from '../api/types.ts'
import { Scrolled } from '../ui/scroll-area.tsx'

/**
 * The screen a hub with no nodes shows, which is also the screen a hub shows on
 * the day it is installed.
 *
 * It is a real screen and not a shrug. A hub with nothing enrolled is not
 * broken, it is unfinished, and the difference is worth a paragraph: what a
 * node is, what it does for you, and the one line that starts one. The three
 * steps are in dependency order — the password is already done by the time
 * anybody reads this, because reading it required logging in.
 */

export function FirstRun({
  github,
  gitlab,
  onSettings,
  onNodes,
}: {
  github: GithubState | undefined
  gitlab?: GitlabState
  onSettings: () => void
  onNodes: () => void
}) {
  const connections = [...(github?.connections ?? []), ...(gitlab?.connections ?? [])]
  return (
    <Scrolled
      render={<main />}
      className="flex-1 bg-card"
      content="grid min-h-full place-items-center px-8 py-12"
    >
      <div className="grid max-w-lg justify-items-center gap-5 text-center">
        <span
          className="grid size-15 place-items-center rounded-2xl border border-line-2
          font-mono text-xl text-faint"
        >
          ◇
        </span>

        <div>
          <h2 className="text-lg font-medium">Connect a node</h2>
          <p className="mt-2 text-sm text-ink-3 text-pretty">
            A node is any unix machine — a VM, bare metal, or a container. The daemon runs there,
            holds your topics' terminals, and forwards terminal state on request. Nothing runs here
            but the page you are looking at.
          </p>
        </div>

        <ol className="grid w-full gap-2.5 text-left text-sm">
          <Step done={true} what="Set a password.">
            Done — it is how you got here.
          </Step>
          <Step done={connections.length > 0} what="Connect a Git provider.">
            {connections.length > 0 ? (
              `${connections.length} connections: ${connections.map((connection) => connection.name).join(', ')}`
            ) : (
              <button type="button" className="btn-quiet" onClick={onSettings}>
                Open Settings
              </button>
            )}
          </Step>
          <Step done={false} what="Add a node.">
            Issue an enrollment token and run the daemon on the machine with the token in hand.{' '}
            <button type="button" className="btn-quiet" onClick={onNodes}>
              Manage nodes
            </button>
          </Step>
        </ol>
      </div>
    </Scrolled>
  )
}

/** One step, struck through once it is behind the operator rather than ahead. */
function Step({ done, what, children }: { done: boolean; what: string; children: ReactNode }) {
  return (
    <li className="rounded-xl border border-line bg-surface px-4 py-3">
      <strong className={`font-medium ${done ? 'text-dim line-through' : 'text-ink'}`}>
        {what}
      </strong>{' '}
      <span className="text-xs text-dim">{children}</span>
    </li>
  )
}
