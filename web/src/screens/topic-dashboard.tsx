import { Collapsible } from '@base-ui/react/collapsible'
import { Menu } from '@base-ui/react/menu'
import { Tabs } from '@base-ui/react/tabs'
import { defineChart, lineY } from '@tanstack/charts'
import { crosshair } from '@tanstack/charts/crosshair'
import { Chart } from '@tanstack/charts/react'
import { scaleLinear } from '@tanstack/charts/scales/linear'
import { tooltip } from '@tanstack/charts/tooltip'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'

import type { HubClient } from '../api/client.ts'
import type {
  SandboxStorageObservation,
  TopicLifecycle,
  TopicProcess,
  TopicStats,
} from '../api/protocol.ts'
import { HISTORY, memoryCeiling, remember } from '../api/stats.ts'
import type {
  RelaySettingsStatus,
  TopicDenial,
  TopicDenialSaturation,
  TopicSandboxStorage,
  TopicView,
} from '../api/types.ts'
import { Card } from '../ui/card.tsx'
import { NamedIcon } from '../ui/file-icons/icon.tsx'
import { ago, clock, number, when } from '../ui/format.ts'
import {
  ActivityIcon,
  ArchiveIcon,
  ChevronRightIcon,
  DeleteIcon,
  DeniedIcon,
  PencilIcon,
  PortIcon,
  ResetIcon,
  StartIcon,
  StopTopicIcon,
  UnarchiveIcon,
} from '../ui/icons.tsx'
import { AllowKnownDialog, KnownGroups, knownCount, knownRules } from '../ui/known-domains.tsx'
import { type Landing, type TopicFocus, type TopicPane, useLanding } from '../ui/landing.ts'
import { gravely, item, Surface, separator } from '../ui/menu.tsx'
import { isSilenced, SilenceAction, SilencedDestinations } from '../ui/network-silence.tsx'
import { poll } from '../ui/poll.ts'
import { PortBadge } from '../ui/port-badge.tsx'
import { RenameHere } from '../ui/rename-here.tsx'
import { Scrolled } from '../ui/scroll-area.tsx'
import { Skeleton } from '../ui/skeleton.tsx'
import { TAB } from '../ui/tab.ts'
import { Tooltip } from '../ui/tooltip.tsx'
import { classify, groupPorts, hidden, type ListeningPort } from './listening-ports.ts'
import { TopicMCP } from './mcp-screen.tsx'
import { NoticeBar, useNotices } from './notice-bar.tsx'
import { OpenPort } from './open-port.tsx'
import { type PreparationView, preparationOf, storageOperation } from './operation-progress.tsx'
import { SandboxHealthStatus } from './sandbox-health.tsx'
import { type SidebarActions, topicStopped } from './sidebar.tsx'
import { TopicClaudeDesktop } from './topic-claude-desktop.tsx'
import { TopicFleet } from './topic-fleet.tsx'
import { TopicDocker, TopicStorage, useTopicStorage } from './topic-storage.tsx'
import {
  googleReady,
  TopicVault,
  type TopicVaultConditions,
  useTopicGoogleAccess,
} from './topic-vault.tsx'

const REFRESH = 2000

export type SandboxStatus = {
  state: 'loading' | 'error' | 'away' | 'ready' | 'preparing' | 'stopped' | 'failed'
  label: string
  detail: string
}

/**
 * The card's reading of one durable lifecycle snapshot, without the questions
 * of loading and reachability around it.
 */
function recorded(
  preparation: PreparationView,
  networkPending: boolean,
): Omit<SandboxStatus, 'state'> & { state: 'ready' | 'preparing' | 'stopped' | 'failed' } {
  if (preparation.status === 'preparing') {
    return {
      state: 'preparing',
      label: storageOperation(preparation.kind) ?? 'Preparing',
      detail: [preparation.phase, preparation.detail].filter(Boolean).join(' · '),
    }
  }
  if (preparation.status === 'archived') {
    return {
      state: 'stopped',
      label: 'Stopped',
      detail: 'The guest disk is retained in a snapshot.',
    }
  }
  if (preparation.status === 'failed') {
    return {
      state: 'failed',
      label: 'Failed',
      detail: preparation.failure.trim() || 'Preparation failed without a reported cause.',
    }
  }
  if (networkPending) {
    return {
      state: 'ready',
      label: 'Ready · network changes pending',
      detail: 'Restart applies the saved network policy to this Sandbox.',
    }
  }

  return {
    state: 'ready',
    label: 'Ready',
    detail: 'The Sandbox is available for terminals.',
  }
}

/**
 * What the status card says, read from the hub's own durable lifecycle record
 * and from nothing else. The node is never asked: it is not an authority on
 * this, two clients would disagree the moment their timings differed, and the
 * answer has to survive the machine being unreachable — which is exactly when
 * an operator most wants to read it.
 *
 * An away node therefore keeps the durable facts and says they are the last
 * ones recorded. It does not fall back to anything the node once said: stale
 * output presented as current is worse than none (SBX-16.6).
 *
 * The resource cards below this one are the opposite kind of thing and are
 * built the opposite way. Cpu, memory, processes and listening ports are not
 * durable and cannot be: they are what a machine is doing this second, only
 * that machine knows it, and there is no hub record to fall back on because a
 * reading two minutes old is not a weaker answer — it is a wrong one. So they
 * come from the node over a live stream, and when the node is away they say
 * so and hold the last snapshot dimmed under a banner rather than pretending
 * it is current. The same rule, reached from the other side.
 */
export function sandboxStatus(
  lifecycle: TopicLifecycle | undefined,
  loading: boolean,
  error: string,
  nodeAway: boolean,
  networkPending = false,
): SandboxStatus {
  const preparation = lifecycle === undefined ? undefined : preparationOf(lifecycle)

  if (nodeAway) {
    return {
      state: 'away',
      label: preparation ? `${recorded(preparation, false).label} · node away` : 'Node away',
      detail: preparation
        ? 'The hub’s last durable record. Live state and operation output are unavailable until the node reconnects.'
        : 'Current Sandbox state is unavailable until the node reconnects.',
    }
  }
  if (loading) return { state: 'loading', label: 'Loading', detail: 'Reading the Sandbox state…' }
  if (error !== '') return { state: 'error', label: 'Unavailable', detail: error }
  if (preparation === undefined) {
    return {
      state: 'error',
      label: 'Unavailable',
      detail: 'The hub has no lifecycle record for this topic.',
    }
  }

  return recorded(preparation, networkPending)
}

/** What the status card says about the environment itself, as facts. */
export function sandboxDetail(
  report: TopicSandboxStorage | undefined,
  observation: SandboxStorageObservation | undefined,
): string | undefined {
  if (report === undefined) return undefined

  return [
    `Docker ${report.desired.enabled ? 'on' : 'off'}`,
    observation === undefined ? 'no storage reading' : `storage read ${ago(observation.at)}`,
  ].join(' · ')
}

function withPort(host: string, port: string): string {
  if (port === '') return host
  return host.includes(':') ? `[${host}]:${port}` : `${host}:${port}`
}

/**
 * How a destination reads: the name the sandbox resolved, or the address when
 * there was none, with the port.
 *
 * Structural rather than `TopicDenial`, because a project's aggregate denial
 * (`ProjectDenial`) names a destination the same way and the reader must not
 * learn two formats for one thing.
 */
export function deniedDestination(denial: {
  hostname: string
  peer: string
  port: string
}): string {
  return withPort(denial.hostname || denial.peer, denial.port)
}

/**
 * The rule the row stands for: direction and protocol, plus the address when
 * the row's name is not the address itself. Two rows may share a name — a
 * name resolves to several addresses, or is denied over two protocols — and
 * each is its own rule. Empty for a denial with no source evidence.
 */
