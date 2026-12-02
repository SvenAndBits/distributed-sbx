import { useEffect, useRef, useState } from 'react'

import { ApiError, type HubClient } from '../api/client.ts'
import type { MCPOverrides } from '../api/mcp.ts'
import type { SandboxImages } from '../api/protocol.ts'
import type {
  Capability,
  NodeView,
  Overview,
  ProjectFavorite,
  ProjectIcon,
  ProjectNode,
  Repository,
  VaultSelection,
} from '../api/types.ts'
import { Details, Field, Modal, OptionList, Switch } from '../ui/kit.tsx'
import { machineName } from '../ui/machines.ts'
import { projectOrigin, projectsForTopic } from '../ui/projects.ts'
import { Rocket } from '../ui/rocket.tsx'
import { Select } from '../ui/select.tsx'
import { Skeleton } from '../ui/skeleton.tsx'
import { NewTopicMCP } from './mcp-screen.tsx'
import { NewTopicFleet } from './topic-fleet.tsx'
import {
  emptyVaultSelection,
  matchedRegistries,
  NewTopicVault,
  recheckedSelection,
  useTopicGoogleAccess,
  type VaultProbe,
} from './topic-vault.tsx'

/**
 * Starting a topic: a project, then the questions about its sandbox.
 *
 * The project is the only thing the operator has in mind when they start, and
 * it is the only question here that is a list of seventy-seven things. So it
 * takes a column of its own, and the short questions take the other.
 *
 * Down the right column the order is the order the hub needs the answers in:
 * the node first, because it is the node that fetches the project and says
 * whether it can sandbox it; then the image; then the integrations. Nothing is asked twice and nothing is derived out of order.
 *
 * Nothing on this screen explains itself. An option that can be chosen says
 * its name; one that cannot says why in two words, and where two words are
 * not enough there is a `Details` beside it with the machine's own message
 * and the one thing to do. The footer carries the one line that changes: what
 * the hub is doing, or what stopped it. So the dialog is the same shape in
 * every state, and a non-default answer never moves anything.
 *
 * There is no name to type. A topic is named after its directory, and renamed
 * in one click afterwards.
 */

/** What the caller needs in order to start the work. */
export interface Start {
  mcp?: boolean
  mcpOverrides?: MCPOverrides
  nodeId: string
  repo: string
  cwd: string
  /**
   * Whether this topic runs the managed Docker engine. Absent where
   * the operator left the switch as it opened: the hub's own default then
   * decides, and keeps deciding for as long as nobody says otherwise here.
   */
  docker?: boolean
  /** Whether the topic opens the destinations Claude Desktop's own Claude Code reaches. */
  claudeDesktop: boolean
  vault?: VaultSelection
  fleet?: string[]
  /** The sandbox image version the topic is pinned to for its life. */
  imageTag?: string
}

/**
 * The sandbox image versions this dialog has, for as long as it is open.
 *
 * Read once, when the dialog opens, and kept: the registry’s
 * answer does not change while somebody fills in a dialog, and a list that
 * re-read itself could move the option under the pointer.
 */
export type ImageChoice =
  | { state: 'loading' }
  | ({ state: 'listed' } & SandboxImages)
  | { state: 'refused'; error: string }

/**
 * What the Image field offers: the current version first, then every other
 * version the registry published, in the order the hub listed them.
 *
 * Current is an option rather than a badge because it is what the topic is
 * pinned to when nobody says otherwise, and it carries the version it resolves
 * to so the choice is never a promise about a moving tag. The version it
 * resolves to is not listed twice.
 */
export function imageOptions(listed: { current: string; versions: string[] }): {
  value: string
  label: string
}[] {
  return [
    { value: listed.current, label: `Current (${listed.current})` },
    ...listed.versions
      .filter((version) => version !== listed.current)
      .map((version) => ({ value: version, label: version })),
  ]
}

/** What there is to say about a problem, beyond the two words that name it. */
export interface Explanation {
  title: string
  /** The machine's own words, verbatim. */
  code?: string
  /** What it means and what to do about it. */
  text?: string
}

/** No project: a sandbox without a checkout. */
export const ADHOC = ''

/**
 * Where the probe of the selected node stands. Undefined for an ad-hoc topic —
 * no checkout, nothing to probe. Never cached or kept sticky:
 * a fresh probe runs on every dialog opening and on every node or project
 * change, because nodes and their local state differ between openings.
 */
