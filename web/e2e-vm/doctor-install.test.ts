import { type ChildProcess, spawn } from 'node:child_process'
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

import { Terminal } from '@xterm/headless'
import { test as base, describe, expect } from 'vitest'
import { machine, operatorEnv, publishRelease, requireNoNode, until } from './machine.ts'

/**
 * `distributed-doctor install` putting everything on the machine it is on.
 *
 * The fixture tests in `doctor/install_test.go` prove the sequence against
 * recorded answers. This is the thing an operator does: the packaged doctor,
 * at a terminal, answering the wizard's questions with the keyboard — and then
 * apt, the system hub sealing its key and starting under systemd, its password
 * set, the node running as the operator's user unit and enrolling with that
 * hub over loopback, and the doctor's own check of the result.
 *
 * Only the doctor is installed first, by apt, since `install` never installs
 * itself. The release is built from this tree at one version, which is the
 * doctor's own, so `install` installs that one without being told.
 *
 * Two stand-ins, each for something out of the guest's reach:
 *
 * - GitHub (`publishRelease`): a loopback server, since the real release
 *   would need this tree's packages published on GitHub.
 * - systemd-creds has-tpm2, and the TPM2 key: the runner guest has no TPM2,
 *   and the hub refuses to set up without one. The stand-in says there is one
 *   and seals with the host key instead, which systemd opens for the unit the
 *   same way — so the drop-in, the credential and the unit starting on it are
 *   all real, and only the key under the seal is not the TPM's.
 *
 * Runs on a throwaway sandbox runner guest (`machine.ts`), so nothing is
 * undone afterwards.
 */

/** The release this tree is packaged as, and the tag the doctor resolves. */
const VERSION = '0.0.1+e2e'
const TAG = `v${VERSION}`

/** The hub's password, typed into the wizard. */
const PASSWORD = 'install-e2e-password'

/** The packaged system hub's default loopback listener. */
const HUB_URL = 'http://127.0.0.1:29300'

/** How long a step of the wizard has to draw its next question. */
const DRAW_TIMEOUT = 30_000

/** How long the install has from the yes to the done screen. */
const INSTALL_TIMEOUT = 10 * 60_000

/** How long the node has to reach the hub once it is installed. */
const CONNECT_TIMEOUT = 90_000

/** The terminal the wizard is drawn on. */
const COLS = 120
const ROWS = 40

/**
 * The stand-in systemd-creds, because the runner guest has no TPM2 and the hub
 * refuses to set up without one: `has-tpm2` says there is one, and the seal is
 * made with the host key in the TPM2's place. Everything else is the real
 * systemd-creds — the seal itself, the drop-in `setup` writes, and systemd
 * opening the credential through LoadCredentialEncrypted when it starts the
 * unit — so only the key under the seal is not the TPM's.
 */
const SYSTEMD_CREDS = `#!/bin/bash
set -euo pipefail
case "\${1:-}" in
  has-tpm2)
    exit 0
    ;;
  encrypt)
    args=()
    for arg in "$@"; do
      [ "$arg" = --with-key=tpm2 ] && arg=--with-key=host
      args+=("$arg")
    done
    exec /usr/bin/systemd-creds "\${args[@]}"
    ;;
  *)
    exec /usr/bin/systemd-creds "$@"
    ;;
esac
`

/** A program running at a terminal a test types into and reads. */
interface AtATerminal {
  /** type sends keystrokes, as a person at the keyboard would. */
  type: (keys: string) => void
  /** shows waits for the screen to show this. */
  shows: (text: string, within?: number) => Promise<string>
  /** screen is everything drawn, scrollback included. */
  screen: () => string
  /** exited is the program's exit status, once it has one. */
  exited: Promise<number | null>
}

/**
 * atATerminal runs a command as the operator on a real pseudo-terminal —
 * `script`'s, since the suite has none of its own — drawn by the same headless
 * emulator the hub's tests read screens with. The emulator's answers to the
 * program's terminal queries go back to it, as a terminal's would.
 */