export function deniedRule(denial: {
  hostname: string
  peer: string
  protocol: string
  direction: string
}): string {
  if (denial.direction === '' && denial.protocol === '') return ''
  const rule = `${denial.direction} ${denial.protocol}`.trim()
  if (denial.hostname === '' || denial.peer === denial.hostname) return rule
  return `${rule} to ${denial.peer}`
}

/**
 * What tells one denied destination from another: everything the hub keys a
 * denial on. The row's identity in the list, and what a badge's popover line
 * hands back to land on it.
 */
export function denialKey(denial: TopicDenial): string {
  return [
    denial.direction,
    denial.protocol,
    denial.peerKind,
    denial.peer,
    denial.port,
    denial.hostname,
  ].join(':')
}

export function denialSaturationWarning(saturation: TopicDenialSaturation): string {
  return `The runtime destination limit was full. ${number(saturation.count)} denied packet${saturation.count === 1 ? '' : 's'} could not be assigned to a destination; this list is incomplete as of ${ago(saturation.lastSeen)}.`
}

export function networkState(
  report: TopicDenial[] | undefined,
  saturation: TopicDenialSaturation | undefined,
  failed: string,
): 'loading' | 'empty' | 'error' | 'populated' | 'saturation' {
  if (failed !== '') return 'error'
  if (report === undefined) return 'loading'
  if (report.length === 0 && saturation === undefined) return 'empty'
  return saturation === undefined ? 'populated' : 'saturation'
}

/**
 * Where the dashboard's links lead: the pages the hub owns and the topic's
 * own files. Callbacks rather than routes because the hub has no
 * router — a screen is state in `HubScreen`, and only it can set that.
 */
export interface DashboardLinks {
  /** The project's page. */
  project: (repo: string) => void
  /** The nodes screen: there is no page for one node, so the overview is it. */
  nodes: () => void
}

