import { type ChildProcess, execFile } from 'node:child_process'
import { once } from 'node:events'
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { connect } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { promisify } from 'node:util'

import { afterAll, beforeAll, expect, test } from 'vitest'
import { PATIENCE } from '../e2e/stop.ts'
import { startNodeController } from '../e2e-browser/node-controller.ts'

// Bounds hangs in ownership/teardown; synchronization below uses process and
// socket events, never a timer. Longer than stop()'s SIGTERM grace period.
const timeout = 10_000
const waiting = 'process.stdin.resume()'

function expectReaped(child: ChildProcess) {
  const { pid } = child
  expect(pid).toBeTypeOf('number')
  if (pid === undefined) throw new Error('The real child must have spawned')
  expect(child.exitCode !== null || child.signalCode !== null).toBe(true)
  expect(() => process.kill(pid, 0)).toThrowError(expect.objectContaining({ code: 'ESRCH' }))
}

test.each(['ENOENT', 'EACCES'] as const)(
  'a real %s spawn rejection does not strand teardown',
  { timeout },
  async (code) => {
    const dir = await mkdtemp(join(tmpdir(), 'distributed-node-controller-'))
    const controller = await startNodeController()
    try {
      const binary = join(dir, 'node')
      if (code === 'EACCES') await writeFile(binary, '#!/bin/sh\nexit 0\n', { mode: 0o644 })
      const rejected = expect(controller.add('failed', binary, [], {})).rejects.toMatchObject({
        code,
      })
      // Begin teardown while the spawn error is still pending, as setup rollback
      // can do. Failed children must never enter the exit-waiting cleanup list.
      const stopped = controller.stop()
      await rejected
      await stopped
    } finally {
      await controller.stop()
      await rm(dir, { recursive: true, force: true })
    }
  },
)

test('teardown drains an admitted spawn before taking its owned-child snapshot', {
  timeout,
}, async () => {
  const controller = await startNodeController()
  try {
    const launching = controller.add('pending', process.execPath, ['-e', waiting], {
      stdio: ['pipe', 'ignore', 'ignore'],
    })
    // spawn's event has not been delivered yet: ownership will be published
    // after stop begins. Draining must include that child in the final snapshot.
    const stopped = controller.stop()
    const child = await launching
    await stopped
    expectReaped(child)
    await expect(controller.add('late', process.execPath, ['-e', waiting], {})).rejects.toThrow(
      'Node controller is stopping',
    )
  } finally {
    await controller.stop()
  }
})

test('teardown rejects a delayed HTTP start on an existing connection', { timeout }, async ({
  onTestFinished,
}) => {
  const controller = await startNodeController()
  onTestFinished(() => controller.stop())
  const target = await controller.add('target', process.execPath, ['-e', waiting], {
    stdio: ['pipe', 'ignore', 'ignore'],
  })
  const held = await controller.add(
    'held',
    process.execPath,
    [
      '-e',
      `
      process.on('SIGTERM', () => process.send('stopping'));
      process.on('message', message => {
        if (message === 'finish') process.exit(0);
      });
      process.send('ready');
    `,
    ],
    { stdio: ['ignore', 'ignore', 'inherit', 'ipc'] },
  )
  const address = new URL(controller.url)
  const socket = connect(Number(address.port), address.hostname)
  const connected = once(socket, 'connect')
  try {
    expect(await once(held, 'message')).toEqual(['ready', undefined])
    const stoppedTarget = await fetch(`${controller.url}/stop?name=target`, { method: 'POST' })
    expect(stoppedTarget.status).toBe(204)
    expectReaped(target)
    await connected
    // Keep the request's headers incomplete until teardown has taken its child
    // snapshot. The same stopped target would otherwise be launchable here.
    socket.write('POST /start?name=target HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n')
    const signalled = once(held, 'message')
    const stopped = controller.stop()
    expect(await signalled).toEqual(['stopping', undefined])
    const answered = (async () => {
      let response = ''
      for await (const chunk of socket) response += String(chunk)
      return response
    })()
    socket.write('Content-Length: 0\r\n\r\n')
    const response = await answered
    expect(response).toMatch(/^HTTP\/1\.1 503 /)
    expect(response).toContain('Node controller is stopping')
    held.send('finish')
    await stopped
    expectReaped(held)
  } finally {
    socket.destroy()
    held.kill('SIGKILL')
    await controller.stop()
  }
})

