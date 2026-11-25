import { copyFileSync, existsSync, mkdirSync, mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

import { test as base, describe, expect } from 'vitest'
import { type RunningHub, startHub } from '../e2e/hubd.ts'
import {
  installNode,
  type Machine,
  machine,
  publishRelease,
  requireNoNode,
  until,
} from './machine.ts'

/**
 * The doctor moving a real machine from one release to the next.
 *
 * Every other test of `distributed-doctor update` runs against a fixture: a
 * temporary directory standing in for a machine, and recorded answers standing
 * in for apt, systemctl and gh. That proves the sequence. It cannot prove the
 * thing an operator does, which is run the packaged doctor on a machine where
 * apt is apt, the unit is a unit the user manager owns, and the binary the
 * doctor replaces is the one it is running from — and then see the node come
 * back to the hub as the new version.
 *
 * Nor can a deb smoke test in a container: there the doctor reads every
 * component as container-owned and plans, correctly, to do nothing. So this
 * runs on the machine it is on — a disposable machine, thrown away afterwards,
 * so nothing is uninstalled (`machine.ts`).
 *
 * Two releases of this tree, differing in nothing but the version stamped into
 * the binaries, are handed in: `make e2e-update-releases` builds both into the
 * directory DISTRIBUTED_UPDATE_RELEASES names. The machine is installed from the
 * first, and the second is put where a stand-in `gh` finds it. The doctor is then told to
 * update — it replaces itself first and hands over to the new one, moves the
 * node through apt and restarts it through the operator's own user manager,
 * moves the hub through apt and leaves it alone because nothing runs it, and
 * checks the machine again.
 *
 * The hub daemon is installed and not set up: `distributed-hubd setup` seals
 * the hub's key to a TPM. What its presence proves is that a component nothing
 * runs is moved and not started. A final test then starts that packaged hub as
 * a system service with a plaintext test DEK and moves it again as the
 * operator: SQLite, sudo, the package and the system unit are all real.
 *
 * gh is a script. The real one needs a login and a repository with the release
 * on it, and what this suite is about is what the doctor does once gh has
 * answered; the answer is the shape the real gh gives — the same `--json
 * tagName,assets` document, the same `release download` arguments.
 *
 * No credential: nothing here talks to a model or to GitHub.
 */

/** How long the node has to appear in the hub once its unit is up. */
const ENROLL_TIMEOUT = 90_000

/** How long a restarted node has to come back to the hub at its new version. */
const RETURN_TIMEOUT = 120_000

/**
 * The two releases, as the doctor will compare them: semver with build
 * metadata, which is the shape a build away from a tag has. The metadata is
 * ignored by the comparison, so the patch number is what makes one newer.
 */
const OLD = '0.0.1+e2e'
const NEW = '0.0.2+e2e'

/** The name the doctor resolves and downloads by. */
const TAG = `v${NEW}`

/** The packaged system hub's database and default loopback listener. */
const SYSTEM_HUB_DB = '/var/lib/distributed-hubd/hub.db'
const SYSTEM_HUB_URL = 'http://127.0.0.1:29300'

/** The components a release carries, in the order the doctor moves them. */
const COMPONENTS = ['doctor', 'node', 'hubd']

/** What a .deb of a component is called at a version, as `packaging/debs.sh` names it. */
function deb(component: string, version: string): string {
  return `distributed-${component}_${version}_amd64.deb`
}

/**
 * The directory holding both releases' packages, asserted whole: a missing
 * package is a build that did not happen, not a test to skip.
 */
function handedReleases(): string {
  const dir = process.env.DISTRIBUTED_UPDATE_RELEASES ?? ''
  if (dir === '') {
    throw new Error(
      'this suite needs DISTRIBUTED_UPDATE_RELEASES: the directory `make e2e-update-releases` ' +
        `fills with the rehearsal packages at ${OLD} and ${NEW}`,
    )
  }
  const missing = [OLD, NEW].flatMap((version) =>
    COMPONENTS.map((component) => deb(component, version)).filter(
      (name) => !existsSync(join(dir, name)),
    ),
  )
  if (missing.length > 0) {
    throw new Error(`DISTRIBUTED_UPDATE_RELEASES names ${dir}, which lacks ${missing.join(', ')}`)
  }

  return dir
}

const test = base
  // biome-ignore lint/correctness/noEmptyPattern: the empty pattern is the declaration
  .extend('dir', { scope: 'file' }, async ({}, { onCleanup }) => {
    const dir = mkdtempSync(join(tmpdir(), 'distributed-doctor-update-'))
    onCleanup(() => rmSync(dir, { recursive: true, force: true }))

    return dir
  })
  /**
   * The two releases, handed in, and the newer one published where the
   * stand-in gh finds it.
   */
  .extend('releases', { scope: 'file' }, async ({ dir }) => {
    const old = handedReleases()
    const next = join(dir, 'release')
    mkdirSync(next)
    for (const component of COMPONENTS) {
      copyFileSync(join(old, deb(component, NEW)), join(next, deb(component, NEW)))
    }

    return { old, next, bin: publishRelease(dir, TAG, next) }
  })
  .extend('hub', { scope: 'file' }, async ({ dir }, { onCleanup }) => {
    const hub = await startHub({ dir })
    onCleanup(() => hub.stop())

    return hub
  })
  /**
   * This machine at the old release: the node enrolled and running as the
   * operator, the hub daemon and the doctor installed beside it, and the
   * stand-in gh first on the operator's PATH.
   */
  .extend('machine', { scope: 'file' }, async ({ hub, releases }) => {
    const on = machine(releases.bin)
    await requireNoNode(on, ['distributed-node', 'distributed-hubd', 'distributed-doctor'])

    const { token } = await hub.api.issueEnrollmentToken()
    await installNode(on, {
      deb: join(releases.old, deb('node', OLD)),
      hub: `ws://127.0.0.1:${hub.port}/enroll`,
      enrollToken: token,
      name: 'the-machine-being-updated',
    })

    // The other two packages of the old release, through apt as the node was.
    // The hub is installed and not set up, on purpose — see the file comment.
    for (const component of ['hubd', 'doctor']) {
      await on.sh(
        `sudo env DEBIAN_FRONTEND=noninteractive apt-get install -y ${join(releases.old, deb(component, OLD))}`,
      )
    }

    return { ...on, id: await enrolled(on, hub) }
  })

async function enrolled(on: Machine, hub: RunningHub): Promise<string> {
  try {
    const node = await until(
      async () => (await hub.api.nodes()).find((listed) => listed.connected),
      ENROLL_TIMEOUT,
      'the node to enroll',
    )

    return node.id
  } catch (cause) {
    throw new Error(`${(cause as Error).message}\n${await on.journal()}`, { cause })
  }
}

/** versions is what each installed binary says it is. */
async function versions(on: Machine): Promise<Record<string, string>> {
  const out: Record<string, string> = {}
  for (const component of ['node', 'hubd', 'doctor']) {
    out[component] = (await on.sh(`/usr/bin/distributed-${component} --version`)).trim()
  }

  return out
}

async function systemHubAt(on: Machine, version: string): Promise<void> {
  await until(
    async () => {
      const said = await on.sh(
        'python3 -',
        `import json, urllib.error, urllib.request
try:
    with urllib.request.urlopen('${SYSTEM_HUB_URL}/api/hub/hello', timeout=2) as response:
        print(json.load(response)['version'])
except urllib.error.URLError as error:
    if not isinstance(error.reason, ConnectionRefusedError):
        raise
    print('starting')
`,
      )
      return said.trim() === version ? true : undefined
    },
    RETURN_TIMEOUT,
    `the system hub to serve at ${version}`,
  )
}

/** What `distributed-doctor check --json` answers, as far as these tests read it. */
interface Checked {
  results: { check: string; status: string }[]
}

/** What `distributed-doctor update --json` answers, as far as these tests read it. */
interface Updated {
  handoff?: string
  done: { component?: string; did: string; why: string }[]
}

/**
 * The documents an update wrote, in order. A doctor that hands over writes its
 * own and the new one writes the rest to the same stream; each starts with a
 * `{` at the start of a line, which nothing inside an indented document does.
 */
function documents(said: string): Updated[] {
  return said
    .split(/^(?=\{)/m)
    .filter((document) => document.trim() !== '')
    .map((document) => JSON.parse(document) as Updated)
}

describe('the doctor updating the machine it is on', () => {
  test('starts from the old release, with the node enrolled', async ({ hub, machine }) => {
    expect(await versions(machine)).toEqual({ node: OLD, hubd: OLD, doctor: OLD })

    const nodes = await hub.api.nodes()
    expect(nodes).toHaveLength(1)
    expect(nodes[0]).toMatchObject({ id: machine.id, connected: true, version: OLD })
  })

  test('plans the move before making it', async ({ machine }) => {
    const plan = await machine.sh(`distributed-doctor update --check --release ${TAG} --json`)
    const parsed = JSON.parse(plan) as {
      release: string
      steps: {
        component: string
        installed: string
        target: string
        changes: boolean
        asset: string
      }[]
    }

    expect(parsed.release).toBe(TAG)
    // The doctor first, then the daemons, every one of them a .deb through apt.
    expect(parsed.steps.map((step) => step.component)).toEqual(['doctor', 'node', 'hubd'])
    for (const step of parsed.steps) {
      expect(step).toMatchObject({
        installed: OLD,
        target: NEW,
        changes: true,
        asset: deb(step.component, NEW),
      })
    }
  })

  test('moves every component, restarts the node, and the node comes back as the new release', async ({
    hub,
    machine,
  }) => {
    // As the operator, with no terminal to ask, so --yes is the agreement.
    //
    // The exit status and the report are both read: 3 is the command itself
    // failing, and a check that fails afterwards is a machine the update left
    // wrong. The node dials the hub on loopback, so `node.hub.scheme` passes.
    const said = await machine.sh(
      `distributed-doctor update --yes --json --release ${TAG} > /tmp/update.json 2>/tmp/update.log; echo "exit=$?"; cat /tmp/update.log /tmp/update.json`,
    )
    expect(said, said).toMatch(/^exit=[01]$/m)
    const updates = documents(await machine.sh('cat /tmp/update.json'))
    expect(
      updates.flatMap((update) => update.done).filter((done) => done.did === 'failed'),
      said,
    ).toEqual([])
    const after = JSON.parse(await machine.sh('distributed-doctor check --json; true')) as Checked
    expect(
      after.results.filter((found) => found.status === 'fail').map((found) => found.check),
      said,
    ).toEqual([])

    // The old doctor handed over, and the new one finished. What the machine
    // holds now is the release, all of it.
    expect(
      updates.map((update) => update.handoff),
      said,
    ).toEqual(['/usr/bin/distributed-doctor', undefined])
    expect(await versions(machine)).toEqual({ node: NEW, hubd: NEW, doctor: NEW })

    // The node was restarted through the operator's own manager and is
    // serving again — which the hub is the witness to.
    expect((await machine.sh('systemctl --user is-active distributed-node')).trim()).toBe('active')
    const back = await until(
      async () =>
        (await hub.api.nodes()).find(
          (listed) => listed.id === machine.id && listed.connected && listed.version === NEW,
        ),
      RETURN_TIMEOUT,
      `the node to come back at ${NEW}`,
    )
    expect(back.id).toBe(machine.id)

    // The hub daemon was moved and, because nothing runs it, not started.
    expect(
      updates[1]?.done.filter((done) => done.component === 'hubd'),
      said,
    ).toEqual([
      { component: 'hubd', did: 'applied', why: `${NEW}, left stopped: no service is turned on` },
    ])
    expect(
      (await machine.sh('systemctl --user is-active distributed-hubd || true')).trim(),
    ).not.toBe('active')

    // And a second plan finds nothing left to do.
    const again = JSON.parse(
      await machine.sh(`distributed-doctor update --check --release ${TAG} --json`),
    ) as { steps: { changes: boolean }[] }
    expect(again.steps.every((step) => !step.changes)).toBe(true)
  })

  test('backs up a protected live system hub through sudo while updating as the operator', async ({
    machine,
    releases,
  }) => {
    await machine.sh(
      `sudo env DEBIAN_FRONTEND=noninteractive apt-get install -y --allow-downgrades ${join(releases.old, deb('hubd', OLD))}`,
    )
    await machine.sh(
      'sudo install -d -m 0700 -o distributed-hub -g distributed-hub /var/lib/distributed-hubd',
    )
    await machine.sh(
      'sudo -u distributed-hub python3 -',
      `import os
with open('/var/lib/distributed-hubd/hub.dek', 'xb') as key:
    os.fchmod(key.fileno(), 0o600)
    key.write(os.urandom(32))
`,
    )
    await machine.sh(
      'sudo tee /etc/distributed/hubd.env > /dev/null',
      `DISTRIBUTED_DB=${SYSTEM_HUB_DB}
DISTRIBUTED_ADDR=127.0.0.1:29300
DISTRIBUTED_ORIGINS=https://app.example
DISTRIBUTED_PUBLIC_URL=https://hub.example
DISTRIBUTED_HUB_DEK=/var/lib/distributed-hubd/hub.dek
`,
    )
    await machine.sh('sudo systemctl enable --now distributed-hubd')
    await systemHubAt(machine, OLD)

    await machine.sh(
      'sudo -u distributed-hub python3 -',
      `import os, sqlite3
db = sqlite3.connect('file:${SYSTEM_HUB_DB}?mode=rw', uri=True)
assert db.execute('PRAGMA journal_mode').fetchone()[0] == 'wal'
db.execute('PRAGMA wal_autocheckpoint=0')
db.execute('CREATE TABLE doctor_backup_probe (value TEXT)')
db.execute("INSERT INTO doctor_backup_probe VALUES ('before update')")
db.commit()
assert os.stat('${SYSTEM_HUB_DB}-wal').st_size > 0
main = sqlite3.connect('file:${SYSTEM_HUB_DB}?immutable=1', uri=True)
assert main.execute("SELECT count(*) FROM sqlite_master WHERE name = 'doctor_backup_probe'").fetchone()[0] == 0
`,
    )
    // Assert the exact privilege mismatch before the update, including stat
    // of its destination. Otherwise a test running as root would pass the bug.
    const access = await machine.sh(
      'python3 -',
      `import os
assert os.geteuid() != 0
try:
    os.stat('${SYSTEM_HUB_DB}.before-${NEW}')
except PermissionError:
    print('permission denied')
else:
    raise AssertionError('the operator can inspect the protected backup')
`,
    )
    expect(access.trim()).toBe('permission denied')

    // Findings are not this test's subject — the system hub's placeholder
    // origins may draw one — so only the command failing (3) fails it.
    const said = await machine.sh(
      `distributed-doctor update --yes --release ${TAG} > /tmp/system-update.log 2>&1; echo "exit=$?"; cat /tmp/system-update.log`,
    )
    expect(said, said).toMatch(/^exit=[012]$/m)
    expect(await versions(machine)).toEqual({ node: NEW, hubd: NEW, doctor: NEW })
    await systemHubAt(machine, NEW)
    // The system unit the operator enabled is still enabled: the package's own
    // upgrade did not turn it off. A package's prerm speaks to the system
    // manager and never to the operator's, so a system unit is the only scope
    // it could break.
    expect((await machine.sh('systemctl is-enabled distributed-hubd')).trim()).toBe('enabled')
    expect((await machine.sh('systemctl --user is-active distributed-node')).trim()).toBe('active')

    // Started under sudo, the doctor runs itself again as the operator and
    // reads the system hub through its privileged child — so the database is
    // checked, and nothing is left unchecked.
    const checked = JSON.parse(
      await machine.sh('sudo distributed-doctor check --json; true'),
    ) as Checked
    const summary = JSON.stringify(checked.results)
    expect(
      checked.results.map((found) => found.check),
      summary,
    ).toContain('hubd.database.schema')
    expect(
      checked.results.filter((found) => found.status === 'skip'),
      summary,
    ).toEqual([])

    const backup = `${SYSTEM_HUB_DB}.before-${NEW}`
    await machine.sh(
      'sudo python3 -',
      `import os, sqlite3, stat
info = os.stat('${backup}')
assert info.st_uid == 0
assert stat.S_IMODE(info.st_mode) == 0o600
snapshot = sqlite3.connect('file:${backup}?mode=ro', uri=True)
assert snapshot.execute('PRAGMA integrity_check').fetchone()[0] == 'ok'
assert snapshot.execute('PRAGMA user_version').fetchone()[0] > 0
assert snapshot.execute('SELECT value FROM doctor_backup_probe').fetchall() == [('before update',)]
live = sqlite3.connect('file:${SYSTEM_HUB_DB}?mode=rw', uri=True)
live.execute("INSERT INTO doctor_backup_probe VALUES ('after update')")
live.commit()
`,
    )
    const first = await machine.sh(`sudo sha256sum ${backup}`)
    const retry = await machine.sh(
      `sudo /usr/bin/distributed-doctor backup-hub-database -- ${SYSTEM_HUB_DB} ${TAG}`,
    )
    expect(retry).toContain('earlier attempt is kept')
    expect(await machine.sh(`sudo sha256sum ${backup}`)).toBe(first)
  })
})