export function TopicDashboard({
  api,
  platform,
  view,
  nodeNoticeCount,
  focus,
  actions,
  links,
  onChange,
  onOpenTerminal,
}: {
  api: HubClient
  platform: string | undefined
  view: TopicView
  /** The overview's count of the topic's node's own notices, a trigger only. */
  nodeNoticeCount: number
  /**
   * What a line in one of the row's badge popovers asked to see: a tab, and
   * the row on it that line stood for. A fresh object per click, which is how
   * a second click on the same line is told from a re-render.
   */
  focus: TopicFocus | undefined
  actions: SidebarActions | null
  links: DashboardLinks
  /** Re-read the overview: what the header does after renaming the topic. */
  onChange: () => Promise<unknown>
  /** Opens a terminal in the topic's sandbox; absent while the topic is not ready for one. */
  onOpenTerminal?: () => void
}) {
  // Every age on this screen — a denial's, a reading's, a storage report's —
  // is read off the clock at render, and the polls are what usually re-read
  // it. A hub that has gone unreachable stops them dead, so without this the
  // screen holds "4m" and an hour-old denial's red wash for as long as the hub
  // stays away.
  const [, setTick] = useState(0)
  useEffect(() => {
    const timer = setInterval(() => setTick((count) => count + 1), AGE_TICK_MS)

    return () => clearInterval(timer)
  }, [])

  // Caller validation: cloud integrations require a project; ad-hoc sandboxes have no checkout.
  const cloudIntegrations = view.projectId !== 0
  const [networkPending, setNetworkPending] = useState(false)
  // The tab the topic view is showing. Controlled rather than defaulted, because
  // the dashboard's network summary is a second way into the Network tab.
  const [pane, setPane] = useState<Pane>('dashboard')
  // The row a badge's popover line named, until the next one names another.
  const [landing, setLanding] = useState<Landing>()
  const landings = useRef(0)
  const screen = useRef<HTMLElement>(null)
  useEffect(() => {
    if (focus === undefined) return

    setPane(focus.pane)
    setLanding(
      focus.landing === undefined ? undefined : { id: focus.landing, nonce: ++landings.current },
    )
    // The line handed the keyboard over rather than giving it back to the rail,
    // so this screen takes it. The row the line named takes it from here when it
    // lands, and a row that is no longer listed — a notice dismissed, a
    // destination allowed — leaves the keyboard on the screen it asked for
    // rather than on `<body>`.
    screen.current?.focus({ preventScroll: true })
  }, [focus])
  // The one denial poll, hoisted out of the card that used to own it: the
  // dashboard's summary and the Network tab read the same answer, and the
  // status card's "network changes pending" is fed from it on either tab.
  const denials = useTopicDenials(api, view, setNetworkPending)
  const relay = useRelaySettings(api)
  // What the integration cards have to report to the status card: what they
  // have selected that Google must authorize, and what the node said about the
  // project's registries. Reported up rather than drawn on the cards, because
  // the status card is where every condition is read.
  const [vaultConditions, setVaultConditions] = useState<TopicVaultConditions>({
    googleSelected: false,
    buildWarnings: [],
  })
  // The hub's durable lifecycle record, read straight from the hub: it is
  // where the environment's state, its operation and that operation's outcome
  // live, it survives a reload and it is the same answer a second client gets.
  // The node is not asked, by this card or by anything else on this screen.
  const [lifecycle, setLifecycle] = useState<TopicLifecycle>()
  const [loading, setLoading] = useState(true)
  const [failed, setFailed] = useState('')
  // The title being edited in place. Owned here rather than by the title
  // because the menu's Rename opens the same box.
  const [renaming, setRenaming] = useState(false)
  // The `Change…` beside the image row, which the keyboard goes back to when
  // its dialog closes.
  const imageTrigger = useRef<HTMLButtonElement>(null)
  // Where the keyboard lands when the summary's `View` opens the Network tab:
  // the button that was pressed is gone with the panel it stood in, and focus
  // falling to the body is a keyboard user starting over.
  const networkTab = useRef<HTMLButtonElement>(null)

  useEffect(() => {
    let live = true
    setLifecycle(undefined)
    setFailed('')
    setLoading(true)

    const stop = poll(
      () =>
        api
          .topicLifecycle(view.topic.id)
          .then((answer) => {
            // A round still in flight when the operator picks another topic
            // would otherwise paint this topic's operation on that one's card.
            if (!live) return
            setLifecycle(answer)
            setFailed('')
            setLoading(false)
          })
          .catch((error: Error) => {
            // Logged on every bad round, so a client that is simply broken is
            // never silent, and kept for the card, which shows it only while
            // there is no record to show instead: blanking a record that did
            // arrive would take the way into a failed operation away at the
            // moment it is needed.
            console.error('reading the topic lifecycle failed', error)
            if (!live) return
            setFailed(error.message)
            setLoading(false)
          }),
      REFRESH,
    )
    return () => {
      live = false
      stop()
    }
  }, [api, view.topic.id])

  const stats = useTopicStats(api, view.topic.id)
  // Both readings are hoisted here because the status card and the cards they
  // belong to read the same answer: a second poll of either would let the two
  // disagree for a round at a time.
  const storage = useTopicStorage(api, view, lifecycle, onChange)
  const access = useTopicGoogleAccess(api, cloudIntegrations)

  const status = sandboxStatus(
    lifecycle,
    loading,
    lifecycle === undefined ? failed : '',
    view.nodeAway === true,
    networkPending,
  )
  // Undefined is nobody having said yet, which is not the same as missing.
  const googleWanted =
    vaultConditions.googleSelected && access.status !== undefined && !googleReady(access.status)
  const detail = sandboxDetail(storage.report, storage.observation)

  // Everything the operator should be told about this topic — its own and its
  // node's — re-read when the overview's count moves.
  const topicId = view.topic.id
  const loadNotices = useCallback(() => api.topicNotices(topicId), [api, topicId])
  const noticed = useNotices(loadNotices, (view.notices ?? 0) + nodeNoticeCount)

  // The dashboard’s own panel: the topic itself, before anything the tabs split
  // off.
  const dashboardBody = (
    <div className="topic-dashboard-body">
      {/*
        One sentence for all three live cards, above the mosaic and exactly as
        wide as it. They have one source: when the readings stop they stop
        together, so saying it once is the honest shape — three copies would
        read as three things having gone wrong.
      */}
      <LiveStatus live={stats} />
      <div className="topic-dashboard-mosaic">
        <Card className="topic-dashboard-status" name="Sandbox status">
          <div data-dashboard-state={status.state}>
            <SandboxHealthStatus
              key={view.topic.id}
              health={view.health}
              topicId={view.topic.id}
              api={api}
              onChange={onChange}
              landing={landing}
              onLanded={() => setLanding(undefined)}
            />
            {status.state === 'ready' && detail ? (
              <p className="mt-1 text-xs text-dim">{detail}</p>
            ) : null}
            <div className="flex flex-wrap gap-2 empty:hidden">
              {/*
                  A condition's own way out, offered while it holds. There
                  is no Restart here: the header's own button is this
                  screen's restart, and the condition above says what one
                  would apply.
                */}
              {googleWanted ? (
                <button
                  type="button"
                  className="btn mt-3"
                  disabled={!access.canConnect}
                  onClick={access.reconnect}
                >
                  Reconnect Google
                </button>
              ) : null}
            </div>
          </div>
        </Card>

        <NetworkSummary
          report={denials.report}
          saturation={denials.saturation}
          failed={denials.failed}
          onOpen={() => {
            setPane('network')
            networkTab.current?.focus()
          }}
        />

        <Card className="topic-dashboard-details" name="Topic details">
          <dl className="grid gap-2.5">
            <Fact name="project">
              {view.topic.repo === '' ? (
                'none · ad-hoc'
              ) : (
                <Link onClick={() => links.project(String(view.projectId))}>{view.topic.repo}</Link>
              )}
            </Fact>
            <Fact name="node">
              <Link onClick={links.nodes}>{view.nodeName}</Link>
              {view.nodeAway ? ' · away' : ''}
            </Fact>
            <Fact name="starts in">{view.topic.dir || '—'}</Fact>
            {/*
              The version of the combined default image this topic is
              pinned to, and the one way it moves.
            */}
            <Fact name="image">
              <span className="flex flex-wrap items-baseline gap-2">
                {lifecycle?.imageTag || '—'}
                <button
                  ref={imageTrigger}
                  type="button"
                  className="btn-quiet"
                  disabled={view.nodeAway === true || actions === null}
                  onClick={() => actions?.changeImage(view, imageTrigger)}
                >
                  Change…
                </button>
              </span>
            </Fact>
            <Fact name="started">{when(view.topic.createdAt)}</Fact>
          </dl>
        </Card>

        <TopicFleet
          key={`fleet/${api.origin}/${view.topic.id}`}
          api={api}
          view={view}
          restartPending={networkPending}
        />
        <TopicMCP key={`mcp/${api.origin}/${view.topic.id}`} api={api} topicId={view.topic.id} />
        <TopicClaudeDesktop
          key={`claude-desktop/${api.origin}/${view.topic.id}`}
          api={api}
          topicId={view.topic.id}
        />
        <TopicDocker storage={storage} />
        <TopicStorage storage={storage} />
        {cloudIntegrations ? (
          <TopicVault
            key={view.topic.id}
            api={api}
            view={view}
            access={access}
            onConditions={setVaultConditions}
          />
        ) : null}

        <PortsCard live={stats} api={api} view={view} platform={platform} relay={relay} />
        <ResourcesCard live={stats} />
        {/* Keep Processes last: a long list effectively hides cards below it. */}
        <ProcessesCard live={stats} />
      </div>
    </div>
  )

  return (
    <Scrolled
      render={<section ref={screen} aria-label="Topic dashboard" tabIndex={-1} />}
      className="topic-dashboard flex-1 bg-paper outline-none"
    >
      <div className="mx-auto w-full max-w-[68rem] p-4 @min-[50rem]:p-6">
        {noticed.notices.length > 0 ? (
          <div className="mb-4 overflow-hidden rounded-lg border border-line">
            <NoticeBar
              notices={noticed.notices}
              landing={landing}
              onLanded={() => setLanding(undefined)}
              topicActions={{ view, actions }}
              onDismiss={(notice) =>
                void api.dismissNotice(notice.id).then(noticed.refresh, noticed.refresh)
              }
            />
          </div>
        ) : null}
        <header className="mb-4 flex w-full flex-wrap items-end gap-2 border-b border-line pb-3">
          <div className="mr-auto min-w-48 flex-1">
            <p className="font-mono text-2xs text-faint">sandbox topic</p>
            <Title
              view={view}
              api={api}
              editing={renaming}
              onEditing={setRenaming}
              onChange={onChange}
            />
          </div>
          {onOpenTerminal ? (
            <button type="button" className="btn btn-primary" onClick={onOpenTerminal}>
              Open terminal
            </button>
          ) : null}
          {/* A stopped topic's button is Start, the row menu's Start topic; an archived topic has neither. */}
          {view.archived ? null : topicStopped(view) ? (
            <button
              type="button"
              className="btn"
              disabled={view.nodeAway === true || actions === null || status.state === 'preparing'}
              onClick={() => actions?.stop(view)}
            >
              <StartIcon />
              Start
            </button>
          ) : (
            <button
              type="button"
              className="btn"
              disabled={view.nodeAway === true || actions === null || status.state === 'preparing'}
              onClick={() => actions?.restart(view)}
            >
              <ResetIcon />
              Restart
            </button>
          )}
          <TopicActionsMenu view={view} actions={actions} onRename={() => setRenaming(true)} />
        </header>

        <Tabs.Root value={pane} onValueChange={(next) => setPane(next as Pane)}>
          <Tabs.List aria-label="Topic views" className="mb-4 flex gap-1 border-b border-line">
            <Tabs.Tab value="dashboard" className={TAB}>
              Dashboard
            </Tabs.Tab>
            <Tabs.Tab ref={networkTab} value="network" className={TAB}>
              Network
            </Tabs.Tab>
          </Tabs.List>
          <Tabs.Panel value="dashboard">{dashboardBody}</Tabs.Panel>
          <Tabs.Panel value="network">
            <NetworkPanel
              view={view}
              denials={denials}
              landing={landing}
              onLanded={() => setLanding(undefined)}
            />
          </Tabs.Panel>
        </Tabs.Root>
      </div>
    </Scrolled>
  )
}

/**
 * The topic's name, renamed where it is read.
 *
 * A click on the name opens the box over it — the way an issue tracker's
 * title works — and the box is the sidebar row's own, so Enter, Escape and
 * blur mean the same thing in both places. The overview is re-read on
 * success rather than the name being set here: the hub is the authority on
 * what the topic is called, and the next poll would say so anyway.
 */
function Title({
  view,
  api,
  editing,
  onEditing,
  onChange,
}: {
  view: TopicView
  api: HubClient
  editing: boolean
  onEditing: (editing: boolean) => void
  onChange: () => Promise<unknown>
}) {
  const [failed, setFailed] = useState('')
  const name = useRef<HTMLButtonElement>(null)
  const wasEditing = useRef(false)

  // The keyboard goes back to the name when the box closes, whichever way it
  // closed: the box is unmounted by then, and without this the browser drops
  // focus on `<body>`.
  useEffect(() => {
    if (wasEditing.current && !editing) name.current?.focus()
    wasEditing.current = editing
  }, [editing])

  if (editing) {
    return (
      <RenameHere
        was={view.topic.name}
        className="text-lg font-medium"
        onCancel={() => onEditing(false)}
        // The box closes on Enter and the hub is asked afterwards: a box held
        // open across the request would take a second Enter, and a blur, as
        // second requests. A name the hub refuses is quoted in the alert, so
        // what was typed is still there to read and try again.
        onRename={(wanted) => {
          onEditing(false)
          setFailed('')
          api
            .renameTopic(view.topic.id, wanted)
            .then(() => onChange())
            .catch((error: Error) => setFailed(`Renaming to “${wanted}” failed: ${error.message}`))
        }}
      />
    )
  }

  return (
    <>
      <h1 className="truncate text-lg font-medium">
        <button
          ref={name}
          type="button"
          title="Click to rename"
          className="max-w-full cursor-text truncate rounded border-0 bg-transparent px-0 text-left
            text-lg font-medium text-ink hover:bg-wash"
          onClick={() => onEditing(true)}
        >
          {view.topic.name}
        </button>
      </h1>
      {failed !== '' ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failed}
        </p>
      ) : null}
    </>
  )
}

