import { spawn } from 'node:child_process'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test as base, describe, expect } from 'vitest'

import { build, eventually, startHub } from './hubd.ts'
import { nodeEnvironment } from './node-environment.ts'
import { stop } from './stop.ts'

/**
 * Two daemons at once, which is the only way "multi-node" is tested rather than
 * assumed. Both are the built binary, both enrol the way a container does, and
 * both are driven through the one hub a browser would talk to.
 *
 * What can only go wrong with two: topics crossing between machines, the
 * aggregate view that exists to save the operator from opening each node in
 * turn, and forgetting one node without disturbing the other.
 */

interface Node {
  id: string
  dir: string
  halt: () => Promise<void>
}

const test = base
  // biome-ignore lint/correctness/noEmptyPattern: the empty pattern is the declaration
  .extend('dir', { scope: 'file' }, async ({}, { onCleanup }) => {
    const dir = mkdtempSync(join(tmpdir(), 'distributed-two-nodes-'))
    onCleanup(() => rmSync(dir, { recursive: true, force: true }))

    return dir
  })
  .extend('hub', { scope: 'file' }, async ({ dir }, { onCleanup }) => {
    const hub = await startHub({ dir })
    onCleanup(() => hub.stop())

    return hub
  })
  /**
   * Both nodes, built once and started together. Each gets its own credential file
   * and its own directory, because two daemons sharing either would be one daemon
   * wearing two names.
   */
  .extend('nodes', { scope: 'file' }, async ({ dir, hub }, { onCleanup }) => {
    const binary = join(dir, 'distributed-node')
    await build('./daemon/cmd/distributed-node', binary)
    await build('./fleet/cmd/distributed-fleet', join(dir, 'distributed-fleet'))

    const start = async (name: string): Promise<Node> => {
      const made = mkdtempSync(join(tmpdir(), `distributed-${name}-`))

      const { token } = await hub.api.issueEnrollmentToken()
      const daemon = spawn(
        binary,
        [
          'serve',
          '--addr',
          '127.0.0.1:0',
          '--credentials',
          join(made, 'credentials.json'),
          '--hub',
          `${hub.url.replace('http:', 'ws:')}/enroll`,
          '--enroll-token',
          token,
          '--name',
          name,
          '--project-dir',
          join(made, 'projects'),
        ],
        {
          stdio: ['ignore', 'inherit', 'inherit'],
          env: { ...nodeEnvironment(made), PATH: `${made}:${process.env.PATH ?? ''}` },
        },
      )
      const halt = () => stop(daemon)

      // Asked through the hub's own API, which is the only place a browser
      // could learn it either.
      const connected = await eventually(
        async () => (await hub.api.nodes()).find((node) => node.name === name && node.connected),
        `${name} to enroll`,
      )

      return { id: connected.id, dir: made, halt }
    }

    const first = await start('first-machine')
    const second = await start('second-machine')

    // One cleanup for both, because a fixture gets one: each daemon is stopped
    // before its directory goes, or it would write into a directory that is
    // being deleted underneath it.
    onCleanup(async () => {
      for (const node of [first, second]) {
        await node.halt()
        rmSync(node.dir, { recursive: true, force: true })
      }
    })

    return { first, second }
  })

describe('two nodes on one hub', () => {
  // File fixtures are lazy: initialize the fleet under the existing hook budget,
  // so cold Go compilation does not consume the first test's assertion deadline.
  test.beforeAll(({ nodes }) => {
    void nodes
  })

  test('both enrol, each with its own identity', async ({ hub, nodes }) => {
    const listed = await hub.api.nodes()

    expect(nodes.first.id).not.toBe(nodes.second.id)
    expect(
      listed
        .filter((node) => node.connected)
        .map((node) => node.name)
        .sort(),
    ).toEqual(['first-machine', 'second-machine'])
  })

  // Last on purpose: it takes one of the two nodes away, and the tests above
  // need both. The fixtures are file-scoped, so this is the end of the file
  // rather than a hidden dependency between tests.
  test('forgetting one node leaves the other alone', async ({ hub, nodes }) => {
    await hub.api.forgetNode(nodes.second.id)

    const listed = await hub.api.nodes()
    expect(listed.map((node) => node.id)).toEqual([nodes.first.id])

    // The tunnel went with the record, so the node is not merely hidden.
    expect((await hub.api.probeNode(nodes.second.id)).ok).toBe(false)
    // And the one that was kept is untouched.
    expect((await hub.api.probeNode(nodes.first.id)).ok).toBe(true)
  })
})
