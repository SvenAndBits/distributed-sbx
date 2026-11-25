import { ApiError } from '../api/client.ts'
import {
  isTerminalTrouble,
  type TerminalProcess,
  type TerminalTroubleKind,
} from '../api/protocol.ts'

/**
 * Closing a terminal, when it did not simply happen.
 *
 * The node answers a close it will not do, or could not finish, with a document
 * rather than a sentence — which of the three it is, and the processes it is
 * about. This is the reading of that document, kept away from the dialog that
 * draws it because the reading is the part worth testing: what the app does
 * next differs for each kind, and two of them arrive with the same status.
 */

/**
 * What a close ran into.
 *
 * `unknown` is the fourth kind and is not the node's: it is anything else that
 * came back — a node that has gone away mid-close, a proxy answering for it, a
 * failure with no document at all. It is here so the dialog has something to
 * say in front of an operator who is owed an answer either way.
 */
export interface CloseTrouble {
  kind: TerminalTroubleKind | 'unknown'
  /** What went wrong, in the node's own words where it gave any. */
  message: string
  /** What would have been killed, or what survived. Empty for the other kinds. */
  processes: TerminalProcess[]
}

/** Whether this is the guard rather than a failure: nothing was signalled. */
export const isGuard = (trouble: CloseTrouble): boolean => trouble.kind === 'busy'

/**
 * Whether trying the same close again is worth offering.
 *
 * Only for the kind where nothing happened. A kill that ran and left survivors
 * has already taken the shell with it, so there is no terminal left to close
 * and a button offering to try would be a button that 404s; and an `unknown`
 * failure is one this app cannot say anything about, including whether
 * repeating it is safe.
 */
export const isRetryable = (trouble: CloseTrouble): boolean => trouble.kind === 'unsignalled'

/**
 * What came back from a close that did not happen.
 *
 * Anything the node described is taken at its word. Anything else becomes
 * `unknown` with whatever message there was, because a dialog that stayed open
 * saying nothing would be worse than the silence it replaced.
 */
export function troubleOf(error: unknown): CloseTrouble {
  const message = error instanceof Error ? error.message : 'the close did not finish'

  if (error instanceof ApiError && isTerminalTrouble(error.detail)) {
    return {
      kind: error.detail.kind,
      message: error.detail.error,
      processes: error.detail.processes,
    }
  }

  return { kind: 'unknown', message, processes: [] }
}

/** One process, and where it sits in the tree the app draws. */
export interface TreeRow {
  process: TerminalProcess
  /** How far in it is drawn: a direct child of the shell is at nought. */
  depth: number
  /** Whether it is the last of its parent's children, which is the glyph. */
  last: boolean
}

/**
 * The processes under a shell, ordered and indented as a tree.
 *
 * The node sends a flat list in which every entry names its parent, and the
 * shell that was at the root of it is not in the list — it is what is being
 * closed rather than what the operator is being warned about. So the roots here
 * are whatever names a parent nobody in the list is: the shell's own children
 * in the ordinary case, and the strays whose parent has exited since in the
 * case where a tree changed shape while it was being read.
 */
export function treeRows(processes: TerminalProcess[]): TreeRow[] {
  const listed = new Set(processes.map((one) => one.pid))
  const children = new Map<number, TerminalProcess[]>()
  const roots: TerminalProcess[] = []

  for (const one of processes) {
    if (!listed.has(one.ppid)) {
      roots.push(one)
      continue
    }

    const under = children.get(one.ppid)
    if (under === undefined) children.set(one.ppid, [one])
    else under.push(one)
  }

  const rows: TreeRow[] = []
  /** The pids already drawn — see the walk below, and what follows it. */
  const drawn = new Set<number>()

  const walk = (of: TerminalProcess[], depth: number): void => {
    of.forEach((one, at) => {
      if (drawn.has(one.pid)) return
      drawn.add(one.pid)

      rows.push({ process: one, depth, last: at === of.length - 1 })
      walk(children.get(one.pid) ?? [], depth + 1)
    })
  }
  walk(roots, 0)

  // Whatever the walk could not reach from a root, drawn flat. This list is
  // another machine's account of its own process table: the daemon refuses a
  // parent chain that comes back on itself before sending one, and if a browser
  // is handed one anyway then a process drawn in the wrong place is a far better
  // answer than a process missing from a warning about what is about to die —
  // or than a walk that never returns.
  const stray = processes.filter((one) => !drawn.has(one.pid))
  walk(stray, 0)

  return rows
}

/** The pids of these processes, one per line, for an operator to paste. */
export const pidList = (processes: TerminalProcess[]): string =>
  processes.map((one) => String(one.pid)).join('\n')
