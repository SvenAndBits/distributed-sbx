import type { ExecFileOptions } from 'node:child_process'
import { execFile, spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import { chmodSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:net'
import { homedir, userInfo } from 'node:os'
import { join } from 'node:path'
import { promisify } from 'node:util'

/**
 * The machine this suite runs on, driven as its operator.
 *
 * These suites install packages, turn on lingering and enable a user unit on
 * the machine they run on — there is no guest between them and it. They are
 * written for a disposable machine: a fresh Ubuntu install per run, with
 * systemd as PID 1, thrown away when the job ends. So nothing here uninstalls,
 * disables or restores anything, and each CI job runs one suite on a guest of
 * its own.
 *
 * `requireNoNode` is what stops a run on a machine that is not throwaway from
 * overwriting a node somebody depends on.
 */

/**
 * The environment an operator's login shell has, and nothing of the process
 * running the suite.
 *
 * The suite's own PATH — devbox's by hand, the setup actions' on CI — puts its
 * tools, `gh` and `go` among them, ahead of the system's. A command about the installed package has to find
 * `/usr/bin/distributed-node`, and a doctor that shells out to `gh` has to find
 * the one the suite put there. `XDG_RUNTIME_DIR` is what `systemctl --user`
 * needs to reach the operator's own manager, and where `systemd-run --user`
 * finds the user bus.
 */
export function operatorEnv(pathPrefix: string | undefined): Record<string, string> {
  const uid = userId()
  const system = '/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin'
  const user = userInfo().username

  return {
    HOME: homedir(),
    USER: user,
    LOGNAME: user,
    LANG: 'C.UTF-8',
    PATH: pathPrefix === undefined ? system : `${pathPrefix}:${system}`,
    XDG_RUNTIME_DIR: `/run/user/${uid}`,
  }
}

function userId(): number {
  // Defends the caller: `process.getuid` is absent off POSIX, and a uid is
  // what names the operator's runtime directory.
  if (process.getuid === undefined) throw new Error('these suites run on Linux only')

  return process.getuid()
}

/** What a command that failed says, with the status it failed with. */
class Exited extends Error {
  constructor(command: string, code: number | null, said: string) {
    super(`${command} exited ${code}: ${said}`)
    this.name = 'Exited'
  }
}

const exec = promisify(execFile)

/** Include both captured streams in the error message rendered by test reporters. */
export async function runCommand(command: string, args: string[], options: ExecFileOptions = {}) {
  try {
    return await exec(command, args, { ...options, encoding: 'utf8' })
  } catch (cause) {
    // Diagnostic validation: spawn failures may not contain captured streams.
    if (!(cause instanceof Error)) throw cause
    const code = 'code' in cause ? String(cause.code) : 'unknown'
    const stdout = 'stdout' in cause ? String(cause.stdout) : ''
    const stderr = 'stderr' in cause ? String(cause.stderr) : ''
    throw new Error(
      `${cause.message}\nexit status: ${code}\nstdout:\n${stdout}\nstderr:\n${stderr}`,
      { cause },
    )
  }
}

export interface Machine {
  /**
   * sh runs a bash script as the operator, in the operator's environment, and
   * returns what it printed. `input` goes to its stdin, so a credential handed
   * to the machine is never an argument in the process table.
   */
  sh: (script: string, input?: string) => Promise<string>
  /** What the node's user unit has been saying, for a failure to quote. */
  journal: () => Promise<string>
}

/**
 * machine is this computer, with `pathPrefix` ahead of the system's PATH for
 * every command — where a suite puts a stand-in for a tool it does not want
 * the real one of.
 */
export function machine(pathPrefix?: string): Machine {
  const env = operatorEnv(pathPrefix)

  const sh = (script: string, input?: string): Promise<string> =>
    new Promise((resolve, reject) => {
      const child = spawn('bash', ['-c', script], {
        env,
        stdio: [input === undefined ? 'ignore' : 'pipe', 'pipe', 'pipe'],
      })
      if (input !== undefined) child.stdin?.end(input)
      let out = ''
      let err = ''
      child.stdout?.on('data', (chunk: Buffer) => {
        out += chunk.toString()
      })
      child.stderr?.on('data', (chunk: Buffer) => {
        err += chunk.toString()
      })
      child.on('error', (cause) => reject(new Error(`bash: ${cause.message}`, { cause })))
      child.on('close', (code) =>
        code === 0 ? resolve(out) : reject(new Exited(script, code, `${out}\n${err}`.trim())),
      )
    })

  return {
    sh,
    // Through sudo and by field: a user manager's journal is kept in the
    // system journal, and `--user-unit` also matches the caller's uid, which
    // under sudo is root's.
    journal: () =>
      sh('sudo journalctl --no-pager --lines 80 _SYSTEMD_USER_UNIT=distributed-node.service').catch(
        (cause: Error) => `the journal could not be read: ${cause.message}`,
      ),
  }
}

/**
 * requireNoNode refuses a machine that already has any of these packages, or a
 * node configuration in the operator's home.
 *
 * The guard defends the machine: these suites overwrite
 * `~/.config/distributed/node.env` and install over whatever is there, which on
 * an operator's own computer is their real node. The runner guest these suites
 * are written for has none, so the precondition is also the assertion that the
 * run starts from a clean machine.
 */
export async function requireNoNode(on: Machine, packages: string[]): Promise<void> {
  const present = await on.sh(
    `for p in ${packages.join(' ')}; do
       dpkg-query -W -f='\${Package} \${Status}\\n' "$p" 2>/dev/null | grep ' installed$' || true
     done
     [ ! -e "$HOME/.config/distributed/node.env" ] || echo "$HOME/.config/distributed/node.env"`,
  )
  if (present.trim() !== '') {
    throw new Error(
      'this suite installs distributed-sbx on the machine it runs on, and this machine already ' +
        `has it:\n${present.trim()}\nRun it on a throwaway machine.`,
    )
  }
}

/**
 * requireInstalled refuses a machine without the Debian package `name`, saying
 * why the suite needs it and how to install it. A minimal Ubuntu — the runner
 * guest — lacks what a desktop or server install carries; CI installs these
 * before the suite.
 */
export async function requireInstalled(on: Machine, name: string, why: string): Promise<void> {
  const status = await on.sh(
    `dpkg-query -W -f='\${Status}' ${JSON.stringify(name)} 2>/dev/null || true`,
  )
  if (!status.endsWith(' installed')) {
    throw new Error(
      `this machine has no ${name}: ${why} — install it: ` +
        `sudo apt-get install --no-install-recommends ${name}`,
    )
  }
}

/** How long the operator's user manager gets to come up once lingering is on. */
const MANAGER_TIMEOUT = 60_000

/**
 * installNode installs a node package and runs it as the operator's user unit,
 * the way docs/manual-install.md tells an operator to: install the package, write the
 * config file it ships a commented copy of, turn on lingering, enable the unit.
 *
 * The package rather than a binary, and the shipped unit rather than one
 * written here, because that is the half only a real machine checks. Returns
 * once `systemctl --user` says the unit is active; whether the node enrolled is
 * the caller's to find out.
 */
export async function installNode(
  on: Machine,
  options: { deb: string; hub: string; enrollToken: string; name: string },
): Promise<void> {
  await on.sh(
    `sudo env DEBIAN_FRONTEND=noninteractive apt-get install -y ${JSON.stringify(options.deb)}`,
  )

  // The package's dependency, asserted: without pam_systemd the manager
  // lingering starts opens its PAM session with no XDG_RUNTIME_DIR and exits
  // at once, which the wait below would only report as a timeout.
  const pam = await on.sh(`dpkg-query -W -f='\${Status}' libpam-systemd 2>/dev/null || true`)
  if (!pam.endsWith(' installed')) {
    throw new Error('the node package installed without libpam-systemd, which it depends on')
  }

  // Lingering, then the manager, then the unit: a `systemctl --user` with no
  // manager to talk to fails, and a node that runs only while somebody is
  // logged in is not a node.
  await userManager(on)

  const port = await freePort()
  await on.sh(
    `set -eu
     mkdir -p "$HOME/.config/distributed" "$HOME/projects"
     umask 077
     cat > "$HOME/.config/distributed/node.env"`,
    // DISTRIBUTED_PROJECT_DIR has no default and the daemon refuses to start
    // without it.
    `DISTRIBUTED_HUB=${options.hub}
DISTRIBUTED_ENROLL_TOKEN=${options.enrollToken}
DISTRIBUTED_NAME=${options.name}
DISTRIBUTED_ADDR=127.0.0.1:${port}
DISTRIBUTED_PROJECT_DIR=${join(homedir(), 'projects')}
`,
  )

  // daemon-reload because the manager may have started before the package put
  // its unit in place.
  await on.sh('systemctl --user daemon-reload && systemctl --user enable --now distributed-node')
  const active = (await on.sh('systemctl --user is-active distributed-node || true')).trim()
  if (active !== 'active') {
    throw new Error(`the node's user unit is ${active}\n${await on.journal()}`)
  }
}

/**
 * userManager turns lingering on and waits for the operator's systemd user
 * manager, which a suite running outside a login session has none of until
 * then.
 */
async function userManager(on: Machine): Promise<void> {
  await on.sh('sudo loginctl enable-linger "$USER"')
  await until(
    async () => {
      const state = await on.sh('systemctl --user is-system-running || true').catch(() => '')

      return /^(running|degraded)$/m.test(state) ? true : undefined
    },
    MANAGER_TIMEOUT,
    "the operator's systemd user manager to come up after enable-linger — without it this " +
      'machine cannot run the node as a user unit',
  )
}

/** freePort is a loopback port nothing is listening on, which the caller is about to claim. */
function freePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const socket = createServer()
    socket.on('error', reject)
    socket.listen(0, '127.0.0.1', () => {
      const address = socket.address()
      if (address === null || typeof address === 'string') {
        reject(new Error('a listening socket has no port'))
        return
      }
      socket.close(() => resolve(address.port))
    })
  })
}

