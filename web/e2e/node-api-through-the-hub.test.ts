import { execFileSync, spawn } from 'node:child_process'
import { chmodSync, existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test as base, describe, expect } from 'vitest'

import type { NodeView, SandboxProbe } from '../src/api/types.ts'
import { build, eventually, startHub } from './hubd.ts'
import { nodeEnvironment } from './node-environment.ts'
import { stop } from './stop.ts'

/**
 * The whole path a browser's request takes: hub API → tunnel → node daemon.
 *
 * Nothing here is stood in for. The daemon is the built binary, enrolled the
 * way a container enrols; the hub is the real store, endpoint and proxy. This
 * is the acceptance criterion "curl through the tunnel reaches the daemon's REST
 * API", written down so it stays true.
 */

/**
 * checkoutCommand writes the `gh` the node will fetch a repository with. A real
 * one clones; this one creates a Git checkout with a committed note, so the
 * node's file request can report a real HEAD even without sandbox.yaml.
 */
function checkoutCommand(dir: string): void {
  const gh = join(dir, 'gh')
  writeFileSync(
    gh,
    [
      '#!/bin/sh',
      'set -e',
      // The node appends the repository and the directory to whatever the
      // command is, so the subcommand words in front of them are dropped.
      'while [ $# -gt 2 ]; do shift; done',
      'git init --quiet "$2"',
      'git -C "$2" remote add origin "https://github.com/$1.git"',
      'printf \'%s\' "$1" > "$2/cloned-from"',
      'git -C "$2" add cloned-from',
      'git -C "$2" -c user.name=Fixture -c user.email=fixture@example.com commit --quiet -m cloned',
      '',
    ].join('\n'),
  )
  chmodSync(gh, 0o755)
}

/**
 * One hub and one node for the file, each fixture undoing what it did. A test
 * asks for what it needs by name, and gets nothing it did not ask for.
 */