/**
 * One row of the details card. `min-w-0` on the row and `break-all` on the
 * value: a path is one unbreakable word, and a grid row's minimum is its
 * content's — so without both, a long directory widened the row past the card
 * and drew outside it.
 */
function Fact({ name, children }: { name: string; children: React.ReactNode }) {
  return (
    <div className="flex min-w-0 items-baseline gap-2.5">
      <dt className="w-20 shrink-0 font-mono text-2xs text-faint">{name}</dt>
      <dd className="min-w-0 font-mono text-xs break-all text-ink-2">{children}</dd>
    </div>
  )
}

/** A value on a card that is also a way to where it is described. */
function Link({ onClick, children }: { onClick: () => void; children: React.ReactNode }) {
  return (
    <button
      type="button"
      className="cursor-pointer border-0 bg-transparent p-0 text-left font-mono text-xs text-link
        hover:underline"
      onClick={onClick}
    >
      {children}
    </button>
  )
}

/**
 * The topic's `⋯`: the same commands as its row's menu, with the same glyphs,
 * less what the row offers because the dashboard has a button for it.
 */
function TopicActionsMenu({
  view,
  actions,
  onRename,
}: {
  view: TopicView
  actions: SidebarActions | null
  onRename: () => void
}) {
  const trigger = useRef<HTMLButtonElement>(null)
  return (
    <Menu.Root modal={false}>
      <Menu.Trigger
        nativeButton
        render={
          <button
            ref={trigger}
            type="button"
            className="btn px-2.5 font-mono"
            aria-label="Topic actions"
            disabled={actions === null}
          >
            ⋯
          </button>
        }
      />
      <Surface width="w-52">
        <Menu.Item className={item} onClick={onRename}>
          <PencilIcon />
          Rename
        </Menu.Item>
        <Menu.Item className={item} onClick={() => actions?.stop(view)}>
          {topicStopped(view) ? <StartIcon /> : <StopTopicIcon />}
          {topicStopped(view) ? 'Start topic' : 'Stop topic'}
        </Menu.Item>
        <Menu.Item className={item} onClick={() => actions?.archive(view, trigger)}>
          {view.archived ? <UnarchiveIcon /> : <ArchiveIcon />}
          {view.archived ? 'Unarchive' : 'Archive'}
        </Menu.Item>
        <Menu.Separator className={separator} />
        <Menu.Item
          className={item}
          disabled={view.nodeAway === true}
          onClick={() => actions?.changeImage(view, trigger)}
        >
          <ResetIcon />
          Change image version…
        </Menu.Item>
        <Menu.Item
          className={gravely}
          disabled={view.nodeAway === true}
          onClick={() => actions?.recreate(view, trigger)}
        >
          <ResetIcon />
          Destroy &amp; recreate
        </Menu.Item>
        <Menu.Item className={gravely} onClick={() => actions?.delete(view, trigger)}>
          <DeleteIcon />
          Delete
        </Menu.Item>
      </Surface>
    </Menu.Root>
  )
}

/** The tab the topic view is showing. */
type Pane = TopicPane

/** How long a denial stays worth noticing on the dashboard: one hour. */
export const DENIAL_ATTENTION_MS = 60 * 60 * 1000

/** How often the screen re-reads the clock, which is what `ago` resolves to. */
const AGE_TICK_MS = 60 * 1000

/**
 * Whether anything in the list was denied within the window, which is what the
 * dashboard's summary tints itself for. A pending-restart row is not one: the
 * rule is already written and only the restart is owed.
 */
export function denialsRecent(denials: TopicDenial[], now: number): boolean {
  return denials.some(
    (denial) =>
      denial.state !== 'pending-restart' && now - Date.parse(denial.lastSeen) < DENIAL_ATTENTION_MS,
  )
}

/**
 * One topic's denial report, for as long as the dashboard is on the screen.
 *
 * Hoisted out of the card that used to own it. The dashboard's summary and the
 * Network tab read the same answer — two polls would let them disagree for a
 * round at a time — and the status card's "network changes pending" comes from
 * it on either tab, so it keeps polling whether or not the tab is open.
 */
export function useTopicDenials(
  api: HubClient,
  view: TopicView,
  onPending: (pending: boolean) => void,
) {
  const [report, setReport] = useState<TopicDenial[]>()
  const [saturation, setSaturation] = useState<TopicDenialSaturation>()
  const [failed, setFailed] = useState('')
  const [busy, setBusy] = useState(false)
  const selected = useRef(`${view.nodeId}/${view.topic.id}`)
  const reportGeneration = useRef(0)
  selected.current = `${view.nodeId}/${view.topic.id}`

  useEffect(() => {
    let live = true
    setReport(undefined)
    setSaturation(undefined)
    setFailed('')
    setBusy(false)
    onPending(false)

    const refresh = () => {
      const request = ++reportGeneration.current
      return api
        .topicDenials(view.topic.id)
        .then((answer) => {
          // A newer read follows a global mutation; an older answer cannot undo it.
          if (!live || request !== reportGeneration.current) return
          setReport(answer.denials)
          setSaturation(answer.saturation)
          setFailed('')
          onPending(answer.changesPending)
        })
        .catch((error: Error) => {
          if (live && request === reportGeneration.current) setFailed(error.message)
        })
    }
    const stop = poll(refresh, REFRESH)
    const unsubscribe = api.onNetworkSilenceChanged(() => {
      void refresh()
    })
    return () => {
      live = false
      stop()
      unsubscribe()
    }
  }, [api, onPending, view.topic.id])

  const allow = (entries: string[]) => {
    const topic = `${view.nodeId}/${view.topic.id}`
    setBusy(true)
    setFailed('')
    void (
      view.projectId === 0
        ? api.appendAdhocSandboxAllow(entries)
        : api.appendProjectAllow(String(view.projectId), entries)
    )
      .then(async () => {
        const request = ++reportGeneration.current
        return { answer: await api.topicDenials(view.topic.id), request }
      })
      .then(({ answer, request }) => {
        // Preserve the selected topic and any newer post-silence read.
        if (selected.current !== topic || request !== reportGeneration.current) return
        setReport(answer.denials)
        setSaturation(answer.saturation)
        onPending(answer.changesPending)
      })
      .catch((error: Error) => {
        if (selected.current === topic) setFailed(error.message)
      })
      .finally(() => {
        if (selected.current === topic) setBusy(false)
      })
  }

  return { api, report, saturation, failed, busy, allow }
}

/**
 * The dashboard's network card: a count and when it last moved, with a mild
 * tint while a denial is recent. The list itself is the Network tab; the card's
 * `View` is the second way in, beside the tab itself.
 */