/**
 * The stand-in gh, ahead of any real one on the operator's PATH.
 *
 * `auth status` is logged in; `release view` answers with the recorded
 * document; `release download` copies each `--pattern` from the release's
 * directory into `--dir`. Anything else is a failure, because anything else
 * would be the doctor asking something these suites did not know it asks.
 */
function ghScript(tag: string, document: string, released: string): string {
  return `#!/bin/bash
set -euo pipefail
case "$1 $2" in
  "auth status")
    ;;
  "release view")
    # The tag is the last argument when one is named, after --repo and --json.
    [ "\${@: -1}" = "${tag}" ] || { echo "gh: no release \${@: -1}" >&2; exit 1; }
    cat ${JSON.stringify(document)}
    ;;
  "release download")
    dir=""
    patterns=()
    shift 2
    tag="$1"; shift
    while [ $# -gt 0 ]; do
      case "$1" in
        --dir) dir="$2"; shift 2 ;;
        --pattern) patterns+=("$2"); shift 2 ;;
        --repo) shift 2 ;;
        *) echo "gh: unexpected argument $1" >&2; exit 2 ;;
      esac
    done
    [ "$tag" = "${tag}" ] || { echo "gh: no release $tag" >&2; exit 1; }
    for pattern in "\${patterns[@]}"; do
      cp ${JSON.stringify(released)}/"$pattern" "$dir/$pattern"
    done
    ;;
  *)
    echo "gh: unexpected command $*" >&2
    exit 2
    ;;
esac
`
}