const test = base
  // Vitest reads the destructuring pattern to know what a fixture depends on,
  // so this one has to say out loud that it depends on nothing.
  // biome-ignore lint/correctness/noEmptyPattern: the empty pattern is the declaration
  .extend('dir', { scope: 'file' }, async ({}, { onCleanup }) => {
    const dir = mkdtempSync(join(tmpdir(), 'distributed-hub-api-'))
    onCleanup(() => rmSync(dir, { recursive: true, force: true }))

    checkoutCommand(dir)

    return dir
  })
  // biome-ignore lint/correctness/noEmptyPattern: this fixture has no dependencies.
  .extend('github', { scope: 'file' }, async ({}, { onCleanup }) => {
    const repository = {
      id: 901,
      name: 'payments-api',
      full_name: 'acme/payments-api',
      owner: { login: 'acme' },
      description: 'Proxy checkout fixture',
      default_branch: 'main',
      private: false,
      pushed_at: '2026-10-19T10:00:00Z',
      html_url: 'https://github.com/acme/payments-api',
      clone_url: 'https://github.com/acme/payments-api.git',
      ssh_url: 'git@github.com:acme/payments-api.git',
    }
    const unexpected: string[] = []
    const server = createServer((request, response) => {
      const path = new URL(request.url ?? '', 'http://fixture').pathname
      response.setHeader('content-type', 'application/json')
      if (request.headers.authorization !== 'Bearer fixture-account-token') {
        unexpected.push(`${request.method} ${path}: missing account credential`)
        response.writeHead(401).end(JSON.stringify({ message: 'Account credential required' }))
        return
      }
      if (path === '/user') {
        response.end(JSON.stringify({ id: 51, login: 'fixture-operator' }))
      } else if (path === '/user/repos') {
        response.end(JSON.stringify([repository]))
      } else if (path === '/repositories/901' || path === '/repos/acme/payments-api') {
        response.end(JSON.stringify(repository))
      } else {
        unexpected.push(`${request.method} ${path}`)
        response.writeHead(404).end(JSON.stringify({ message: 'Unknown fixture endpoint' }))
      }
    })
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
    onCleanup(async () => {
      await new Promise<void>((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
      expect(unexpected, 'GitHub metadata fixture requests').toEqual([])
    })
    const address = server.address()
    if (!address || typeof address === 'string')
      throw new Error('GitHub metadata fixture has no loopback address')
    return `http://127.0.0.1:${address.port}`
  })
  /** hub is what a browser would address, with the client a browser would use. */
  .extend('hub', { scope: 'file' }, async ({ dir, github }, { onCleanup }) => {
    const hub = await startHub({ dir, githubApi: github })
    onCleanup(() => hub.stop())

    return hub
  })
  .extend('projectId', { scope: 'file' }, async ({ hub }) => {
    const account = await hub.api.linkGithub('fixture-account-token', 'Proxy fixture')
    expect(account.linked).toBe(true)
    const catalog = await hub.api.repositories()
    expect(catalog.state).toBe('ready')
    expect(catalog.errors).toEqual([])
    expect(catalog.repositories).toHaveLength(1)
    const repository = catalog.repositories[0]
    if (!repository) throw new Error('GitHub metadata fixture did not produce a saved project')
    expect(repository).toMatchObject({
      provider: 'github',
      instance: 'https://github.com',
      namespace: 'acme/payments-api',
      upstreamId: 901,
      defaultBranch: 'main',
      webUrl: 'https://github.com/acme/payments-api',
    })
    expect(repository.source).not.toBeNull()
    expect(repository.projectId).toBeGreaterThan(0)
    expect(repository.projectId).not.toBe(repository.upstreamId)
    return repository.projectId
  })
  /** id is the node's hub-issued identity, which is how the API names it. */
  .extend('id', { scope: 'file' }, async ({ dir, hub }, { onCleanup }) => {
    const binary = join(dir, 'distributed-node')
    await build('./daemon/cmd/distributed-node', binary)
    await build('./fleet/cmd/distributed-fleet', join(dir, 'distributed-fleet'))

    const { token } = await hub.api.issueEnrollmentToken()
    const daemon = spawn(
      binary,
      [
        'serve',
        '--addr',
        '127.0.0.1:0',
        '--credentials',
        join(dir, 'credentials.json'),
        '--hub',
        `${hub.url.replace('http:', 'ws:')}/enroll`,
        '--enroll-token',
        token,
        '--name',
        'the-node-under-test',
        '--project-dir',
        join(dir, 'projects'),
        // Named absolutely, so the checkout command does not depend on PATH.
        '--checkout',
        `${join(dir, 'gh')} repo clone`,
      ],
      {
        stdio: ['ignore', 'inherit', 'inherit'],
        // A PATH this test decides, rather than the one whoever is running it
        // happens to have.
        env: { ...nodeEnvironment(dir), PATH: `${dir}:/usr/bin:/bin` },
      },
    )
    onCleanup(() => stop(daemon))

    // Asked through the hub's API, which is where a browser would learn it too.
    const enrolled = await eventually(
      async () => (await hub.api.nodes()).find((node) => node.connected),
      'the daemon to enroll',
    )

    return enrolled.id
  })

describe('a node driven through the hub', () => {
  // File fixtures are lazy: initialize the fleet under the existing hook budget,
  // so cold Go compilation does not consume the first test's assertion deadline.
  test.beforeAll(({ id }) => {
    void id
  })

  test('appears in the hub as connected', async ({ dir, hub, id }) => {
    const answer = await fetch(`${hub.url}/api/nodes`, {
      headers: { authorization: `Bearer ${hub.token}` },
    })
    const nodes = (await answer.json()) as NodeView[]

    expect(nodes).toHaveLength(1)
    expect(nodes[0]).toMatchObject({
      id,
      name: 'the-node-under-test',
      connected: true,
      projectDir: join(dir, 'projects'),
      canCheckout: true,
    })
  })

  test('probes for a sandbox through the proxy, cloning the checkout on the way', async ({
    dir,
    hub,
    id,
    projectId,
  }) => {
    // The POST-through-the-proxy proof, and the product's own way a project
    // lands on a node: the probe ensures the checkout — cloned when absent —
    // before it answers.
    const probe = async () => {
      const answer = await fetch(`${hub.url}/api/nodes/${id}/sandbox-probes`, {
        method: 'POST',
        headers: { 'content-type': 'application/json', authorization: `Bearer ${hub.token}` },
        body: JSON.stringify({ projectId, clone: true }),
      })

      expect(answer.status).toBe(200)

      return (await answer.json()) as SandboxProbe
    }

    const first = await probe()

    // A plain project on a node without sandbox support: the honest answer is
    // host, and the checkout it read is where the node put the clone.
    expect(first).toEqual({
      capable: false,
      eligible: false,
      dir: join(dir, 'projects', 'github.com', 'acme', 'payments-api'),
      // Without sandbox support the node has not discovered registry requirements.
      integrations: { profiles: null, registries: null, secrets: null },
      registryHosts: null,
      registryDiscovery: null,
    })
    // The node ran the command it was given, on the machine the project is on.
    expect(
      readFileSync(
        join(dir, 'projects', 'github.com', 'acme', 'payments-api', 'cloned-from'),
        'utf8',
      ),
    ).toBe('acme/payments-api')
    const checkout = join(dir, 'projects', 'github.com', 'acme', 'payments-api')
    expect(
      execFileSync('git', ['-C', checkout, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim(),
    ).toMatch(/^[0-9a-f]{40}$/)
    expect(existsSync(join(checkout, '.distributed', 'sandbox.yaml'))).toBe(false)

    // Probed again on every dialog opening, and after the first it is a stat:
    // the same directory, and the same answer.
    expect(await probe()).toEqual(first)
  })

  test('probes a hub-only sandbox config with a real checkout and no repository file', async ({
    dir,
    hub,
    id,
    projectId,
  }) => {
    const headers = { authorization: `Bearer ${hub.token}`, 'content-type': 'application/json' }
    const favorite = await fetch(`${hub.url}/api/project-favorites/${projectId}`, {
      method: 'PUT',
      headers,
    })
    expect(favorite.status).toBe(200)
    const configured = await fetch(`${hub.url}/api/project-config/${projectId}`, {
      method: 'PUT',
      headers,
      body: JSON.stringify({
        yaml: 'network:\n  allow: [api.example.com]\n',
        generation: 0,
        dockerfile: '',
        dockerfileEnabled: false,
      }),
    })
    expect(configured.status).toBe(200)

    const response = await fetch(`${hub.url}/api/nodes/${id}/sandbox-probes`, {
      method: 'POST',
      headers,
      body: JSON.stringify({ projectId, clone: true }),
    })
    expect(response.status).toBe(200)
    expect(await response.json()).toMatchObject({
      eligible: true,
      capable: false,
      dir: join(dir, 'projects', 'github.com', 'acme', 'payments-api'),
    })
    expect(
      existsSync(
        join(dir, 'projects', 'github.com', 'acme', 'payments-api', '.distributed', 'sandbox.yaml'),
      ),
    ).toBe(false)
  })

  test('is reachable by nobody who has not logged in', async ({ hub, id }) => {
    // The same request as the ones above, from a browser holding no token. The
    // node behind it is real, connected and entirely out of reach. The probe
    // aims at a route that exists — the overview every logged-in screen reads
    // — so the 401 is the guard's answer, not a dead path's.
    const listed = await fetch(`${hub.url}/api/overview`)
    // And the socket without the ticket that is the only way onto it.
    const attached = new WebSocket(
      `${hub.url.replace('http:', 'ws:')}/attach/${id}/terminals/trm_anything`,
    )

    expect(listed.status).toBe(401)
    await expect(
      new Promise((_, reject) => {
        attached.onerror = () => reject(new Error('refused'))
        attached.onopen = () => reject(new Error('the socket opened'))
      }),
    ).rejects.toThrow('refused')
  })

  // The tunnel's local port used to be checked here, by asking it for a topic
  // without a credential. There is no longer anywhere to learn that port from:
  // the hub keeps it in the registry and hands it to nothing that reaches a
  // browser, which is a stronger version of the same property than the test
  // was. What the port answers without a token is `daemon/httpapi`'s
  // TestEveryRouteNeedsTheToken, route by route.
})