export function NetworkSummary({
  report,
  saturation,
  failed,
  onOpen,
}: {
  report: TopicDenial[] | undefined
  saturation: TopicDenialSaturation | undefined
  failed: string
  onOpen: () => void
}) {
  const current = (report ?? []).filter(
    (denial) => !isSilenced(denial) && denial.state !== 'rule-active',
  )
  const recent = denialsRecent(current, Date.now())
  // Compared as instants: `lastSeen` is RFC3339Nano, which drops trailing
  // zeros from the fraction, so "10:00:00.5Z" sorts before "10:00:00Z" as text.
  // A stamp that will not parse is not a candidate — hubd writes these, so one
  // that does not parse is a row this card cannot date at all, and letting it
  // win would freeze every comparison after it against NaN.
  const last = current.reduce<TopicDenial | undefined>((newest, denial) => {
    const at = Date.parse(denial.lastSeen)
    if (Number.isNaN(at)) return newest

    return newest === undefined || at > Date.parse(newest.lastSeen) ? denial : newest
  }, undefined)

  return (
    <Card
      className="topic-dashboard-network data-[recent]:border-bad/30 data-[recent]:bg-bad/5"
      name="Network"
      data-recent={recent ? '' : undefined}
      action={
        <button type="button" className="btn" onClick={onOpen}>
          View
        </button>
      }
    >
      {failed !== '' ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failed}
        </p>
      ) : null}
      {/*
        Until an answer arrives there are no facts to state: the skeleton keeps
        the card's height, and a failure says itself instead of a count that
        would be a claim about an answer nobody read.
      */}
      {report === undefined ? (
        failed === '' ? (
          <div aria-busy="true" className="grid gap-1.5">
            <span className="sr-only">Loading denied destinations…</span>
            <Skeleton className="h-4 w-40" />
            <Skeleton className="h-3 w-32" />
          </div>
        ) : null
      ) : (
        <>
          {saturation ? (
            <p className="mb-2 rounded-lg border border-bad/30 bg-bad/5 px-3 py-2 text-xs text-bad">
              {denialSaturationWarning(saturation)}
            </p>
          ) : null}
          {last === undefined ? (
            // "Recorded" is the hub's durable history; rules already active
            // leave rows in it, so theirs is the present tense.
            <p className="text-xs text-dim">
              {report.length === 0
                ? 'No denied destinations recorded.'
                : 'No destinations are currently denied.'}
            </p>
          ) : (
            <>
              <p
                className={`flex items-center gap-1.5 font-mono text-sm ${
                  recent ? 'text-bad-ink' : 'text-ink-2'
                }`}
              >
                <DeniedIcon />
                {number(current.length)} denied destination{current.length === 1 ? '' : 's'}
              </p>
              <p className="mt-1 text-xs text-dim">last blocked {ago(last.lastSeen)}</p>
            </>
          )}
        </>
      )}
    </Card>
  )
}

/**
 * The Network tab: the denial list the dashboard card used to hold, as the
 * tab's content rather than a card of its own.
 */
export function NetworkPanel({
  view,
  denials,
  landing,
  onLanded,
}: {
  view: TopicView
  denials: ReturnType<typeof useTopicDenials>
  /** The destination a badge's popover line led here for, if it is still listed. */
  landing: Landing | undefined
  onLanded: () => void
}) {
  const land = useLanding(landing, onLanded)
  const { api, report, saturation, failed, busy, allow } = denials
  const [confirming, setConfirming] = useState(false)
  const state = networkState(report, saturation, failed)
  const current = (report ?? []).filter(
    (denial) => !isSilenced(denial) && denial.state !== 'rule-active',
  )
  const previous = (report ?? []).filter(
    (denial) => !isSilenced(denial) && denial.state === 'rule-active',
  )
  const known = knownRules(current.map((denial) => ({ ...denial, allow: denial.batchAllow })))

  return (
    <div
      className="mx-auto w-full max-w-[42rem]"
      data-dashboard-state={view.nodeAway ? 'away' : state}
    >
      {/* Closes when a poll leaves nothing to allow: an empty batch is refused. */}
      {confirming && known.length > 0 ? (
        <AllowKnownDialog
          rules={known}
          subtitle={`${view.topic.repo} · ${view.nodeName}`}
          disabled={busy || view.nodeAway === true}
          onCancel={() => setConfirming(false)}
          onAllow={() => {
            setConfirming(false)
            allow(known.map((rule) => rule.rule))
          }}
        />
      ) : null}
      {view.nodeAway ? (
        <p className="mb-3 rounded-lg bg-wash px-3 py-2 text-xs text-dim">
          Allow is disabled while {view.nodeName} is away.
        </p>
      ) : null}
      {failed !== '' ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failed}
        </p>
      ) : null}
      {state === 'loading' ? (
        // Two rows the shape of a denial: a destination and its count line.
        <div aria-busy="true" className="grid gap-3">
          <span className="sr-only">Loading denied destinations…</span>
          {[0, 1].map((row) => (
            <div key={row} className="grid gap-1.5">
              <Skeleton className="h-3.5 w-40" />
              <Skeleton className="h-3 w-56 max-w-full" />
            </div>
          ))}
        </div>
      ) : null}
      {current.length === 0 && state !== 'loading' && state !== 'error' ? (
        <Empty icon={<DeniedIcon />}>
          {saturation
            ? 'No denied destinations to show.'
            : report?.length === 0
              ? 'No denied destinations recorded.'
              : 'No destinations are currently denied.'}
        </Empty>
      ) : null}
      {saturation ? (
        <p className="mb-3 rounded-lg border border-bad/30 bg-bad/5 px-3 py-2 text-xs text-bad">
          {denialSaturationWarning(saturation)}
        </p>
      ) : null}
      {known.length > 0 ? (
        <div className="mb-3 flex justify-end">
          <button
            type="button"
            className="btn"
            disabled={busy || view.nodeAway === true}
            onClick={() => setConfirming(true)}
          >
            Allow {knownCount(known.length)}
          </button>
        </div>
      ) : null}
      <ul className="divide-y divide-line">
        {current.map((denial) => {
          let action: React.ReactNode
          if (denial.state === 'pending-restart') {
            action = <span className="font-mono text-2xs text-waiting-ink">pending restart</span>
          } else if (denial.state === 'denied-again') {
            action = <span className="font-mono text-2xs text-bad">denied again</span>
          } else if (denial.state === 'claude-desktop-off') {
            action = <span className="font-mono text-2xs text-dim">Claude Desktop switch off</span>
          } else if (denial.allow) {
            const entry = denial.allow
            const button = (
              <button
                type="button"
                className="btn"
                // Named by the rule it writes: for a known domain that can be a
                // whole domain rather than the one name on the row.
                aria-label={`Allow domain ${entry}`}
                disabled={busy || view.nodeAway === true}
                onClick={() => allow([entry])}
              >
                Allow domain
              </button>
            )
            // A known domain's rule can be a whole domain, so the button says
            // which on focus as well as on the badge's hover.
            action = denial.known?.length ? <Tooltip content={entry}>{button}</Tooltip> : button
          }

          const rule = deniedRule(denial)
          return (
            <li
              key={denialKey(denial)}
              ref={landing?.id === denialKey(denial) ? land : undefined}
              className="flex flex-wrap items-center gap-2.5 py-3 first:pt-2 last:pb-0"
            >
              <span className="min-w-48 flex-1" title={`first seen ${when(denial.firstSeen)}`}>
                <span className="flex flex-wrap items-center gap-x-1.5 gap-y-1">
                  <span className="font-mono text-xs break-all text-ink-2">
                    {deniedDestination(denial)}
                    {rule === '' ? null : <span className="text-2xs text-faint"> · {rule}</span>}
                  </span>
                  <KnownGroups groups={denial.known} rule={denial.allow} />
                </span>
                <span className="block font-mono text-2xs text-dim">
                  blocked {denial.count === 1 ? 'once' : `${number(denial.count)} times`} · last
                  blocked {ago(denial.lastSeen)}
                </span>
                {denial.reason ? (
                  <span className="block text-xs text-dim">{denial.reason}</span>
                ) : null}
              </span>
              {action}
              {denial.silenceRule ? <SilenceAction api={api} rule={denial.silenceRule} /> : null}
            </li>
          )
        })}
      </ul>
      {previous.length > 0 ? (
        <section className="mt-4 border-t border-line pt-3">
          <h3 className="mb-2 font-mono text-2xs text-faint">Previous denied destinations</h3>
          <ul className="divide-y divide-line">
            {previous.map((denial) => {
              const rule = deniedRule(denial)
              return (
                <li
                  key={denialKey(denial)}
                  ref={landing?.id === denialKey(denial) ? land : undefined}
                  className="flex items-center gap-2.5 py-2"
                >
                  <span className="flex min-w-0 flex-1 flex-wrap items-center gap-x-1.5 gap-y-1">
                    <span className="font-mono text-xs break-all text-dim">
                      {deniedDestination(denial)}
                      {rule === '' ? null : <span className="text-faint"> · {rule}</span>}
                    </span>
                    <KnownGroups groups={denial.known} />
                  </span>
                  <span className="font-mono text-2xs text-dim">rule active</span>
                  {denial.silenceRule ? (
                    <SilenceAction api={api} rule={denial.silenceRule} />
                  ) : null}
                </li>
              )
            })}
          </ul>
        </section>
      ) : null}
      <SilencedDestinations api={api} denials={report ?? []} />
    </div>
  )
}