/**
 * publishRelease lays the packages in `released` out as the release `tag`, the
 * way the doctor expects to find one — beside a SHA256SUMS that names them
 * `./name`, as `sha256sum` writes it from inside the directory — and puts a
 * stand-in gh for it in a directory of `dir`'s, which it returns for the PATH.
 *
 * gh is a script because the real one needs a login and a repository with the
 * release on it, and what these suites are about is what the doctor does once
 * gh has answered; the answer is the shape the real gh gives.
 */
export function publishRelease(dir: string, tag: string, released: string): string {
  const sums = readdirSync(released)
    .filter((name) => name !== 'SHA256SUMS')
    .map((name) => {
      const digest = createHash('sha256')
        .update(readFileSync(join(released, name)))
        .digest('hex')

      return `${digest}  ./${name}\n`
    })
    .join('')
  writeFileSync(join(released, 'SHA256SUMS'), sums)

  // The document the real gh answers `release view --json tagName,assets`
  // with, shortened to the two fields the doctor reads.
  const document = join(dir, 'release.json')
  writeFileSync(
    document,
    JSON.stringify({
      tagName: tag,
      assets: readdirSync(released).map((name) => ({
        name,
        size: readFileSync(join(released, name)).length,
      })),
    }),
  )

  const bin = join(dir, 'bin')
  mkdirSync(bin, { recursive: true })
  writeFileSync(join(bin, 'gh'), ghScript(tag, document, released))
  chmodSync(join(bin, 'gh'), 0o755)

  return bin
}

/** until polls for something a process somewhere else is on its way to becoming. */
export async function until<T>(
  what: () => Promise<T | undefined> | T | undefined,
  within: number,
  whatFor: string,
): Promise<T> {
  const deadline = Date.now() + within
  for (;;) {
    const value = await what()
    if (value !== undefined) return value
    if (Date.now() > deadline) throw new Error(`gave up waiting for ${whatFor}`)
    await new Promise((resolve) => setTimeout(resolve, 250))
  }
}
