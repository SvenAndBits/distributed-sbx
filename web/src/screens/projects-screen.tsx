import { Collapsible } from '@base-ui/react/collapsible'
import { useEffect, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import type {
  Catalog,
  NodeView,
  Overview,
  ProjectFavorite,
  ProjectIcon,
  ProjectMove,
  Repository,
} from '../api/types.ts'
import { CatalogNotices } from '../ui/catalog-notices.tsx'
import { number, when } from '../ui/format.ts'
import { IconField } from '../ui/icon-field.tsx'
import { SandboxIcon, StarIcon } from '../ui/icons.tsx'
import { Input } from '../ui/kit.tsx'
import { moveOf, moveVerdict, underHubNames } from '../ui/project-moves.ts'
import {
  favoriteGroups,
  type ProjectEntry,
  type ProjectVerdict,
  projectOrigin,
  projectVerdict,
  sandboxAvailable,
  type TokenAnswer,
} from '../ui/projects.ts'
import { Scrolled } from '../ui/scroll-area.tsx'
import { Card, Row } from '../ui/settings-row.tsx'
import { Tooltip } from '../ui/tooltip.tsx'
import { ProjectMoveNotices } from './project-moves.tsx'

/**
 * The projects, which is to say the five to ten the operator actually works in.
 *
 * A GitHub account holds hundreds of repositories and an operator works in a
 * handful of them, so this screen is those: a card each, with a picture, the
 * one line that says whether work could start there now, and how much is
 * already under way. The card opens the project's own page, where everything
 * else about it lives.
 *
 * The rest of the account is not gone — it is folded away below, with a filter,
 * because that is where a project is starred in the first place and where one
 * you forgot to star is found again. The account itself is linked on the
 * Settings screen; until one is linked the hub cannot offer a project, and this
 * screen says so and points there.
 */

export function ProjectsScreen({
  catalog,
  overview,
  repositories,
  icons,
  favorites,
  nodes,
  api,
  onIcons,
  onFavorite,
  onUnfavorite,
  onSettings,
  onRefresh,
  onOpen,
  moves,
  moving,
  onMove,
  onRetry,
}: {
  catalog?: Catalog
  /** Every topic on every node, for the count on each card. */
  overview: Overview
  repositories: Repository[] | undefined
  icons: ProjectIcon[]
  /** Which projects the operator starred. Nothing else decides what a card is. */
  favorites: ProjectFavorite[]
  /**
   * The fleet, which is half of what a card's verdict is read out of.
   * Undefined until it has answered — a card must not say "no node can check
   * out" about machines nobody has asked yet.
   */
  nodes: NodeView[] | undefined
  api: HubClient
  onIcons: (icons: ProjectIcon[]) => void
  /**
   * One star, up. Not the whole list: the holder folds it into what it holds
   * now, so two stars pressed inside one poll interval both survive.
   */
  onFavorite: (marked: ProjectFavorite) => void
  onUnfavorite: (repo: string) => void
  /** Sends the operator to the Settings screen, where the account is linked. */
  onSettings: () => void
  onRefresh?: () => void
  /** Opens one project's own page, which is what a card is. */
  onOpen: (repo: string) => void
  /** Repositories GitHub moved that the hub found, and how far each move got. */
  moves: ProjectMove[]
  /** The moves this screen asked for and has not heard back about. */
  moving: string[]
  onMove: (from: string) => void
  /** Asks GitHub again about a refused move. */
  onRetry: (from: string) => void
}) {
  return (
    <Scrolled
      render={<main aria-label="Projects" />}
      className="flex-1 bg-surface"
      // The list is the account's repositories, or the prompt to link one.
      remember={{
        key: 'projects',
        ready: catalog !== undefined,
      }}
    >
      <div className="mx-auto grid max-w-3xl gap-3 px-8 py-8">
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 md:grid-cols-3">
          <button
            type="button"
            data-project="0"
            className="flex items-start gap-3 rounded-xl border border-line bg-card p-3 text-left hover:bg-wash"
            onClick={() => onOpen('0')}
          >
            <span className="flex size-10 shrink-0 items-center justify-center rounded-lg border border-line text-dim">
              <SandboxIcon />
            </span>
            <span className="grid min-w-0 gap-1">
              <span className="font-mono text-sm font-medium text-ink">No project</span>
              <span className="font-mono text-2xs text-faint">Sandbox configuration</span>
            </span>
          </button>
        </div>
        {catalog === undefined && repositories === undefined ? (
          <p className="text-xs text-dim">Asking the hub…</p>
        ) : catalog?.state !== 'no-connections' || repositories?.length ? (
          <>
            {catalog?.state === 'no-connections' ? (
              <Card>
                <Row
                  line="Connections · 0"
                  actions={
                    <button type="button" className="btn" onClick={onSettings}>
                      Connections
                    </button>
                  }
                />
              </Card>
            ) : null}
            <CatalogNotices
              errors={catalog?.errors ?? []}
              onRefresh={onRefresh}
              onConnections={onSettings}
            />
            {catalog?.state === 'failed' && !repositories?.length ? null : (
              <Repositories
                repositories={repositories}
                icons={icons}
                favorites={favorites}
                nodes={nodes}
                overview={overview}
                api={api}
                onIcons={onIcons}
                onFavorite={onFavorite}
                onUnfavorite={onUnfavorite}
                onOpen={onOpen}
                moves={moves}
                moving={moving}
                onMove={onMove}
                onRetry={onRetry}
              />
            )}
          </>
        ) : (
          <div className="grid gap-3">
            <Card>
              <Row line="Connections · 0" />
            </Card>
            <button
              type="button"
              className="btn btn-primary justify-self-start"
              onClick={onSettings}
            >
              Connections
            </button>
          </div>
        )}
      </div>
    </Scrolled>
  )
}

function Repositories({
  repositories,
  icons,
  favorites,
  nodes,
  overview,
  api,
  onIcons,
  onFavorite,
  onUnfavorite,
  onOpen,
  moves,
  moving,
  onMove,
  onRetry,
}: {
  repositories: Repository[] | undefined
  icons: ProjectIcon[]
  favorites: ProjectFavorite[]
  nodes: NodeView[] | undefined
  /** What is being worked on, which is what a project is worth knowing about. */
  overview: Overview
  api: HubClient
  onIcons: (icons: ProjectIcon[]) => void
  onFavorite: (marked: ProjectFavorite) => void
  onUnfavorite: (repo: string) => void
  onOpen: (repo: string) => void
  moves: ProjectMove[]
  moving: string[]
  onMove: (from: string) => void
  /** Asks GitHub again about a refused move. */
  onRetry: (from: string) => void
}) {
  const starred = favorites
    .map((favorite) => String(favorite.projectId))
    .sort()
    .join('\n')
  const tokens = useProjectTokens(api, starred)
  const [query, setQuery] = useState('')
  const [open, setOpen] = useState(false)
  const [failure, setFailure] = useState<string>()

  if (repositories === undefined) return <p className="text-xs text-dim">Loading projects…</p>
  if (repositories.length === 0) {
    return <span className="text-xs text-dim">0 projects</span>
  }

  const groups = favoriteGroups(underHubNames(repositories, moves), favorites, overview)
  const asked = query.trim().toLowerCase()
  const shown =
    asked === ''
      ? groups.rest
      : groups.rest.filter((project) => project.repository.namespace.toLowerCase().includes(asked))

  // Only the repository that changed goes up. Nothing here closes over the
  // favourites this render was drawn from, so two stars pressed in quick
  // succession do not each start from the same array and lose one another.
  const star = (repo: string) => {
    void api
      .setProjectFavorite(repo)
      .then((marked) => {
        onFavorite(marked)
        setFailure(undefined)
      })
      .catch((error: Error) => setFailure(`could not star ${repo}: ${error.message}`))
  }

  const unstar = (repo: string) => {
    void api
      .clearProjectFavorite(repo)
      .then(() => {
        onUnfavorite(repo)
        setFailure(undefined)
      })
      .catch((error: Error) => setFailure(`could not unstar ${repo}: ${error.message}`))
  }

  return (
    <div className="grid gap-6">
      <ProjectMoveNotices
        moves={moves}
        projects={repositories}
        nodes={nodes ?? []}
        moving={moving}
        onMove={onMove}
        onRetry={onRetry}
      />
      {/*
        A star the hub refused. Said out loud rather than left as a press that
        did nothing: the only evidence of a favourite is where the project is
        on this screen, so a silent failure looks exactly like a slow one.
      */}
      {failure === undefined ? null : (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      )}

      {groups.favorites.length === 0 ? null : (
        <ul
          aria-label="Favorite projects"
          className="grid grid-cols-1 gap-3 sm:grid-cols-2 md:grid-cols-3"
        >
          {groups.favorites.map((project) => (
            <ProjectCard
              key={project.repository.projectId}
              project={project}
              icons={icons}
              nodes={nodes}
              token={tokens[project.repository.projectId]}
              origin={projectOrigin(project.repository, repositories)}
              api={api}
              onIcons={onIcons}
              onOpen={onOpen}
              onUnstar={unstar}
              moves={moves}
              moving={moving}
            />
          ))}
        </ul>
      )}

      {/*
        Closed by default, and closed is the point: the account is hundreds of
        repositories and the grid above is the screen. This is where one gets
        starred and where one you forgot to star is found again.
      */}
      <Collapsible.Root open={open} onOpenChange={setOpen} className="grid gap-2">
        <Collapsible.Trigger
          className="flex w-full cursor-pointer items-center gap-2 rounded-lg border-0
            bg-transparent px-3 py-2 font-mono text-2xs uppercase tracking-[0.08em] text-faint
            hover:bg-card"
        >
          <span aria-hidden="true">{open ? '▾' : '▸'}</span>
          Other repositories
          <span className="flex-1" />
          <span>{number(groups.rest.length)}</span>
        </Collapsible.Trigger>
        <Collapsible.Panel className="grid gap-2">
          <Input
            type="search"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder={`filter ${number(groups.rest.length)} repositories`}
            aria-label="Filter repositories"
            className="w-full"
          />
          <ul className="grid gap-0.5">
            {shown.map(({ repository, topics }) => (
              <li
                key={repository.projectId}
                className="flex items-center gap-3 rounded-lg px-3 py-1.5 hover:bg-card"
              >
                <button
                  type="button"
                  aria-label={`Favorite ${repository.namespace}`}
                  className="grid size-6 shrink-0 cursor-pointer place-items-center rounded-md
                    border-0 bg-transparent p-0 text-fainter hover:text-waiting-ink"
                  onClick={() => star(String(repository.projectId))}
                >
                  <StarIcon />
                </button>
                <button
                  type="button"
                  className="min-w-0 flex-1 cursor-pointer truncate border-0 bg-transparent p-0
                    text-left font-mono text-xs text-ink-2 hover:text-accent-deep"
                  onClick={() => onOpen(String(repository.projectId))}
                >
                  {repository.namespace}
                  {projectOrigin(repository, repositories) === undefined ? null : (
                    <span className="block text-2xs text-faint">
                      {projectOrigin(repository, repositories)}
                    </span>
                  )}
                </button>
                {/*
                  The one fact that survives not being starred: work is already
                  under way here. A project somebody forgot to star is still
                  findable by the topics running in it.
                */}
                {topics > 0 ? (
                  <span className="shrink-0 font-mono text-2xs text-waiting-ink">
                    {topics} topic{topics === 1 ? '' : 's'}
                  </span>
                ) : null}
                <span className="shrink-0 font-mono text-2xs text-faint">
                  {repository.activityAt ? when(repository.activityAt) : ''}
                </span>
                <span className="shrink-0 font-mono text-2xs text-fainter">
                  {repository.webUrl === ''
                    ? 'disconnected'
                    : repository.private
                      ? 'private'
                      : 'public'}
                </span>
              </li>
            ))}
          </ul>
        </Collapsible.Panel>
      </Collapsible.Root>
    </div>
  )
}

/**
 * The stored token for each starred project, one request each.
 *
 * One GET per favorite, on mount and whenever the set of favorites changes.
 * That is a handful of requests — the whole point of the star is that an
 * operator keeps five or ten — and it is why this is not asked for every
 * repository on the account.
 *
 * A request that failed records `unreadable` rather than nothing. Absent is
 * "the answer has not arrived", which the verdict is right to compute without —
 * an unanswered token is evidence of neither a good one nor a bad one. A
 * request that failed is a different fact, and dropping it would spend the
 * verdict's silence on something that did go wrong. The token itself is never
 * here — the hub only ever returns its status.
 */
function useProjectTokens(api: HubClient, starred: string): Record<string, TokenAnswer> {
  const [tokens, setTokens] = useState<Record<string, TokenAnswer>>({})

  useEffect(() => {
    let live = true
    const repos = starred === '' ? [] : starred.split('\n')

    void Promise.all(
      repos.map((repo) =>
        api
          .projectCredential(repo)
          .then((status) => [repo, status as TokenAnswer] as const)
          .catch(() => [repo, 'unreadable' as TokenAnswer] as const),
      ),
    ).then((answers) => {
      if (!live) return

      setTokens(Object.fromEntries(answers))
    })

    return () => {
      live = false
    }
  }, [api, starred])

  return tokens
}

/** What colour a verdict is said in, which is the whole of the dot beside it. */
const TONES: Record<ProjectVerdict['tone'], string> = {
  bad: 'bg-bad',
  waiting: 'bg-waiting',
  idle: 'bg-idle',
}

/**
 * One starred project: its picture, its name, whether it is ready, and what is
 * already happening in it.
 *
 * Three controls on one card, and only one of them is the card. The star and
 * the icon each change one operator-owned fact and sit outside the body button
 * for it — a button cannot contain a button, and pressing the star to open the
 * page would be the wrong thing happening either way.
 */
function ProjectCard({
  project,
  origin,
  icons,
  nodes,
  token,
  api,
  onIcons,
  onOpen,
  onUnstar,
  moves,
  moving,
}: {
  project: ProjectEntry
  origin: string | undefined
  icons: ProjectIcon[]
  nodes: NodeView[] | undefined
  token: TokenAnswer | undefined
  api: HubClient
  onIcons: (icons: ProjectIcon[]) => void
  onOpen: (repo: string) => void
  onUnstar: (repo: string) => void
  moves: ProjectMove[]
  moving: string[]
}) {
  const repo = String(project.repository.projectId)
  const namespace = project.repository.namespace
  const slash = namespace.lastIndexOf('/')
  const owner = slash === -1 ? '' : namespace.slice(0, slash)
  const name = slash === -1 ? namespace : namespace.slice(slash + 1)
  // A move under way says so on the card's one line, in place of the usual.
  const move = moveOf(moves, repo)
  const verdict =
    move === undefined
      ? project.repository.webUrl === ''
        ? { words: 'disconnected', tone: 'idle' as const }
        : projectVerdict(nodes, token, Date.now(), project.repository.provider)
      : moveVerdict(move, nodes ?? [], moving.includes(String(move.projectId)))

  return (
    <li className="relative rounded-xl border border-line bg-card p-3">
      <div className="flex items-start gap-3">
        <ProjectIconField
          repo={repo}
          namespace={namespace}
          icon={icons.find((chosen) => String(chosen.projectId) === repo)?.icon}
          icons={icons}
          api={api}
          onIcons={onIcons}
        />
        {/*
          The card is the way in. A project has a page of its own — its
           readiness on each machine, its token, what its
          sandboxes have been refused, its topics — and the card is what opens
          it, the way a topic row opens the dashboard.
        */}
        <button
          type="button"
          // The card's accessible name is a sentence about this project's state
          // — the verdict changes with the fleet — so nothing can address the
          // card by name. This is what a test opens, the way `[data-harness]`
          // and `[data-project-icon]` are what a topic row is found by.
          data-project={repo}
          data-project-name={namespace}
          className="grid min-w-0 flex-1 cursor-pointer gap-1 border-0 bg-transparent p-0 pr-14
            text-left"
          onClick={() => onOpen(repo)}
        >
          <span className="truncate font-mono text-sm font-medium text-ink">{name}</span>
          <span className="truncate font-mono text-2xs text-faint">{owner}</span>
          {origin === undefined ? null : (
            <span className="truncate font-mono text-2xs text-faint">{origin}</span>
          )}
          {verdict === undefined ? null : (
            <span className="flex items-center gap-1.5 font-mono text-2xs text-dim">
              <span
                aria-hidden="true"
                className={`size-1.5 shrink-0 rounded-full ${TONES[verdict.tone]}`}
              />
              <span className="truncate">{verdict.words}</span>
            </span>
          )}
          <span className="font-mono text-2xs text-faint">
            {project.topics === 0
              ? 'no topics'
              : `${project.topics} topic${project.topics === 1 ? '' : 's'}`}
          </span>
        </button>
      </div>

      <div className="absolute right-2 top-2 flex items-center gap-1.5">
        {sandboxAvailable(nodes) ? (
          <Tooltip content="Sandbox available">
            <span role="img" aria-label="Sandbox available" className="relative mr-1 text-dim">
              <SandboxIcon />
              <svg
                viewBox="0 0 12 12"
                aria-hidden="true"
                className="absolute -right-1 -bottom-1 size-2.5 rounded-full bg-card text-running"
                fill="none"
                stroke="currentColor"
                strokeWidth="2"
              >
                <path d="m2 6 2.5 2.5L10 3" />
              </svg>
            </span>
          </Tooltip>
        ) : null}
        <button
          type="button"
          aria-label={`Unfavorite ${namespace}`}
          className="grid size-6 cursor-pointer place-items-center rounded-md border-0
            bg-transparent p-0 text-waiting hover:text-waiting-ink"
          onClick={() => onUnstar(repo)}
        >
          <StarIcon filled />
        </button>
      </div>
    </li>
  )
}

/**
 * The icon, which is its own control: pressing it opens the dialog that
 * carries the actions. Projects and machines share the field and its dialog;
 * what is a project's here is the repo it is kept against.
 */
export function ProjectIconField({
  repo,
  namespace,
  icon,
  icons,
  api,
  onIcons,
}: {
  repo: string
  namespace?: string
  icon: string | undefined
  icons: ProjectIcon[]
  api: HubClient
  onIcons: (icons: ProjectIcon[]) => void
}) {
  return (
    <IconField
      subject={namespace ?? repo}
      title="Project icon"
      ariaLabel={`Change the icon for ${namespace ?? repo}`}
      icon={icon}
      accept="image/png,image/jpeg,image/svg+xml"
      formats="png, jpeg or svg"
      save={(chosen) => api.setProjectIcon(repo, chosen)}
      clear={() => api.clearProjectIcon(repo)}
      onSaved={(saved) =>
        onIcons(
          saved === undefined
            ? icons.filter((chosen) => String(chosen.projectId) !== repo)
            : [saved, ...icons.filter((chosen) => String(chosen.projectId) !== repo)],
        )
      }
    />
  )
}