export type Probe =
  | { state: 'probing' }
  | (VaultProbe & {
      state: 'answered'
      dir: string
      capable: boolean
      eligible: boolean
      /** Why the node cannot sandbox, in its own words, when it cannot. */
      reason: string
      /** The project's declared Dockerfile path, empty when it declares none. */
      dockerfile: string
      /** Whether this node could build that Dockerfile. */
      build: Capability | undefined
    })
  | { state: 'failed'; stage: string; error: string }

/**
 * Whether a topic for this project can run in a sandbox on this node, and
 * when it cannot, the two words that say why and whatever there is behind
 * them.
 *
 * Every reason is one the operator can act on, and the details say how: a
 * project that is not set up is shown the file to add; a config that could
 * not be read is shown the parser's own message; a node that cannot sandbox
 * is shown the capability report's reason. A probe that failed at the clone
 * is not here — it stops the whole dialog, and the footer says so.
 */
export function sandboxOffer(
  repo: string,
  node: NodeView | undefined,
  probe: Probe | undefined,
): { available: boolean; note?: string; wrong?: boolean; details?: Explanation } {
  if (node === undefined) return { available: false, note: 'needs a node' }
  // Caller validation: an ad-hoc topic needs a healthy sandbox node, not a checkout probe.
  if (repo === ADHOC) {
    return node.connected && node.health?.sandbox?.supported && node.health.sandbox.healthy
      ? { available: true }
      : { available: false, note: 'not on this node' }
  }
  if (probe === undefined || probe.state === 'probing') {
    return { available: false, note: 'checking…' }
  }
  if (probe.state === 'failed') {
    if (probe.stage === 'config read or parse') {
      return {
        available: false,
        note: 'config error',
        wrong: true,
        details: {
          title: 'Sandbox configuration error',
          code: probe.error,
        },
      }
    }

    return { available: false, note: 'not checked', wrong: true }
  }
  if (!probe.eligible) return { available: false, note: 'not set up' }
  if (!probe.capable) {
    return {
      available: false,
      // Never the machine's name: the machine is chosen in the same column,
      // and its name in this card's accessible name collided with the node
      // radio that carries the same one.
      note: 'not on this node',
      details: {
        title: `${machineName(node)} cannot run sandboxes`,
        code: probe.reason,
        text: 'Install the sandbox-capable node package on it — linux/amd64, linux/arm64 or Apple Silicon — and restart it.',
      },
    }
  }
  if (probe.dockerfile !== '' && probe.build !== undefined && !probe.build.available) {
    return {
      available: false,
      note: 'not on this node',
      details: {
        title: `${machineName(node)} cannot build this project’s Dockerfile`,
        code: probe.build.reason,
        text: 'The project may build its own image through Docker on the node, before any Sandbox exists — always when it declares only a build, and as the fallback when its registry does not hold the declared image yet. Wire a builder there, or pick a node that has one.',
      },
    }
  }

  return { available: true }
}

/**
 * Why this node can host no topic at all, in two words, or nothing: it is
 * down, or it cannot run sandboxes, and every topic runs in one. Such a node
 * is listed and said to be unusable rather than left out.
 */
export function nodeUnusable(node: NodeView): string | undefined {
  if (!node.connected) return 'unreachable'
  if (node.health !== undefined && !node.health.sandbox.healthy) return 'no sandbox'

  return undefined
}

/**
 * What is wrong with this node for a topic in this project, in two words, or
 * nothing. Two different faults, and the operator can only act on the one
 * they are told about: a machine with nowhere to put projects is configured
 * wrong, and a machine without `gh` is missing a program. An ad-hoc topic
 * needs neither, so for one every reachable node will do.
 *
 * A warning rather than a refusal, except for an unusable machine: the
 * checkout may already be on a node that cannot fetch one, and the probe —
 * which ensures the checkout, cloning only when absent — is the authority
 * on that. The dialog only prefers a node with nothing wrong with it.
 */
export function nodeAbsence(
  node: NodeView,
  repo: string,
  provider: 'github' | 'gitlab' = 'github',
): string | undefined {
  const unusable = nodeUnusable(node)
  if (unusable !== undefined) return unusable
  if (repo === ADHOC) return undefined
  if (node.projectDir === '') return 'no project dir'
  if (provider === 'gitlab' ? node.canCheckoutGitlab === false : !node.canCheckout)
    return provider === 'gitlab' ? 'no glab' : 'no gh'

  return undefined
}