/**
 * What the live cards have to draw: the window of snapshots, and why there is
 * nothing newer if there is nothing newer.
 */
interface LiveStats {
  /** The last `HISTORY` snapshots, oldest first. Empty until the first one. */
  history: TopicStats[]
  /** The newest snapshot, or none yet. */
  latest: TopicStats | undefined
  /**
   * Why no snapshot is arriving, in the words of whoever said so, or empty
   * while they are. The node is away, the hub could not be reached, the
   * connection was cut — or the sandbox is not ready yet, which is a state it
   * leaves on its own.
   */
  away: string
  /** The node will not sample this topic, and this is what it said. Final. */
  refused: string
}

/**
 * One topic's stats stream, for as long as this dashboard is on the screen.
 *
 * One stream, keyed on the topic: the dashboard is only ever rendered for the
 * selected topic and only one topic is ever selected, so the effect opening on
 * the id and closing on cleanup is the whole of the "at most one stream" rule.
 */
function useTopicStats(api: HubClient, topicId: string): LiveStats {
  const [history, setHistory] = useState<TopicStats[]>([])
  const [away, setAway] = useState('')
  const [refused, setRefused] = useState('')

  useEffect(() => {
    setHistory([])
    setAway('')
    setRefused('')

    const watch = api.topicStats(topicId, {
      onStats: (stats) => {
        setHistory((kept) => remember(kept, stats))
        setAway('')
      },
      // Kept with its message: "the hub cannot be reached" and "the node is
      // away" are different facts, and a banner that says the second when the
      // first happened sends the operator to the wrong machine.
      onUnavailable: (message) => {
        setAway(message)
      },
      // The stream is over when this arrives — the node answered, and its
      // answer will not change until the topic does.
      onRefused: (message) => {
        setAway('')
        setRefused(message)
      },
    })

    return () => watch.close()
  }, [api, topicId])

  return { history, latest: history.at(-1), away, refused }
}

/** Bytes as an operator reads them: three significant figures and a unit. */
export function bytes(count: number): string {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let size = count
  let unit = 0
  while (size >= 1024 && unit < units.length - 1) {
    size /= 1024
    unit += 1
  }

  return `${number(size, size < 10 && unit > 0 ? 1 : 0)} ${units[unit]}`
}

/** How long a process has been running, in the two largest units it needs. */
export function elapsed(seconds: number): string {
  const whole = Math.max(0, Math.floor(seconds))
  const days = Math.floor(whole / 86_400)
  const hours = Math.floor((whole % 86_400) / 3_600)
  const minutes = Math.floor((whole % 3_600) / 60)
  if (days > 0) return `${days}d ${hours}h`
  if (hours > 0) return `${hours}h ${minutes}m`

  return `${minutes}m ${whole % 60}s`
}

/** Whether the readings have stopped, whatever the reason. */
function quiet(live: LiveStats): boolean {
  return live.refused !== '' || live.away !== ''
}

/**
 * The one place the live cards say why they are not live.
 *
 * Once, above all three, because there is one stream behind them: three copies
 * of the same sentence would read as three separate things having gone wrong.
 *
 * Whoever stopped the readings says why in their own words — an unreachable
 * hub, an away node and a sandbox that is not ready yet are three different
 * things to go and do something about — and the moment is given in full rather
 * than as how long ago: nothing re-renders this while nothing is arriving, so
 * a relative time would stop where the stream ended and read as current for as
 * long as the operator looked at it.
 */
function LiveStatus({ live }: { live: LiveStats }) {
  if (!quiet(live)) return null
  const said = live.refused !== '' ? live.refused : live.away
  const last =
    live.refused !== '' || live.latest === undefined ? '' : ` · last read ${when(live.latest.at)}`

  return (
    <p
      className="topic-dashboard-alert rounded-lg bg-wash px-3 py-2 text-xs text-dim"
      data-dashboard-state={live.refused !== '' ? 'refused' : 'away'}
    >
      {said}
      {last}
    </p>
  )
}

/**
 * What a live card shows in place of a reading it does not have: the shape of
 * the reading, while one is on its way, so its arrival fills the card in
 * rather than growing it.
 *
 * "measuring" is a claim about what is happening, so it is only made while it
 * is true: with the stream stopped, nothing is being measured and the banner
 * above says why.
 */
function Nothing({ live, children }: { live: LiveStats; children: React.ReactNode }) {
  if (quiet(live)) return <p className="text-xs text-dim">No readings.</p>

  return (
    <div aria-busy="true">
      <span className="sr-only">{MEASURING}</span>
      {children}
    </div>
  )
}

/** A card with a reading that says there is nothing in it: an icon and why. */
function Empty({ icon, children }: { icon: React.ReactNode; children: React.ReactNode }) {
  return (
    <div className="flex flex-col items-center gap-1.5 py-5 text-center">
      <span className="text-faint [&_svg]:size-6">{icon}</span>
      <p className="text-xs text-dim">{children}</p>
    </div>
  )
}

/** As many placeholder rows as a card holds before its first reading. */
const ROWS = ['first', 'second', 'third']

/** A table's worth of rows, before there are rows. */
function Rows({ count, widths }: { count: number; widths: string[] }) {
  return (
    <div className="grid gap-2.5 pt-1">
      {ROWS.slice(0, count).map((row) => (
        <div key={row} className="flex gap-3">
          {widths.map((width) => (
            <Skeleton key={width} className={`h-3 ${width}`} />
          ))}
        </div>
      ))}
    </div>
  )
}

/**
 * One live card: its contents, dimmed when they are the last ones rather than
 * the current ones.
 *
 * Dimmed rather than blanked: the numbers were true and are worth reading, and
 * reading them as current is what the banner above guards against.
 */
function Live({
  className,
  title,
  action,
  live,
  children,
}: {
  className: string
  title: string
  action?: React.ReactNode
  live: LiveStats
  children: React.ReactNode
}) {
  return (
    <Card className={className} name={title} action={action}>
      {/*
        `data-quiet` rather than a class: the dimming is the same fact the
        state attribute above already carries, and the stylesheet is where the
        rule that they look faded belongs.
      */}
      <div
        data-dashboard-state={live.refused !== '' ? 'refused' : live.away !== '' ? 'away' : 'live'}
        data-quiet={quiet(live) ? '' : undefined}
      >
        {children}
      </div>
    </Card>
  )
}

/** The sentence a card shows before the first snapshot has arrived. */
const MEASURING = 'measuring…'

