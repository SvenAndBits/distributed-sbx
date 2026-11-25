import type { ChildProcess } from 'node:child_process'

/**
 * Stop a child process, and wait until it has actually stopped.
 *
 * `kill` only asks. Every one of these tests puts a process's state, its
 * sockets and its checkouts inside a temporary directory that the next cleanup
 * deletes, so a signal that has been sent but not yet acted on is a process
 * writing into a directory being removed underneath it — which is `ENOTEMPTY`
 * from the remove, on a machine slow enough for the two to overlap.
 *
 * SIGKILL is the second ask, for a process that did not act on the first one.
 * Waiting forever for a polite shutdown turns one wedged child into a run that
 * never finishes and says nothing about why.
 */

/** How long a process gets to leave politely before it is killed. */
export const PATIENCE = 5000

export function stop(child: ChildProcess): Promise<void> {
  return stopEscalating(child, 'SIGKILL')
}

/** Dump a failed Go fixture's stacks before normal shutdown can cancel its operation. */
export function dumpAndStop(child: ChildProcess): Promise<void> {
  return stopEscalating(child, 'SIGKILL', 'SIGQUIT')
}

/** Give Go its normal shutdown first; dump a stuck fixture instead of hard-killing it. */
export function stopWithDiagnostics(child: ChildProcess): Promise<void> {
  // Failure fixtures can leave their owned node frozen. Go cannot handle QUIT
  // while stopped, so resume it only at this final shutdown boundary.
  child.kill('SIGCONT')
  return stopEscalating(child, 'SIGQUIT')
}

function stopEscalating(
  child: ChildProcess,
  escalation: NodeJS.Signals,
  signal: NodeJS.Signals = 'SIGTERM',
): Promise<void> {
  return new Promise((resolve) => {
    if (child.exitCode !== null || child.signalCode !== null) {
      resolve()
      return
    }

    const hard = setTimeout(() => child.kill(escalation), PATIENCE)
    child.once('exit', () => {
      clearTimeout(hard)
      resolve()
    })
    child.kill(signal)
  })
}
