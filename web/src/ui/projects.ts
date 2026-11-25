import type { SandboxCapability } from '../api/protocol.ts'
import type {
  NodeView,
  Overview,
  Project,
  ProjectCredentialStatus,
  ProjectFavorite,
  ProjectMove,
  Repository,
} from '../api/types.ts'
import { when } from './format.ts'

/**
 * A repository and what the operator's own fleet has to say about it. One entry
 * per repository on either list — not a rank: `favoriteGroups` puts both of its
 * groups in alphabetical order, and only `projectsForTopic` ranks anything.
 */
export interface ProjectEntry {
  repository: Repository
  /** Live topics in this project, on every node. */
  topics: number
}

/** Keep saved work visible without inventing catalog metadata or clone endpoints. */
export function knownRepositories(
  repositories: Repository[],
  projects: Project[],
  favorites: ProjectFavorite[],
  overview: Overview,
  moves: ProjectMove[],
): Repository[] {
  const retained = new Set([
    ...favorites.map((one) => one.projectId),
    ...overview.topics.map((one) => one.projectId),
    ...moves.map((one) => one.projectId),
    ...moves.flatMap((one) => (one.heldBy === undefined ? [] : [one.heldBy])),
  ])
  const available = new Set(repositories.map((one) => one.projectId))
  return [
    ...repositories,
    ...projects
      .filter(
        (one) =>
          (one.saved === true || retained.has(one.projectId)) && !available.has(one.projectId),
      )
      .map((one) => ({
        ...one,
        description: '',
        defaultBranch: '',
        activityAt: null,
        private: false,
        webUrl: '',
        source: null,
      })),
  ]
}

/**
 * The Projects screen, in two parts: what the operator starred, and the rest of
 * the account.
 *
 * Five to ten projects are worked in; an account holds hundreds. The star is
 * the whole of the distinction — there is no evidence the hub can read that
 * tells a project somebody cares about from one they cloned once — so both
 * groups are alphabetical and neither is ranked.
 */
export function favoriteGroups(
  repositories: Repository[],
  favorites: ProjectFavorite[],
  overview: Overview,
): { favorites: ProjectEntry[]; rest: ProjectEntry[] } {
  const starred = new Set(favorites.map((favorite) => favorite.projectId))
  const counts = topicCounts(overview)
  const projects = repositories.map((repository) => entryFor(repository, counts))

  return {
    favorites: projects.filter((project) => starred.has(project.repository.projectId)).sort(byName),
    rest: projects.filter((project) => !starred.has(project.repository.projectId)).sort(byName),
  }
}

/**
 * Projects for starting work: the starred ones, then whatever is being worked
 * on, then the rest.
 *
 * The dialog used to offer the newest repositories on the account under the
 * active ones, which is a guess about what an operator means to work on next.
 * The star is the answer to that question, given by the operator, so it is the
 * first ordering here too.
 */
export function projectsForTopic(
  repositories: Repository[],
  favorites: ProjectFavorite[],
  overview: Overview,
): ProjectEntry[] {
  const groups = favoriteGroups(repositories, favorites, overview)
  const rest = groups.rest.sort((left, right) => {
    if (left.topics !== right.topics) return right.topics - left.topics

    return byName(left, right)
  })

  return [...groups.favorites, ...rest]
}

/**
 * Adding and removing one star, as functions of what is already there.
 *
 * They exist so nothing closes over the favourites of the render it was drawn
 * in: two stars pressed inside one poll interval would each start from that
 * same array and the second would drop the first. The caller hands up the one
 * repository that changed and the holder folds it into whatever it holds now.
 */
export function withFavorite(
  favorites: ProjectFavorite[],
  marked: ProjectFavorite,
): ProjectFavorite[] {
  return [marked, ...favorites.filter((one) => one.projectId !== marked.projectId)]
}

export function withoutFavorite(favorites: ProjectFavorite[], repo: string): ProjectFavorite[] {
  return favorites.filter((one) => String(one.projectId) !== repo)
}

/**
 * What is known about a project's stored token: what the hub said, or that the
 * hub could not be asked. The two are not the same as no answer yet.
 */
export type TokenAnswer = ProjectCredentialStatus | 'unreadable'

/** How a project's one-line verdict reads, and what colour it is said in. */
export interface ProjectVerdict {
  words: string
  tone: 'bad' | 'waiting' | 'idle'
}