/** Both charts, and the skeleton that holds their place: one height. */
const CHART_HEIGHT = 132

/**
 * Cpu and resident memory over the window the browser keeps.
 *
 * The two axes answer different questions and are scaled differently for it.
 * Cpu is a share of the machine and reads as one: 0 to 100, always, so a quiet
 * topic looks quiet. Memory is a quantity, and a quantity against the
 * machine's whole memory is a flat line on the floor that says nothing about
 * whether it is growing — so it follows the window's own peak, rounded up and
 * held above a floor, with the machine's total kept in the label beside it so
 * the share is still there to read.
 */
function ResourcesCard({ live }: { live: LiveStats }) {
  // Indexed backwards from the newest reading, which sits at zero: the x axis
  // is then the age of a reading, the newest is pinned to the right edge, and
  // a window that is still filling grows in from the right and stays there
  // rather than starting at the left and marching across for two minutes.
  const points = useMemo(
    () =>
      live.history.map((stats, index) => ({
        index: index - (live.history.length - 1),
        at: stats.at,
        cpu: stats.cpu,
        resident: stats.memory.resident,
      })),
    [live.history],
  )
  const ceiling = useMemo(() => memoryCeiling(live.history), [live.history])

  // A single reading is a dot: a line through one point draws nothing, and a
  // card that has measured once should not look like a card that has failed.
  const dot = points.length === 1

  const cpu = useMemo(
    () =>
      defineChart({
        marks: [
          lineY(points, { x: 'index', y: 'cpu', stroke: 'var(--color-accent)', points: dot }),
          crosshair({ x: true, y: false }),
        ],
        focus: 'nearest-x',
        tooltip: {
          use: tooltip,
          sticky: false,
          format: (point) => `${clock(point.datum.at)} · CPU ${number(point.datum.cpu, 1)}%`,
        },
        scales: {
          // Scale instances, not factories: a factory's domain is inferred
          // from the data, and inferring these is the thing to avoid — the
          // point of both axes is that they are absolute.
          x: { scale: scaleLinear().domain([-(HISTORY - 1), 0]), axis: false },
          y: {
            scale: scaleLinear().domain([0, 100]),
            grid: true,
            axis: { ticks: { count: 3, format: (value: number) => `${number(value)}%` } },
          },
        },
      }),
    [dot, points],
  )

  const memory = useMemo(
    () =>
      defineChart({
        marks: [
          lineY(points, {
            x: 'index',
            y: 'resident',
            stroke: 'var(--color-category-blue)',
            points: dot,
          }),
          crosshair({ x: true, y: false }),
        ],
        focus: 'nearest-x',
        tooltip: {
          use: tooltip,
          sticky: false,
          format: (point) => `${clock(point.datum.at)} · Resident ${bytes(point.datum.resident)}`,
        },
        scales: {
          x: { scale: scaleLinear().domain([-(HISTORY - 1), 0]), axis: false },
          y: {
            scale: scaleLinear().domain([0, ceiling]),
            grid: true,
            axis: { ticks: { count: 3, format: (value: number) => bytes(value) } },
          },
        },
      }),
    [ceiling, dot, points],
  )

  return (
    <Live className="topic-dashboard-resources" title="Resources" live={live}>
      {live.latest === undefined ? (
        <Nothing live={live}>
          {/* The two charts' places: a label line, and the chart's height under it. */}
          <div className="grid gap-4 @min-[34rem]:grid-cols-2">
            {['cpu', 'resident'].map((chart) => (
              <div key={chart}>
                <Skeleton className="mb-1.5 h-3 w-24" />
                <Skeleton className="w-full" style={{ height: CHART_HEIGHT }} />
              </div>
            ))}
          </div>
        </Nothing>
      ) : (
        <div className="grid gap-4 @min-[34rem]:grid-cols-2">
          <div>
            <p className="mb-1 font-mono text-2xs text-faint">
              cpu · {number(live.latest.cpu, 1)}%
            </p>
            <Chart
              definition={cpu}
              height={CHART_HEIGHT}
              ariaLabel="Cpu over the last two minutes"
            />
          </div>
          <div>
            <p className="mb-1 font-mono text-2xs text-faint">
              resident · {bytes(live.latest.memory.resident)} of {bytes(live.latest.memory.total)}
            </p>
            <Chart
              definition={memory}
              height={CHART_HEIGHT}
              ariaLabel="Resident memory over the last two minutes"
            />
          </div>
        </div>
      )}
    </Live>
  )
}

/**
 * Every process the topic is running, busiest first.
 *
 * The rows are the whole guest.
 */
