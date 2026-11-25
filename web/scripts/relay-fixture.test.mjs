import assert from 'node:assert/strict'
import { execFile } from 'node:child_process'
import { once } from 'node:events'
import { mkdtemp, readdir, rm, stat, writeFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { promisify } from 'node:util'
import { closeRelayFixture } from '../e2e-local/relay-cookie.mjs'

const execute = promisify(execFile)
const fixtureURL = new URL('../e2e-local/relay-cookie.mjs', import.meta.url).href
const childExitDeadline = 15_000

for (const failure of ['missing tool', 'occupied HTTPS port']) {
  test(`initialization rolls back after ${failure}`, async (t) => {
    const parent = await mkdtemp(join(tmpdir(), 'relay-fixture-rollback-'))
    t.after(() => rm(parent, { recursive: true, force: true }))
    const occupied = createServer()
    occupied.listen(0, '127.0.0.1')
    await once(occupied, 'listening')
    t.after(
      () =>
        new Promise((resolve, reject) =>
          occupied.close((error) => (error ? reject(error) : resolve())),
        ),
    )

    const env = {
      ...process.env,
      TMPDIR: parent,
      RELAY_TEST_HTTPS_PORT: String(occupied.address().port),
    }
    const code = failure === 'missing tool' ? 'ENOENT' : 'EADDRINUSE'
    // The real certutil lookup fails; no replacement executable or mocked filesystem.
    if (failure === 'missing tool') env.PATH = ''
    await execute(
      process.execPath,
      [
        '--input-type=module',
        '-e',
        `
      import assert from 'node:assert/strict'
      import { relayFixture } from ${JSON.stringify(fixtureURL)}
      await assert.rejects(relayFixture({ httpsPort: Number(process.env.RELAY_TEST_HTTPS_PORT) }), { code: ${JSON.stringify(code)} })
    `,
      ],
      { env, timeout: childExitDeadline },
    )

    // A leaked HTTP listener keeps the child alive until the deadline, so exit is part of the proof.
    assert.deepEqual(await readdir(parent), [])
  })
}

test('cleanup removes keys and closes other listeners after a server-close error', async (t) => {
  const home = await mkdtemp(join(tmpdir(), 'relay-fixture-cleanup-'))
  const servers = [createServer(), createServer()]
  t.after(() =>
    closeRelayFixture(
      home,
      servers.filter((server) => server.listening),
    ),
  )
  await writeFile(join(home, 'private-key-marker'), 'must be removed', { mode: 0o600 })
  for (const server of servers) {
    server.listen(0, '127.0.0.1')
    await once(server, 'listening')
  }
  await new Promise((resolve, reject) =>
    servers[0].close((error) => (error ? reject(error) : resolve())),
  )
  await assert.rejects(closeRelayFixture(home, servers), (error) => {
    assert.ok(error instanceof AggregateError)
    assert.equal(error.errors.length, 1)
    assert.equal(error.errors[0].code, 'ERR_SERVER_NOT_RUNNING')
    return true
  })
  assert.equal(servers[1].listening, false)
  await assert.rejects(stat(home), { code: 'ENOENT' })
})
