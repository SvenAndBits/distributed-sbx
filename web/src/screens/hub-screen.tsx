import { Menu } from '@base-ui/react/menu'
import { Popover } from '@base-ui/react/popover'
import {
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import type { SortDescriptor } from 'react-aria-components'

import { ApiError, type HubClient } from '../api/client.ts'
import type { Terminal } from '../api/protocol.ts'
import type {
  GithubState,
  Hub,
  NodeIcon,
  NodeView,
  Overview,
  ProjectFavorite,
  ProjectIcon,
  ProjectMove,
  ProjectNode,
  Repository,
  TopicView,
} from '../api/types.ts'
import { began, type History } from '../ui/browsing.ts'
import {
  closedFile,
  type FileTab,
  keptFile,
  openedFile,
  type StoredFileView,
  storeBrowserDir,
  storedBrowserDir,
  storedFileTabs,
  storedFileViews,
  storeFileTabs,
  storeFileViews,
} from '../ui/file-tabs.ts'
import { baseName } from '../ui/files.ts'
import { useFormats } from '../ui/format.ts'
import { activeCatalogErrors, catalogErrorText } from '../ui/github-status.ts'
import { HotkeyProvider, ShortcutTooltip, useHotkey } from '../ui/hotkeys.tsx'
import { WarningIcon } from '../ui/icons.tsx'
import { HeldInDialog, IconButton, Modal } from '../ui/kit.tsx'
import { machineName } from '../ui/machines.ts'
import { item as menuItem, Surface } from '../ui/menu.tsx'
import { Notice } from '../ui/notice.tsx'
import { survivingTab } from '../ui/pane-tabs.ts'
import { poll } from '../ui/poll.ts'
import { catalogAnswerScope, catalogRetryDelay } from '../ui/project-catalog.ts'
import { knownRepositories, withFavorite, withoutFavorite } from '../ui/projects.ts'
import { Column, Columns, Middle, ResizeHandle } from '../ui/resize.tsx'
import { hasAddress, rememberedAddress, restoredSelection, screenFromHash } from '../ui/routing.ts'
import { Scrolled } from '../ui/scroll-area.tsx'
import { troubleOf } from '../ui/terminal-close.ts'
import { chooseTheme, type ThemeChoice, useThemeChoice } from '../ui/theme.ts'
import { TopicPageContext, useTopicPages } from '../ui/topic-pages.tsx'
import { appVersion, mismatched } from '../ui/version.ts'
import { type RememberedPane, rememberView, storedView } from '../ui/view-memory.ts'
import { opener, terminalKey } from './attachment.ts'
import { BrowserPane } from './browser-pane.tsx'
import { BrowserRequests } from './browser-requests.ts'
import { CloseTerminal, type Closing } from './close-terminal.tsx'
import { type Drafts, draftKey, forgottenDrafts } from './file-editor.ts'
import { type FileFace, type FileMemory, FilePane } from './file-pane.tsx'
import { useFileRoots } from './file-roots.ts'
import { useFilesModel } from './files-model.ts'
import { filesTarget } from './files-target.ts'
import { FirstRun } from './first-run.tsx'
import { FleetConnections, useFleetRequests } from './fleet-connections.tsx'
import { FleetScreen } from './fleet-screen.tsx'
import { HubConfiguration } from './hub-configuration.tsx'
import { MCPApprovals, useMCPApprovals } from './mcp-approvals.tsx'
import { MCPScreen } from './mcp-screen.tsx'
import { NodesScreen } from './nodes-screen.tsx'
import { NoticeBar, useNotices } from './notice-bar.tsx'
import { OperationView, operationShown } from './operation-progress.tsx'
import { type ConfigNavigation, ProjectConfigScreen } from './project-config-screen.tsx'
import { ProjectScreen } from './project-screen.tsx'
import { ProjectsScreen } from './projects-screen.tsx'
import { Rail } from './rail.tsx'
import { SettingsScreen } from './settings-screen.tsx'
import { type Selection, Sidebar, type SidebarActions } from './sidebar.tsx'
import { Tabs } from './tabs.tsx'
import { TerminalPane, type Typing } from './terminal-pane.tsx'
import { TopicDashboard } from './topic-dashboard.tsx'
import { Unreachable } from './unreachable.tsx'
import { WebPane } from './web-pane.tsx'

/**
 * The hub, on one screen.
 *
 * Topics on the left, the terminal in the middle, detail on the right. There is
 * no navigating to a machine and then to a topic: an operator who has to go
 * looking to find out whether anything needs them will not look.
 *
 * There is no router. The three screens across the top are three states of this
 * one component, and an address bar that named them would be inventing
 * navigation the app does not have: nothing here is worth a bookmark, and a
 * reload puts the operator back on the hub, which is where they want to be.
 */

/**
 * Everything is polled: a node appearing, or a topic becoming ready, is the
 * news. The gap between one round finishing and the next starting, rather than
 * the gap between two rounds starting — see `poll`.
 */
const POLL = 2000

/** GitHub's repository list changes much more slowly than the running fleet. */
const PROJECT_REFRESH = 5 * 60 * 1000
// Browser timeouts overflow above a signed 32-bit millisecond delay.
const MAX_RETRY_TIMEOUT = 2 ** 31 - 1

/**
 * What a file tab's unsaved document is filed under: the tab, said in full.
 *
 * Every part of it is part of what the tab is — two topics of one project
 * share a checkout, so the same path is a different file in each topic's VM —
 * and it is the string the
 * pane is mounted under as well, so a remount finds this tab's document and
 * no other tab's.
 */
function tabKey(view: TopicView, tab: FileTab): string {
  return draftKey({
    nodeId: view.nodeId,
    topicId: view.topic.id,
    root: tab.root,
    path: tab.path,
  })
}
/**
 * The screens across the top, plus the one that is not up there: a project's
 * own page is reached from a card on the Projects screen and never from the tab
 * bar, the way the topic dashboard is reached from a topic. `SCREENS` is the
 * bar, so `project` is deliberately not in it — and the Projects tab stays the
 * current one while a project is open, because that is where the operator is.
 */
type Screen =
  | 'hub'
  | 'projects'
  | 'project'
  | 'project-config'
  | 'nodes'
  | 'fleet'
  | 'mcp'
  | 'settings'

/**
 * What the tab bar has open instead of the topic's dashboard: one of the
 * topic's terminals, a file opened from the tree, or the file browser. The
 * dashboard's tab is the absence of all three, which is what keeps it the
 * bar's fixed anchor.
 *
 * The browser carries no directory of its own: there is one per topic and
 * where it is looking is remembered per topic below, so a tab that also held
 * a directory would be a second answer to the same question.
 */
type OpenTab =
  | { kind: 'terminal'; topicId: string; terminalId: string }
  | {
      kind: 'file'
      topicId: string
      path: string
      /**
       * Which face the gesture that opened it asked for, when it asked for
       * one. The gesture's face is not stored: it is about the moment the
       * operator clicked. The face the pane last showed is kept per file
       * with the file's offsets, `storedFileViews`.
       */
      face?: FileFace
      focusEditor?: boolean
      fragment?: string
    }
  | { kind: 'browser'; topicId: string }

function paneId(tab: OpenTab): string {
  switch (tab.kind) {
    case 'terminal':
      return `terminal:${tab.terminalId}`
    case 'file':
      return `file:${tab.path}`
    case 'browser':
      return 'browser'
  }
}

/** The screen the address bar names right now, and `hub` when it names none. */
function screenNow(current: Screen): Screen {
  return screenFromHash(window.location.hash, current, 'hub')
}

const EVERY_SCREEN = Object.keys({
  hub: true,
  projects: true,
  project: true,
  'project-config': true,
  nodes: true,
  fleet: true,
  mcp: true,
  settings: true,
} satisfies Record<Screen, true>) as Screen[]

/**
 * The address to remember for a screen. Read from the address bar rather than
 * from the screen's state, because Fleet moves
 * through its addresses with `pushState` and `replaceState`, which fire no
 * event.
 */
function addressNow(screen: Screen): string | undefined {
  return hasAddress(screen) ? rememberedAddress(screen, window.location.hash) : undefined
}

/**
 * The screen to open on: the one the address names, and otherwise the one the
 * view memory holds. An address is an instruction, so it wins. A remembered
 * screen that has an address of its own gets it back, with the selection the
 * address carries.
 *
 * Called as a `useState` initializer, so it may run twice under StrictMode;
 * the `replaceState` below writes the same address both times.
 */
function openingScreen(): Screen {
  if (window.location.hash !== '') return screenNow('hub')

  const view = storedView()
  const screen = EVERY_SCREEN.find((one) => one === view.screen)
  if (screen === undefined) return 'hub'
  // Caller validation: a remembered page must name a local project ID, never a namespace.
  if (
    (screen === 'project' || screen === 'project-config') &&
    (view.project === undefined ||
      (!(screen === 'project-config' && view.project === '0') &&
        !/^[1-9]\d*$/.test(view.project)) ||
      !Number.isSafeInteger(Number(view.project)))
  )
    return 'projects'
  if (hasAddress(screen)) {
    const address = rememberedAddress(screen, `#${view.address ?? ''}`)
    window.history.replaceState(null, '', `#${address}`)
  }

  return screen
}

/** The parts of a pane tab that outlive the page. */
function paneMemory(tab: OpenTab | undefined): RememberedPane | undefined {
  switch (tab?.kind) {
    case undefined:
      return undefined
    case 'terminal':
      return { kind: 'terminal', topicId: tab.topicId, terminalId: tab.terminalId }
    case 'file':
      return { kind: 'file', topicId: tab.topicId, path: tab.path }
    case 'browser':
      return { kind: 'browser', topicId: tab.topicId }
  }
}

export function HubScreen(props: {
  api: HubClient
  hub: Hub | undefined
  onLogOut: () => void
  /** The desktop shell's hub tabs, in the header before the theme switch. */
  tabs?: ReactNode
}) {
  // A format change, here or from another window of the profile, redraws the
  // whole mounted tree from this component, so every value takes the new
  // format at once.
  useFormats()
  return (
    <HotkeyProvider>
      <HubScreenContent key={props.api.origin} {...props} />
    </HotkeyProvider>
  )
}

function HubScreenContent({
  api,
  hub,
  onLogOut,
  tabs,
}: {
  api: HubClient
  /** What the hub says it is. Undefined until it has answered. */
  hub: Hub | undefined
  onLogOut: () => void
  tabs?: ReactNode
}) {
  const [screen, updateScreen] = useState<Screen>(openingScreen)
  const fleetRequests = useFleetRequests(api)
  const mcpApprovals = useMCPApprovals(api)
  const configNavigation = useRef<ConfigNavigation | null>(null)
  const [configDirty, setConfigDirty] = useState(false)
  const acceptedAddress = useRef(window.location.hash)
  // Capture the initiating control, not whichever control has focus when a
  // delayed overview finally mounts the terminal. Restoration grants no focus.
  const terminalFocusFrom = useRef<Element | null>(null)
  const navigate = useCallback((action: () => void) => {
    if (configNavigation.current) configNavigation.current.request(action)
    else action()
  }, [])
  const setScreen = useCallback(
    (next: Screen, focusFrom: Element | null = null) => {
      navigate(() => {
        terminalFocusFrom.current = next === 'hub' ? focusFrom : null
        if (hasAddress(next)) window.location.hash = next
        else if (screenNow(next) !== next)
          window.history.pushState(null, '', window.location.pathname + window.location.search)
        acceptedAddress.current = window.location.hash
        updateScreen(next)
      })
    },
    [navigate],
  )
  useHotkey('screen.hub', () => setScreen('hub', document.activeElement))
  useHotkey('screen.projects', () => setScreen('projects'))
  useHotkey('screen.nodes', () => setScreen('nodes'))
  useHotkey('screen.fleet', () => setScreen('fleet'))
  useHotkey('screen.mcp', () => setScreen('mcp'))
  useHotkey('screen.settings', () => setScreen('settings'))
  useEffect(() => {
    const changed = () => {
      const requested = window.location.hash
      if (requested === acceptedAddress.current) return
      // Keep the editor's address until the complete address-driven action is accepted.
      window.history.replaceState(
        null,
        '',
        window.location.pathname + window.location.search + acceptedAddress.current,
      )
      navigate(() => {
        window.history.replaceState(
          null,
          '',
          window.location.pathname + window.location.search + requested,
        )
        acceptedAddress.current = requested
        updateScreen((current) => screenFromHash(requested, current, 'hub'))
      })
    }
    window.addEventListener('popstate', changed)
    window.addEventListener('hashchange', changed)
    return () => {
      window.removeEventListener('popstate', changed)
      window.removeEventListener('hashchange', changed)
    }
  }, [navigate])
  // Which project the project page is about. Set by the Projects screen when a
  // row is opened, or by the view memory on load, and cleared on the way back
  // so the page is never rendered about a project nobody asked for.
  const [project, setProject] = useState(() =>
    screen === 'project' || screen === 'project-config' ? storedView().project : undefined,
  )
  // Written on every screen change, and again as the page goes away, which
  // is when an address the screen changed in place is read.
  useEffect(() => {
    const write = () => rememberView({ screen, project, address: addressNow(screen) })
    write()
    window.addEventListener('pagehide', write)

    return () => window.removeEventListener('pagehide', write)
  }, [screen, project])
  // Undefined until the first answer, like `github`: a hub that has not been
  // asked yet has no nodes and no lack of them, and the first-run screen would
  // be a claim about the fleet made before looking at it.
  const [nodes, setNodes] = useState<NodeView[]>()
  // Whether the overview has been answered at least once. The overview itself
  // cannot say: an empty fleet and an unasked hub are the same object.
  const [fleetRead, setFleetRead] = useState(false)
  const [everything, setEverything] = useState<Overview & { receivedAt: number }>({
    receivedAt: 0,
    browserRequests: [],
    nodeNotices: {},
    topics: [],
    unreachable: [],
    ending: [],
  })
  // Undefined until the first answer: "no account linked" is a claim the UI
  // should only make once the hub has actually said it.
  const [github, setGithub] = useState<GithubState>()
  const [gitlab, setGitlab] = useState<import('../api/types.ts').GitlabState>()
  const [catalog, setCatalog] = useState<import('../api/types.ts').Catalog>()
  const [remembered, setChosen] = useState<Selection>()
  const [webSelection, setWebSelection] = useState<{ topicId: string; id: string }>()
  const webFocusRequested = useRef(false)
  const [icons, setIcons] = useState<ProjectIcon[]>([])
  // The pictures the operator gave machines. Not on the poll, and not part of
  // the GitHub catalog: a picture is set a few times and read on every sidebar
  // row, so it is fetched once and folded into as the operator changes one.
  const [nodeIcons, setNodeIcons] = useState<NodeIcon[]>([])
  // The projects the operator starred, which is what the Projects screen is
  // and the order the New topic dialog offers. Part of the catalog because it
  // is about the linked account's repositories and goes when they do.
  const [favorites, setFavorites] = useState<ProjectFavorite[]>([])
  const [repositories, setRepositories] = useState<Repository[]>()
  const [savedProjects, setSavedProjects] = useState<import('../api/types.ts').Project[]>([])
  // Repositories GitHub moved that the hub found, on the fleet's poll: a move
  // an away node finishes when it reconnects is gone on the next round.
  const [moves, setMoves] = useState<ProjectMove[]>([])
  // The moves this app asked for and has not heard back about.
  const [moving, setMoving] = useState<string[]>([])
  // Bumped to re-read the catalog at once, after a move renamed what it holds.
  const [catalogTick, setCatalogTick] = useState(0)
  const catalogWake = useRef<(() => void) | undefined>(undefined)
  const retriedGithubPauses = useRef(new Set<string>())
  const [, setPauseClock] = useState(0)
  const [projectNodes, setProjectNodes] = useState<ProjectNode[]>([])
  const [catalogFor, setCatalogFor] = useState('')
  const [catalogFailure, setCatalogFailure] = useState<string>()
  const catalogRevision = useRef(0)
  const [failure, setFailure] = useState<string>()
  // The terminal the operator has been asked about, from the moment the node
  // refuses to close it until it is closed or the failure has been read.
  const [closing, setClosing] = useState<Closing>()
  const topicActions = useRef<SidebarActions | null>(null)
  const [topicActionsReady, setTopicActionsReady] = useState(false)
  const fleetReadGeneration = useRef(0)

  const load = useCallback(() => {
    const generation = ++fleetReadGeneration.current
    return Promise.all([
      api.nodes().then(setNodes),
      api.overview().then((overview) => {
        // A post-mutation overview supersedes any older in-flight reads.
        if (generation !== fleetReadGeneration.current) return
        setEverything({ ...overview, receivedAt: performance.now() })
        // What separates a fleet with no work from one nobody has asked yet.
        setFleetRead(true)
      }),
      api.github().then(setGithub),
      api.gitlab().then(setGitlab),
      api.projectMoves().then((report) => setMoves(report.moves)),
    ])
      .then(() => setFailure(undefined))
      .catch((error: Error) => {
        // A token the hub no longer honours — it expired, or the hub was
        // reinstalled — is not an error to show on the screen behind it. The
        // client has already dropped it; this puts the operator where they
        // can do something about it.
        if (error instanceof ApiError && error.status === 401) {
          onLogOut()

          return
        }

        setFailure(error.message)
      })
  }, [api, onLogOut])

  // One round at a time. Each ask above can wait on a node, and an
  // interval that started a round regardless of the last one piled them up
  // until the operator's own write queued behind reads that were already stale.
  useEffect(() => poll(load, POLL), [load])
  useEffect(
    () =>
      api.onNetworkSilenceChanged(() => {
        void load()
      }),
    [api, load],
  )

  // A node's picture is read once rather than on the two-second poll the fleet
  // already rides: an icon is a data URI, and carrying every one of them on
  // every round is the whole set's bytes for a preference that moves a few
  // times a year. A second client picks a change up on its next load, as it
  // does for a project's.
  useEffect(() => {
    let live = true
    void api
      .nodeIcons()
      .then((found) => {
        if (live) setNodeIcons(found)
      })
      .catch((error: Error) => setFailure(error.message))

    return () => {
      live = false
    }
  }, [api])

  /**
   * Closing a terminal, both times it is asked.
   *
   * The same call twice: the node refuses one that has processes under it and
   * answers with them, and the second carries the operator's answer to that.
   * Asking what is running is not a separate request — a list read before the
   * dialog opened would be a list the close no longer matches.
   *
   * Whatever comes back that is not a close stays on screen as the dialog. That
   * includes the two ways a forced close fails, which are not the same thing
   * and are not the same screen: nothing signalled is a tree still running, and
   * survivors are processes nothing on that machine holds any more.
   */
  const closeTerminal = useCallback(
    (what: { topicId: string; terminalId: string; label: string }, force: boolean) => {
      if (!force) tabCloseOpener.current = document.activeElement as HTMLElement | null
      if (force) setClosing((was) => (was === undefined ? was : { ...was, working: true }))

      return api
        .closeTerminal(what.topicId, what.terminalId, force)
        .then(() => {
          setClosing(undefined)
          setFailure(undefined)

          return load()
        })
        .catch((error: unknown) => {
          // A terminal the node no longer has is a terminal that is closed,
          // which is what was asked for. It happens when the shell exits on its
          // own while the question is on screen: the node forgets a terminal
          // whose process has gone, and the close that follows finds nothing.
          if (error instanceof ApiError && error.status === 404) {
            setClosing(undefined)

            return load()
          }

          setClosing({ ...what, trouble: troubleOf(error), working: false })

          // Reloaded even though this failed, because one of the failures took
          // the shell with it: the tab is gone on the machine, and a bar still
          // offering it would offer a terminal that answers nothing.
          return load()
        })
    },
    [api, load],
  )

  const catalogAccount =
    github === undefined || gitlab === undefined
      ? undefined
      : [
          ...github.connections.map(
            (connection) => `github:${connection.id}:${connection.revision}:${connection.present}`,
          ),
          ...gitlab.connections.map(
            (connection) =>
              `gitlab:${connection.instance}:${connection.id}:${connection.revision}:${connection.present}`,
          ),
        ]
          .sort()
          .join(',')

  // biome-ignore lint/correctness/useExhaustiveDependencies: catalogTick is the signal to re-read, not a value the read uses
  useEffect(() => {
    if (catalogAccount === undefined) {
      setCatalogFor('')
      setRepositories(undefined)
      setSavedProjects([])
      setCatalog(undefined)
      setIcons([])
      setFavorites([])
      setProjectNodes([])
      setCatalogFailure(undefined)

      return
    }

    let live = true
    let loaded = false
    let running = false
    let requested = false
    let timer: ReturnType<typeof setTimeout> | undefined

    const refresh = async () => {
      running = true
      const revision = catalogRevision.current
      let againIn = PROJECT_REFRESH

      try {
        const [found, chosenIcons, starred, remembered, saved] = await Promise.all([
          api.repositories(),
          api.projectIcons(),
          api.projectFavorites(),
          api.projectNodes(),
          api.projects(),
        ])
        const scope = catalogAnswerScope(live, revision, catalogRevision.current)
        if (scope === 'discard') return

        setRepositories(found.repositories)
        setSavedProjects(saved.projects)
        setCatalog(found)
        // A refresh started before a local mutation must not put its older
        // answer back over the value the operator just chose.
        if (scope === 'all') {
          setIcons(chosenIcons)
          setFavorites(starred)
          setProjectNodes(remembered)
        }
        setCatalogFor(catalogAccount)
        setCatalogFailure(undefined)
        loaded = true
      } catch (error) {
        if (!live) return
        setCatalogFailure(error instanceof Error ? error.message : 'could not load projects')
        // A first load that failed is retried promptly. Once stale data is on
        // screen, an upstream outage keeps the slower refresh cadence instead
        // of hammering GitHub while that data remains useful.
        againIn = catalogRetryDelay(loaded, POLL, PROJECT_REFRESH)
      }

      running = false
      if (live) {
        if (requested) {
          requested = false
          void refresh()
        } else timer = setTimeout(refresh, againIn)
      }
    }

    const wake = () => {
      if (timer !== undefined) clearTimeout(timer)
      // A deadline reached during acquisition needs one read after that older
      // request finishes, not overlapping catalog requests or one per resource.
      if (running) requested = true
      else void refresh()
    }
    catalogWake.current = wake

    void refresh()

    return () => {
      live = false
      if (catalogWake.current === wake) catalogWake.current = undefined
      if (timer !== undefined) clearTimeout(timer)
    }
  }, [api, catalogAccount, catalogTick])

  const retrySchedule = JSON.stringify(
    github?.connections.flatMap((connection) => {
      const pauses = [
        ...connection.pauses,
        ...(catalogFor === catalogAccount
          ? (catalog?.errors.flatMap((error) =>
              error.provider === 'github' && error.connectionId === connection.id && error.rateLimit
                ? [error.rateLimit]
                : [],
            ) ?? [])
          : []),
      ]
      const latest = new Map<string, (typeof pauses)[number]>()
      for (const pause of pauses) {
        const key = `${pause.resource}:${pause.kind}`
        const previous = latest.get(key)
        // A catalog response predating a longer connection pause cannot bring
        // its earlier retry deadline back into the schedule.
        if (!previous || Date.parse(pause.retryAt) > Date.parse(previous.retryAt))
          latest.set(key, pause)
      }
      return [...latest.values()].map((pause) => [
        `${connection.id}:${connection.revision}:${pause.resource}:${pause.kind}:${pause.retryAt}`,
        Date.parse(pause.retryAt),
      ])
    }) ?? [],
  )
  useEffect(() => {
    const deadlines = new Map<string, number>(JSON.parse(retrySchedule) as [string, number][])
    const consumed = retriedGithubPauses.current
    for (const key of consumed) {
      if (!deadlines.has(key)) consumed.delete(key)
    }
    let live = true
    let timer: ReturnType<typeof setTimeout> | undefined
    const schedule = () => {
      const pending = [...deadlines].filter(([key]) => !consumed.has(key))
      if (!pending.length) return
      const due = Math.min(...pending.map(([, at]) => at))
      timer = setTimeout(
        () => {
          const now = Date.now()
          // Long provider deadlines and a clock moved backwards must not cause
          // an early acquisition or an overflowing timeout retry loop.
          if (now < due) {
            schedule()
            return
          }
          for (const [key, at] of pending) {
            if (at <= now) consumed.add(key)
          }
          // Expiry removes warnings immediately, before a fresh acquisition succeeds.
          setPauseClock((tick) => tick + 1)
          catalogWake.current?.()
          void api
            .github()
            .then((state) => {
              if (live) setGithub(state)
            })
            .catch((error: Error) => {
              if (live) setFailure(error.message)
            })
          schedule()
        },
        Math.min(MAX_RETRY_TIMEOUT, Math.max(0, due - Date.now())),
      )
    }
    schedule()
    return () => {
      live = false
      clearTimeout(timer)
    }
  }, [api, retrySchedule])

  // A move the hub has made renamed what the catalog holds — the favourite, the
  // icon, the remembered node — so the catalog is read again the moment the
  // fleet's poll shows one still owing a node's part. A move finished inside
  // another window's request is never seen here, and waits for the catalog's
  // own refresh.
  const madeMoves = moves
    .filter((move) => move.movedAt !== undefined)
    .map((move) => `${move.projectId}:${move.movedAt}`)
    .join('\n')
  useEffect(() => {
    if (madeMoves !== '') setCatalogTick((tick) => tick + 1)
  }, [madeMoves])

  // Never show one linked account's cached projects under another one's name.
  const catalogCurrent = catalogFor === catalogAccount
  // Only the current credential revision can extend a catalog warning. Status
  // polls see extensions before the next five-minute catalog acquisition.
  const visibleCatalog =
    catalogCurrent && catalog
      ? {
          ...catalog,
          errors: catalog.errors.map((error) => {
            // Only GitHub throttle failures have local pause facts to reconcile.
            if (error.provider !== 'github' || !error.rateLimit) return error
            const connection = github?.connections.find((entry) => entry.id === error.connectionId)
            const rateLimit = (connection?.pauses ?? []).reduce(
              (latest, pause) =>
                Date.parse(pause.retryAt) > Date.parse(latest.retryAt) ? pause : latest,
              error.rateLimit,
            )
            return { ...error, rateLimit }
          }),
        }
      : undefined
  const catalogRepositories =
    catalogCurrent && repositories !== undefined
      ? knownRepositories(repositories, savedProjects, favorites, everything, moves)
      : undefined
  const catalogIcons = catalogCurrent ? icons : []
  const catalogFavorites = catalogCurrent ? favorites : []
  const catalogProjectNodes = catalogCurrent ? projectNodes : []

  const updateIcons = (next: ProjectIcon[]) => {
    catalogRevision.current += 1
    setIcons(next)
  }

  // Folded into whatever is held now rather than into a list a screen was
  // rendered from: two stars pressed inside one poll interval both survive.
  const markFavorite = (marked: ProjectFavorite) => {
    catalogRevision.current += 1
    setFavorites((current) => withFavorite(current, marked))
  }

  const unmarkFavorite = (repo: string) => {
    catalogRevision.current += 1
    setFavorites((current) => withoutFavorite(current, repo))
  }

  // The operator's Move. The hub's part is made at once and the nodes' while
  // the request runs; the fleet's poll shows the parts land. A project page
  // open on the old name follows the project to its new one.
  const moveProject = (from: string) => {
    setMoving((current) => [...current, from])
    void api
      .moveProject(from)
      .then((report) => {
        setMoves(report.moves)
        // Keep navigation made while Move was pending; only retarget its source selection.
        setProject((current) => (current === from ? String(report.projectId) : current))
        setRepositories((current) =>
          current?.map((repository) => {
            const accepted = report.moves.find(
              (move) => move.projectId === repository.projectId && move.movedAt !== undefined,
            )
            return accepted === undefined ? repository : { ...repository, namespace: accepted.to }
          }),
        )
        setCatalogTick((tick) => tick + 1)
        setFailure(undefined)
        void load()
      })
      .catch((error: Error) => setFailure(`could not move ${from}: ${error.message}`))
      .finally(() => setMoving((current) => current.filter((one) => one !== from)))
  }

  // Try again on a refused move: GitHub is asked now, and what the hub makes
  // of its answer is the moves this screen shows.
  const recheckMove = (from: string) => {
    setMoving((current) => [...current, from])
    void api
      .recheckProjectMove(from)
      .then((report) => {
        setMoves(report.moves)
        setFailure(undefined)
      })
      .catch((error: Error) => setFailure(`could not ask GitHub about ${from}: ${error.message}`))
      .finally(() => setMoving((current) => current.filter((one) => one !== from)))
  }

  const rememberProjectNode = (repo: string, nodeId: string) => {
    catalogRevision.current += 1
    setProjectNodes((current) => [
      { projectId: Number(repo), nodeId, usedAt: new Date().toISOString() },
      ...current.filter((entry) => String(entry.projectId) !== repo),
    ])
  }

  // The selection is held as ids and resolved against the latest poll, so a
  // topic that changed underneath is redrawn rather than frozen, and one that
  // went away takes the terminal with it instead of leaving a dead socket.
  const chosen = remembered
  const topic = everything.topics.find(
    (view) => view.nodeId === chosen?.nodeId && view.topic.id === chosen.topicId,
  )
  const chosenNode = chosen?.nodeId
  const chosenTopic = chosen?.topicId

  // The workspace's filesystem, held here rather than in the rail's Files tab
  // so that its listings outlive the tab: switching tabs and back must not
  // re-walk every open directory, and the file browser beside the terminals
  // reads the same directories the tree does. It starts no work of its own,
  // so the poll re-rendering this screen every two seconds costs nothing.
  const files = useFilesModel(api, filesTarget(topic))

  // A node that stopped answering still has its topics on the list — they are
  // the hub's — so the pane says the machine is away above whatever it shows.
  const gone =
    chosen === undefined || (topic !== undefined && topic.nodeAway !== true)
      ? undefined
      : missing(chosen, nodes ?? [], everything)
  const lost = gone

  // On a wide screen the list and the terminal are side by side, and choosing a
  // topic changes what is already in front of you. Narrower than `lg` they are
  // one scrolling column, list first — so the terminal is below the fold, and
  // further below the more topics there are. Somebody who clicked a topic on a
  // phone was left looking at the list they clicked in, with nothing to say the
  // thing they asked for was down the page.
  const terminal = useRef<HTMLElement>(null)

  const choose = useCallback((selection: Selection | undefined, focusFrom: Element | null) => {
    terminalFocusFrom.current = focusFrom
    setChosen(selection)
    setWebSelection(undefined)
    webFocusRequested.current = false

    // The breakpoint the layout below uses. Asked of the browser rather than of
    // a resize handler this would have to keep in step with.
    if (selection === undefined) return
    if (window.matchMedia('(min-width: 64rem)').matches) return

    terminal.current?.scrollIntoView({ behavior: 'smooth', block: 'start' })
  }, [])

  // The topic chosen on the last visit, held until the fleet has been read and
  // can say whether it still exists. Undefined once settled.
  const [restoring, setRestoring] = useState(() => storedView().selection)
  const chosenNow = useRef<Selection | undefined>(undefined)
  chosenNow.current = chosen
  useEffect(() => {
    if (restoring === undefined) return
    // A topic chosen while the fleet was still being read is what the
    // operator asked for now; the memory gives way.
    if (chosenNow.current !== undefined) {
      setRestoring(undefined)
      return
    }
    if (!fleetRead) return

    const at = restoredSelection(everything, restoring)
    if (at !== undefined) {
      terminalFocusFrom.current = null
      setChosen(at)
    }
    setRestoring(undefined)
  }, [restoring, fleetRead, everything])
  // Written once the memory above has settled, so the empty selection the
  // screen starts with does not overwrite the one being restored.
  useEffect(() => {
    if (restoring !== undefined) return
    rememberView({
      selection:
        chosenNode === undefined || chosenTopic === undefined
          ? undefined
          : { nodeId: chosenNode, topicId: chosenTopic },
    })
  }, [restoring, chosenNode, chosenTopic])

  // The topic's environment is what the screen is about while an operation
  // runs on it, or after one failed: it takes the middle and the rail.
  const operation = operationShown(topic?.lifecycle)
  const operating = topic !== undefined && (operation === 'running' || operation === 'failed')

  // Which tab is open. Each kind carries its topic, because the bar belongs to
  // the topic in front of the operator: an id left over from the topic they
  // were looking at a moment ago would put somebody else's shell — or file —
  // on screen. Held here rather than in the bar so that it survives the bar
  // being redrawn by a poll. Which files are open is persisted per topic,
  // below; the tab on top is part of the view memory, so a reload or a profile
  // switch comes back to it. A remembered terminal or file that has gone
  // resolves to the dashboard the same way a closed one does.
  const [tab, updateTab] = useState<OpenTab | undefined>(() => storedView().pane)
  useEffect(() => rememberView({ pane: paneMemory(tab) }), [tab])
  const setTab = useCallback((next: OpenTab | undefined, focusFrom: Element | null = null) => {
    terminalFocusFrom.current = focusFrom
    setWebSelection(undefined)
    webFocusRequested.current = false
    updateTab(next)
  }, [])
  const selectedTabRef = useRef<HTMLElement | null>(null)
  const focusedPaneControl = useRef<HTMLElement | null>(null)
  useLayoutEffect(() => {
    const lost = focusedPaneControl.current
    // A closed tab can remove its own control or the pane's input (e.g. exit
    // typed in xterm). Restore only abandoned focus, never a surviving control.
    if (lost !== null && !lost.isConnected && document.activeElement === document.body) {
      selectedTabRef.current?.focus({ preventScroll: true })
    }
  })
  const tabCloseOpener = useRef<HTMLElement | null>(null)
  const returnToTab = () => {
    // Base UI resolves finalFocus during unmount, before React removes the
    // opener or attaches the newly selected ref. Resolve after that commit,
    // in the same microtask phase Base UI uses to perform its own focus return.
    queueMicrotask(() => {
      const target = tabCloseOpener.current?.isConnected
        ? tabCloseOpener.current
        : selectedTabRef.current
      target?.focus({ preventScroll: true })
    })
    return false
  }
  // The last terminal list the node gave, held while it is away: the hub cannot
  // ask it, and an empty list would close tabs whose shells still run. Written
  // during render; the same inputs write the same value.
  const heldTerminals = useRef<{ topicId: string; terminals: Terminal[] }>(undefined)
  if (topic !== undefined && topic.nodeAway !== true) {
    heldTerminals.current = { topicId: topic.topic.id, terminals: topic.terminals ?? [] }
  }
  const held = heldTerminals.current
  const terminals =
    topic?.nodeAway === true && held !== undefined && held.topicId === topic.topic.id
      ? held.terminals
      : (topic?.terminals ?? [])
  // Only attach to terminals still present in the latest poll, or the last one
  // while the node is away.
  const openTerminal =
    tab?.kind === 'terminal' &&
    tab.topicId === topic?.topic.id &&
    terminals.some((one) => one.id === tab.terminalId)
      ? tab.terminalId
      : undefined
  // A terminal opens on a ready topic whose node is here and that no
  // lifecycle operation is working on.
  const canOpenTerminal =
    topic !== undefined &&
    topic.nodeAway !== true &&
    topic.lifecycle?.state === 'ready' &&
    !operating
  const openTopicTerminal = (of: TopicView) => {
    const focusFrom = document.activeElement
    void api
      .openTerminal(of.topic.id)
      .then((opened) => {
        // Straight to the new tab: opening a shell is asking to be in it.
        setTab({ kind: 'terminal', topicId: of.topic.id, terminalId: opened.id }, focusFrom)
        setFailure(undefined)

        return load()
      })
      .catch((error: Error) => setFailure(error.message))
  }

  // The open files, per topic: what storage remembers until this visit
  // touches a topic, then what it changed. Reading storage on render is one
  // tiny entry, and it saves every never-touched topic a state of its own.
  const [openFiles, setOpenFiles] = useState<Record<string, FileTab[]>>({})
  // Every unsaved document, by file, so a tab that is not on screen keeps
  // what was typed into it: the pane is torn down when its tab is left, and
  // this is what it comes back to. A ref, because a keystroke that redrew the
  // whole hub would be the poll's work thirty times over — what the screen
  // does have to redraw for is the marker, which is the set below.
  const drafts = useRef<Drafts>(new Map())
  const fileViews = useRef(new Map<string, FileMemory>())
  // Where each open file tab was scrolled to, written when the page goes away:
  // a reload, a profile switch, the app closing, or a log out. Each pane keeps
  // its offsets in `fileViews` as it scrolls, so this is one write per load
  // rather than one per scroll event.
  useEffect(() => {
    const write = () => {
      const byTopic = new Map<string, Record<string, StoredFileView>>()
      for (const memory of fileViews.current.values()) {
        const { topicId, path } = memory.where
        const views = byTopic.get(topicId) ?? storedFileViews(topicId)
        views[path] = {
          face: memory.face,
          preview: { top: memory.preview.top, left: memory.preview.left },
          source: { top: memory.source.top, left: memory.source.left },
        }
        byTopic.set(topicId, views)
      }
      for (const [topicId, views] of byTopic) {
        storeFileViews(
          topicId,
          views,
          storedFileTabs(topicId).map((one) => one.path),
        )
      }
    }
    window.addEventListener('pagehide', write)

    return () => {
      window.removeEventListener('pagehide', write)
      write()
    }
  }, [])
  const [unsaved, setUnsaved] = useState<string[]>([])
  const noteDirty = useCallback((key: string, dirty: boolean) => {
    setUnsaved((current) => {
      if (dirty === current.includes(key)) return current

      return dirty ? [...current, key] : current.filter((one) => one !== key)
    })
  }, [])
  // The pane's own save, for the tab menu. Held as state because the menu is
  // drawn from it: a ref would leave the item missing until something else
  // redrew the bar.
  const [editor, setEditor] = useState<{ save: () => void }>()
  const onEditor = useCallback((next: { save: () => void } | undefined) => setEditor(next), [])
  // A dirty tab the operator asked to close, waiting for the answer.
  const [discarding, setDiscarding] = useState<{ topicId: string; path: string; key: string }>()
  const fileTabs =
    topic === undefined ? [] : (openFiles[topic.topic.id] ?? storedFileTabs(topic.topic.id))
  // Resolved against the open set the way a terminal is against the poll's
  // list, so a tab this very render closed cannot leave its pane behind.
  const openFile =
    tab?.kind === 'file' && tab.topicId === topic?.topic.id
      ? fileTabs.find((one) => one.path === tab.path)
      : undefined

  const fileRoots = useFileRoots(
    `${files?.identity ?? ''}\0${topic?.topic.id ?? ''}`,
    files?.target.root ?? '',
    openFile,
    fileTabs,
  )
  const railFiles =
    files === undefined
      ? undefined
      : { ...files, target: { ...files.target, root: fileRoots.root } }

  // Where each topic's browser is looking, read the same way the open files
  // are: storage until this visit moves one, then what it moved to. `null` is
  // the tab closed — distinct from "never asked", which is what falls back to
  // storage, and there is no other way to say "closed" without asking storage
  // again for an answer this visit has already changed.
  const [browserDirs, setBrowserDirs] = useState<Record<string, string | null>>({})
  const remembersBrowser = topic === undefined ? undefined : browserDirs[topic.topic.id]
  const browserDir =
    topic === undefined
      ? undefined
      : remembersBrowser === undefined
        ? storedBrowserDir(topic.topic.id)
        : (remembersBrowser ?? undefined)
  // Reconcile removals before rendering a pane, including shells removed by a
  // poll. New terminals can be selected before their first poll arrives; only
  // a tab actually present in the previous set can have closed.
  const panes: OpenTab[] =
    topic === undefined
      ? []
      : [
          ...terminals.map(
            (terminal): OpenTab => ({
              kind: 'terminal',
              topicId: topic.topic.id,
              terminalId: terminal.id,
            }),
          ),
          ...(browserDir === undefined
            ? []
            : [{ kind: 'browser' as const, topicId: topic.topic.id }]),
          ...fileTabs.map(
            (file): OpenTab => ({ kind: 'file', topicId: topic.topic.id, path: file.path }),
          ),
        ]
  const paneIds = panes.map(paneId)
  // Whose bar this is: the topic.
  const barOwner = topic?.topic.id ?? ''
  const [previousPanes, setPreviousPanes] = useState({ owner: barOwner, ids: paneIds })
  if (
    previousPanes.owner !== barOwner ||
    previousPanes.ids.length !== paneIds.length ||
    previousPanes.ids.some((id, index) => id !== paneIds[index])
  ) {
    setPreviousPanes({ owner: barOwner, ids: paneIds })
    if (
      tab !== undefined &&
      tab.topicId === topic?.topic.id &&
      previousPanes.owner === barOwner &&
      previousPanes.ids.includes(paneId(tab)) &&
      !paneIds.includes(paneId(tab))
    ) {
      const next = survivingTab(previousPanes.ids, paneIds, paneId(tab))
      setTab(panes.find((pane) => paneId(pane) === next))
    }
  }

  // Resolved against that, so a tab this very render closed cannot leave its
  // pane behind — the same rule the terminal and the file tab follow.
  const showingBrowser =
    tab?.kind === 'browser' && tab.topicId === topic?.topic.id && browserDir !== undefined

  // Where each topic's browser has been this visit, and which column it is
  // ordered by. Both belong to the tab rather than to the directory, and
  // neither is stored: they are how somebody is reading a folder right now.
  //
  // They are up here rather than inside the pane because the pane is torn down
  // every time the operator looks at a terminal — a back button emptied by
  // glancing away is not one anybody would trust — and rebuilt when they come
  // back to the browser.
  const [browserTrails, setBrowserTrails] = useState<Record<string, History>>({})
  const [browserSorts, setBrowserSorts] = useState<Record<string, SortDescriptor>>({})
  // A browser nobody has moved yet has been exactly where it opened.
  const browserTrail =
    topic === undefined || browserDir === undefined
      ? undefined
      : (browserTrails[topic.topic.id] ?? began(browserDir))
  const browserSort = topic === undefined ? BY_NAME : (browserSorts[topic.topic.id] ?? BY_NAME)

  // Written through to storage as it changes, like the widths. Inside the
  // updater so the callback identities can stay still; the write is
  // idempotent, so an updater run twice stores the same answer twice.
  const changeFiles = useCallback(
    (topicId: string, change: (tabs: FileTab[]) => FileTab[]) =>
      setOpenFiles((previous) => {
        const current = previous[topicId] ?? storedFileTabs(topicId)
        const next = change(current)
        // The caller can report an edit on an already-retained tab. A no-op
        // must not serialize storage or redraw the hub on every keystroke.
        if (next === current) return previous
        storeFileTabs(topicId, next)

        return { ...previous, [topicId]: next }
      }),
    [],
  )

  const fileDirty = useCallback(
    (key: string, dirty: boolean) => {
      const draft = drafts.current.get(key)
      // The editor records the caller's draft before notifying us: promote it
      // in the same update so another sidebar open cannot replace unsaved work.
      if (dirty && draft !== undefined) {
        changeFiles(draft.where.topicId, (tabs) => keptFile(tabs, draft.where.path))
      }
      noteDirty(key, dirty)
    },
    [changeFiles, noteDirty],
  )

  const showFile = (
    path: string,
    root?: string,
    face?: FileFace,
    preview = false,
    focusEditor = false,
    fragment?: string,
  ) => {
    if (topic === undefined) return
    // The root the fetch is confined to, remembered with the tab: the browser
    // names its own directory, and the tree names its selected base directory,
    // which can be a remembered location rather than the topic's own.
    const opened = { root: root ?? topic.topic.dir, path, preview }
    changeFiles(topic.topic.id, (tabs) => openedFile(tabs, opened))
    setTab({ kind: 'file', topicId: topic.topic.id, path, face, focusEditor, fragment })
  }

  const closeFile = useCallback(
    (topicId: string, path: string) => {
      for (const [key, memory] of fileViews.current) {
        if (memory.where.topicId === topicId && memory.where.path === path)
          fileViews.current.delete(key)
      }
      changeFiles(topicId, (tabs) => closedFile(tabs, path))
    },
    [changeFiles],
  )

  // Written through to storage as it changes, like the open files above.
  const changeBrowser = useCallback((topicId: string, dir: string | null) => {
    storeBrowserDir(topicId, dir ?? undefined)
    setBrowserDirs((previous) => ({ ...previous, [topicId]: dir }))
  }, [])

  const showBrowser = () => {
    if (topic === undefined || topic.topic.dir === '') return
    // Where it was left, or the topic's own directory. Asking for the browser a
    // second time is asking to be taken back to it, not to be taken home: the
    // directory it is at is the only thing the tab knows about itself.
    changeBrowser(topic.topic.id, browserDir ?? topic.topic.dir)
    setTab({ kind: 'browser', topicId: topic.topic.id })
  }

  const closeBrowser = (topicId: string) => {
    changeBrowser(topicId, null)
    // The trail and the sort go with the tab. Reopening the browser puts it at
    // the topic's own directory, and a "back" out of there into where a closed
    // tab used to be would be a step nobody took.
    setBrowserTrails((previous) => forgetting(previous, topicId))
    setBrowserSorts((previous) => forgetting(previous, topicId))
  }

  // The sentence about something that quietly went wrong up here: a file
  // deleted underneath its tab, a clipboard the browser refused. Dismissed by
  // hand — cleared on a timer it would vanish exactly when somebody looks up
  // to ask what happened.
  const [notice, setNotice] = useState<string>()
  const topicPages = useTopicPages(
    api,
    (topicId, id) => {
      const view = everything.topics.find((one) => one.topic.id === topicId)
      // Only a topic in the authoritative overview can own a page pane.
      if (!view) return
      navigate(() => {
        if (chosen?.topicId !== topicId) choose({ nodeId: view.nodeId, topicId }, null)
        updateTab(undefined)
        webFocusRequested.current = true
        setWebSelection({ topicId, id })
        setScreen('hub')
      })
    },
    setNotice,
  )
  const { retain: retainPages } = topicPages
  const [, browserRequestsChanged] = useState(0)
  const redrawBrowserRequests = useCallback(
    () => browserRequestsChanged((revision) => revision + 1),
    [],
  )
  const browserRequests = useMemo(
    () =>
      new BrowserRequests(api, window.sessionStorage, topicPages.openInTab, redrawBrowserRequests),
    [api, topicPages.openInTab, redrawBrowserRequests],
  )
  useEffect(() => {
    // Only an authenticated, authoritative overview may trigger automatic handoffs.
    if (fleetRead) void browserRequests.process(everything.browserRequests)
  }, [fleetRead, everything, browserRequests])
  useEffect(() => {
    if (fleetRead) retainPages(new Set(everything.topics.map((view) => view.topic.id)))
  }, [everything, fleetRead, retainPages])
  const webPages = topicPages.pages.filter((page) => page.source.topicId === topic?.topic.id)
  const webPage =
    webSelection?.topicId === topic?.topic.id
      ? webPages.find((page) => page.id === webSelection?.id)
      : undefined
  const webTabs = {
    webPages,
    openWeb: webPage?.id,
    onOpenWeb: (id: string) => {
      if (!topic) return // A pane gesture must still have its owning topic.
      terminalFocusFrom.current = null
      updateTab(undefined)
      webFocusRequested.current = true
      setWebSelection({ topicId: topic.topic.id, id })
    },
    onCloseWeb: (id: string) => {
      void topicPages
        .close(id)
        .then((closed) => {
          if (!closed) return
          setWebSelection((selected) => (selected?.id === id ? undefined : selected))
          requestAnimationFrame(() => selectedTabRef.current?.focus({ preventScroll: true }))
        })
        .catch(() => setNotice('Could not close the browser page'))
    },
  }

  // Stable while the same file is on screen, because the pane refetches when
  // `onGone` changes identity — and an identity fresh every render would be
  // the 2-second poll wearing a new name. The guard is for the narrowing:
  // the pane only exists while both are defined.
  const shownTopic = topic?.topic.id
  const shownPath = openFile?.path
  // Where the file on screen keeps its unsaved document, and what the pane is
  // mounted under — the whole of what the tab is, which is what `tabKey`
  // spells out.
  const shownKey =
    topic === undefined || openFile === undefined ? undefined : tabKey(topic, openFile)

  /** Forgets a file's unsaved document, and the marker with it. */
  const forgetDraft = useCallback(
    (key: string) => {
      drafts.current.delete(key)
      noteDirty(key, false)
    },
    [noteDirty],
  )

  const shownFace = tab?.kind === 'file' ? tab.face : undefined
  const fileGone = useCallback(() => {
    if (shownTopic === undefined || shownPath === undefined) return
    // The file is not on the machine any more, so there is nothing left for
    // the document to be an edit of.
    if (shownKey !== undefined) forgetDraft(shownKey)
    closeFile(shownTopic, shownPath)
    setNotice(`“${baseName(shownPath)}” was deleted on the machine, so its tab is closed.`)
  }, [shownTopic, shownPath, shownKey, forgetDraft, closeFile])

  // Drafts belonging to a topic the hub no longer lists. Their tab cannot be
  // reached again, so keeping them would arm the question below over work
  // nobody can get back to.
  useEffect(() => {
    if (!fleetRead) return
    const topics = new Set(everything.topics.map((view) => view.topic.id))
    for (const key of forgottenDrafts(drafts.current, topics)) {
      drafts.current.delete(key)
      noteDirty(key, false)
    }
    for (const [key, memory] of fileViews.current) {
      if (!topics.has(memory.where.topicId)) fileViews.current.delete(key)
    }
  }, [everything, fleetRead, noteDirty])

  // The browser's own "you have unsaved work" question, which is the only one
  // that can be asked at that moment: a reload throws every draft away —
  // nothing here is persisted — and the page cannot say so afterwards.
  const anyUnsaved = unsaved.length > 0 || configDirty
  useEffect(() => {
    if (!anyUnsaved) return
    const ask = (event: BeforeUnloadEvent) => event.preventDefault()
    window.addEventListener('beforeunload', ask)

    return () => window.removeEventListener('beforeunload', ask)
  }, [anyUnsaved])

  // A way into the terminal that is attached, for the terminal keys menu, or
  // nothing while no socket is open. Held as state rather than a ref because the
  // bar has to be drawn again when it changes: the pane reports one when its
  // socket opens, takes it away when it goes, and reports a new one when the
  // program in it turns bracketed paste on.
  const [paste, setPaste] = useState<Typing>()
  const onPaste = useCallback((pasting: Typing | undefined) => setPaste(pasting), [])

  // Whether a tab other than the dashboard is in front. The dashboard carries
  // the topic's notices and reviews itself; any other pane gets them above
  // the tab bar.
  const paneShown =
    webPage !== undefined || showingBrowser || openFile !== undefined || openTerminal !== undefined

  // Held apart from the topic so that the pane's opener changes when the
  // machine or the open shell does and at no other time: an attach costs a
  // ticket, and a callback rebuilt every render would spend one on every poll.
  const attachNode = topic?.nodeId
  const openAttach = useMemo(
    () =>
      attachNode === undefined || openTerminal === undefined
        ? undefined
        : opener(api, attachNode, openTerminal),
    [api, attachNode, openTerminal],
  )

  // Projects renders its own per-connection catalog errors and controls.
  const catalogFailureOnScreen = screen === 'projects' && catalogCurrent && catalog?.errors.length
  const globalFailure =
    failure ??
    catalogFailure ??
    (catalogFailureOnScreen
      ? undefined
      : visibleCatalog
        ? activeCatalogErrors(visibleCatalog.errors).map(catalogErrorText).join('\n') || undefined
        : undefined)
  const content = (
    // The viewport's height and no more, so the terminal is the only thing that
    // ever scrolls its own contents and the page itself never does. A hub that
    // scrolls is a hub where the thing asking you a question can be off screen.
    <div className="flex h-dvh flex-col overflow-hidden">
      <header className="desktop-title-bar h-13 shrink-0 border-b border-line bg-surface">
        <div
          className="desktop-title-bar-content flex items-center gap-4 px-4 max-lg:gap-3
            max-xs:gap-0.5 max-xs:px-2"
        >
          <span className="flex items-baseline gap-1.5">
            <span className="text-base font-semibold tracking-tight max-xs:text-sm">
              Distributed
            </span>
            {/*
            Which build this is, beside the name — this app's own, not the
            hub's. The two halves ship and are upgraded separately, and the
            number on the masthead answers "which one am I looking at", which
            is a question about the thing being looked at. What the daemon is
            is worth reading only when it disagrees, and then it is in the
            popup below.

            Gone on an upright phone: the header carries five tabs now, and the
            version is the least of what is in it. Measured rather than guessed
            — the browser suite asserts that nothing scrolls sideways at 390px,
            and it failed the moment a fifth tab, Settings, arrived; the tabs
            keep their room by tightening their own padding there instead.
          */}
            <span className="font-mono text-2xs text-fainter max-xs:hidden">v{appVersion}</span>
            {/*
            The triangle stays at every width, unlike the number it is about: a
            warning that is only shown when there is room is a warning nobody
            gets on the machine they are holding, and the popup names both
            builds anyway.
          */}
            {hub !== undefined && mismatched(hub.version) ? (
              // Nothing until the hub has answered: `hub` is undefined for the
              // first paint of every load, and a triangle that appears and
              // vanishes is a fault the operator has already read.
              <VersionMismatch hubd={hub.version} />
            ) : null}
          </span>
          <nav className="flex min-w-0 self-stretch overflow-x-auto" aria-label="Screens">
            {SCREENS.map(([id, label]) => (
              <ShortcutTooltip key={id} id={`screen.${id}`} label={label}>
                <button
                  type="button"
                  aria-current={
                    screen === id ||
                    (id === 'projects' && (screen === 'project' || screen === 'project-config'))
                  }
                  title={
                    id === 'nodes' && anyNodeNoticed(everything)
                      ? 'Some nodes have notices'
                      : undefined
                  }
                  onClick={() => setScreen(id, document.activeElement)}
                  className="cursor-pointer border-0 border-b-2 border-transparent bg-transparent px-3
                  text-sm text-dim max-xs:px-1 max-xs:text-xs aria-[current=true]:border-accent
                  aria-[current=true]:font-medium aria-[current=true]:text-ink hover:text-ink"
                >
                  {label}
                  {/* The same light for the same reason: a node has something to say. */}
                  {id === 'nodes' && anyNodeNoticed(everything) ? (
                    <span
                      aria-hidden="true"
                      data-noticed="true"
                      className="ml-1 inline-block size-1.5 rounded-full bg-waiting align-middle"
                    />
                  ) : null}
                </button>
              </ShortcutTooltip>
            ))}
          </nav>
          <span className="flex-1" />
          {tabs}
          <ThemeSwitch />
          <button
            type="button"
            className="btn"
            onClick={() =>
              navigate(() => {
                void api
                  .logOut()
                  .then(onLogOut)
                  .catch((error: Error) => setNotice(error.message))
              })
            }
          >
            Log out
          </button>
        </div>
      </header>

      <HubConfiguration
        key={everything.configuration?.revision ?? 'unobserved'}
        status={everything.configuration}
      />

      {globalFailure ? (
        <Notice severity="error" className="border-b border-line">
          {globalFailure}
        </Notice>
      ) : null}

      <Notice
        label="Hub notice"
        className="border-b border-line"
        onDismiss={() => setNotice(undefined)}
      >
        {notice}
      </Notice>

      {screen === 'fleet' ? (
        <FleetScreen key={api.origin} api={api} nodes={nodes ?? []} topics={everything.topics} />
      ) : screen === 'mcp' ? (
        <MCPScreen key={api.origin} api={api} />
      ) : screen === 'nodes' ? (
        <NodesScreen
          nodes={nodes ?? []}
          read={nodes !== undefined}
          nodeIcons={nodeIcons}
          overview={everything}
          hub={hub}
          api={api}
          onNodeIcons={setNodeIcons}
          onChange={load}
        />
      ) : screen === 'projects' ? (
        <ProjectsScreen
          catalog={visibleCatalog}
          onRefresh={() => setCatalogTick((tick) => tick + 1)}
          overview={everything}
          repositories={catalogRepositories}
          icons={catalogIcons}
          favorites={catalogFavorites}
          // Not defaulted: this screen draws a verdict per project, and an
          // unasked fleet is not an empty one.
          nodes={nodes}
          api={api}
          onIcons={updateIcons}
          onFavorite={markFavorite}
          onUnfavorite={unmarkFavorite}
          onSettings={() => setScreen('settings')}
          onOpen={(repo) => {
            navigate(() => {
              setProject(repo)
              setScreen(repo === '0' ? 'project-config' : 'project')
            })
          }}
          moves={moves}
          moving={moving}
          onMove={moveProject}
          onRetry={recheckMove}
        />
      ) : screen === 'project-config' && project !== undefined ? (
        <ProjectConfigScreen
          key={project}
          repo={project}
          namespace={
            catalogRepositories?.find((one) => String(one.projectId) === project)?.namespace
          }
          api={api}
          onReturn={() => updateScreen(project === '0' ? 'projects' : 'project')}
          navigation={configNavigation}
          onDirty={setConfigDirty}
        />
      ) : screen === 'project' && project !== undefined ? (
        <ProjectScreen
          // Rebuilt per project rather than re-read: the page holds a pasted
          // token, which must not carry into another project.
          key={project}
          repo={project}
          repositories={catalogRepositories}
          icons={catalogIcons}
          api={api}
          onIcons={updateIcons}
          nodes={nodes}
          overview={everything}
          onBack={() => {
            navigate(() => {
              setProject(undefined)
              setScreen('projects')
            })
          }}
          onTopic={(nodeId, topicId) => {
            navigate(() => {
              choose({ nodeId, topicId }, null)
              setScreen('hub')
            })
          }}
          moves={moves}
          moving={moving}
          onMove={moveProject}
          onRetry={recheckMove}
          onConfiguration={() => {
            // Caller validation: a pending move will replace this project's identity and editor key.
            if (!moving.includes(project)) setScreen('project-config')
          }}
        />
      ) : screen === 'settings' ? (
        <SettingsScreen github={github} nodes={nodes ?? []} api={api} onChange={load} />
      ) : nodes?.length === 0 ? (
        <FirstRun
          github={github}
          gitlab={gitlab}
          onSettings={() => setScreen('settings')}
          onNodes={() => setScreen('nodes')}
        />
      ) : (
        <Columns>
          <Column side="sidebar">
            <Sidebar
              catalog={catalog}
              onConnections={() => setScreen('settings')}
              overview={everything}
              read={fleetRead}
              nodes={nodes ?? []}
              api={api}
              repositories={catalogRepositories}
              icons={catalogIcons}
              nodeIcons={nodeIcons}
              favorites={catalogFavorites}
              projectNodes={catalogProjectNodes}
              onProjectNode={rememberProjectNode}
              chosen={chosen}
              onChoose={(selection, focusFrom) => navigate(() => choose(selection, focusFrom))}
              onChange={load}
              actionsRef={topicActions}
              onActionsReady={setTopicActionsReady}
              browserRequests={browserRequests}
              fleetRequests={fleetRequests.requests}
              mcpApprovals={mcpApprovals.approvals}
            />
          </Column>

          <ResizeHandle side="sidebar" />

          <Middle stacked>
            {operating && topic !== undefined ? (
              <OperationView
                // The topic is the key, so an operation on another topic is a
                // fresh read rather than this one's steps under a new name.
                key={topic.topic.id}
                api={api}
                topic={{
                  id: topic.topic.id,
                  name: topic.topic.name,
                  repo: topic.topic.repo,
                  nodeName: topic.nodeName,
                }}
                expected={topic.lifecycle?.operation?.kind}
                // Which operation the fleet says this topic is on. A settled
                // view has stopped reading its record; this is what tells it
                // the row's own menu, or another client, started another one.
                operation={topic.lifecycle?.operation?.id}
                onChanged={load}
                onDelete={
                  topicActionsReady && topicActions.current !== null
                    ? (opener) => topicActions.current?.delete(topic, opener)
                    : undefined
                }
                // Calling a filing off is the filing being undone, so it is
                // the sidebar's own stop and archive — the same two the row's
                // menu and the dashboard make — rather than an action of this
                // screen's.
                cleanup={
                  topicActionsReady && topicActions.current !== null
                    ? {
                        archived: topic.archived === true,
                        cancel: (opener) =>
                          topic.archived === true
                            ? topicActions.current?.archive(topic, opener)
                            : topicActions.current?.stop(topic),
                      }
                    : undefined
                }
              />
            ) : (
              /*
              The unreachable screen sits above the terminal rather than instead
              of it. What the operator wants at that moment is the last thing the
              shell said and the line about where it went — replacing the screen
              with a notice would answer "is it lost" by losing it.
            */
              <section
                ref={terminal}
                onFocusCapture={(event) => {
                  focusedPaneControl.current = event.target as HTMLElement
                }}
                onBlurCapture={(event) => {
                  if (
                    event.relatedTarget !== null &&
                    !event.currentTarget.contains(event.relatedTarget)
                  ) {
                    focusedPaneControl.current = null
                  }
                }}
                className="flex min-h-0 min-w-0 flex-1 flex-col bg-card max-lg:min-h-[60dvh]"
                aria-label="Terminal"
              >
                {/*
                  What the node wants said about this topic and itself, above
                  the tab bar: it is about the topic, not any one tab in it. The
                  dashboard shows the same notices in its own header.
                */}
                {topic && paneShown ? (
                  <TopicNotices
                    api={api}
                    topic={topic}
                    actions={topicActionsReady ? topicActions.current : null}
                    nodeNoticeCount={everything.nodeNotices[topic.nodeId] ?? 0}
                  />
                ) : null}
                {/* Scroll each queue separately so neither hides the other or the tabs. */}
                {topic && paneShown ? (
                  <Scrolled key={topic.topic.id} className="max-h-[20dvh] shrink-0">
                    <FleetConnections
                      api={api}
                      topicId={topic.topic.id}
                      topics={[topic]}
                      nodes={nodes ?? []}
                      compact
                      {...fleetRequests}
                    />
                  </Scrolled>
                ) : null}
                {topic !== undefined && paneShown ? (
                  <Scrolled key={`${topic.topic.id}/mcp`} className="max-h-[20dvh] shrink-0">
                    <MCPApprovals api={api} topicId={topic.topic.id} compact {...mcpApprovals} />
                  </Scrolled>
                ) : null}

                {lost ? <Unreachable node={lost.name} reason={lost.reason} onRetry={load} /> : null}

                {topic ? (
                  <Tabs
                    {...webTabs}
                    topicName={topic.topic.name}
                    root={topic.topic.dir}
                    selectedTabRef={selectedTabRef}
                    terminals={terminals}
                    open={openTerminal}
                    files={fileTabs.map((one) => ({
                      path: one.path,
                      preview: one.preview,
                      unsaved: unsaved.includes(tabKey(topic, one)),
                    }))}
                    openFile={openFile?.path}
                    browser={browserDir}
                    browserOpen={showingBrowser}
                    onOpenBrowser={() => setTab({ kind: 'browser', topicId: topic.topic.id })}
                    onCloseBrowser={() => closeBrowser(topic.topic.id)}
                    onOpen={(terminalId) => {
                      setTab(
                        terminalId === undefined
                          ? undefined
                          : { kind: 'terminal', topicId: topic.topic.id, terminalId },
                        document.activeElement,
                      )
                    }}
                    onKeepFile={(path) =>
                      changeFiles(topic.topic.id, (tabs) => keptFile(tabs, path))
                    }
                    onOpenFile={(path) => {
                      const file = fileTabs.find((one) => one.path === path)
                      // The caller names a tab from this render's open set.
                      if (file !== undefined) fileRoots.select(file.root)
                      setTab({ kind: 'file', topicId: topic.topic.id, path })
                    }}
                    onCloseFile={(path) => {
                      const tab = fileTabs.find((one) => one.path === path)
                      const key = tab === undefined ? undefined : tabKey(topic, tab)
                      // A tab with edits nobody has saved asks first: closing it
                      // is the one gesture here that destroys work, and the ✕ is
                      // a pixel from the tab it sits on.
                      if (key !== undefined && unsaved.includes(key)) {
                        tabCloseOpener.current = document.activeElement as HTMLElement | null
                        setDiscarding({ topicId: topic.topic.id, path, key })

                        return
                      }
                      closeFile(topic.topic.id, path)
                    }}
                    onSaveFile={openFile === undefined ? undefined : editor?.save}
                    // Only while a terminal is attached: the pane reports it
                    // when its socket opens and takes it away when it goes, and
                    // a file tab has no pane to report anything.
                    keys={openTerminal === undefined ? undefined : paste}
                    onTrouble={setNotice}
                    canCreateTerminal={canOpenTerminal}
                    onAdd={() => openTopicTerminal(topic)}
                    onClose={(terminalId) =>
                      void closeTerminal(
                        {
                          topicId: topic.topic.id,
                          terminalId,
                          // The tab's own label, so the dialog names the shell
                          // the operator clicked rather than an id they have
                          // never seen.
                          label: terminals.find((one) => one.id === terminalId)?.title ?? '',
                        },
                        false,
                      )
                    }
                  />
                ) : null}

                {webPage ? (
                  <WebPane
                    key={webPage.id}
                    page={webPage}
                    api={api}
                    focusRequested={webFocusRequested}
                  />
                ) : showingBrowser &&
                  topic !== undefined &&
                  browserDir !== undefined &&
                  browserTrail !== undefined &&
                  files !== undefined ? (
                  <BrowserPane
                    // Keyed by the workspace rather than by the directory: the
                    // pane follows the operator from folder to folder, and one
                    // torn down and rebuilt per step would throw away the rows
                    // it has for the folder they are stepping back into. A
                    // different workspace behind the same paths is a different
                    // pane.
                    key={files.identity}
                    model={files}
                    dir={browserDir}
                    onDir={(next) => changeBrowser(topic.topic.id, next)}
                    history={browserTrail}
                    onHistory={(next) =>
                      setBrowserTrails((previous) => ({ ...previous, [topic.topic.id]: next }))
                    }
                    sorting={browserSort}
                    onSorting={(next) =>
                      setBrowserSorts((previous) => ({ ...previous, [topic.topic.id]: next }))
                    }
                    // The browser's directory as the file tab's root: it is the
                    // only root that can see a file the topic's directory does
                    // not contain.
                    onOpen={(root, path, face, preview, focusEditor) =>
                      showFile(path, root, face, preview, focusEditor)
                    }
                  />
                ) : openFile !== undefined && topic !== undefined ? (
                  <FilePane
                    focusEditor={tab?.kind === 'file' && tab.focusEditor === true}
                    // Keyed by everything that makes the file a different file —
                    // the machine, the topic, the root and the
                    // path — so switching between file tabs tears one pane down
                    // and builds, and refetches, the next. The same rule the
                    // terminals follow.
                    //
                    // The asked-for face rides along, so choosing Show changes
                    // on a tab that is already open and already showing its
                    // source is a gesture that lands. It is not part of the
                    // draft key underneath: what was typed into this file stays
                    // filed under the file, and a remount for a face finds it.
                    key={`${tabKey(topic, openFile)}:${shownFace ?? ''}`}
                    api={api}
                    nodeId={topic.nodeId}
                    root={openFile.root}
                    path={openFile.path}
                    // The browsed topic: the node reads the file from that
                    // topic's VM. A scalar rather than an object: this screen
                    // re-renders on every poll, and the pane refetches the file
                    // when it changes.
                    topicId={topic.topic.id}
                    face={shownFace}
                    fragment={tab?.kind === 'file' ? tab.fragment : undefined}
                    onNavigated={() =>
                      updateTab((current) =>
                        current?.kind === 'file' &&
                        current.topicId === topic.topic.id &&
                        current.path === openFile.path
                          ? { ...current, fragment: undefined }
                          : current,
                      )
                    }
                    onOpenLink={(path, preview, fragment) =>
                      showFile(
                        path,
                        openFile.root,
                        fragment ? 'preview' : undefined,
                        preview,
                        false,
                        fragment,
                      )
                    }
                    onGone={fileGone}
                    // Where the pane leaves an unsaved document when its tab is
                    // left, and finds it again when the tab comes back: the
                    // screen outlives the pane, and a dirty tab that refetched
                    // would silently undo what somebody typed.
                    drafts={drafts.current}
                    views={fileViews.current}
                    onDirty={fileDirty}
                    onEditor={onEditor}
                  />
                ) : topic !== undefined &&
                  openTerminal !== undefined &&
                  openAttach !== undefined ? (
                  <TerminalPane
                    api={api}
                    focusFrom={terminalFocusFrom}
                    topicId={topic.topic.id}
                    imageTarget={{
                      nodeId: topic.nodeId,
                      terminalId: openTerminal,
                      topic: { id: topic.topic.id },
                    }}
                    // One pane per terminal: switching tabs tears one socket
                    // down and builds another.
                    key={`${topic.nodeId}:${terminalKey({ topic: topic.topic.id, id: openTerminal })}`}
                    terminal={openTerminal}
                    open={openAttach}
                    node={topic.nodeName}
                    onPaste={onPaste}
                  />
                ) : topic !== undefined ? (
                  /*
                The topic itself is what is selected, so the topic itself is
                what is shown.
              */
                  <TopicDashboard
                    // The topic is the key, so switching topics builds a new
                    // dashboard rather than reusing this one. Everything it
                    // holds is about one topic — a lifecycle record, a window of
                    // readings, a live stream — and reusing the component paints
                    // the previous topic's processes and charts under the new
                    // topic's header until each effect has caught up.
                    key={topic.topic.id}
                    api={api}
                    platform={nodes?.find((node) => node.id === topic.nodeId)?.platform}
                    view={topic}
                    nodeNoticeCount={everything.nodeNotices[topic.nodeId] ?? 0}
                    // What a badge's popover line on the row asked to see. It
                    // rides the selection because it is part of the click that
                    // made it: selecting the topic and saying which row of it.
                    focus={chosen?.focus}
                    actions={topicActionsReady ? topicActions.current : null}
                    links={{
                      project: (repo) => {
                        navigate(() => {
                          setProject(repo)
                          setScreen('project')
                        })
                      },
                      nodes: () => setScreen('nodes'),
                    }}
                    onChange={load}
                    onOpenTerminal={canOpenTerminal ? () => openTopicTerminal(topic) : undefined}
                  />
                ) : lost ? null : (
                  <p className="m-auto text-sm text-dim">
                    {everything.topics.length === 0
                      ? 'No topics yet. Start one, and it appears here.'
                      : 'Pick a topic on the left.'}
                  </p>
                )}
              </section>
            )}
            {topic?.archived ? (
              <div
                className="flex shrink-0 flex-wrap items-center gap-2 border-t border-line
                        bg-surface px-3 py-2"
              >
                <span className="text-xs text-dim">This topic is archived.</span>
                <button
                  type="button"
                  className="btn btn-primary"
                  onClick={() =>
                    void api
                      .setTopicView(topic.nodeId, topic.topic.id, { archived: false })
                      .then((filing) => {
                        setEverything((overview) => ({
                          ...overview,
                          topics: overview.topics.map((one) =>
                            one.topic.id === filing.topicId
                              ? { ...one, archived: filing.archived }
                              : one,
                          ),
                        }))
                        return load()
                      })
                      .catch((error: Error) => setFailure(error.message))
                  }
                >
                  Unarchive topic
                </button>
              </div>
            ) : null}
          </Middle>

          {/*
            The rail goes with the terminal, and the library takes a panel
            being unmounted: the group re-measures from the panels that are
            there, and the middle one takes the width the two of them leave.
          */}
          {operating ? null : <ResizeHandle side="rail" />}

          {operating ? null : (
            <Column side="rail">
              <Rail
                files={railFiles}
                fileRoots={fileRoots.history}
                onFileRoot={fileRoots.select}
                selectedFile={openFile === undefined || tab?.kind !== 'file' ? undefined : tab}
                onOpenFile={
                  topic === undefined
                    ? undefined
                    : (path, face, preview, focusEditor) =>
                        showFile(path, fileRoots.root, face, preview, focusEditor)
                }
                onBrowse={topic === undefined ? undefined : showBrowser}
              />
            </Column>
          )}
        </Columns>
      )}

      {/*
        Outside the columns, and holding its own node rather than reading the
        selected one. It is about a terminal rather than about what is on
        screen: a dialog that went with the pane would take the question away
        when the operator clicked elsewhere mid-thought — and in the state where
        it is reporting processes that outlived the kill, the pids it is showing
        exist in no other place on this screen.
      */}
      {closing === undefined ? null : (
        <CloseTerminal
          opener={returnToTab}
          closing={closing}
          onCancel={() => setClosing(undefined)}
          onConfirm={() => void closeTerminal(closing, true)}
        />
      )}
      {/*
        Closing a tab with unsaved edits. Nothing else on this screen destroys
        work with one click, and the ✕ is a few pixels from the tab's own
        label — so this insists on an answer rather than letting a stray press
        outside dismiss it.
      */}
      {discarding === undefined ? null : (
        <Modal
          title={`Close “${baseName(discarding.path)}” without saving?`}
          opener={returnToTab}
          insists
          onCancel={() => setDiscarding(undefined)}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setDiscarding(undefined)}>
                Cancel
              </button>
              <button
                type="button"
                className="btn btn-danger"
                onClick={() => {
                  forgetDraft(discarding.key)
                  closeFile(discarding.topicId, discarding.path)
                  setDiscarding(undefined)
                }}
              >
                Discard
              </button>
            </>
          }
        >
          <p className="text-sm text-ink-2">
            It has been typed into since it was last saved. Closing the tab keeps nothing — the file
            on the machine is left exactly as it is.
          </p>
        </Modal>
      )}
    </div>
  )
  return (
    <TopicPageContext.Provider value={topicPages.openInTab}>{content}</TopicPageContext.Provider>
  )
}

