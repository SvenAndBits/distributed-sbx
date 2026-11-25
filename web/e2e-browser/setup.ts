import { execFileSync, spawn } from 'node:child_process'
import { createHash, X509Certificate } from 'node:crypto'
import {
  chmodSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs'
import { createServer, type Server } from 'node:http'
import { createServer as createHttpsServer } from 'node:https'
import { connect, type Socket } from 'node:net'
import { tmpdir } from 'node:os'
import { dirname, extname, join, normalize } from 'node:path'
import { createServer as createTlsServer } from 'node:tls'
import { fileURLToPath } from 'node:url'

import { eventually, type RunningHub, runHub } from '../e2e/hubd.ts'
import { nodeEnvironment } from '../e2e/node-environment.ts'
import { gitlabSource } from './gitlab-source.ts'
import { startNodeController } from './node-controller.ts'

/**
 * Everything the browser needs to have something to look at: the app as it is
 * actually shipped, the daemon it talks to, and a node enrolled with that.
 *
 * The two are separate processes on separate origins, because that is what they
 * are. The app is the bundle out of `web/dist`, served by a static file server
 * in this process, so every test says which hub it uses. The hub is the shipped
 * `distributed-hubd` binary with the app's origin in its `--origins` allowlist.
 * Everything the browser does therefore crosses an origin, which is the arrangement
 * an operator gets and the one CORS and bearer tokens exist for. A fixture that
 * served both from one port would test a product nobody ships.
 *
 * The harness is a shell shim, the same one the other end-to-end tests use.
 * Real Claude Code lives in the VM suite; what a browser adds is the page, and
 * the page cannot tell one program at the end of a PTY from another.
 *
 * Both are addressed as `localhost` rather than `127.0.0.1`. Nothing forces it
 * any more — passkeys did, and they are gone — but a name is what an operator
 * types and what a certificate is issued for, so it is the closer fixture.
 *
 * By default both are reached over https, through a certificate this run mints
 * for itself. Worker tests use both plain localhost listeners instead: Chromium
 * trusts that worker origin and accepts Secure cookies there. Keeping both on
 * the same scheme preserves the hub's SameSite cookie authentication.
 */

const HERE = dirname(fileURLToPath(import.meta.url))
const WEB = join(HERE, '..')

/** The bundle `make build` produced, which is what the browser is pointed at. */
const BUNDLE = join(WEB, 'dist')

/**
 * The daemons `make e2e-browser` builds first, stamped with the same version
 * as the bundle; a run started by hand gets whatever `bin/` holds. The node
 * resolves its helpers and the plugin bundle beside itself, which is where the
 * release tarball puts them too.
 */
const BIN = join(WEB, '..', 'bin')
const NODE_BINARY = join(BIN, 'distributed-node')
const HUB_BINARY = join(BIN, 'distributed-hubd')

/** How long a node gets to enrol. */
const READY_TIMEOUT = 60_000

/** Content types of the files a Vite build writes into `web/dist`. */
const CONTENT_TYPES: Record<string, string> = {
  '.css': 'text/css; charset=utf-8',
  '.html': 'text/html; charset=utf-8',
  '.ico': 'image/x-icon',
  '.js': 'text/javascript; charset=utf-8',
  '.json': 'application/json',
  '.mjs': 'text/javascript; charset=utf-8',
  '.png': 'image/png',
  '.svg': 'image/svg+xml',
  '.txt': 'text/plain; charset=utf-8',
  '.wasm': 'application/wasm',
  '.webmanifest': 'application/manifest+json',
  '.woff2': 'font/woff2',
}

export interface Fixture {
  /** Public-key pin for this fleet's ephemeral TLS certificate. */
  certificateSpki: string
  /** HTTPS GitLab fixture origin; deployment paths distinguish instances. */
  gitlab: string
  /** Where the app is, which is what the browser opens. */
  app: string
  /** Trustworthy HTTP origins for tests requiring a real service worker. */
  loopbackApp: string
  loopbackHub: string
  /** Where the daemon is, which is what the app calls. */
  hub: string
  /** A bearer token for it, for the tests that make their own requests. */
  token: string
  /** The directory topics start in, which the browser has to type. */
  cwd: string
  /** Where projects are checked out on the node, which the dialog fills in. */
  projectDir: string
  /** Instance folder containing the GitHub fixture's owner namespaces. */
  githubProjectDir: string
  /** The password this hub printed on its first run, as the operator saw it. */
  password: string
  /** The suite-owned listener that controls real node processes across test workers. */
  nodeControl: string
  /** The path that is a file where a project directory should be, for the row that says so. */
  nowhere: string
}

/**
 * dirOf is the directory a program is actually in, asked of the shell rather
 * than guessed.
 *
 * Used to build a node's PATH from the few things it genuinely needs, so that
 * what it reports about itself is a fact about the fixture rather than about
 * the machine the suite is running on.
 */
export async function dirOf(program: string): Promise<string> {
  const found = await new Promise<string>((resolve, reject) => {
    const child = spawn('sh', ['-c', `command -v ${program}`], {
      stdio: ['ignore', 'pipe', 'ignore'],
    })
    let out = ''
    child.stdout.on('data', (chunk: Buffer) => {
      out += chunk.toString()
    })
    child.on('error', reject)
    // Process exit can precede stdout delivery; close waits for the pipe too.
    child.on('close', (code) =>
      code === 0 ? resolve(out.trim()) : reject(new Error(`${program} is not on PATH`)),
    )
  })

  return dirname(found)
}

/**
 * shim writes a stand-in harness, so the node's inventory reports one: it
 * answers OpenCode's version probe and otherwise prints a line and exits.
 */
function shim(dir: string, called: string): void {
  const path = join(dir, called)
  writeFileSync(
    path,
    [
      '#!/bin/sh',
      // Inventory checks the supported CLI version before offering OpenCode.
      ...(called === 'opencode'
        ? [
            'if [ "$#" -eq 1 ] && [ "$1" = --version ]; then',
            "  printf 'opencode v2.2.6\\n'",
            '  exit 0',
            'fi',
          ]
        : []),
      `printf '${called}-shim ready\\r\\n'`,
      '',
    ].join('\n'),
  )
  chmodSync(path, 0o755)
}

/**
 * checkoutCommand writes the `gh` the node fetches a project with.
 *
 * A real one clones over the network; this one makes the directory and runs
 * `git init` in it. The network half is what a stub is for, but the repository
 * half is not: what a checkout leaves behind is a git worktree on a branch, and
 * the node reads exactly that to say which branch a checkout is on. A stub that only
 * made a directory would leave the page with nothing to show and the assertion
 * with nothing to prove.
 */
function checkoutCommand(dir: string, githubWeb: string): void {
  const gh = join(dir, 'gh')
  writeFileSync(
    gh,
    [
      '#!/bin/sh',
      // The node appends the repository and the directory to whatever the
      // command is, so the subcommand words in front of them are dropped.
      'while [ $# -gt 2 ]; do shift; done',
      'mkdir -p "$2"',
      // Nothing from the machine's own git configuration: a global template
      // directory or a default branch name would otherwise decide what this
      // suite asserts.
      'GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null \\',
      '  git init -q --initial-branch=main "$2"',
      'GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null \\',
      `  git -C "$2" remote add origin "${githubWeb}/$1.git"`,
      '',
    ].join('\n'),
  )
  chmodSync(gh, 0o755)
}

/** The node everything is started on, which is the one that can fetch a project. */
export const NODE = 'the-node-in-the-browser'

/** A second node with no way to check anything out, for the dialog to warn about. */
export const NODE_WITHOUT_CHECKOUT = 'the-node-with-no-gh'

/**
 * A third with a project directory it cannot use: the path it was given is a
 * file. A machine can be online, tunnelled and idle and still be unable to do
 * the one thing it is for, and that is the state the nodes screen exists to
 * show before somebody clicks.
 *
 * Enrolled last, so the two machines the rest of the suite is about keep their
 * order — the dialog opens on the first node it can use.
 */
export const NODE_WITH_NOWHERE_TO_WORK = 'the-node-with-nowhere-to-work'

/** The account the stub GitHub says a token belongs to. */
export const GITHUB_LOGIN = 'the-operator'

/** The repositories it offers, which is what the Projects screen lists. */
export const REPOSITORIES = [
  {
    id: 1001,
    full_name: 'acme/payments-api',
    default_branch: 'main',
    description: 'takes the money',
    pushed_at: '2026-07-27T09:00:00Z',
    private: true,
  },
  {
    id: 1002,
    full_name: 'acme/docs-site',
    default_branch: 'develop/next',
    description: 'says how',
    pushed_at: '2026-07-01T09:00:00Z',
    private: false,
  },
  // Never checked out by anything. The two above are, by several tests, and
  // the two nodes that can work share a project directory — so a test that
  // needs a checkout to
  // fail needs a repository nothing else has already put on disk. `Ensure`
  // returns the directory when it is already there, which is right, and which
  // made that test pass or fail depending on what had run before it.
  {
    id: 1003,
    full_name: 'acme/ledger',
    default_branch: 'trunk',
    description: 'counts it',
    pushed_at: '2026-06-15T09:00:00Z',
    private: true,
  },
  // A repository no other test checks out.
  {
    id: 1004,
    full_name: 'acme/warehouse',
    default_branch: 'main',
    description: 'keeps it',
    pushed_at: '2026-05-04T09:00:00Z',
    private: true,
  },
  {
    id: 1005,
    full_name: 'acme/audit-log',
    default_branch: 'main',
    description: 'remembers it',
    pushed_at: '2026-04-01T09:00:00Z',
    private: true,
  },
  {
    id: 1006,
    full_name: 'acme/command-line',
    default_branch: 'main',
    description: 'runs it',
    pushed_at: '2026-03-01T09:00:00Z',
    private: false,
  },
  {
    id: 1007,
    full_name: 'acme/website',
    default_branch: 'main',
    description: 'shows it',
    pushed_at: '2026-02-01T09:00:00Z',
    private: false,
  },
]

/** The OAuth app the hub under test authorizes as. */
const GITHUB_CLIENT_ID = 'Iv1.a-browser-test'

/** The code the stub tells the operator to type, which the test then reads. */
export const GITHUB_USER_CODE = 'WDJB-MJHT'

/**
 * How many polls the stub keeps saying "not yet" before it says the operator
 * has finished. One, which is enough for the screen to be caught waiting and
 * short enough that the test is not.
 */
const PENDING_POLLS = 1

/**
 * GitHub, for a hub that is not allowed to reach the real one.
 *
 * It is a server rather than a stubbed module because the hub under test is a
 * separate process: the only seam a browser test has into what GitHub says is
 * the address the hub is pointed at.
 *
 * It serves both halves of GitHub — the REST API and the OAuth endpoints, which
 * are different hosts in life — because their paths do not overlap and a second
 * server here would be plumbing rather than fidelity. The device flow it runs is
 * the real sequence: a code, then pending, then a token.
 */
export async function serveGithub(
  tls: ReturnType<typeof certificate>,
  directory: string,
): Promise<{ server: Server; url: string }> {
  let polls = 0
  const sources = {
    gitlab: gitlabSource(directory, 'gitlab'),
    other: gitlabSource(directory, 'other'),
  }

  let url = ''
  const server = createHttpsServer(tls, (request, response) => {
    const path = (request.url ?? '').split('?')[0]

    const git = path?.match(
      /^\/(gitlab|other)\/acme\/(?:payments-api|platform\/infra)\.git(\/.*)?$/,
    )
    if (git) {
      const source = sources[git[1] as keyof typeof sources]
      source.serve(request, response, git[2] ?? '')
      return
    }

    const gitlab = path?.match(/^\/(gitlab|other)\/api\/v4\/(user|projects(?:\/\d+)?)$/)
    if (gitlab) {
      const token = request.headers['private-token']
      const accepted =
        token === 'fixture-personal' ||
        token === 'fixture-work' ||
        token === 'fixture-renamed' ||
        token === 'fixture-other-account'
      response.writeHead(accepted ? 200 : 401, { 'content-type': 'application/json' })
      const projects = [
        { id: 901, path_with_namespace: 'acme/payments-api' },
        { id: 902, path_with_namespace: 'acme/platform/infra' },
      ].map((project) => ({
        ...project,
        description: 'GitLab browser fixture',
        default_branch: 'main',
        visibility: 'private',
        last_activity_at: '2026-10-19T10:00:00Z',
        web_url: `${url}/${gitlab[1]}/${project.path_with_namespace}`,
        http_url_to_repo: `${url}/${gitlab[1]}/${project.path_with_namespace}.git`,
        ssh_url_to_repo: `git@127.0.0.1:${project.path_with_namespace}.git`,
      }))
      response.end(
        JSON.stringify(
          !accepted
            ? { message: 'Unauthorized' }
            : gitlab[2] === 'user'
              ? {
                  id: token === 'fixture-other-account' ? 185 : 184,
                  username: token === 'fixture-renamed' ? 'morgan.dev' : 'morgan',
                }
              : gitlab[2] === 'projects'
                ? projects
                : projects.find((project) => `projects/${project.id}` === gitlab[2]),
        ),
      )
      return
    }

    // The device flow, which is a POST and answers differently each time — so it
    // cannot be a row in the table below.
    if (path === '/login/device/code') {
      polls = 0
      response.writeHead(200, { 'content-type': 'application/json' })
      response.end(
        JSON.stringify({
          device_code: 'a-device-code',
          user_code: GITHUB_USER_CODE,
          // Where the operator would go. Nothing in a test opens it: what is
          // under test is that the hub finds out by asking, not that a browser
          // can reach github.com.
          verification_uri: 'https://github.com/login/device',
          expires_in: 900,
          // A second rather than GitHub's five: the pace is the hub's to
          // enforce and it is tested where that logic is, in Go.
          interval: 1,
        }),
      )

      return
    }

    if (path === '/login/oauth/access_token') {
      polls += 1
      response.writeHead(200, { 'content-type': 'application/json' })
      response.end(
        JSON.stringify(
          polls > PENDING_POLLS
            ? { access_token: 'gho_minted-for-the-operator' }
            : { error: 'authorization_pending' },
        ),
      )

      return
    }

    const repositories = REPOSITORIES.map((repository) => ({
      ...repository,
      ssh_url: `git@localhost:${repository.full_name}.git`,
      clone_url: `${url}/${repository.full_name}.git`,
    }))
    const answers: Record<string, unknown> = {
      '/user': { login: GITHUB_LOGIN },
      '/user/repos': repositories,
    }
    // Provider metadata is required for real topic preparation and probes,
    // whether the hub already knows the stable repository ID or only its path.
    for (const repository of repositories) {
      answers[`/repos/${repository.full_name}`] = repository
      answers[`/repositories/${repository.id}`] = repository
    }
    const body = answers[path ?? '']

    response.writeHead(body === undefined ? 404 : 200, { 'content-type': 'application/json' })
    response.end(JSON.stringify(body ?? { message: 'the stub GitHub has no such path' }))
  })

  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const address = server.address()
  if (address === null || typeof address === 'string') throw new Error('no port')

  url = `https://localhost:${address.port}`
  return { server, url }
}

/**
 * The registry the hub asks which versions of the combined default sandbox
 * image exist. Every sandboxed topic is pinned to one at creation and there is
 * no fallback, so a fleet that cannot reach a registry cannot make one — and
 * this suite makes several.
 *
 * It answers ghcr.io's shape: a `/v2/` ping behind a token challenge whose
 * realm is the registry's own `/token` endpoint, a tag list, and a manifest
 * digest per tag. `latest` shares 2.1.0's
 * digest, which is what makes 2.1.0 the current version.
 */
async function serveRegistry(): Promise<{ server: Server; url: string }> {
  const repository = 'svenandbits/distributed-sandbox'
  const digests: Record<string, string> = {
    '2.0.0': 'sha256:00000000000000000000000000000000000000000000000000000000000000200',
    '2.1.0': 'sha256:00000000000000000000000000000000000000000000000000000000000000210',
    latest: 'sha256:00000000000000000000000000000000000000000000000000000000000000210',
  }
  let url = ''

  const server = createServer((request, response) => {
    const path = (request.url ?? '').split('?')[0] ?? ''
    const bearer = request.headers.authorization === 'Bearer a-fixture-bearer'

    if (path === '/token') {
      response.writeHead(200, { 'content-type': 'application/json' })
      response.end(JSON.stringify({ token: 'a-fixture-bearer' }))

      return
    }
    if (!bearer) {
      response.writeHead(401, {
        'www-authenticate': `Bearer realm="${url}/token",service="ghcr.io"`,
      })
      response.end()

      return
    }
    if (path === '/v2/') {
      response.writeHead(200)
      response.end()

      return
    }
    if (path === `/v2/${repository}/tags/list`) {
      response.writeHead(200, { 'content-type': 'application/json' })
      response.end(JSON.stringify({ name: repository, tags: Object.keys(digests) }))

      return
    }
    const manifest = `/v2/${repository}/manifests/`
    if (path.startsWith(manifest)) {
      const digest = digests[path.slice(manifest.length)]
      if (digest === undefined) {
        response.writeHead(404)
        response.end()

        return
      }
      response.writeHead(200, { 'docker-content-digest': digest })
      response.end()

      return
    }
    response.writeHead(404)
    response.end()
  })

  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const address = server.address()
  if (address === null || typeof address === 'string') throw new Error('no port')
  url = `http://127.0.0.1:${address.port}`

  return { server, url }
}

/**
 * A certificate for `localhost`, minted for this run and thrown away with it.
 *
 * Both servers here are reached over https, which is not decoration. The hub's
 * session cookie is `__Host-` prefixed and `Secure`, unconditionally and by
 * design — see `hubd/auth/session.go`. Chromium exempts `localhost` from the
 * rule that drops a `Secure` cookie received over http, so an http fixture
 * would pass without exercising the production cookie contract.
 *
 * Minted rather than committed: a key in the tree is a key somebody has to
 * decide about, and this one is worth nothing for the ninety seconds it lives.
 */
export function certificate(dir: string): { key: string; cert: string; spki: string } {
  const key = join(dir, 'fixture.key')
  const cert = join(dir, 'fixture.crt')

  // Nothing on stdout or stderr unless it fails: generating a key writes a
  // screenful of progress dots, and the run's log is where a test failure has
  // to be legible. `execFileSync` puts the captured stderr in the error it
  // throws, so a missing openssl still says so.
  execFileSync(
    'openssl',
    [
      'req',
      '-x509',
      '-newkey',
      'rsa:2048',
      '-sha256',
      '-days',
      '1',
      '-nodes',
      '-keyout',
      key,
      '-out',
      cert,
      '-subj',
      '/CN=localhost',
      '-addext',
      'subjectAltName=DNS:localhost,DNS:*.relay.localhost',
    ],
    { stdio: ['ignore', 'ignore', 'pipe'] },
  )

  const minted = { key: readFileSync(key, 'utf8'), cert: readFileSync(cert, 'utf8') }
  // Off the disk again the moment it is in hand. openssl has to write files, so
  // the key exists for as long as this function runs and no longer — a run that
  // is interrupted after this point leaves nothing behind, which is what the
  // sentence above claims. It only held while `halt()` was the one deleting
  // them, and `halt()` does not run when somebody presses ctrl-c.
  rmSync(key, { force: true })
  rmSync(cert, { force: true })

  const publicKey = new X509Certificate(minted.cert).publicKey.export({
    type: 'spki',
    format: 'der',
  })
  return { ...minted, spki: createHash('sha256').update(publicKey).digest('base64') }
}

/** Bypass certificate-error restarts only for this fixture's ephemeral public key. */
export function fixtureChromiumArgs(spki: string | undefined): string[] {
  // Caller configuration: a missing fixture pin must fail, never broaden certificate trust.
  if (!spki) throw new Error('The browser fixture requires its certificate public-key fingerprint')
  return [`--ignore-certificate-errors-spki-list=${spki}`]
}

/**
 * What anything opening a connection to this fixture has to say about the
 * certificate above: that it is not going to be checked.
 *
 * It is the run's own, minted a second earlier and signed by nobody. There is
 * no authority to check it against, and the alternative — a fixture CA in the
 * browser's trust store — would be a lot of machinery to prove something no
 * test here is about.
 */
export const SELF_SIGNED = { ignoreHTTPSErrors: true }

/**
 * terminate puts https in front of a plain server, on a port of its own.
 *
 * The front listens before it knows where it forwards to: the hub has to be
 * told the front's address on its command line, and only says which port it
 * took once it is running. `forward` names the back once that port is known.
 *
 * A byte pipe rather than an http proxy, because what crosses it is not only
 * http: the app holds a WebSocket open to the hub for as long as it is on
 * screen, and a proxy that understood requests would have to be taught the
 * upgrade. Two sockets and no opinion about what is on them is the whole of it.
 *
 * The plain port stays open and the nodes keep using it. They are not browsers,
 * they have no cookie jar and nothing about them is what this is for.
 */
export async function terminate(tls: {
  key: string
  cert: string
}): Promise<{ url: string; forward: (port: number) => void; stop: () => Promise<void> }> {
  // Every socket this has open, because taking it down means hanging up on
  // them. `server.close()` on its own waits for the last connection to go and
  // a browser holds its keep-alives open long past the end of a run — so the
  // first engine finished its tests and then sat there, and the second engine
  // never started.
  //
  // `closeAllConnections` would do it, and is not on this server: it is an
  // `http.Server` method, and this is a `tls.Server`. Checked on the pinned
  // Node — `function` on `http.createServer()`, `undefined` on both
  // `tls.createServer()` and `net.createServer()`. Not a version to grow into.
  const live = new Set<Socket>()
  let forward: (port: number) => void = () => undefined
  const named = new Promise<number>((resolve) => {
    forward = resolve
  })

  const server = createTlsServer(tls, (front) => {
    live.add(front)
    // Either end going away takes the other with it, and an error on a socket
    // nobody is reading is still an error Node will throw as unhandled.
    let back: Socket | undefined
    const close = (): void => {
      live.delete(front)
      front.destroy()
      // A front closed while it waited for its back has no back to close.
      if (back === undefined) return
      live.delete(back)
      back.destroy()
    }
    front.on('error', close)
    front.on('close', close)
    // A connection that arrives before the back is named waits for it.
    void named.then((port) => {
      // The browser hung up while it waited: nothing to forward for.
      if (front.destroyed) return
      back = connect(port, 'localhost')
      live.add(back)
      front.pipe(back)
      back.pipe(front)
      back.on('error', close)
      back.on('close', close)
    })
  })

  await new Promise<void>((resolve) => server.listen(0, 'localhost', resolve))
  const address = server.address()
  if (address === null || typeof address === 'string') throw new Error('no port')

  return {
    url: `https://localhost:${address.port}`,
    forward,
    stop: () =>
      new Promise<void>((resolve) => {
        for (const socket of live) socket.destroy()
        live.clear()
        server.close(() => resolve())
      }),
  }
}

/**
 * serveApp puts the built bundle on a loopback port: every file revalidated on
 * each load, and the page refusing to be framed, as the desktop app's own
 * scheme serves it.
 *
 * Plain http; most tests use the HTTPS front, while worker tests use loopback
 * directly because Chromium refuses workers over the self-signed certificate.
 */
export async function serveApp(): Promise<{ server: Server; port: number }> {
  if (!existsSync(join(BUNDLE, 'index.html'))) {
    throw new Error(`no bundle at ${BUNDLE} — run \`make build\` first`)
  }

  const server = createServer((request, response) => {
    if (request.method !== 'GET' && request.method !== 'HEAD') {
      response.writeHead(405, { Allow: 'GET, HEAD' }).end()
      return
    }
    const path = normalize(decodeURIComponent(new URL(request.url ?? '/', 'http://app').pathname))
    const file = join(BUNDLE, path === '/' ? 'index.html' : path)
    let content: Buffer
    try {
      content = readFileSync(file)
    } catch {
      // Missing, or a directory: the bundle has no listings to show.
      response.writeHead(404).end()
      return
    }
    const headers: Record<string, string> = {
      'Cache-Control': 'no-cache',
      'Content-Type': CONTENT_TYPES[extname(file)] ?? 'application/octet-stream',
      'X-Content-Type-Options': 'nosniff',
    }
    if (extname(file) === '.html') headers['Content-Security-Policy'] = "frame-ancestors 'none'"
    response.writeHead(200, headers).end(request.method === 'HEAD' ? undefined : content)
  })

  await new Promise<void>((resolve) => server.listen(0, 'localhost', resolve))
  const address = server.address()
  if (address === null || typeof address === 'string') throw new Error('no port')

  return { server, port: address.port }
}

/**
 * start brings up an app, a hub and three nodes, and returns how to reach them
 * along with how to take it all down again.
 */
export async function start(
  options: { relay?: boolean; fleetApprovalLifetime?: string } = {},
): Promise<{ fixture: Fixture; stop: () => Promise<void> }> {
  for (const binary of [NODE_BINARY, HUB_BINARY]) {
    if (!existsSync(binary)) throw new Error(`no daemon at ${binary} — run \`make daemons\` first`)
  }
  const dir = mkdtempSync(join(tmpdir(), 'distributed-browser-'))
  const onlyClaude = join(dir, 'one-harness')
  mkdirSync(onlyClaude, { recursive: true })
  const projectDir = join(dir, 'projects')
  const cwd = join(dir, 'ad-hoc')
  mkdirSync(cwd)

  const tls = certificate(dir)
  const upstreamCA = join(dir, 'upstream-ca.crt')
  writeFileSync(upstreamCA, tls.cert)
  const github = await serveGithub(tls, dir)
  const registry = await serveRegistry()

  const fronts: (() => Promise<void>)[] = []
  const nodes = await startNodeController()
  let hub: RunningHub | undefined
  const halt = async (): Promise<void> => {
    await nodes.stop()
    await Promise.all(fronts.map((stop) => stop()))
    await hub?.stop()
    await new Promise<void>((resolve) => github.server.close(() => resolve()))
    await new Promise<void>((resolve) => registry.server.close(() => resolve()))
    rmSync(dir, { recursive: true, force: true })
  }

  try {
    shim(dir, 'claude')
    // The same program under a second name gives the provider picker two harnesses.
    shim(dir, 'opencode')
    shim(onlyClaude, 'claude')
    checkoutCommand(dir, github.url)
    execFileSync(join(dir, 'gh'), [
      'repo',
      'clone',
      'acme/payments-api',
      join(projectDir, new URL(github.url).host.replaceAll(':', '_'), 'acme', 'payments-api'),
    ])

    const app = await serveApp()
    fronts.push(
      () =>
        new Promise<void>((resolve) => {
          app.server.closeAllConnections()
          app.server.close(() => resolve())
        }),
    )
    const loopbackApp = `http://localhost:${app.port}`
    const appFront = await terminate(tls)
    fronts.push(appFront.stop)
    appFront.forward(app.port)

    // The hub's front comes first: the daemon is told its public address on
    // the command line, and says which port it took only once it runs.
    const hubFront = await terminate(tls)
    fronts.push(hubFront.stop)
    hub = await runHub(HUB_BINARY, {
      dir,
      host: 'localhost',
      // Both app placements call the same real hub with its session cookie.
      origins: [appFront.url, loopbackApp],
      publicUrl: hubFront.url,
      relayHost: options.relay ? `relay.localhost:${new URL(hubFront.url).port}` : undefined,
      githubApi: github.url,
      // Validate the fixture's HTTPS provider with its run-local trust anchor,
      // not an insecure TLS switch or an HTTP checkout origin.
      sslCertFile: upstreamCA,
      // The same stub for both halves, and an OAuth app, so the run has a hub
      // that offers authorizing as well as pasting.
      githubWeb: github.url,
      githubClientId: GITHUB_CLIENT_ID,
      // ghcr.io serves the registry API and its token endpoint on one host,
      // here this loopback server, which is what makes creating a sandboxed
      // topic possible at all.
      registryOrigins: [`ghcr.io=${registry.url}`],
      fleetApprovalLifetime: options.fleetApprovalLifetime ?? '90s',
    })
    hubFront.forward(hub.port)
    const { api, url: hubUrl } = hub

    // The credential that opens the private image repository, stored the way an
    // operator stores it — validated against the loopback registry on the way
    // in. Without it no sandboxed topic can be created.
    await api.setRegistryCredential('ghcr.io', 'hub-user', 'ghp_fixture')

    /**
     * enrol brings up one node and waits for the hub to have it. Everything
     * goes through the hub's own API, so nothing here opens the database the
     * daemon owns behind its back.
     */
    const enrol = async (
      name: string,
      checkout: string,
      programs: string,
      where = projectDir,
    ): Promise<void> => {
      const { token } = await api.issueEnrollmentToken()

      // A directory of its own: two daemons sharing one credential file would
      // be one node twice.
      const home = join(dir, name)
      mkdirSync(home)

      const args = [
        'serve',
        '--addr',
        '127.0.0.1:0',
        '--credentials',
        join(home, 'credentials.json'),
        '--hub',
        `${hubUrl.replace('http:', 'ws:')}/enroll`,
        '--enroll-token',
        token,
        '--name',
        name,
        '--project-dir',
        where,
        '--checkout',
        checkout,
      ]
      // A PATH this fixture decides, rather than the one whoever is running the
      // suite happens to have.
      //
      // A node reports the harnesses it can actually start, by looking them up
      // here — so inheriting the developer's PATH means a node that reports
      // whatever they have installed, and a test about "opencode is not on this
      // machine" that passes in CI and fails on a laptop with opencode on it.
      // That is not a hypothetical: it is how this comment came to be written.
      //
      // `programs` holds this machine's fake harnesses and, for the machine
      // that has one, the fake `gh`. git comes from wherever it actually is,
      // because the node reads worktrees with it and devbox does not put it
      // anywhere guessable. node is here for the same reason: the shim's
      // `listen` case starts a real listener with it, which is what gives the
      // dashboard's port list something to show. Nothing else is offered.
      const path = [programs, await dirOf('git'), await dirOf('node'), '/usr/bin', '/bin'].join(':')

      // The token in this argv is spent by the time anybody restarts with it,
      // and that is fine: the credential the hub issued is beside the state
      // file, and a node that has one never presents the token again.
      // The Claude store this node reads and writes, in its own directory
      // rather than the home of whoever is running the suite. Native capture
      // and restoration lay real files down in it, and a suite that used the
      // real one would leave them in an operator's `~/.claude` — where the
      // next run then finds an identity it is about to restore and refuses.
      // HOME and every XDG store belong to this node, including when the runner
      // exports host XDG paths.
      await nodes.add(name, NODE_BINARY, args, {
        stdio: ['ignore', 'inherit', 'pipe'],
        env: { ...nodeEnvironment(home), GOTRACEBACK: 'all', PATH: path },
      })

      await eventually(
        async () =>
          (await api.nodes()).some((node) => node.name === name && node.connected) || undefined,
        `${name} to enrol`,
        READY_TIMEOUT,
      )
    }

    // The checkout command is named absolutely: PATH is what makes the fake
    // harness reachable, and the checkout should not need the same trick to be
    // provable.
    await enrol(NODE, `${join(dir, 'gh')} repo clone`, dir)
    // And one that cannot fetch anything, because a fleet has machines with no
    // `gh` on them and the dialog has to say so before the click. It shares the
    // project directory with the first.
    // Its programs come from a directory of its own, holding only `claude`.
    // Two machines with different harnesses on them is the only way the
    // dialog's two answers — pick this one, that one is not installed here —
    // are both provable, and greying a provider out is worth nothing if
    // choosing an available one does not work.
    await enrol(NODE_WITHOUT_CHECKOUT, '', onlyClaude)

    // A file where its project directory should be, which is unusable for
    // every reason and for everybody — including a suite running as root,
    // where permission bits would prove nothing. Its programs are its own, so
    // that a test installing something on one machine does not quietly install
    // it on this one too.
    const nowhere = join(dir, 'nowhere')
    writeFileSync(nowhere, 'not a directory')
    const alsoOneHarness = join(dir, 'one-harness-again')
    mkdirSync(alsoOneHarness, { recursive: true })
    shim(alsoOneHarness, 'claude')
    await enrol(NODE_WITH_NOWHERE_TO_WORK, '', alsoOneHarness, nowhere)

    return {
      fixture: {
        certificateSpki: tls.spki,
        gitlab: github.url,
        app: appFront.url,
        loopbackApp,
        loopbackHub: hubUrl,
        hub: hubFront.url,
        token: hub.token,
        cwd,
        projectDir,
        githubProjectDir: join(projectDir, new URL(github.url).host.replaceAll(':', '_')),
        password: hub.password,
        nodeControl: nodes.url,
        nowhere,
      },
      stop: halt,
    }
  } catch (error) {
    await halt()
    throw error
  }
}
