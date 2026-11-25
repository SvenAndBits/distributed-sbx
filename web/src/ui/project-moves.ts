import type { NodeView, Project, ProjectMove, Repository } from '../api/types.ts'
import { machineName } from './machines.ts'
import type { ProjectVerdict } from './projects.ts'

/**
 * A repository GitHub moved, as the screens show it: a notice on the project
 * with a Move button, then the move's progress part by part — the hub's own
 * rename, then each node's checkout — and a line on the project's card. The
 * hub says what it found and how far the move got; this is only how that
 * reads.
 */

/** The move a project is part of, under its old name or its new one. */
export function moveOf(moves: ProjectMove[], repo: string): ProjectMove | undefined {
  return moves.find((move) => String(move.projectId) === repo)
}

/**
 * The account's repositories under the names the hub keeps its projects by.
 *
 * GitHub lists a moved repository under its new name only, while the hub's
 * project — its favourite, its icon, its topics — is still under the old one
 * until the operator says Move. So until then the listed repository stands
 * under the old name. A refused move leaves the new name where it is: that
 * name is a project of its own, about another repository.
 */
export function underHubNames(repositories: Repository[], moves: ProjectMove[]): Repository[] {
  const pending = moves.filter((move) => move.movedAt === undefined)
  if (pending.length === 0) return repositories

  return repositories.map((repository) => {
    const move = pending.find((one) => one.projectId === repository.projectId)
    return move === undefined ? repository : { ...repository, namespace: move.from }
  })
}

/** One part of a move, as a row under the notice. */
export interface MoveStep {
  who: string
  /** Undefined for the hub, which is always there. */
  connected?: boolean
  what: 'rename' | 'origin'
  state: 'done' | 'running' | 'wait' | 'offline' | 'kept'
}

/** How the notice about one move reads, and what it offers. */
export interface MoveNotice {
  severity: 'warning' | 'error'
  title: string
  detail?: string
  steps: MoveStep[]
  /**
   * `move` is the Move button and `moving` the same button while it works;
   * `retry` asks GitHub again about a refused move, `retrying` while it asks.
   */
  action?: 'move' | 'moving' | 'retry' | 'retrying'
}

/** `owner` when only the owner changed, which is what a transfer is; the whole name otherwise. */
function destination(move: ProjectMove): string {
  const [fromOwner, fromName] = move.from.split('/')
  const [toOwner, toName] = move.to.split('/')
  return fromName === toName && fromOwner !== toOwner ? (toOwner ?? move.to) : move.to
}

function nameOf(nodes: NodeView[], id: string): string {
  const node = nodes.find((one) => one.id === id)
  return node === undefined ? id : machineName(node)
}

/** The nodes that still owe their part, by name. */
function owing(move: ProjectMove, nodes: NodeView[]): string[] {
  return move.nodes.filter((part) => part.outcome === '').map((part) => nameOf(nodes, part.nodeId))
}

/**
 * The parts of a move, once there are any. A node with no checkout of the
 * project had nothing to move and is not a part worth a row.
 */
export function moveSteps(move: ProjectMove, nodes: NodeView[], moving: boolean): MoveStep[] {
  const hub: MoveStep = {
    who: 'hubd',
    what: 'rename',
    state: move.movedAt !== undefined ? 'done' : moving ? 'running' : 'wait',
  }
  const parts = move.nodes
    .filter((part) => part.outcome !== 'absent')
    .map((part): MoveStep => {
      const connected = nodes.find((node) => node.id === part.nodeId)?.connected === true
      const state: MoveStep['state'] =
        part.outcome === 'moved'
          ? 'done'
          : part.outcome === 'kept'
            ? 'kept'
            : !connected
              ? 'offline'
              : moving
                ? 'running'
                : 'wait'
      return { who: nameOf(nodes, part.nodeId), connected, what: 'origin', state }
    })

  return [hub, ...parts]
}

/** Whether a node that could take its part again is connected now. */
function retryable(move: ProjectMove, nodes: NodeView[]): boolean {
  return move.nodes.some(
    (part) =>
      (part.outcome === '' || part.outcome === 'kept') &&
      nodes.find((node) => node.id === part.nodeId)?.connected === true,
  )
}

/** The nodes whose checkout still names the old repository: owed or kept. */
function stillOld(move: ProjectMove, nodes: NodeView[]): string[] {
  return move.nodes
    .filter((part) => part.outcome === '' || part.outcome === 'kept')
    .map((part) => nameOf(nodes, part.nodeId))
}

/**
 * The notice for one move. `moving` is this screen's own Move, or Try again,
 * in flight.
 *
 * Found and not yet moved, it names the move and offers Move. Moving, it shows
 * each part. Moved with a node's part still open — owed, or kept because its
 * origin carries a credential — it says which checkouts still name the old
 * repository; Move is offered again only while one of those nodes is
 * connected. A refused move is a fact until GitHub's answer changes, and
 * offers only asking GitHub again.
 */
export function moveNotice(
  move: ProjectMove,
  nodes: NodeView[],
  moving: boolean,
  projects: Project[] = [],
): MoveNotice {
  if (move.refused) {
    const action = moving ? 'retrying' : 'retry'
    return move.heldBy !== undefined
      ? {
          severity: 'error',
          title: `Move refused: ${projects.find((one) => one.projectId === move.heldBy)?.namespace ?? `project ${move.heldBy}`} is the same repository`,
          detail: `${move.provider} id ${move.upstreamId}`,
          steps: [],
          action,
        }
      : {
          severity: 'error',
          title: `Move refused: ${move.to} is a different repository`,
          detail: `${move.provider} id ${move.upstreamId} ≠ ${move.targetUpstreamId ?? '?'}`,
          steps: [],
          action,
        }
  }
  const moved = `${move.from} moved to ${move.to}`
  if (moving)
    return {
      severity: 'warning',
      title: moved,
      steps: moveSteps(move, nodes, true),
      action: 'moving',
    }
  if (move.movedAt === undefined)
    return { severity: 'warning', title: moved, steps: [], action: 'move' }

  return {
    severity: 'warning',
    title: `${stillOld(move, nodes).join(', ')} origin still ${move.from}`,
    steps: moveSteps(move, nodes, false),
    action: retryable(move, nodes) ? 'move' : undefined,
  }
}

/** The line a move puts on its project's card, in place of the usual verdict. */
export function moveVerdict(move: ProjectMove, nodes: NodeView[], moving: boolean): ProjectVerdict {
  if (move.refused) return { words: 'move refused', tone: 'bad' }
  if (moving) return { words: `moving to ${destination(move)}`, tone: 'waiting' }
  if (move.movedAt === undefined) return { words: `moved to ${destination(move)}`, tone: 'waiting' }

  const away = owing(move, nodes)
  if (away.length > 0) return { words: `origin pending on ${away.join(', ')}`, tone: 'waiting' }
  const kept = move.nodes
    .filter((part) => part.outcome === 'kept')
    .map((part) => nameOf(nodes, part.nodeId))
  return { words: `origin kept on ${kept.join(', ')}`, tone: 'waiting' }
}
