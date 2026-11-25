import { spawn } from 'node:child_process'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test as base, describe, expect } from 'vitest'

import { build, eventually, startHub } from './hubd.ts'
import { nodeEnvironment } from './node-environment.ts'
import { stop } from './stop.ts'

/**
 * A daemon that came up before its machine was enrolled, enrolled where it
 * stands.
 *
 * This is the ordinary order of operations: the service starts at boot and the
 * operator enrols afterwards, from a token they have just been shown. It is the
 * only order on macOS, where `enroll` cannot drive launchd — it prints the
 * `brew services restart` line and leaves it to the operator, so a credential
 * the running daemon ignores is a node that never appears.
 *
 * Nothing here is stood in for, because there is nothing here that could be:
 * the whole claim is that one process notices a file another process wrote,
 * and both are the built binary. What is asserted is what the operator sees —
 * a node on the hub's own list, connected — with no restart in between.
 */

/**
 * How long the daemon gets to notice an enrollment.
 *
 * Well over its thirty-second retry ceiling, and under the suite's own test
 * timeout — a deadline at or above that one never expires, and the failure
 * reads as "the test timed out" rather than naming what was being waited for.
 */
const NOTICE = 45_000

const test = base
  // biome-ignore lint/correctness/noEmptyPattern: the empty pattern is the declaration
  .extend('dir', { scope: 'file' }, async ({}, { onCleanup }) => {
    const dir = mkdtempSync(join(tmpdir(), 'distributed-enrol-running-'))
    onCleanup(() => rmSync(dir, { recursive: true, force: true }))

    return dir
  })
  .extend('hub', { scope: 'file' }, async ({ dir }, { onCleanup }) => {
    const hub = await startHub({ dir })
    onCleanup(() => hub.stop())

    return hub
  })
  .extend('binary', { scope: 'file' }, async ({ dir }) => {
    const binary = join(dir, 'distributed-node')
    await build('./daemon/cmd/distributed-node', binary)

    return binary
  })

/** Runs a command to completion and gives back what it said. */
function run(binary: string, args: string[], env: NodeJS.ProcessEnv): Promise<string> {
  return new Promise((resolve, reject) => {
    const child = spawn(binary, args, {
      stdio: ['ignore', 'pipe', 'pipe'],
      env,
    })

    let said = ''
    child.stdout?.on('data', (chunk: Buffer) => {
      said += chunk.toString('utf8')
    })
    child.stderr?.on('data', (chunk: Buffer) => {
      said += chunk.toString('utf8')
    })

    child.on('error', reject)
    child.on('exit', (code) =>
      code === 0 ? resolve(said) : reject(new Error(`enroll exited ${code}: ${said}`)),
    )
  })
}

describe('a node enrolled while its daemon is running', () => {
  // Compile and start the hub under the existing hook budget. The test's deadline
  // belongs to the running daemon noticing enrollment, not cold Go compilation.
  test.beforeAll(({ hub, binary }) => {
    void hub
    void binary
  })

  test('connects without being restarted', async ({ dir, hub, binary }) => {
    const machine = mkdtempSync(join(tmpdir(), 'distributed-unenrolled-'))
    const credentials = join(machine, 'credentials.json')

    // No token and no credential: everything this daemon needs to reach the hub
    // arrives after it has already started.
    //
    // Its stdout is captured rather than inherited, because it announces the
    // bearer token its own API expects and there is no reason for that to be in
    // a CI log that outlives the daemon by months.
    const daemon = spawn(
      binary,
      [
        'serve',
        '--addr',
        '127.0.0.1:0',
        '--credentials',
        credentials,
        '--hub',
        `${hub.url.replace('http:', 'ws:')}/enroll`,
        '--name',
        'enrolled-in-place',
        '--project-dir',
        join(machine, 'projects'),
      ],
      { stdio: ['ignore', 'pipe', 'inherit'], env: nodeEnvironment(machine) },
    )

    let announced = ''
    daemon.stdout?.on('data', (chunk: Buffer) => {
      announced += chunk.toString('utf8')
    })

    try {
      // Up, and up before anything else is asserted. A daemon that had failed to
      // start would make "not on the hub" true for the wrong reason, and
      // `exitCode` cannot be that guard: it is null until the process has
      // actually exited, which includes every moment before it has begun.
      await eventually(
        () => (/serving on http:/.test(announced) ? true : undefined),
        'the daemon to bind its API',
      )
      expect(await hub.api.nodes()).toEqual([])

      // The operator enrols the machine from a token they were just shown.
      //
      // `--service user` and `HOME` keep this inside the test's own directory.
      // Without the scope, `enroll` asks the machine which unit is enabled — so
      // on a developer's own machine it would refuse as ambiguous, or pick the
      // system scope and write a test hub's address into the real
      // /etc/distributed/node.env. `--no-restart` stops the restart but not that
      // write. The token travels in the environment rather than on argv, because
      // everything on this machine can read another process's arguments.
      const { token } = await hub.api.issueEnrollmentToken()
      await run(
        binary,
        [
          'enroll',
          '--hub',
          `${hub.url.replace('http:', 'ws:')}/enroll`,
          '--credentials',
          credentials,
          '--service',
          'user',
          '--no-restart',
          '--project-dir',
          join(machine, 'projects'),
        ],
        { ...nodeEnvironment(dir), DISTRIBUTED_ENROLL_TOKEN: token },
      )

      // The daemon was never signalled, never restarted and never told: it read
      // the credential file the command wrote.
      //
      // Named, because `enroll` opens an enrollment socket of its own and hangs
      // up, and the hub holds that connection in its registry for as long as it
      // takes to notice — under the machine's hostname, since the command sends
      // its own description. Waiting for any connected node at all would
      // sometimes catch that one instead.
      const connected = await eventually(
        async () =>
          (await hub.api.nodes()).find(
            (node) => node.connected && node.name === 'enrolled-in-place',
          ),
        'the running daemon to notice it had been enrolled',
        NOTICE,
      )

      // The daemon's own connection, not the one `enroll` made: it is the only
      // thing that could still be connected once that command has exited.
      expect(connected.connected).toBe(true)
      expect(daemon.exitCode).toBeNull()
    } finally {
      await stop(daemon)
      rmSync(machine, { recursive: true, force: true })
    }
  })
})