/**
 * The hub says which build it is; this says so when that is not this build.
 *
 * A popover rather than the label the trigger already has on hover, because two
 * version strings are a thing to read and to read on a touch screen, where
 * there is no hover to explain a fault with. It is not dismissible either: the
 * triangle goes when the mismatch goes, and a warning somebody can silence is a
 * warning nobody sees the second time.
 */
function VersionMismatch({ hubd }: { hubd: string }) {
  return (
    <Popover.Root>
      <Popover.Trigger
        render={
          // Important, because the kit's own `text-dim` and this are the same
          // specificity and the winner would otherwise be whichever Tailwind
          // emitted last. Amber is the point of the glyph.
          <IconButton label="Versions differ" className="text-waiting-ink!">
            <WarningIcon />
          </IconButton>
        }
      />
      <Popover.Portal>
        <Popover.Positioner sideOffset={6} align="start" className="z-40 outline-none">
          <Popover.Popup
            className="grid w-72 gap-2 rounded-lg border border-line bg-card p-3 text-xs
              shadow-lg outline-none"
          >
            <HeldInDialog />
            <Popover.Title className="text-sm font-semibold text-ink">
              The hub and its daemon differ
            </Popover.Title>
            <dl className="grid grid-cols-[1fr_auto] items-baseline gap-x-3 gap-y-0.5">
              <dt className="text-ink-3">This app</dt>
              <dd className="font-mono text-2xs text-ink">{appVersion}</dd>
              <dt className="text-ink-3">Hub daemon</dt>
              <dd className="font-mono text-2xs text-ink">{hubd}</dd>
            </dl>
            <Popover.Description className="text-ink-2">
              They are built and tested as one release. Upgrade the older half; until then a screen
              may ask the hub for something it does not have.
            </Popover.Description>
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  )
}