test('concurrent HTTP starts reserve a stopped node once', { timeout }, async () => {
  const controller = await startNodeController()
  try {
    const original = await controller.add('target', process.execPath, ['-e', waiting], {
      stdio: ['pipe', 'ignore', 'ignore'],
    })
    expect((await fetch(`${controller.url}/stop?name=target`, { method: 'POST' })).status).toBe(204)
    expectReaped(original)
    const responses = await Promise.all([
      fetch(`${controller.url}/start?name=target`, { method: 'POST' }),
      fetch(`${controller.url}/start?name=target`, { method: 'POST' }),
    ])
    expect(responses.map((response) => response.status).sort()).toEqual([204, 500])
    const rejected = responses.find((response) => response.status === 500)
    if (!rejected) throw new Error('One concurrent start must be rejected')
    expect(await rejected.text()).toMatch(/already (pending|running)/)
  } finally {
    await controller.stop()
  }
})

// Compiling the Go fixture is not teardown work, so it gets its own bound
// instead of consuming the test's.
const buildTimeout = 120_000
let fixture = ''

beforeAll(async () => {
  fixture = await mkdtemp(join(tmpdir(), 'distributed-node-fixture-'))
  const source = join(fixture, 'main.go')
  await writeFile(
    source,
    `package main
import ("fmt"; "os"; "os/signal"; "syscall")
func blockedCleanup() { var b [1]byte; os.Stdin.Read(b[:]) }
func main() { if len(os.Args) > 1 { signal.Notify(make(chan os.Signal, 1), syscall.SIGTERM) }; fmt.Fprintln(os.Stderr, "fixture ready"); blockedCleanup() }
`,
  )
  await promisify(execFile)('go', ['build', '-o', join(fixture, 'node'), source])
}, buildTimeout)

afterAll(() => rm(fixture, { recursive: true, force: true }))

// The stuck fixture ignores SIGTERM, so final teardown always waits the whole
// grace period before SIGQUIT; the bound covers that wait plus the usual one.
test('failure diagnostics retain a real Go dump only at final teardown', {
  timeout: PATIENCE + timeout,
}, async () => {
  const dir = await mkdtemp(join(tmpdir(), 'distributed-node-diagnostics-'))
  const controller = await startNodeController()
  try {
    const binary = join(fixture, 'node')
    const child = await controller.add('target', binary, ['stuck'], {
      stdio: ['pipe', 'ignore', 'pipe'],
      env: { ...process.env, GOTRACEBACK: 'all' },
    })
    if (!child.stderr) throw new Error('The fixture requires stderr capture')
    await once(child.stderr, 'data')
    const normal = await controller.add('normal', binary, [], {
      stdio: ['pipe', 'ignore', 'pipe'],
    })
    if (!normal.stderr) throw new Error('The fixture requires stderr capture')
    await once(normal.stderr, 'data')
    const url = new URL('/diagnostics', controller.url)
    url.searchParams.set('name', 'target')
    url.searchParams.set('directory', join(dir, 'artifacts'))
    const response = await fetch(url, { method: 'POST' })
    expect(await response.text()).toBe('')
    expect(response.status).toBe(204)
    const prefix = join(dir, 'artifacts', `node-${child.pid}`)
    expect(await readFile(`${prefix}-processes.txt`, 'utf8')).toContain(`Node: ${child.pid}`)
    const before = await readFile(`${prefix}-stderr.log`, 'utf8')
    expect(before).toContain('fixture ready')
    expect(before).not.toContain('SIGQUIT')
    expect(child.exitCode).toBeNull()
    expect(child.signalCode).toBeNull()
    url.searchParams.set('name', 'normal')
    expect((await fetch(url, { method: 'POST' })).status).toBe(204)
    // A failed lifecycle spec may leave this exact owned node frozen. Final
    // diagnostic shutdown must still terminate it and finish writing its dump.
    expect((await fetch(`${controller.url}/freeze?name=target`, { method: 'POST' })).status).toBe(
      204,
    )
    await controller.stop()
    expectReaped(child)
    expectReaped(normal)
    expect(normal.signalCode).toBe('SIGTERM')
    expect(
      await readFile(join(dir, 'artifacts', `node-${normal.pid}-stderr.log`), 'utf8'),
    ).not.toContain('SIGQUIT')
    const after = await readFile(`${prefix}-stderr.log`, 'utf8')
    expect(after).toContain('SIGQUIT')
    expect(after).toContain('main.blockedCleanup')
    expect(after).toContain('goroutine 1')
  } finally {
    await controller.stop()
    await rm(dir, { recursive: true, force: true })
  }
})
