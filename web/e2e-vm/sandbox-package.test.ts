import { existsSync, mkdtempSync, rmSync } from 'node:fs'
import { homedir, tmpdir } from 'node:os'
import { join, resolve } from 'node:path'

import { test as base, describe, expect } from 'vitest'
import { type RunningHub, startHub } from '../e2e/hubd.ts'
import type { TopicLifecycle } from '../src/api/protocol.ts'
import type { Attachment } from '../src/ui/terminal.ts'
import { ran, still, type Viewer, viewer } from './driving.ts'
import {
  installNode,
  type Machine,
  machine,
  requireInstalled,
  requireNoNode,
  until,
} from './machine.ts'
import { type Secret, Vault } from './secrets.ts'

/**
 * The packaged smoke: the node's .deb, installed on a real machine the way an
 * operator installs it, sandboxing a topic.
 *
 * The other real-VM suites are Go tests linked against the runtime by the test
 * binary's own build tags. This one installs the release artifact — the tagged
 * cgo node, the guest filesystem image and the fork runtime, with maintainer
 * scripts and a user unit — and then asks that node, through the hub, to
 * sandbox a topic. Nothing here can pass on a binary a test built for itself.
 *
 * The machine is the one the suite runs on: a CI runner guest, a fresh
 * Ubuntu microVM per CI job with systemd as PID 1 and a /dev/kvm of its own.
 * The node runs as the runner user's systemd user unit, the unit
 * docs/manual-install.md recommends. Nothing is uninstalled afterwards: the guest is thrown away with
 * the job (`machine.ts`).
 *
 * The package comes from `DISTRIBUTED_NODE_DEB`.
 *
 * Linux amd64 only.
 */

/** How long the node has to appear in the hub once its unit is up. */
const ENROLL_TIMEOUT = 90_000

/**
 * How long a sandboxed topic gets to become a ready guest environment: pulling
 * the default sandbox image from the registry, booting a microVM, cloning a private
 * repository into it over https, and running the project's setup. On a cold
 * runner the pull alone is most of it.
 */
const PREPARE_TIMEOUT = 20 * 60_000

/** How long a denial has to travel from the fork runtime to the hub's database. */
const DENIAL_TIMEOUT = 3 * 60_000

/**
 * The project the topic is about.
 *
 * A real private https repository, because a sandboxed topic clones from its
 * host checkout's `origin` and the node refuses an origin that is not https.
 * The clone into the microVM lands only if the project's credential reached
 * github.com.
 */
const REPO = 'SvenAndBits/distributed-sbx'

/** The node's default project directory, GitHub instance folder and full namespace (IDL 0051). */
const CHECKOUT = join(homedir(), 'projects', 'github.com', REPO)

/**
 * A destination the project's config does not allow, used to provoke a denial.
 *
 * A real name, because DNS is allowed inside the sandbox and the denial this
 * suite is about is the TCP connect being dropped. A name that does not resolve
 * fails in the resolver and produces no deny event at all.
 */
const DENIED = 'example.com'

/**
 * The project's sandbox configuration, planted untracked in the checkout —
 * local, gitignored configuration in the host checkout is authoritative.
 *
 * No `image`, so the node selects the release default image and the hub's
 * registry credential is what opens it: the shipped path. No `network.allow`,
 * so `DENIED` is refused.
 */
function config(): string {
  return `# Written by web/e2e-vm/sandbox-package.test.ts. Not committed.
cpus: 2
memory: 3072
setup:
  - git --version
`
}

/**
 * enrolled waits for the node to introduce itself, and quotes its journal if it
 * never does: the assertion can only report that nothing arrived, and the
 * reason is always in the node's own log.
 */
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

/**
 * What the node says about its own ability to sandbox anything, asked inside
 * the user manager the daemon runs under — so the answer is about the daemon's
 * own credentials and environment rather than the test's.
 */
async function capability(on: Machine): Promise<Record<string, string>> {
  const said = await on.sh(
    'systemd-run --user --pipe --wait --quiet /usr/bin/distributed-node sandbox-capability',
  )
  const report: Record<string, string> = {}
  for (const line of said.split('\n')) {
    const [name, ...rest] = line.split(':')
    if (name !== undefined && rest.length > 0) report[name.trim()] = rest.join(':').trim()
  }

  return report
}

/**
 * What the node and the runtime said, for a path that is already failing.
 *
 * The sandbox process is not the node's to speak for: the SDK spawns it
 * detached and it writes its own `runtime.log`, kernel console and
 * `boot-error.json` into the sandbox's directory under the node's log
 * directory, which outlives the sandbox. A microVM that died reaches the hub as a
 * signal number and nothing else, so the account of what it was doing is these
 * files, the node's journal and the machine's memory.
 *
 * Best-effort: a read that also fails must not replace the failure it was
 * called to explain.
 */