/** The selected palette, including the choice to follow the system. */
function ThemeSwitch() {
  const choice = useThemeChoice()
  const choices: ThemeChoice[] = ['system', 'dark', 'light']
  const [open, setOpen] = useState(false)
  useHotkey('theme.menu', () => setOpen(true))

  return (
    <Menu.Root modal={false} open={open} onOpenChange={setOpen}>
      <ShortcutTooltip id="theme.menu" label={`Theme: ${choice}`}>
        <Menu.Trigger
          nativeButton
          render={
            <button
              type="button"
              aria-label={`Theme: ${choice}`}
              className="grid size-5 shrink-0 cursor-pointer place-items-center rounded border-0 bg-transparent font-mono text-xs text-dim hover:bg-wash-2 hover:text-ink"
            >
              <ThemeGlyph choice={choice} />
            </button>
          }
        />
      </ShortcutTooltip>
      <Surface width="w-32">
        <Menu.RadioGroup aria-label="Theme" value={choice} onValueChange={chooseTheme}>
          {choices.map((option) => (
            <Menu.RadioItem
              key={option}
              value={option}
              closeOnClick
              className={`${menuItem} flex items-center gap-2 capitalize`}
            >
              <ThemeGlyph choice={option} />
              {option}
              <Menu.RadioItemIndicator className="ml-auto">✓</Menu.RadioItemIndicator>
            </Menu.RadioItem>
          ))}
        </Menu.RadioGroup>
      </Surface>
    </Menu.Root>
  )
}