function atATerminal(command: string, gitHub: string): AtATerminal {
  const terminal = new Terminal({
    cols: COLS,
    rows: ROWS,
    scrollback: 1000,
    allowProposedApi: true,
  })
  const child: ChildProcess = spawn(
    'script',
    ['-qefc', `stty cols ${COLS} rows ${ROWS}; exec ${command}`, '/dev/null'],
    {
      env: { ...operatorEnv(gitHub), TERM: 'xterm-256color' },
      stdio: ['pipe', 'pipe', 'pipe'],
    },
  )
  child.stdout?.on('data', (chunk: Buffer) => terminal.write(chunk))
  child.stderr?.on('data', (chunk: Buffer) => terminal.write(chunk))
  terminal.onData((answer) => child.stdin?.write(answer))

  const exited = new Promise<number | null>((resolve, reject) => {
    child.on('error', reject)
    child.on('exit', (code) => resolve(code))
  })

  const screen = (): string => {
    const buffer = terminal.buffer.active
    const lines: string[] = []
    for (let i = 0; i < buffer.length; i++)
      lines.push(buffer.getLine(i)?.translateToString(true) ?? '')

    return lines.join('\n')
  }

  return {
    type: (keys) => child.stdin?.write(keys),
    shows: async (text, within = DRAW_TIMEOUT) => {
      try {
        return await until(
          () => (screen().includes(text) ? screen() : undefined),
          within,
          JSON.stringify(text),
        )
      } catch (cause) {
        throw new Error(`${(cause as Error).message}\n${screen()}`, { cause })
      }
    },
    screen,
    exited,
  }
}

/**
 * answer waits for a question and answers it. A question with two inputs is
 * answered one input at a time: the second is focused, and marked so, only
 * once the first has been handed on.
 */
async function answer(wizard: AtATerminal, question: string, keys: string): Promise<void> {
  await wizard.shows(question)
  wizard.type(keys)
}

/** focusedOn waits for the input under `label` to be the one being typed into. */
async function focusedOn(wizard: AtATerminal, label: string): Promise<void> {
  await until(
    () =>
      wizard
        .screen()
        .split('\n')
        .some((line) => line.includes(label) && line.trimStart().startsWith('┃'))
        ? true
        : undefined,
    DRAW_TIMEOUT,
    `the ${label} input to be focused\n${wizard.screen()}`,
  )
}

/** What `distributed-doctor check --json` answers, as far as this test reads it. */
interface Checked {
  installations: {
    component: string
    present: boolean
    version?: string
    service?: { active?: string }
    runtime?: { running: boolean; connected?: boolean }
  }[]
  results: { check: string; status: string; observed: string }[]
}

/** The packages a release of this tree carries, as `packaging/debs.sh` names them. */
const PACKAGES = ['doctor', 'node', 'hubd'].map(
  (component) => `distributed-${component}_${VERSION}_amd64.deb`,
)

/**
 * The release at VERSION, taken from the packages `make e2e-update-releases`
 * built into the directory DISTRIBUTED_UPDATE_RELEASES names, and put alone in
 * a directory under dir for `publishRelease` to serve. A missing package is a
 * build that did not happen, not a test to skip.
 */
function handedRelease(dir: string): string {
  const handed = process.env.DISTRIBUTED_UPDATE_RELEASES ?? ''
  if (handed === '') {
    throw new Error(
      'this suite needs DISTRIBUTED_UPDATE_RELEASES: the directory `make e2e-update-releases` ' +
        `fills with the rehearsal packages, ${VERSION} among them`,
    )
  }
  const missing = PACKAGES.filter((name) => !existsSync(join(handed, name)))
  if (missing.length > 0) {
    throw new Error(
      `DISTRIBUTED_UPDATE_RELEASES names ${handed}, which lacks ${missing.join(', ')}`,
    )
  }

  const released = join(dir, 'release')
  mkdirSync(released)
  for (const name of PACKAGES) copyFileSync(join(handed, name), join(released, name))

  return released
}

const test = base
  // biome-ignore lint/correctness/noEmptyPattern: the empty pattern is the declaration
  .extend('dir', { scope: 'file' }, async ({}, { onCleanup }) => {
    const dir = mkdtempSync(join(tmpdir(), 'distributed-doctor-install-'))
    onCleanup(() => rmSync(dir, { recursive: true, force: true }))

    return dir
  })
  /**
   * This machine with nothing of distributed-sbx on it but the doctor, the
   * release served on loopback as GitHub serves one, and a TPM2 as far as
   * systemd-creds says. No user manager runs for the operator: the suite is
   * not a login session, and starting one is the install's.
   */
  .extend('gitHub', { scope: 'file' }, async ({ dir }, { onCleanup }) => {
    const released = handedRelease(dir)
    const published = await publishRelease(TAG, released)
    onCleanup(() => published.close())
    const gitHub = published.url

    const on = machine(gitHub)
    await requireNoNode(on, ['distributed-node', 'distributed-hubd', 'distributed-doctor'])
    await on.sh(
      `sudo env DEBIAN_FRONTEND=noninteractive apt-get install -y ${join(released, `distributed-doctor_${VERSION}_amd64.deb`)}`,
    )

    // The real systemd-creds is what the stand-in hands the seal to, and it
    // must be where the stand-in calls it.
    await on.sh('test -x /usr/bin/systemd-creds')
    // Through cat, never /dev/stdin: node hands a child its input on a socket,
    // and opening a socket through /proc fails with ENXIO.
    await on.sh(
      'sudo sh -c "cat > /usr/local/bin/systemd-creds && chmod 0755 /usr/local/bin/systemd-creds"',
      SYSTEMD_CREDS,
    )
    expect((await on.sh('command -v systemd-creds')).trim()).toBe('/usr/local/bin/systemd-creds')
    expect((await on.sh('sudo sh -c "command -v systemd-creds"')).trim()).toBe(
      '/usr/local/bin/systemd-creds',
    )

    // Asserted rather than assumed: with a manager already running the
    // wizard asks about lingering, and this suite answers as if it does not.
    expect((await on.sh('systemctl --user is-system-running 2>&1 || true')).trim()).not.toMatch(
      /^(running|degraded|starting)$/,
    )

    return gitHub
  })