async function runtimeSaid(on: Machine, vault: Vault): Promise<string> {
  const diagnostic = await on
    .sh(
      `set -u
       runtime_home="$HOME/.distributed/data/runtime"
       for dir in "$HOME/.distributed/data/logs"/*; do
         [ -d "$dir" ] || continue
         for file in "$dir"/boot-error.json "$dir"/runtime.log "$dir"/kernel.log; do
           [ -f "$file" ] || continue
           echo "--- $file"
           tail -c 20000 "$file"
           echo
         done
       done
       echo "--- what the runtime still has"
       MSB_HOME="$runtime_home" MSB_LIBKRUNFW_PATH=/usr/lib/distributed/runtime/lib/libkrunfw.so.5 \
         /usr/lib/distributed/runtime/bin/msb ls 2>&1 || true
       echo "--- what the node was doing"
       sudo journalctl --no-pager --lines 80 _SYSTEMD_USER_UNIT=distributed-node.service
       echo "--- what the kernel saw"
       sudo dmesg | tail -60
       echo "--- what the machine had left"
       free -m`,
    )
    .catch((cause: Error) => `the machine could not be asked what happened: ${cause.message}`)

  return vault.redact(diagnostic)
}

const test = base
  // Vitest reads the destructuring pattern to know what a fixture depends on,
  // so this one has to say out loud that it depends on nothing.
  // biome-ignore lint/correctness/noEmptyPattern: the empty pattern is the declaration
  .extend('dir', { scope: 'file' }, async ({}, { onCleanup }) => {
    const dir = mkdtempSync(join(tmpdir(), 'distributed-sandbox-package-'))
    onCleanup(() => rmSync(dir, { recursive: true, force: true }))

    return dir
  })
  /**
   * The package under test and the credentials the suite cannot run without,
   * checked before anything is installed and named together when missing, so
   * whoever sets this up learns the whole list the first time.
   *
   * The GitHub token opens the private repository. The ghcr.io pair
   * authenticates the default sandbox image. No stub and no skip.
   */
  // biome-ignore lint/correctness/noEmptyPattern: the empty pattern is the declaration
  .extend('secrets', { scope: 'file' }, async ({}) => {
    const need = {
      github: 'DISTRIBUTED_GITHUB_TOKEN',
      registryUser: 'DISTRIBUTED_GHCR_USER_NAME',
      registryToken: 'DISTRIBUTED_GHCR_PAT',
    }
    const found = Object.entries(need).map(([as, name]) => [as, process.env[name] ?? ''] as const)
    const missing = found
      .filter(([, value]) => value === '')
      .map(([as]) => need[as as keyof typeof need] as string)
    const deb = process.env.DISTRIBUTED_NODE_DEB ?? ''
    if (deb === '') missing.push('DISTRIBUTED_NODE_DEB')

    if (missing.length > 0) {
      throw new Error(
        `this suite needs ${missing.join(', ')} and they are not set. It installs the ` +
          'sandbox-capable node package, clones a private repository into a microVM and pulls ' +
          'the default sandbox image from the real registry.',
      )
    }
    if (!existsSync(deb)) {
      throw new Error(`DISTRIBUTED_NODE_DEB names ${deb}, and there is no file there`)
    }

    // Every credential into the vault: each is real and each reaches a shell
    // or a screen this suite quotes on failure.
    const vault = new Vault()
    const held = Object.fromEntries(
      found.map(([as, value]) => [as, vault.keep(need[as as keyof typeof need], value)]),
    ) as Record<keyof typeof need, Secret>

    return { ...held, vault, deb: resolve(deb) }
  })
  /**
   * The shipped hub, on loopback, holding the credentials a sandboxed topic
   * needs from it, stored the way an operator stores them: through Settings
   * and through the project's credential route. None is ever passed to the
   * node by this test.
   */
  .extend('hub', { scope: 'file' }, async ({ dir, secrets }, { onCleanup }) => {
    const hub = await startHub({ dir })
    onCleanup(() => hub.stop())

    await hub.api.linkGithub(secrets.github.reveal())
    // Validated against the real registry on the way in, so a revoked pair
    // fails here rather than inside a preparation that cannot pull.
    await hub.api.setRegistryCredential(
      'ghcr.io',
      secrets.registryUser.reveal(),
      secrets.registryToken.reveal(),
    )
    const catalog = await hub.api.repositories()
    const repository = catalog.repositories.find(
      (one) => one.provider === 'github' && one.namespace === REPO,
    )
    if (repository === undefined) throw new Error(`Project catalog does not contain ${REPO}`)
    await hub.api.setProjectCredential(String(repository.projectId), secrets.github.reveal())

    return hub
  })
  /**
   * This machine, with the package installed and the node running as the
   * operator's user unit, enrolled with the hub above.
   */
  .extend('node', { scope: 'file' }, async ({ hub, secrets }) => {
    const on = machine()
    await requireNoNode(on, ['distributed-node'])
    // Defends `capability`: `systemd-run --user --wait` talks to the user
    // manager over the user bus, which only dbus-user-session provides.
    await requireInstalled(
      on,
      'dbus-user-session',
      'systemd-run --user, which asks the node about itself, needs the user bus',
    )

    const { token } = await hub.api.issueEnrollmentToken()
    await installNode(on, {
      deb: secrets.deb,
      hub: `ws://127.0.0.1:${hub.port}/enroll`,
      enrollToken: token,
      name: 'the-packaged-node',
    })

    return { on, id: await enrolled(on, hub) }
  })
  /**
   * The project on this machine: a real checkout of a real private repository,
   * with the sandbox configuration beside it.
   *
   * Cloned by the test, because a checkout that is already there is the node's
   * own first case — "used as-is when present". The credential goes in over
   * stdin to a mode-600 temporary credential-store file, so git's arguments and
   * the checkout's origin carry only the plain https URL; an origin carrying
   * credentials would be refused by the node.
   */
  .extend('project', { scope: 'file' }, async ({ node, secrets }) => {
    await node.on.sh(
      `set -eu
       credential="$(mktemp)"
       trap 'rm -f "$credential"' EXIT
       chmod 600 "$credential"
       cat > "$credential"
       git -c credential.helper= -c "credential.helper=store --file=$credential" \
         clone --depth 1 --quiet https://github.com/${REPO}.git ${CHECKOUT}
       mkdir -p ${CHECKOUT}/.distributed`,
      `https://x-access-token:${secrets.github.reveal()}@github.com\n`,
    )
    await node.on.sh(`cat > ${CHECKOUT}/.distributed/sandbox.yaml`, config())

    return CHECKOUT
  })
  /**
   * The topic, prepared: a real microVM from the default sandbox image, with
   * the repository cloned into it and the project's setup run.
   *
   * Created the way the dialog creates one — probe, topic, wait on the hub's
   * durable lifecycle. One topic for the file: every test below
   * is about the same guest.
   */
  .extend('topic', { scope: 'file' }, async ({ hub, node, project, secrets }) => {
    const catalog = await hub.api.repositories()
    const repository = catalog.repositories.find(
      (one) => one.provider === 'github' && one.namespace === REPO,
    )
    if (repository === undefined) throw new Error(`Project catalog does not contain ${REPO}`)
    const probe = await hub.api.probeSandbox(node.id, String(repository.projectId), true)
    if (!('capable' in probe) || !probe.capable || !probe.eligible) {
      throw new Error(
        `the node will not sandbox ${REPO}: ${JSON.stringify(probe)}\n` +
          `checkout at ${project}\n${(await capability(node.on)).reason ?? ''}`,
      )
    }
    expect(probe.dir, 'the probe must reuse the checkout holding the local config').toBe(project)

    // Pinned to the current version of the combined default image, the way the
    // dialog pins a new topic.
    const images = await hub.api.sandboxImages()
    const topic = await hub.api.createTopic({
      nodeId: node.id,
      name: 'sandboxed from the package',
      projectId: repository.projectId,
      dir: project,
      imageTag: images.current,
    })

    let ready: TopicLifecycle
    try {
      ready = await until(
        async () => {
          const lifecycle = await hub.api.topicLifecycle(topic.id)
          if (lifecycle === undefined) {
            throw new Error('the project-backed topic has no durable lifecycle')
          }
          if (lifecycle.state === 'failed') {
            const failure = lifecycle.failure ?? lifecycle.operation?.failure
            throw new Error(
              `preparing the sandbox failed: ${failure?.message ?? 'no reason given'}\n` +
                `last phase ${failure?.phase ?? lifecycle.operation?.phase ?? '?'}`,
            )
          }

          return lifecycle.state === 'ready' ? lifecycle : undefined
        },
        PREPARE_TIMEOUT,
        'the sandboxed topic lifecycle to become ready',
      )
    } catch (cause) {
      throw new Error(
        secrets.vault.redact(
          `${(cause as Error).message}\n${await runtimeSaid(node.on, secrets.vault)}`,
        ),
      )
    }

    return { id: topic.id, ready }
  })
  /**
   * A terminal on the topic — a shell inside the microVM — opened through the
   * hub the way the app opens one.
   */
  .extend('shell', { scope: 'test' }, async ({ hub, node, secrets, topic }, { onCleanup }) => {
    const open: Attachment[] = []
    onCleanup(() => {
      for (const attachment of open) attachment.close()
    })

    return async (): Promise<Viewer> => {
      const terminal = await hub.api.openTerminal(topic.id).catch(async (cause: Error) => {
        throw new Error(
          secrets.vault.redact(`${cause.message}\n${await runtimeSaid(node.on, secrets.vault)}`),
        )
      })
      const view = viewer(
        await hub.api.terminalAttachUrl(node.id, terminal.id),
        open,
        secrets.vault,
      )

      // A shell draws a prompt and stops, so settling is how this knows the
      // guest is ready to be typed at.
      await still(() => view.screen(), 'the guest shell to draw a prompt')

      return view
    }
  })

