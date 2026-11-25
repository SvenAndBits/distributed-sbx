import { type ChildProcess, execFile, spawn } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { promisify } from 'node:util'

import manifest from '../package.json' with { type: 'json' }
import { createClient, type HubClient, memoryTokens } from '../src/api/client.ts'
import { dumpAndStop, stop } from './stop.ts'

/**
 * A real hub, in a real process, for a test to talk to.
 *
 * The hub is a daemon now, so there is nothing to assemble in-process out of
 * its modules — and nothing that should be. What these tests are about is the
 * path a browser's request takes, and half of that path is the daemon's own
 * flag parsing, its store on a real file, and the CORS and bearer-token rules
 * it applies to a caller from somewhere else. A hub built out of its own
 * packages inside the test process would skip all of it.
 *
 * The password is read off the daemon's stdout, because that is where an
 * operator reads it: it is printed once on a first run and never stored in the
 * clear, so there is no other honest way to know it.
 */

const HERE = dirname(fileURLToPath(import.meta.url))
const REPO = join(HERE, '..', '..')

/** How long the hub gets to print its password and answer. */
const READY = 30_000

export interface RunningHub {
  /** Where the API is, as an origin with no trailing slash. */
  url: string
  /** The port out of that, for a caller that has to forward it rather than call it. */
  port: number
  /** What it printed on its first run, as the operator saw it. */
  password: string
  /** A client already logged in with that password, as the app would be. */
  api: HubClient
  /** The bearer token behind that client, for callers that make their own requests. */
  token: string
  stop(): Promise<void>
}

export interface HubOptions {
  /** A run-local CA for an HTTPS external-service fixture, using normal Go TLS verification. */
  sslCertFile?: string
  relayHost?: string
  /**
   * A directory the caller owns and cleans up. The daemon's binary, its data
   * encryption key and, unless `database` is given, its database go there.
   */
  dir: string
  /**
   * A database created beforehand, by a fixture that seeds it before the hub
   * opens it. Left out, a fresh database is created in `dir`.
   */
  database?: HubDatabase
  /** Origins the web app is served from. Nothing else may call the API. */
  origins?: string[]
  /** What the hub tells the app to put in an enrollment command. */
  publicUrl?: string
  /** Where GitHub is, which in a test is a stub on loopback. */
  githubApi?: string
  /**
   * Where GitHub's OAuth endpoints are. A different host from the REST API in
   * life; in a test it is the same stub, because their paths do not overlap and
   * standing up a second server to say one thing is plumbing.
   */
  githubWeb?: string
  /** The OAuth app to authorize. Left out, the hub offers only a pasted token. */
  githubClientId?: string
  /**
   * Where a registry host's API answers, as `host=origin`. A fixture stands the
   * registry on loopback and says so here; left out, the hub asks the real
   * hosts, which is what an installed one does.
   */
  registryOrigins?: string[]
  /** Fleet approval window; omitted keeps the production 90-second default. */
  fleetApprovalLifetime?: string
  /** The host to serve on. */
  host?: string
}

/**
 * What the daemons built here say they are.
 *
 * The same rule `vite.config.ts` uses for the bundle, so a fixture hub and the
 * app in front of it agree the way an installed pair does. Unstamped they do
 * not: a `go build` with no ldflags reports `dev`, and the app would then show
 * its version-mismatch warning through every browser test — a fixture that is
 * in a fault state before a test has asserted anything.
 */
const VERSION = process.env.VERSION || manifest.version

/**
 * Builds a Go command into `into` and resolves when it is there.
 *
 * Built rather than taken from `make build`, because these tests run before the
 * build does and a stale binary would prove something about last week.
 *
 * Without cgo, as everything this project ships is: a Go build that finds a C
 * toolchain links against the libc of the machine it ran on, and one of these
 * binaries is copied onto another machine entirely.
 */
export function build(pkg: string, into: string): Promise<void> {
  return new Promise((resolve, reject) => {
    const go = spawn('go', ['build', '-ldflags', `-X main.version=${VERSION}`, '-o', into, pkg], {
      cwd: REPO,
      stdio: ['ignore', 'inherit', 'inherit'],
      env: { ...process.env, CGO_ENABLED: '0' },
    })
    go.on('error', reject)
    go.on('exit', (code) =>
      code === 0 ? resolve() : reject(new Error(`go build ${pkg} exited ${code}`)),
    )
  })
}

/**
 * Waits for something that is not there yet, and gives up loudly.
 *
 * Shared by everything here that is waiting on another process to reach a
 * state: a poll with a deadline is the only synchronisation available across a
 * process boundary, and it is at least an honest one.
 */
export async function eventually<T>(
  what: () => Promise<T | undefined> | T | undefined,
  whatFor: string,
  within = READY,
): Promise<T> {
  const deadline = Date.now() + within
  for (;;) {
    const value = await what()
    if (value !== undefined) return value
    if (Date.now() > deadline) throw new Error(`gave up waiting for ${whatFor}`)
    await new Promise((resolve) => setTimeout(resolve, 25))
  }
}

/** What starts a hubd verb on a test database: arguments after the verb, and environment. */
export interface HubDatabase {
  args: string[]
  env: Record<string, string>
}

/**
 * Creates a migrated hub database in `dir` with the repository's test database
 * command and returns what starts hubd on it. A second call on the same
 * directory fails.
 */