function ThemeGlyph({ choice }: { choice: ThemeChoice }) {
  return (
    <svg
      viewBox="0 0 24 24"
      className="size-3.5 shrink-0"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      {choice === 'system' ? (
        <>
          <rect width="20" height="14" x="2" y="3" rx="2" />
          <path d="M8 21h8M12 17v4" />
        </>
      ) : choice === 'dark' ? (
        <path d="M20.9 13.1A8 8 0 1 1 10.9 3a6.5 6.5 0 0 0 10 10.1Z" />
      ) : (
        <>
          <circle cx="12" cy="12" r="4" />
          <path d="M12 2v2M12 20v2M4.93 4.93l1.42 1.42M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41" />
        </>
      )}
    </svg>
  )
}

/** The screens across the top, in the order they are needed. */
const SCREENS: [Exclude<Screen, 'project' | 'project-config'>, string][] = [
  ['hub', 'Topics'],
  ['projects', 'Projects'],
  ['nodes', 'Nodes'],
  ['fleet', 'Fleet'],
  ['mcp', 'MCP'],
  ['settings', 'Settings'],
]

/**
 * The node behind a selection that has nothing to show, when the reason is the
 * machine rather than the operator.
 *
 * Two shapes of gone, one screen: a node whose tunnel dropped is no longer in
 * the registry at all, and one that is connected but silent is named in the
 * overview with what it did. A selection whose node is neither — it was
 * forgotten, or the topic was simply deleted — is not this screen, and falls
 * back to the placeholder.
 */