describe('the node package, sandboxing a topic on the machine it is installed on', () => {
  /**
   * Installed through apt and running as the operator's user unit: the
   * package's unit, its config file and lingering, as docs/manual-install.md has them.
   */
  test('installs, and runs as the user unit', async ({ hub, node }) => {
    expect((await node.on.sh('systemctl --user is-active distributed-node')).trim()).toBe('active')
    expect(await hub.api.nodes()).toEqual([
      expect.objectContaining({ id: node.id, connected: true }),
    ])
  })

  /**
   * The release claim about the package. `supported` is about the build: the
   * untagged static node answers "this build has no sandbox support".
   * `healthy` is about this machine: the runtime is complete and at the pinned
   * commit, the guest image is where the package put it, and `/dev/kvm` opens
   * for the account the daemon runs as.
   */
  test('reports itself able to sandbox a topic, from the installed package', async ({ node }) => {
    const said = await capability(node.on)

    expect(said, `sandbox-capability said:\n${JSON.stringify(said, null, 2)}`).toMatchObject({
      supported: 'true',
      healthy: 'true',
    })
  })

  /**
   * The fixture already had to reach `ready`; this names it as the acceptance,
   * so a broken preparation fails here rather than in a later test.
   */
  test('prepares a real microVM', async ({ topic }) => {
    expect(topic.ready.state).toBe('ready')
    expect(topic.ready.failure).toBeUndefined()
  })

  /**
   * A terminal on the topic, opened through the hub the way the app opens one,
   * runs a command inside the microVM. A keystroke coming back proves the PTY
   * path end to end; the output proves the command ran in the guest, in the
   * clone preparation made of the project's repository.
   */
  test('runs a command in a terminal inside the microVM', async ({ shell }) => {
    const view = await shell()

    view.type('echo typed-from-the-package')
    await view.shows('typed-from-the-package')
    // Ctrl-U clears the typed line, so the command below runs on its own.
    view.type('\u0015')

    const printed = await ran(
      view,
      'uname -s; git remote get-url origin',
      'the guest to run a command',
    )

    expect(printed.split('\n').map((line) => line.trim())).toEqual([
      'Linux',
      `https://github.com/${REPO}.git`,
    ])
  })

  /**
   * A denied destination, followed the whole way: the fork runtime observes
   * it, the node sums it, the tunnel carries it, and the hub keeps it — read
   * back from the hub's own route, the one the app's network panel reads.
   *
   * Counted per destination, because a window an earlier test opened against
   * something else can flush during this test. Provoked repeatedly, because a
   * single attempt that dies before the connect produces no event.
   */
  test('denies an unapproved destination, and the hub keeps it', async ({ hub, shell, topic }) => {
    const view = await shell()

    const counts = async (): Promise<Map<string, number>> => {
      const totals = new Map<string, number>()
      for (const host of (await hub.api.topicDenials(topic.id)).denials) {
        const destination = `${host.hostname || host.peer}:${host.port}`
        totals.set(destination, (totals.get(destination) ?? 0) + host.count)
      }
      return totals
    }

    const before = await counts()
    const provoke = async () => {
      await ran(
        view,
        `git -c http.sslVerify=false ls-remote https://${DENIED}/x.git 2>&1 | head -1; printf "(tried)"`,
        `the guest to try ${DENIED}`,
      )
    }

    await provoke()

    const destination = `${DENIED}:443`
    const grown = await until(
      async () => {
        const now = await counts()
        if ((now.get(destination) ?? 0) > (before.get(destination) ?? 0)) return now

        await provoke()

        return undefined
      },
      DENIAL_TIMEOUT,
      `${destination}'s denial count for this topic to rise after reaching for ${DENIED} — ` +
        `the loop is the fork runtime, the node, the tunnel and the hub's store`,
    )

    expect(grown.get(destination), `${destination} never reached the hub`).toBeGreaterThan(
      before.get(destination) ?? 0,
    )
  })
})