function ProcessesCard({ live }: { live: LiveStats }) {
  const [order, setOrder] = useState<ProcessOrder>({ column: 'cpu', descending: true })
  const rows = useMemo(
    () => sortProcesses(visibleProcesses(live.latest?.processes ?? []), order),
    [live.latest, order],
  )

  const columns: { column: ProcessColumn; className: string }[] = [
    { column: 'pid', className: 'w-16' },
    { column: 'cpu', className: 'w-14 pr-2 text-right' },
    { column: 'resident', className: 'w-20 pr-2 text-right' },
    { column: 'elapsed', className: 'w-20 pr-3 text-right' },
    { column: 'command', className: '' },
  ]

  return (
    <Live className="topic-dashboard-processes" title="Processes" live={live}>
      {live.latest === undefined ? (
        <Nothing live={live}>
          <Rows count={3} widths={['w-10', 'w-10', 'w-14', 'w-14', 'flex-1']} />
        </Nothing>
      ) : rows.length === 0 ? (
        <Empty icon={<ActivityIcon />}>Nothing is running.</Empty>
      ) : (
        <table className="w-full table-fixed font-mono text-2xs">
          <thead>
            <tr className="text-left text-faint">
              {columns.map(({ column, className }) => (
                <th
                  key={column}
                  className={`${className} pb-1 font-normal`}
                  aria-sort={
                    order.column === column
                      ? order.descending
                        ? 'descending'
                        : 'ascending'
                      : undefined
                  }
                >
                  <button
                    type="button"
                    className="cursor-pointer border-0 bg-transparent p-0 font-mono text-2xs
                      text-faint hover:text-ink"
                    onClick={() => setOrder(reordered(order, column))}
                  >
                    {column}
                    {order.column === column ? (order.descending ? ' ▾' : ' ▴') : ''}
                  </button>
                </th>
              ))}
            </tr>
          </thead>
          <tbody className="divide-y divide-line">
            {rows.map((process) => {
              return (
                <tr key={process.pid} className="text-ink-2">
                  <td className="py-1">{process.pid}</td>
                  <td className="py-1 pr-2 text-right">{number(process.cpu, 1)}%</td>
                  <td className="py-1 pr-2 text-right">{bytes(process.resident)}</td>
                  <td className="py-1 pr-3 text-right">{elapsed(process.elapsed)}</td>
                  {/*
                    Truncated with the whole of it in the title: a command line
                    is arbitrarily long — a harness's is hundreds of characters
                    of hook configuration — and one row of it would push every
                    other row off the card.
                  */}
                  <td className="truncate py-1" title={process.command}>
                    {process.command}
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      )}
    </Live>
  )
}

export type ProcessColumn = 'pid' | 'cpu' | 'resident' | 'elapsed' | 'command'

/** Hide idle kernel workers. */
export function visibleProcesses(processes: TopicProcess[]): TopicProcess[] {
  return processes.filter((process) => !(process.cpu === 0 && /^\[kworker\//.test(process.command)))
}

export interface ProcessOrder {
  column: ProcessColumn
  descending: boolean
}

/**
 * The order a click on a column header asks for: the other way round on the
 * column already sorted by, otherwise that column the way it is first read —
 * a number biggest first, a name in alphabetical order.
 */
export function reordered(order: ProcessOrder, column: ProcessColumn): ProcessOrder {
  if (order.column === column) return { column, descending: !order.descending }

  return { column, descending: column !== 'command' }
}

/**
 * The rows in the asked-for order. Ties fall back to the pid, so a table of
 * idle processes — every cpu at zero — holds still between snapshots instead
 * of shuffling with each one.
 */
export function sortProcesses(processes: TopicProcess[], order: ProcessOrder): TopicProcess[] {
  const key = (process: TopicProcess): number | string => {
    switch (order.column) {
      case 'pid':
        return process.pid
      case 'cpu':
        return process.cpu
      case 'resident':
        return process.resident
      case 'elapsed':
        return process.elapsed
      case 'command':
        return process.command
    }
  }
  const sign = order.descending ? -1 : 1

  return [...processes].sort((one, other) => {
    const a = key(one)
    const b = key(other)
    const compared =
      typeof a === 'string' && typeof b === 'string' ? a.localeCompare(b) : Number(a) - Number(b)

    return compared === 0 ? one.pid - other.pid : sign * compared
  })
}

/**
 * The hub's relay settings, read once.
 *
 * Owned by the screen rather than by the card that shows them: selecting the
 * Network tab unmounts the dashboard's body, and a read that lived in the card
 * would be re-issued every time the operator came back.
 */
function useRelaySettings(api: HubClient) {
  const [settings, setSettings] = useState<RelaySettingsStatus>()
  const [failure, setFailure] = useState('')
  const reload = useCallback(() => {
    setFailure('')
    setSettings(undefined)
    void api.settings().then(
      ({ relay }) => {
        setSettings(relay)
      },
      (error: Error) => {
        setFailure(error.message)
      },
    )
  }, [api])
  useEffect(reload, [reload])

  return { settings, failure, reload }
}

/**
 * One port: what holds it, where that runs, and who can reach it. The sockets
 * behind it — address, protocol, pid and command line each — fold away.
 */
function PortRow({
  port,
  unavailable,
  onOpen,
}: {
  port: ListeningPort
  unavailable: string
  onOpen: () => void
}) {
  const badge = classify(port)
  const container = badge.kind === 'container'

  return (
    <li>
      <Collapsible.Root>
        {/*
          One line when the card is wide. In a narrow card — the mosaic's usual
          column — the working directory and the families wrap onto a second
          line under the badge, so neither squeezes what holds the port.
        */}
        <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 py-1.5">
          <span className="w-13 flex-none text-xs font-semibold text-ink">:{port.port}</span>
          <span className="flex min-w-0 shrink items-center gap-2 @max-md:flex-1">
            {/* A process gone before the node looked it up has no name to show. */}
            {badge.label === '' ? null : <PortBadge badge={badge} />}
            {badge.target === undefined ? null : (
              <span className="whitespace-nowrap text-faint">→ {badge.target}</span>
            )}
            {badge.title === undefined ? null : (
              <span className="inline-flex min-w-0 items-center gap-1.5 text-ink-2">
                {badge.titleIcon === undefined ? null : <NamedIcon icon={badge.titleIcon} />}
                <span className="truncate">{badge.title}</span>
              </span>
            )}
          </span>
          <span
            className="flex min-w-0 flex-1 items-center gap-2 @max-md:order-last
              @max-md:basis-full @max-md:pl-16"
          >
            <span className="min-w-0 flex-1 truncate text-dim">
              {container || port.cwd === '' ? null : <span title={port.cwd}>{port.cwd}</span>}
            </span>
            {port.families.map((family) => (
              <span
                key={family}
                className={
                  family === 'localhost'
                    ? 'flex-none rounded bg-waiting/15 px-1 text-waiting-ink'
                    : 'flex-none rounded border border-line-2 px-1 text-faint'
                }
              >
                {family}
              </span>
            ))}
          </span>
          <Collapsible.Trigger
            aria-label={`Details for port ${port.port}`}
            className="group grid size-5 flex-none cursor-pointer place-items-center rounded
              border-0 bg-transparent text-faint hover:bg-wash hover:text-ink"
          >
            <span aria-hidden="true" className="group-data-[panel-open]:rotate-90">
              <ChevronRightIcon />
            </span>
          </Collapsible.Trigger>
          <button
            type="button"
            className="btn h-6 px-2 text-2xs"
            disabled={unavailable !== ''}
            title={unavailable || `Open topic port ${port.port}`}
            aria-label={`Open port ${port.port}`}
            onClick={onOpen}
          >
            Open
          </button>
        </div>
        <Collapsible.Panel className="mb-1.5 ml-16 border-l border-line-2 px-2 py-1.5 text-dim">
          {port.sockets.map((socket) => (
            <div
              // The node reports one socket per protocol, address and port.
              key={`${socket.protocol}:${socket.address}`}
              className="flex gap-3 overflow-hidden whitespace-nowrap"
            >
              <span className="w-28 flex-none truncate text-ink-2">
                {withPort(socket.address, String(socket.port))}
              </span>
              <span>{socket.protocol}</span>
              <span>pid {socket.pid}</span>
              <span className="truncate" title={socket.command}>
                {socket.command}
              </span>
            </div>
          ))}
        </Collapsible.Panel>
      </Collapsible.Root>
    </li>
  )
}

/**
 * Where the topic can be reached: what it is listening on, and nothing else.
 *
 * Listening sockets only — an established connection is not somewhere to point
 * a browser. The list is the guest's root network namespace,
 * so published ports with a root-namespace listener are here. NAT-only
 * publication and ports bound only inside a container are not inferred.
 */
function PortsCard({
  live,
  api,
  view,
  platform,
  relay,
}: {
  live: LiveStats
  api: HubClient
  view: TopicView
  platform: string | undefined
  relay: ReturnType<typeof useRelaySettings>
}) {
  const rows = useMemo(
    () => groupPorts((live.latest?.ports ?? []).filter((port) => !hidden(port))),
    [live.latest],
  )
  const [opening, setOpening] = useState<number>()
  const { settings, failure, reload: loadSettings } = relay
  // Capability and settings belong to the caller; listener ownership still belongs to the node.
  let unavailable = ''
  if (platform === undefined) unavailable = 'Waiting for node capabilities.'
  else if (view.nodeAway) unavailable = 'The node is away.'
  else if (failure) unavailable = `Could not read relay settings: ${failure}`
  else if (!settings) unavailable = 'Loading relay settings...'
  else if (!settings.enabled)
    unavailable = "Relay is off. Configure the hub's relay host to open ports."

  return (
    <Live className="topic-dashboard-ports" title="Listening ports" live={live}>
      {live.latest === undefined ? (
        <Nothing live={live}>
          <Rows count={2} widths={['w-24', 'w-8', 'w-12', 'flex-1']} />
        </Nothing>
      ) : rows.length === 0 ? (
        <Empty icon={<PortIcon />}>Nothing is listening.</Empty>
      ) : (
        <ul className="@container divide-y divide-line font-mono text-2xs">
          {rows.map((port) => (
            <PortRow
              key={port.port}
              port={port}
              unavailable={unavailable}
              onOpen={() => {
                setOpening(port.port)
                // Another client may have changed the default since this dashboard loaded.
                loadSettings()
              }}
            />
          ))}
        </ul>
      )}
      {unavailable ? (
        <p role={failure ? 'alert' : 'status'} className="mt-2 text-xs text-dim">
          {unavailable}
        </p>
      ) : null}
      {failure ? (
        <button type="button" className="btn mt-2" onClick={loadSettings}>
          Retry relay settings
        </button>
      ) : null}
      {opening !== undefined && settings ? (
        <OpenPort
          api={api}
          topicId={view.topic.id}
          topicName={view.topic.name}
          nodeName={view.nodeName}
          settings={settings}
          port={opening}
          onCancel={() => setOpening(undefined)}
        />
      ) : null}
    </Live>
  )
}