describe('the doctor installing everything on the machine it is on', () => {
  test('asks, installs, and finds the machine healthy', async ({ gitHub }) => {
    const on = machine(gitHub)
    expect((await on.sh('distributed-doctor --version')).trim()).toBe(VERSION)

    const wizard = atATerminal('distributed-doctor install', gitHub)
    await wizard.shows(`Install distributed-sbx ${VERSION}`)

    // Everything, only this machine: the five answers, every one but the
    // password the one Enter picks. Lingering is not asked: with no user
    // manager it is what starts one, so it is done.
    await answer(wizard, 'What should this machine run?', '\r')
    await answer(wizard, 'Who reaches this hub?', '\r')
    await answer(wizard, "Choose the hub's password", `${PASSWORD}\r`)
    await focusedOn(wizard, 'Again')
    wizard.type(`${PASSWORD}\r`)
    await answer(wizard, 'Relay for topic apps', '\r')
    await answer(wizard, 'Run the node as', '\r')
    await answer(wizard, 'Where do checkouts go?', '\r')

    const review = await wizard.shows('This will:')
    expect(review).toContain(`distributed-hubd, distributed-node ${VERSION}`)
    expect(review).toMatch(/app +not in this release for this machine, so not installed/)
    expect(review).toMatch(/hub +system service, only this machine/)
    expect(review).toMatch(/node +user service, checkouts in ~\/projects/)
    expect(review).toMatch(/node +start at boot/)
    expect(review).not.toContain('Start the node when the machine boots?')
    expect(review).not.toContain('✗')
    // Install is what Enter picks on a review that allows it.
    await answer(wizard, 'Install', '\r')

    const done = await wizard.shows('Next:', INSTALL_TIMEOUT).catch(async (cause: Error) => {
      throw new Error(`${cause.message}\n${await on.journal()}`, { cause })
    })
    // Findings are the check's below, which says what they are; 2 would be
    // a failed step or a problem, and 3 the doctor itself failing.
    const code = await wizard.exited
    expect([0, 1], done).toContain(code)
    for (const line of [
      '✓ hub configured',
      '✓ hub started',
      '✓ hub password set',
      '✓ hub relay on proxy.distributed.localhost:29300',
      '✓ node enrolled with the hub on this machine',
      '✓ node starts at boot',
      '✓ Installed.',
      "The hub's recovery code: ",
      'Next: open the app and sign in with the password you chose.',
    ]) {
      expect(done, done).toContain(line)
    }

    // The doctor's own check, as JSON, as the operator with no terminal —
    // once the node, started last, has reached the hub.
    const checked = await until(
      async () => {
        const report = JSON.parse(await on.sh('distributed-doctor check --json; true')) as Checked
        const node = report.installations.find((found) => found.component === 'node')

        return node?.runtime?.connected ? report : undefined
      },
      CONNECT_TIMEOUT,
      'the installed node to reach the installed hub',
    )
    const summary = JSON.stringify(checked, null, 2)
    expect(
      checked.results.filter((found) => found.status === 'fail' || found.status === 'skip'),
      summary,
    ).toEqual([])
    const node = checked.installations.find((found) => found.component === 'node')
    const hub = checked.installations.find((found) => found.component === 'hubd')
    expect(node, summary).toMatchObject({
      present: true,
      version: VERSION,
      service: { active: 'user' },
      runtime: { running: true, connected: true },
    })
    expect(hub, summary).toMatchObject({
      present: true,
      version: VERSION,
      service: { active: 'system' },
      runtime: { running: true },
    })
    expect(
      checked.results.map((found) => found.check),
      summary,
    ).toContain('hubd.database.schema')

    // The password typed into the wizard is the hub's.
    const login = await fetch(`${HUB_URL}/api/auth/password`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ password: PASSWORD }),
    })
    expect(login.status).toBe(200)

    // Lingering is on, so the node outlives this session.
    expect((await on.sh('loginctl show-user "$USER" --property=Linger')).trim()).toBe('Linger=yes')
  })
})