/**
 * How near a token is to being worth replacing, in days. One threshold, shared
 * with the project's own page, because a card that calls a token fine and a
 * page that calls the same token expiring is worse than either answer alone.
 */
export const EXPIRING_DAYS = 14

/**
 * A card's warning, worst news first. Only connected nodes have a current
 * answer. An unanswered fleet or token is not evidence of a fault.
 */
export function projectVerdict(
  nodes: NodeView[] | undefined,
  token: TokenAnswer | undefined,
  now = Date.now(),
  provider: Repository['provider'] = 'github',
): ProjectVerdict | undefined {
  // The fleet has not answered; do not claim it cannot check out.
  if (nodes === undefined) return undefined

  const connected = nodes.filter((node) => node.connected)
  const sandboxes = connected
    .map((node) => node.health?.sandbox)
    .filter((sandbox): sandbox is SandboxCapability => sandbox !== undefined)

  const broken = sandboxes.find((sandbox) => sandbox.supported && !sandbox.healthy)
  if (broken !== undefined) {
    return { words: broken.reason === '' ? 'the sandbox is unhealthy' : broken.reason, tone: 'bad' }
  }

  const status = token === 'unreadable' ? undefined : token
  if (status?.present === true && !status.valid) return { words: 'token invalid', tone: 'bad' }
  if (status?.present === true && status.expiry !== '') {
    const days = (Date.parse(status.expiry) - now) / 86_400_000
    // Already gone, which is not the same warning: "expires on Tuesday" about a
    // token that stopped working last Tuesday reads as time left to act.
    if (days < 0) return { words: 'token expired', tone: 'bad' }
    if (days < EXPIRING_DAYS) {
      return { words: `token expires ${when(status.expiry)}`, tone: 'waiting' }
    }
  }

  if (
    !connected.some((node) =>
      provider === 'gitlab' ? node.canCheckoutGitlab !== false : node.canCheckout,
    )
  ) {
    return { words: 'no node can check out', tone: 'bad' }
  }

  // A failed credential read is distinct from an absent token.
  if (token === 'unreadable') return { words: 'token status unknown', tone: 'idle' }
  return undefined
}

/** Whether a connected node currently reports usable sandbox capability. */
export function sandboxAvailable(nodes: NodeView[] | undefined): boolean {
  return (
    nodes?.some(
      (node) =>
        node.connected && node.health?.sandbox?.supported === true && node.health.sandbox.healthy,
    ) ?? false
  )
}

function entryFor(repository: Repository, counts: Map<number, number>): ProjectEntry {
  return { repository, topics: counts.get(repository.projectId) ?? 0 }
}

/**
 * Live topics per project.
 *
 * Archived topics are put away and do not count: a card that says "4 topics"
 * about a project whose four topics were all filed months ago is telling the
 * operator to go and look at nothing. A stopped topic does count — it is
 * stopped, not filed, and it is still in the fleet list the operator scans.
 */
function topicCounts(overview: Overview): Map<number, number> {
  const counts = new Map<number, number>()
  for (const view of overview.topics) {
    if (!view.projectId || view.archived) continue
    counts.set(view.projectId, (counts.get(view.projectId) ?? 0) + 1)
  }

  return counts
}

function byName(left: ProjectEntry, right: ProjectEntry): number {
  return (
    left.repository.namespace.localeCompare(right.repository.namespace, undefined, {
      sensitivity: 'base',
    }) ||
    left.repository.provider.localeCompare(right.repository.provider) ||
    left.repository.instance.localeCompare(right.repository.instance) ||
    (left.repository.upstreamId ?? 0) - (right.repository.upstreamId ?? 0) ||
    left.repository.projectId - right.repository.projectId
  )
}

/** Origin facts are needed only for namespace clashes in the full catalog. */
export function projectOrigin(repository: Project, catalog: Project[]): string | undefined {
  const matches = catalog.filter((one) => one.namespace === repository.namespace)
  if (matches.length < 2) return undefined
  const provider = repository.provider === 'github' ? 'GitHub' : 'GitLab'
  return matches.some(
    (one) => one.provider === repository.provider && one.instance !== repository.instance,
  )
    ? `${provider} · ${repository.instance}`
    : provider
}