/** A problem's details, drawn beside the thing they are about. */
function Explained({ about, of }: { about: string; of: Explanation }) {
  return (
    <Details about={about} title={of.title} code={of.code}>
      {of.text ?? null}
    </Details>
  )
}

export function NewTopic({
  nodes,
  api,
  overview,
  repositories,
  catalog,
  onConnections,
  icons,
  favorites,
  projectNodes,
  onProjectNode,
  onCancel,
  onStarted,
}: {
  nodes: NodeView[]
  api: HubClient
  overview: Overview
  repositories: Repository[] | undefined
  catalog?: import('../api/types.ts').Catalog
  onConnections?: () => void
  icons: ProjectIcon[]
  /** The projects the operator starred: what the picker offers first. */
  favorites: ProjectFavorite[]
  projectNodes: ProjectNode[]
  onProjectNode: (repo: string, nodeId: string) => void
  onCancel: () => void
  /** Called once the topic exists, with what to select. */
  onStarted: (selection: { nodeId: string; topicId: string }) => void
}) {
  // What the hub is doing on this dialog's behalf, for the footer.
  const [stage, setStage] = useState<string>()
  const [failure, setFailure] = useState<string>()
  // The dialog owns login until it closes, including when the node or project changes.
  const googleAccess = useTopicGoogleAccess(api)
  // A create whose HTTP response was lost is neither failed nor safe to repeat
  // as a new attempt. Keep the exact accepted input and its request id in this
  // mounted dialog until the operator retries it or the Hub gives a definite
  // response.
  const [pendingCreate, setPendingCreate] = useState<{ asked: Start; requestId: string }>()

  // What has been answered, as opposed to what has been derived. Undefined
  // means nobody has said, which is what lets an answer move when the thing it
  // depends on changes.
  const [pickedRepo, setPickedRepo] = useState<string>()
  const [pickedNode, setPickedNode] = useState<string>()
  const [ordered, setOrdered] = useState<ReturnType<typeof projectsForTopic>>()

  /**
   * The project filter, and the keyboard going into it when it appears.
   *
   * Picking one project out of seventy is typing, so that is where the keyboard
   * belongs — but not by the dialog's own initial focus, because at the moment
   * this dialog opens there is no list: the catalog is ranked from what the
   * fleet has answered so far, and what the focus trap finds first in that
   * instant is whichever card is already chosen.
   *
   * So the keyboard moves when the list turns up, unless the operator has
   * touched the dialog first. That can be a second on a cold page, a second is
   * long enough to Tab to Cancel, and taking the keyboard off a control
   * somebody has just gone to is worse than never having moved it at all. What
   * is watched for is a key or a press rather than an answer changing, because
   * Tab changes no answer — and comparing against whatever had focus a moment
   * ago cannot work either: the trap moves focus on its own schedule, after
   * this component's effects have run.
   *
   * Both effects live here rather than in the list for the ordering: React runs
   * a child's effects before its parent's, and the focus trap is inside this
   * component's tree, so a list that focused itself on mount would be focusing
   * before the trap and losing. These run last.
   */
  const filter = useRef<HTMLInputElement>(null)
  const touched = useRef(false)

  useEffect(() => {
    const note = () => {
      touched.current = true
    }

    // Captured, so that a press on a control inside the dialog counts before
    // that control has done anything with it. The dialog is modal, so anything
    // reaching the document at all is somebody using this dialog.
    document.addEventListener('keydown', note, true)
    document.addEventListener('pointerdown', note, true)

    return () => {
      document.removeEventListener('keydown', note, true)
      document.removeEventListener('pointerdown', note, true)
    }
  }, [])

  useEffect(() => {
    if (ordered === undefined || touched.current) return

    filter.current?.focus()
  }, [ordered])

  const available = repositories
  useEffect(() => {
    if (available === undefined) {
      setOrdered(undefined)
      setPickedRepo(undefined)
      setPickedNode(undefined)

      return
    }
    if (ordered === undefined) {
      setOrdered(projectsForTopic(available, favorites, overview))
    }
  }, [available, favorites, ordered, overview])

  // Frozen once the catalog arrives. The fleet keeps polling behind this
  // dialog; a topic created elsewhere must not move a row under the pointer.
  const ranked = ordered ?? []
  const firstAvailable = ranked.find((one) => one.repository.webUrl !== '')
  const repo = pickedRepo ?? (firstAvailable ? String(firstAvailable.repository.projectId) : ADHOC)
  const repository = available?.find((one) => String(one.projectId) === repo)

  // The node this project was last worked on, which is the answer often enough
  // to be worth not asking. Falling back to the first with nothing wrong with
  // it, then to the first usable one: a dialog that opens on a node that is
  // down or cannot sandbox opens unable to do anything.
  const reachable = nodes.filter((candidate) => nodeUnusable(candidate) === undefined)
  const preferred = projectNodes.find((entry) => String(entry.projectId) === repo)?.nodeId
  const node =
    reachable.find((candidate) => candidate.id === (pickedNode ?? preferred)) ??
    reachable.find(
      (candidate) => nodeAbsence(candidate, repo, repository?.provider) === undefined,
    ) ??
    reachable[0]

  // Where the work goes. A project lands under the node's project directory,
  // which is nobody's to change here; a topic about nothing has no checkout and
  // starts in the guest's home.
  const [probe, setProbe] = useState<Probe>()
  const cwd = repo !== ADHOC && probe?.state === 'answered' ? probe.dir : ''

  // The probe of the selected node, re-run whenever what it was about changes.
  const [recheck, setRecheck] = useState(0)
  const [rechecking, setRechecking] = useState(false)
  const probeScope = useRef<{ api: HubClient; nodeId: string | undefined; repo: string }>(undefined)
  // Project topics use the hub's Docker default; ad-hoc topics default off.
  // Only an explicit per-topic choice is sent.
  const [dockerDefault, setDockerDefault] = useState<boolean>()
  const [dockerDefaultFailure, setDockerDefaultFailure] = useState('')
  const [docker, setDocker] = useState<boolean>()
  const [vault, setVault] = useState(emptyVaultSelection)
  const [mcp, setMCP] = useState(false)
  const [claudeDesktop, setClaudeDesktop] = useState(true)
  const [mcpOverrides, setMCPOverrides] = useState<MCPOverrides>({})
  const [fleet, setFleet] = useState<{ nodeId: string; ids: string[] }>({ nodeId: '', ids: [] })
  // The image versions, and the one chosen.
  const [images, setImages] = useState<ImageChoice>({ state: 'loading' })
  const [pickedImage, setPickedImage] = useState<string>()
  const [vaultCredentialBlocked, setVaultCredentialBlocked] = useState(false)
  const nodeId = node?.id
  useEffect(() => {
    setFleet({ nodeId: nodeId ?? '', ids: [] })
  }, [nodeId])
  // Re-read with the block's recheck: the default is one of the answers that
  // button re-asks, and a read that failed has to have a way back.
  // biome-ignore lint/correctness/useExhaustiveDependencies: the recheck counter is the re-ask; nothing else in the read changes.
  useEffect(() => {
    let stale = false
    setDockerDefault(undefined)
    setDockerDefaultFailure('')
    // Ad-hoc sandboxes default to no Docker; the global project default does not apply.
    if (repo === ADHOC) {
      setDockerDefault(false)
      return
    }
    api
      .sandboxStorageDefaults()
      .then((settings) => {
        if (!stale) setDockerDefault(settings.enabled)
      })
      .catch((error: Error) => {
        if (!stale) {
          setDockerDefault(undefined)
          setDockerDefaultFailure(error.message)
        }
      })

    return () => {
      stale = true
    }
  }, [api, repo, recheck])
  // biome-ignore lint/correctness/useExhaustiveDependencies: explicit recheck repeats the same scoped probe without resetting choices.
  useEffect(() => {
    const previous = probeScope.current
    const sameScope = previous?.api === api && previous.nodeId === nodeId && previous.repo === repo
    probeScope.current = { api, nodeId, repo }
    // The caller's choices belong to one hub/node/project; a recheck preserves that scope.
    if (!sameScope) {
      setDocker(undefined)
      setVault(emptyVaultSelection())
    }
    // An ad-hoc topic has no checkout to probe.
    if (repo === ADHOC || nodeId === undefined) {
      setProbe(undefined)
      setRechecking(false)

      return
    }

    // Guarded against the answer to a question that is no longer being asked:
    // the operator can change node or project while a probe is in flight, and
    // the stale answer must not overwrite the fresh question's.
    let stale = false
    setRechecking(true)
    if (!sameScope) setProbe({ state: 'probing' })
    api
      // Cloned when absent: the operator opening this dialog is about to work
      // in that checkout, and the clone is what they came for.
      .probeSandbox(nodeId, repo, true)
      .then((answer) => {
        if (stale) return
        if ('failure' in answer) {
          setProbe({ state: 'failed', stage: answer.failure.stage, error: answer.failure.error })
        } else {
          setProbe({
            state: 'answered',
            dir: answer.dir,
            capable: answer.capable,
            eligible: answer.eligible,
            reason: answer.reason ?? '',
            dockerfile: answer.dockerfile ?? '',
            build: answer.build,
            integrations: answer.integrations,
            registryHosts: answer.registryHosts,
            registryDiscovery: answer.registryDiscovery,
          })
          setVault((current) =>
            sameScope
              ? recheckedSelection(current, answer)
              : {
                  ...emptyVaultSelection(),
                  // The registries are the node's own reading, so they arrive
                  // approved. An injection is a name the operator picks: the
                  // dialog opens with none.
                  registries: matchedRegistries(answer.integrations, answer.registryHosts),
                },
          )
        }
      })
      .catch((error: Error) => {
        // The probe itself could not be asked — the node away, the hub down.
        // The same rule as a staged failure: Create stays disabled.
        if (!stale) setProbe({ state: 'failed', stage: 'Sandbox probe', error: error.message })
      })
      .finally(() => {
        if (!stale) setRechecking(false)
      })

    return () => {
      stale = true
    }
  }, [api, nodeId, repo, recheck])

  const offer = sandboxOffer(repo, node, probe)
  const probing = rechecking || probe?.state === 'probing'
  // A probe that failed at the clone or could not be asked at all stops the
  // whole dialog, and the footer says why.
  const blocked =
    probe?.state === 'failed' && probe.stage !== 'config read or parse' ? probe : undefined
  // The node is usable and the probe has answered, but a sandbox for this
  // project cannot start on it: the footer says why.
  const unavailable = node !== undefined && !offer.available && !probing && blocked === undefined

  // Asked once, when the dialog opens: the hub reads the registry for this, and
  // the answer is the dialog's for its life.
  useEffect(() => {
    api
      .sandboxImages()
      .then((answer) => setImages({ state: 'listed', ...answer }))
      .catch((error: Error) => setImages({ state: 'refused', error: error.message }))
  }, [api])

  const listed = images?.state === 'listed' ? images : undefined
  const imageTag = pickedImage ?? listed?.current

  const ready =
    node !== undefined &&
    offer.available &&
    // Caller validation: projectless sandboxes start in the guest home and need no checkout.
    (repo === ADHOC || cwd.trim() !== '') &&
    !probing &&
    !googleAccess.busy &&
    blocked === undefined &&
    !vaultCredentialBlocked &&
    // A topic is pinned to an exact version at creation, so there is nothing
    // to create until the hub has said which versions there are.
    imageTag !== undefined

  const start = async (asked: Start, requestId: string = crypto.randomUUID()) => {
    let createSent = false
    setFailure(undefined)

    try {
      // An ad-hoc topic touches no project, so there is no node to remember for one.
      if (asked.repo !== ADHOC) {
        await api.rememberProjectNode(asked.repo, asked.nodeId)
        onProjectNode(asked.repo, asked.nodeId)
      }

      setStage('creating the topic')
      // The directory settles here, with the topic: it is what a terminal
      // starts in.
      createSent = true
      const topic = await api.createTopic({
        nodeId: asked.nodeId,
        name: '',
        projectId: Number(asked.repo),
        dir: asked.repo === ADHOC ? undefined : asked.cwd,
        requestId: requestId,
        vault: asked.vault,
        fleet: asked.fleet,
        mcp: asked.mcp,
        mcpOverrides: asked.mcpOverrides,
        docker: asked.docker,
        claudeDesktop: asked.claudeDesktop,
        imageTag: asked.imageTag,
      })
      setPendingCreate(undefined)

      // Minutes of image, VM and setup are not something to hold anybody in
      // front of: its progress is the topic's own screen from here.
      onStarted({ nodeId: asked.nodeId, topicId: topic.id })
    } catch (error) {
      // A transport failure and a server error are both ambiguous: the Hub may
      // have committed before its response was lost or failed. Only a 4xx is a
      // definite refusal that makes a new request id safe.
      if (createSent && (!(error instanceof ApiError) || error.status >= 500)) {
        setPendingCreate({ asked, requestId })
        setFailure('No response from the hub. Retry resends this request.')
      } else {
        if (error instanceof ApiError) setPendingCreate(undefined)
        setFailure(error instanceof Error ? error.message : 'Request failed')
      }
    } finally {
      setStage(undefined)
    }
  }

  // SBX-07: from the moment a project-backed topic is asked for, its
  // preparation may be running on a node with this dialog the only report of
  // it — so the dialog cannot be left until the hub has answered, and the
  // operation dialog that follows carries the seal on. A create whose answer
  // was lost is the same: the topic may exist and be preparing.
  const sealed =
    googleAccess.finalizing ||
    (stage !== undefined && repo !== ADHOC) ||
    pendingCreate !== undefined
  // Whether the footer already carries a line on its left. The recheck sits
  // leftmost either way; it only takes the free space when nothing else does.
  const footerNote =
    googleAccess.finalizing ||
    stage !== undefined ||
    failure !== undefined ||
    (blocked !== undefined && node !== undefined) ||
    (probing && node !== undefined) ||
    unavailable
  const cancel = () => {
    // The caller cannot dismiss a creation or a Google credential commit already in progress.
    if (!sealed && googleAccess.cancel()) onCancel()
  }

  const questions = (
    <>
      <Field label="Node">
        <OptionList
          name="Node"
          chosen={node?.id ?? ''}
          onChoose={(chosen) => setPickedNode(chosen)}
          choices={nodes.map((candidate) => {
            const absence = nodeAbsence(candidate, repo, repository?.provider)

            return {
              value: candidate.id,
              label: machineName(candidate),
              dot: candidate.connected ? ('running' as const) : ('bad' as const),
              // A machine that is down or cannot sandbox is still a machine the
              // operator has, so it is listed and said to be unusable rather
              // than left out. One that cannot fetch the project is listed and
              // warned about.
              disabled: nodeUnusable(candidate) !== undefined,
              note: absence,
              wrong: absence !== undefined,
            }
          })}
        />
      </Field>

      {/* The topic is pinned to the version chosen here for the rest of its life. */}
      <Field
        label="Image"
        helper={images.state === 'refused' ? images.error : undefined}
        wrong={images.state === 'refused'}
      >
        {images.state === 'loading' ? (
          <Skeleton className="h-8 w-1/2 min-w-[min(100%,12rem)]" />
        ) : (
          /* The kit's choice button, wearing the shape of the input this
               field would otherwise hold — at half of it, because the choice
               is a version number and the field is as wide as a repository
               path. */
          <Select
            label="Image"
            className="h-8 w-1/2 min-w-[min(100%,12rem)] rounded-lg border-line-2 bg-card px-2.5 font-mono text-sm tracking-normal normal-case text-ink hover:bg-paper"
            value={imageTag ?? ''}
            items={listed === undefined ? [] : imageOptions(listed)}
            onChange={setPickedImage}
            disabled={sealed || listed === undefined}
          />
        )}
      </Field>

      {/*
        Last: the least consequential of the answers, after the ones that
        decide where the work runs. `new-topic-shape.spec.ts` measures the
        column against the project list on a 1440×768 screen.
      */}
      <Field label="Integrations">
        {/*
          The integration switches use compact row spacing; expanded facts
          stay with their controls rather than taking the field's wider gap.
        */}
        <div className="grid gap-0.5">
          {/* The managed engine the topic's guest runs. */}
          {dockerDefault !== undefined ? (
            <Switch
              name="docker"
              label="Docker"
              checked={docker ?? dockerDefault}
              disabled={sealed}
              onChange={setDocker}
            />
          ) : null}
          {dockerDefaultFailure !== '' ? (
            <p role="alert" className="font-mono text-2xs text-bad-ink">
              The hub’s Docker default could not be read: {dockerDefaultFailure}
            </p>
          ) : null}
          {/* Checkout/transport failures belong to the footer; configuration was not read. */}
          {repo !== ADHOC &&
          nodeId !== undefined &&
          blocked === undefined &&
          (offer.available || probe?.state !== 'answered') ? (
            <NewTopicVault
              key={`${nodeId}/${repo}`}
              access={googleAccess}
              probe={probe?.state === 'answered' ? probe : undefined}
              loading={probing}
              failure={probe?.state === 'failed' ? `${probe.stage}: ${probe.error}` : ''}
              selection={vault}
              onChange={setVault}
              onCredentialBlocked={setVaultCredentialBlocked}
              disabled={sealed}
            />
          ) : null}
          {nodeId !== undefined && (
            <NewTopicFleet
              key={nodeId}
              api={api}
              nodeId={nodeId}
              selected={fleet.nodeId === nodeId ? fleet.ids : []}
              onChange={(ids) => setFleet({ nodeId, ids })}
              disabled={sealed}
            />
          )}
          {/* Claude Desktop's destinations, open unless the operator closes them. */}
          <Switch
            name="claude-desktop"
            label="Claude Desktop"
            checked={claudeDesktop}
            disabled={sealed}
            onChange={setClaudeDesktop}
          />
          <NewTopicMCP
            api={api}
            enabled={mcp}
            overrides={mcpOverrides}
            onEnabled={setMCP}
            onOverrides={setMCPOverrides}
            disabled={sealed}
          />
        </div>
      </Field>
    </>
  )

  return (
    <Modal
      title="New topic"
      icon={<Rocket mode={stage !== undefined ? 'running' : failure ? 'idle' : 'once'} />}
      wide
      sealed={sealed}
      onCancel={cancel}
      footer={
        <>
          {/*
              One recheck for the dialog: the sandbox, the profiles, the
              injections and the registries come from one probe of one node,
              and the Docker default from the hub — so a button per row was
              several names for one press. In the footer because that is where
              the dialog's own controls are, and left of them because it is not
              one of the two that finish it.
            */}
          {nodeId !== undefined && (repo !== ADHOC || offer.available) ? (
            <button
              type="button"
              className={`font-mono text-2xs text-link hover:underline disabled:opacity-45 ${
                footerNote ? '' : 'mr-auto'
              }`}
              disabled={sealed || probing}
              onClick={() => setRecheck((current) => current + 1)}
            >
              {blocked !== undefined || probe?.state === 'failed'
                ? 'Retry'
                : 'Recheck configuration'}
            </button>
          ) : null}
          {/*
            The one line that changes: what the hub is doing, beside the
            buttons rather than instead of them, or what stopped it — once,
            with the details behind it where there are any.
          */}
          {googleAccess.finalizing ? (
            <span role="status" className="mr-auto min-w-0 font-mono text-2xs text-dim">
              Saving Google connection…
            </span>
          ) : stage !== undefined ? (
            <span className="mr-auto min-w-0 font-mono text-2xs text-dim">{stage}…</span>
          ) : failure !== undefined ? (
            <span role="alert" className="mr-auto min-w-0 font-mono text-2xs text-bad-ink">
              {failure}
            </span>
          ) : blocked !== undefined && node !== undefined ? (
            <span
              role="alert"
              className="mr-auto flex min-w-0 items-center gap-1.5 font-mono text-2xs text-bad-ink"
            >
              <span className="min-w-0">
                {blocked.stage === 'checkout clone'
                  ? `${machineName(node)} could not clone ${repository?.namespace ?? repo}`
                  : `Could not check ${repository?.namespace ?? repo} on ${machineName(node)}`}
              </span>
              <Details
                about={repository?.namespace ?? repo}
                title={
                  blocked.stage === 'checkout clone'
                    ? `Clone failed on ${machineName(node)}`
                    : `Could not reach ${machineName(node)}`
                }
                code={blocked.error}
              >
                {blocked.stage === 'checkout clone'
                  ? `The ${repository?.provider === 'gitlab' ? 'glab' : 'gh'} authentication on ${machineName(node)} cannot access this repository.`
                  : undefined}
              </Details>
            </span>
          ) : probing && node !== undefined ? (
            /*
              The probe blocks Create, so it is said rather than left as a
              button that will not press: which node is fetching what.
            */
            <span className="mr-auto min-w-0 font-mono text-2xs text-dim">
              {machineName(node)} is fetching {repository?.namespace ?? repo}…
            </span>
          ) : unavailable ? (
            <span
              role="alert"
              className={`mr-auto flex min-w-0 items-center gap-1.5 font-mono text-2xs ${
                offer.wrong ? 'text-bad-ink' : 'text-dim'
              }`}
            >
              <span className="min-w-0">Sandbox {offer.note}</span>
              {offer.details === undefined ? null : (
                <Explained about="Sandbox" of={offer.details} />
              )}
            </span>
          ) : null}
          <button
            type="button"
            className="btn"
            disabled={sealed}
            title={
              googleAccess.finalizing
                ? 'The Google connection is being saved'
                : sealed
                  ? 'The topic is being created on the node'
                  : undefined
            }
            onClick={cancel}
          >
            Cancel
          </button>
          {pendingCreate !== undefined ? (
            <button
              type="button"
              className="btn btn-primary"
              disabled={stage !== undefined || googleAccess.busy}
              onClick={() => void start(pendingCreate.asked, pendingCreate.requestId)}
            >
              Retry
            </button>
          ) : (
            <button
              type="button"
              className="btn btn-primary"
              disabled={!ready || stage !== undefined}
              onClick={() => {
                if (node) {
                  void start({
                    nodeId: node.id,
                    repo,
                    cwd: cwd.trim(),
                    mcp,
                    mcpOverrides,
                    docker,
                    claudeDesktop,
                    vault: repo !== ADHOC ? vault : undefined,
                    fleet: fleet.nodeId === node.id ? fleet.ids : [],
                    imageTag,
                  })
                }
              }}
            >
              {stage !== undefined ? 'Starting…' : 'Create'}
            </button>
          )}
        </>
      }
    >
      {/*
        The two columns. The list on the left is the only tall thing here,
        and the questions on the right are a card or two each — stacked,
        that was a dialog whose buttons were below the fold on a laptop.

        The breakpoint is the viewport rather than this box, because the box
        is a fixed function of the viewport: the overlay shrinks a 46rem
        dialog to whatever is there, so a screen too narrow for two columns
        is exactly a screen where the dialog is no longer 46rem.
      */}
      <div className="grid items-start gap-7 md:grid-cols-2">
        <div className="grid content-start gap-4">
          <Field label="Project">
            {catalog?.errors.map((error) => (
              <p
                key={`${error.provider}:${error.instance}:${error.connectionId}`}
                role="alert"
                className="text-xs text-bad-ink"
              >
                {error.name}: {error.message}
              </p>
            ))}
            {catalog?.state === 'no-connections' && onConnections ? (
              <button type="button" className="btn justify-self-start" onClick={onConnections}>
                Connections · 0
              </button>
            ) : null}
            {/*
              Nothing is offered until discovery has answered. Defaulting to
              the no-project row while the list is on its way would preselect
              it for anyone quick enough to look, and quick enough to click.
              The list also renders only once `ordered` is set: mounted with
              the no-project row alone, that row stays the group's tab stop
              after the projects arrive.
            */}
            {available === undefined || ordered === undefined ? (
              <p className="font-mono text-2xs tracking-normal normal-case text-faint">
                Loading projects…
              </p>
            ) : (
              <OptionList
                name="Project"
                filter={filter}
                chosen={repo}
                collapsedAfter={5}
                onChoose={(chosen) => {
                  setPickedRepo(chosen)
                  // The node hangs off the project, so it goes back to being
                  // derived.
                  setPickedNode(undefined)
                }}
                choices={[
                  ...ranked.map((candidate) => ({
                    value: String(candidate.repository.projectId),
                    label: candidate.repository.namespace,
                    icon: icons.find(
                      (chosen) => chosen.projectId === candidate.repository.projectId,
                    )?.icon,
                    glyph: '◇',
                    subtitle: projectOrigin(candidate.repository, available),
                    disabled: candidate.repository.webUrl === '',
                    note:
                      [
                        candidate.repository.webUrl === '' ? 'disconnected' : undefined,
                        candidate.topics === 0
                          ? undefined
                          : `${candidate.topics} topic${candidate.topics === 1 ? '' : 's'}`,
                      ]
                        .filter(Boolean)
                        .join(' · ') || undefined,
                  })),
                  // Last, because it is the unusual one: a scratch sandbox
                  // with no checkout. Nothing is fetched and nothing is
                  // remembered.
                  { value: ADHOC, label: 'No project', glyph: '·', pinned: true },
                ]}
              />
            )}
          </Field>
        </div>

        {/* Compact group gaps keep all integration switches above the laptop fold. */}
        <div className="grid content-start gap-4 md:gap-3">{questions}</div>
      </div>
    </Modal>
  )
}