export async function createHubDatabase(dir: string): Promise<HubDatabase> {
  const { stdout } = await promisify(execFile)(
    'go',
    ['run', './hubd/store/storetest/hubdatabase', dir],
    { cwd: REPO, encoding: 'utf8' },
  )
  return JSON.parse(stdout) as HubDatabase
}

/**
 * The SQLite file of a test database, for tests that write fixture rows the
 * API cannot create with `node:sqlite`. Its callers are the hub database
 * guard's raw-SQLite exceptions until the PostgreSQL switch rewrites them (S9).
 */
export function hubDatabaseSqliteFile(database: HubDatabase): string {
  const flag = database.args.indexOf('--db')
  const file = database.args[flag + 1]
  if (flag < 0 || file === undefined) throw new Error('The test database names no --db file')
  return file
}

/**
 * Builds a hub daemon in `options.dir`, starts it and logs in to it.
 */
export async function startHub(options: HubOptions): Promise<RunningHub> {
  const binary = join(options.dir, 'distributed-hubd')
  await build('./hubd/cmd/distributed-hubd', binary)

  return runHub(binary, options)
}

/**
 * Starts a hub daemon that is already built and logs in to it.
 *
 * The port is always the daemon's to pick — `:0`, and it says which one it
 * took — so nothing here races another process for a number.
 */
export async function runHub(binary: string, options: HubOptions): Promise<RunningHub> {
  // The hub reads its data encryption key from a plaintext file, the way it
  // reads the one systemd unseals from the TPM in life. Write a random one
  // in the hub's directory so the run has an encrypted store and its secret
  // features — linking GitHub, the signing key, the per-repo tokens — actually
  // work; without it every secret write is refused.
  const dekFile = join(options.dir, 'hub.dek')
  writeFileSync(dekFile, randomBytes(32), { mode: 0o600 })
  const database = options.database ?? (await createHubDatabase(options.dir))

  const host = options.host ?? '127.0.0.1'
  const args = ['serve', '--addr', `${host}:0`, ...database.args, '--dek-file', dekFile]
  if (options.origins?.length) args.push('--origins', options.origins.join(','))
  if (options.publicUrl !== undefined) args.push('--public-url', options.publicUrl)
  if (options.relayHost !== undefined) args.push('--relay-host', options.relayHost)
  if (options.githubApi !== undefined) args.push('--github-api', options.githubApi)
  if (options.githubWeb !== undefined) args.push('--github-web', options.githubWeb)
  if (options.githubClientId !== undefined) {
    args.push('--github-client-id', options.githubClientId)
  }
  if (options.fleetApprovalLifetime !== undefined)
    args.push('--fleet-approval-lifetime', options.fleetApprovalLifetime)
  for (const origin of options.registryOrigins ?? []) args.push('--registry-origin', origin)

  const hub = spawn(binary, args, {
    stdio: ['ignore', 'pipe', 'inherit'],
    env: {
      ...process.env,
      ...database.env,
      ...(options.sslCertFile ? { SSL_CERT_FILE: options.sslCertFile } : {}),
    },
  })
  const said = announcement(hub)

  try {
    const { password, port } = await said
    const url = `http://${host}:${port}`

    // A token in memory, not in a `localStorage` that does not exist here. The
    // store is held rather than left to the client so that callers making their
    // own requests can present the same credential the client is using.
    const tokens = memoryTokens()
    const api = createClient(url, { tokens })
    await eventually(
      () =>
        api
          .authState()
          .then(() => true)
          .catch(() => undefined),
      'the hub to answer',
    )
    await api.logIn(password)

    const token = tokens.read()
    if (token === undefined) throw new Error('logging in left no token behind')

    return { url, port, password, api, token, stop: () => stop(hub) }
  } catch (error) {
    try {
      // A startup timeout needs stacks before SIGTERM cancels the operation
      // that blocked readiness. Join the diagnostic exit using normal cleanup.
      await (error instanceof AnnouncementTimeout ? dumpAndStop(hub) : stop(hub))
    } catch (cleanupError) {
      throw new AggregateError([error, cleanupError], 'Hub startup and cleanup failed', {
        cause: error,
      })
    }
    throw error
  }
}

class AnnouncementTimeout extends Error {}

/**
 * The password and the port, out of what the daemon says on the way up.
 *
 * Both are printed before it serves anything, so waiting for them is also
 * waiting for the hub to be worth asking.
 */
function announcement(hub: ChildProcess): Promise<{ password: string; port: number }> {
  return new Promise((resolve, reject) => {
    let seen = ''
    const timer = setTimeout(
      () => reject(new AnnouncementTimeout('the hub said nothing in time')),
      READY,
    )

    hub.stdout?.on('data', (chunk: Buffer) => {
      seen += chunk.toString('utf8')
      const password = /shown once:\s+(\S+)/.exec(seen)?.[1]
      const port = /serving on http:\/\/[^\s:]+:(\d+)/.exec(seen)?.[1]
      if (password === undefined || port === undefined) return

      clearTimeout(timer)
      resolve({ password, port: Number(port) })
    })

    hub.once('exit', (code) => {
      clearTimeout(timer)
      reject(new Error(`the hub stopped before it was ready (exit ${code})`))
    })
  })
}
