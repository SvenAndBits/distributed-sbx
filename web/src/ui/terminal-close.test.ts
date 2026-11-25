import { describe, expect, it } from 'vitest'

import { ApiError } from '../api/client.ts'
import type { TerminalProcess } from '../api/protocol.ts'
import { isGuard, isRetryable, pidList, treeRows, troubleOf } from './terminal-close.ts'

/**
 * Reading what a node said about a close it would not do, and laying the
 * processes out as the tree they are.
 *
 * Both halves are why the dialog can say anything useful: a count is not a
 * decision an operator can make, and the same status carries two failures that
 * ask them for different things.
 */

const one = (pid: number, ppid: number, command: string): TerminalProcess => ({
  pid,
  ppid,
  command,
})

describe('what came back from a close', () => {
  it('reads the guard, with what would have been killed', () => {
    const trouble = troubleOf(
      new ApiError(409, '2 process(es) are running in this terminal', {
        error: '2 process(es) are running in this terminal',
        kind: 'busy',
        processes: [one(41388, 41302, 'pnpm dev'), one(41470, 41302, 'ssh deploy@hub-1')],
      }),
    )

    expect(trouble.kind).toBe('busy')
    expect(trouble.processes.map((p) => p.command)).toEqual(['pnpm dev', 'ssh deploy@hub-1'])
    expect(isGuard(trouble)).toBe(true)
    // Nothing was signalled, so there is nothing to retry — the close has not
    // been attempted yet.
    expect(isRetryable(trouble)).toBe(false)
  })

  it('tells a kill that never ran from one that left survivors', () => {
    const unsignalled = troubleOf(
      new ApiError(500, 'nothing was signalled', {
        error: 'the process tree could not be read; nothing was signalled',
        kind: 'unsignalled',
        processes: [],
      }),
    )
    const survivors = troubleOf(
      new ApiError(500, 'survived', {
        error: '1 process(es) survived the kill: 41390',
        kind: 'survivors',
        processes: [one(41390, 1, 'node vite')],
      }),
    )

    // The difference the two exist for: one is a tree still running normally
    // and worth asking again about, the other is a shell already gone with
    // orphans left over and nothing left to close.
    expect(isRetryable(unsignalled)).toBe(true)
    expect(isRetryable(survivors)).toBe(false)
    expect(isGuard(unsignalled)).toBe(false)
    expect(isGuard(survivors)).toBe(false)
    expect(survivors.processes).toHaveLength(1)
  })

  it('still has something to say about a failure the node did not describe', () => {
    const trouble = troubleOf(new ApiError(502, 'the node is not reachable'))

    expect(trouble.kind).toBe('unknown')
    expect(trouble.message).toBe('the node is not reachable')
    expect(trouble.processes).toEqual([])
    // Nothing is known about what happened, including whether asking again is
    // safe, so neither button is offered.
    expect(isGuard(trouble)).toBe(false)
    expect(isRetryable(trouble)).toBe(false)
  })

  it('does not read a body that is not one of these', () => {
    const trouble = troubleOf(new ApiError(500, 'something else', { error: 'something else' }))

    expect(trouble.kind).toBe('unknown')
  })
})

describe('the tree the dialog draws', () => {
  it('nests each process under the one it descends from', () => {
    // The shell is 41302 and is not in the list: it is what is being closed,
    // not what the warning is about. So `pnpm dev` and `ssh` are the roots
    // here, and vite hangs off pnpm.
    const rows = treeRows([
      one(41388, 41302, 'pnpm dev'),
      one(41470, 41302, 'ssh deploy@hub-1'),
      one(41390, 41388, 'node .../vite'),
    ])

    expect(rows.map((row) => [row.process.pid, row.depth, row.last])).toEqual([
      [41388, 0, false],
      // Drawn under its parent rather than in the order it arrived, which is
      // the whole difference between a tree and a list.
      [41390, 1, true],
      [41470, 0, true],
    ])
  })

  it('draws a process whose parent has exited since as a root of its own', () => {
    const rows = treeRows([one(41390, 41388, 'node .../vite')])

    expect(rows).toHaveLength(1)
    expect(rows[0]?.depth).toBe(0)
  })

  it('draws every process once when a parent chain comes back on itself', () => {
    // Another machine's account of its own process table. The daemon refuses a
    // cycle before it sends one, so this is about what the browser does with a
    // list it cannot check — which must be to draw something, not to hang.
    const rows = treeRows([one(2, 3, 'one'), one(3, 2, 'two')])

    expect(rows.map((row) => row.process.pid).sort()).toEqual([2, 3])
  })

  it('lists the pids for pasting, one per line', () => {
    expect(pidList([one(41390, 1, 'node'), one(41470, 1, 'ssh')])).toBe('41390\n41470')
  })
})