function missing(
  chosen: Selection,
  nodes: NodeView[],
  overview: Overview,
): { id: string; name: string; reason: string | undefined } | undefined {
  const silent = overview.unreachable.find((node) => node.id === chosen.nodeId)
  if (silent) return silent

  // The overview and node list arrive independently. The selected topic's
  // outage is established by the overview, even while an older node response
  // still says connected; keep its terminal mounted throughout.
  const away = overview.topics.find(
    (view) => view.topic.id === chosen.topicId && view.nodeAway === true,
  )
  if (away) return { id: away.nodeId, name: away.nodeName, reason: undefined }

  const known = nodes.find((node) => node.id === chosen.nodeId)

  return known && !known.connected
    ? { id: known.id, name: machineName(known), reason: undefined }
    : undefined
}

/** Where a file browser starts: the node's own order, by name. */
const BY_NAME: SortDescriptor = { column: 'name', direction: 'ascending' }

/** The record without one topic's entry, for a tab that has been closed. */
function forgetting<T>(record: Record<string, T>, topicId: string): Record<string, T> {
  return Object.fromEntries(Object.entries(record).filter(([id]) => id !== topicId))
}

/** Whether any node carries an open node-level notice: the Nodes tab's light. */
function anyNodeNoticed(overview: Overview): boolean {
  return Object.values(overview.nodeNotices).some((count) => count > 0)
}

/** The notices above a topic's tabs: its node's and its own. */
function TopicNotices({
  api,
  topic,
  nodeNoticeCount,
  actions,
}: {
  api: HubClient
  topic: TopicView
  nodeNoticeCount: number
  actions: SidebarActions | null
}) {
  const topicId = topic.topic.id
  const load = useCallback(() => api.topicNotices(topicId), [api, topicId])
  const noticed = useNotices(load, (topic.notices ?? 0) + nodeNoticeCount)

  return (
    <NoticeBar
      notices={noticed.notices}
      topicActions={{ view: topic, actions }}
      onDismiss={(notice) =>
        void api.dismissNotice(notice.id).then(noticed.refresh, noticed.refresh)
      }
    />
  )
}
