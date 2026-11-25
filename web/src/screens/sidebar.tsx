import { Menu } from '@base-ui/react/menu'
import { Popover } from '@base-ui/react/popover'
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from 'react'
import { flushSync } from 'react-dom'

import type { HubClient } from '../api/client.ts'
import type { MCPApproval } from '../api/mcp.ts'
import type {
  FleetRequest,
  NodeIcon,
  NodeView,
  NoticeView,
  Overview,
  ProjectFavorite,
  ProjectIcon,
  ProjectNode,
  Repository,
  TopicConfigDrift,
  TopicDenial,
  TopicView,
} from '../api/types.ts'
import { ago, number } from '../ui/format.ts'
import type { CommandId } from '../ui/hotkey-bindings.ts'
import { ShortcutHint, ShortcutTooltip, useHotkey } from '../ui/hotkeys.tsx'
import {
  ArchiveIcon,
  DeleteIcon,
  DeniedIcon,
  PencilIcon,
  ResetIcon,
  StartIcon,
  StopTopicIcon,
  UnarchiveIcon,
  WarningIcon,
} from '../ui/icons.tsx'
import { HeldInDialog, IconButton, Modal } from '../ui/kit.tsx'
import type { TopicFocus, TopicPane } from '../ui/landing.ts'
import { machineName } from '../ui/machines.ts'
import {
  gravely,
  item as itemClass,
  group as menuGroup,
  groupLabel as menuGroupLabel,
  Surface,
} from '../ui/menu.tsx'
import { isSilenced, useSilenceRevision } from '../ui/network-silence.tsx'
import { poll } from '../ui/poll.ts'
import { RenameHere } from '../ui/rename-here.tsx'
import { Scrolled } from '../ui/scroll-area.tsx'
import { Skeleton } from '../ui/skeleton.tsx'
import { StoredIcon } from '../ui/stored-icon.tsx'
import { Tooltip } from '../ui/tooltip.tsx'
import type { BrowserRequests } from './browser-requests.ts'
import { BrowserRequestsBadge } from './browser-requests-popover.tsx'
import { ImageVersionDialog } from './image-version.tsx'
import { NewTopic } from './new-topic.tsx'
import { scopeOf } from './notice-bar.tsx'
import {
  coarseOf,
  LifecycleQuestion,
  operationShown,
  recoveryFor,
  stepsFor,
} from './operation-progress.tsx'
import { SandboxHealthBadge } from './sandbox-health.tsx'
import { denialKey, deniedDestination } from './topic-dashboard.tsx'

/**
 * Every topic on every node, in the hub's order: active topics, then the
 * stopped and archived lanes.
 */

/** What the operator is looking at: a topic. */
export interface Selection {
  nodeId: string
  topicId: string
  /**
   * What a line in one of the row's badge popovers asked the topic view to
   * show: a tab, and the row on it the line stood for. A fresh object per
   * click, so the same line clicked twice lands twice.
   */
  focus?: TopicFocus
}

/** What a topic's `⋯` can ask about its environment, and this list asks for it. */
type LifecycleAsk = 'restart' | 'recreate' | 'image' | 'delete'

/**
 * What a fleet row says about its topic's environment, from the lifecycle
 * summary the Overview carries — the hub's own record, so it is still there
 * when the machine is not.
 *
 * A ready environment says nothing: that is the ordinary case, and a row that
 * announced it would say it about almost every topic on the page. An operation
 * running, and a failed environment, say more than a word: the row wears the
 * variant below for both and never asks this.
 *
 * Absent for a topic with no record at all — ad-hoc, or from before durable
 * lifecycle. Absence is not a state, and a row does not invent one.
 */
export function environmentNote(view: TopicView): string | undefined {
  const state = view.lifecycle?.state
  if (state === 'preparing') return 'preparing'
  if (state === 'stopped') return 'stopped'

  return undefined
}

/**
 * Whether a topic's Stop reads Start: the operator stopped it, or its sandbox
 * stopped by idling. Start restarts the sandbox either way. An archived topic
 * is filed rather than stopped, and Unarchive is its way back.
 */
export function topicStopped(view: TopicView): boolean {
  return !view.archived && (view.stopped || view.lifecycle?.state === 'stopped')
}

/**
 * Whether a topic offers Restart: not a stopped topic, which runs again through
 * Start, and not an archived one, which Unarchive and then Start bring back.
 * hubd refuses a restart of either (IDL 0106).
 */
export function topicRestartable(view: TopicView): boolean {
  return !view.archived && !topicStopped(view)
}

/**
 * The bar under a row whose environment is being made: one segment per step of
 * the operation the hub is running, the one it is on lit.
 *
 * The whole step list every time: this is a shape to glance at rather than a
 * count to read.
 * There is no percentage and no number for the same reason: the node reports
 * neither.
 */
export function OperationBar({
  steps,
  at,
  failed,
  label,
}: {
  steps: readonly string[]
  /** Which step the operation is on, or -1 for a phase the list does not name. */
  at: number
  failed: boolean
  label: string
}) {
  return (
    <span
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={steps.length}
      aria-valuenow={at < 0 ? 0 : at}
      className="mt-1.5 flex gap-[3px]"
    >
      {steps.map((step, index) => (
        <i
          key={step}
          className="op-segment"
          data-step-state={
            at >= 0 && index < at
              ? 'done'
              : at >= 0 && index === at
                ? failed
                  ? 'failed'
                  : 'running'
                : 'pending'
          }
        />
      ))}
    </span>
  )
}

/** The destructive consequence; detailed cleanup scope belongs in docs. */
export function deletionConsequence(view: TopicView): string {
  const consequence = 'Deletes the sandbox, its snapshots and all Docker data, including volumes.'
  return view.nodeAway ? `${consequence} Node offline; cleanup retries for one week.` : consequence
}

/**
 * The question, and nothing after it.
 *
 * Restart and Destroy & recreate ask first; the moment the hub accepts one the
 * question closes and the topic is selected, where the operation runs in the
 * middle of the screen for as long as it takes. Delete is the one question here
 * that is not an operation: the hub removes the row, and there is nothing to
 * watch.
 */
function TopicLifecycleDialog({
  api,
  asked,
  view,
  onCancel,
  onAct,
  onRefresh,
  onMaintenance,
}: {
  api: HubClient
  asked: {
    kind: LifecycleAsk
    opener?: RefObject<HTMLElement | null>
  }
  view: TopicView | undefined
  onCancel: () => void
  onAct: (work: Promise<unknown>) => void
  /** Says the fleet moved, without taking the dialog off the screen. */
  onRefresh: () => void
  /**
   * Maintenance has started on this topic: the hub accepted a restart or a
   * recreate. Selects the topic (SBX-07.21).
   */
  onMaintenance: () => void
}) {
  // Another client can delete the Hub row while this question is open. There
  // is then no current topic for this request to act on, so the question goes.
  if (view === undefined) return null

  const topic = {
    id: view.topic.id,
    name: view.topic.name,
    repo: view.topic.repo,
    nodeName: view.nodeName,
  }

  /**
   * The hub took it. The question goes, and the processes the previous screen
   * belonged to are ending — so the selection moves onto the topic itself: a
   * terminal left selected across a restart is a live pane for a process that
   * is being stopped (SBX-07.21).
   */
  const accepted = () => {
    onMaintenance()
    onRefresh()
    onCancel()
  }

  if (asked.kind === 'image') {
    return (
      <ImageVersionDialog
        api={api}
        topic={topic}
        opener={asked.opener}
        onCancel={onCancel}
        onAccepted={accepted}
      />
    )
  }

  if (asked.kind === 'delete') {
    return (
      <Modal
        title="Delete topic?"
        subtitle={view.topic.name}
        insists
        opener={asked.opener}
        onCancel={onCancel}
        footer={
          <>
            <button type="button" className="btn" onClick={onCancel}>
              Keep it
            </button>
            <button
              type="button"
              className="btn btn-danger"
              onClick={() => onAct(api.deleteTopic(view.topic.id))}
            >
              Delete
            </button>
          </>
        }
      >
        <p className="text-xs text-dim">{deletionConsequence(view)}</p>
      </Modal>
    )
  }

  return (
    <LifecycleQuestion
      api={api}
      kind={asked.kind === 'recreate' ? 'recreate' : 'restart'}
      topic={topic}
      opener={asked.opener}
      onCancel={onCancel}
      onAccepted={accepted}
    />
  )
}

/** The one owner of topic actions, shared by sidebar rows and the selected-topic dashboard. */
export interface SidebarActions {
  /** Stop, or Start a stopped topic. */
  stop: (view: TopicView) => void
  archive: (view: TopicView, opener?: RefObject<HTMLElement | null>) => void
  restart: (view: TopicView, opener?: RefObject<HTMLElement | null>) => void
  recreate: (view: TopicView, opener?: RefObject<HTMLElement | null>) => void
  /**
   * Pin a topic to another version of the combined default image,
   * which the hard reset that follows applies. The only way a topic's version
   * moves.
   */
  changeImage: (view: TopicView, opener?: RefObject<HTMLElement | null>) => void
  delete: (view: TopicView, opener?: RefObject<HTMLElement | null>) => void
}

export function Sidebar({
  overview,
  nodes,
  icons,
  nodeIcons,
  favorites,
  repositories,
  catalog,
  onConnections,
  projectNodes,
  onProjectNode,
  api,
  chosen,
  onChoose,
  onChange,
  actionsRef,
  onActionsReady,
  browserRequests,
  fleetRequests = [],
  mcpApprovals = [],
  read,
}: {
  overview: Overview
  /**
   * Whether the overview has been read. The topic list's remembered offset is
   * applied once it has.
   */
  read: boolean
  nodes: NodeView[]
  /** The pictures the operator chose for their projects, if any. */
  icons: ProjectIcon[]
  /** The pictures the operator chose for machines, if any. */
  nodeIcons: NodeIcon[]
  /** The projects the operator starred, which the New topic dialog offers first. */
  favorites: ProjectFavorite[]
  repositories: Repository[] | undefined
  catalog?: import('../api/types.ts').Catalog
  onConnections?: () => void
  projectNodes: ProjectNode[]
  onProjectNode: (repo: string, nodeId: string) => void
  api: HubClient
  chosen: Selection | undefined
  onChoose: (selection: Selection, focusFrom: Element | null) => void
  onChange: () => Promise<unknown>
  /** Also drives the selected-topic dashboard, without giving it parallel request state. */
  actionsRef: RefObject<SidebarActions | null>
  onActionsReady: (ready: boolean) => void
  browserRequests?: BrowserRequests
  /** Pending Fleet connections and MCP approvals, matched to rows by their topic. */
  fleetRequests?: FleetRequest[]
  mcpApprovals?: MCPApproval[]
}) {
  const [starting, setStarting] = useState(false)
  useHotkey('topic.new', () => setStarting(true))
  const [showArchived, setShowArchived] = useState(false)
  // The stopped lane folded down to its header. Not remembered across a reload,
  // like everything else here.
  const [laneShut, setLaneShut] = useState(false)
  const [failure, setFailure] = useState<string>()
  const [renaming, setRenaming] = useState<string>()
  const [lifecycle, setLifecycle] = useState<{
    kind: LifecycleAsk
    nodeId: string
    topicId: string
    opener?: RefObject<HTMLElement | null>
  }>()

  // What every row does with a change: clear the last complaint, reload, and
  // put a failure where the operator is looking. The rows have their own copy
  // through `onFailure`; this is the one the strip below the list uses.
  const act = (work: Promise<unknown>) =>
    work
      .then(() => {
        setFailure(undefined)

        return onChange()
      })
      .catch((error: Error) => setFailure(error.message))

  const archived = overview.topics.filter((view) => view.archived)
  const stopped = overview.topics.filter((view) => view.stopped)
  const shown = showArchived
    ? archived
    : overview.topics.filter((view) => !view.archived && !view.stopped)

  const topicKey = (view: TopicView) => `${view.nodeId}/${view.topic.id}`
  const archive = (view: TopicView) =>
    void act(api.setTopicView(view.nodeId, view.topic.id, { archived: !view.archived }))
  const askLifecycle = (
    kind: LifecycleAsk,
    view: TopicView,
    opener?: RefObject<HTMLElement | null>,
  ) => setLifecycle({ kind, nodeId: view.nodeId, topicId: view.topic.id, opener })

  actionsRef.current = {
    stop: (view) =>
      void act(api.setTopicView(view.nodeId, view.topic.id, { stopped: !topicStopped(view) })),
    archive: (view) => archive(view),
    restart: (view, opener) => askLifecycle('restart', view, opener),
    recreate: (view, opener) => askLifecycle('recreate', view, opener),
    changeImage: (view, opener) => askLifecycle('image', view, opener),
    delete: (view, opener) => askLifecycle('delete', view, opener),
  }
  useLayoutEffect(() => {
    onActionsReady(true)
    return () => {
      actionsRef.current = null
      onActionsReady(false)
    }
  }, [actionsRef, onActionsReady])

  // One row, drawn the same wherever it lands — the active list, the stopped
  // lane, the archived view.
  const draw = (view: TopicView) => (
    <TopicRow
      key={`${view.nodeId}:${view.topic.id}`}
      view={view}
      approvalPending={
        // IDL 0107: stopped and archived rows stay unmarked.
        !view.archived &&
        !topicStopped(view) &&
        (fleetRequests.some((request) => request.topicId === view.topic.id) ||
          mcpApprovals.some((approval) => approval.topicId === view.topic.id))
      }
      browserBadge={
        browserRequests ? (
          <BrowserRequestsBadge
            view={view}
            requests={overview.browserRequests.filter(
              (request) => request.topicId === view.topic.id,
            )}
            processor={browserRequests}
          />
        ) : undefined
      }
      icon={icons.find((chosen) => chosen.projectId === view.projectId)?.icon}
      nodeIcon={nodeIcons.find((chosen) => chosen.nodeId === view.nodeId)?.icon}
      chosen={chosen}
      api={api}
      onChoose={onChoose}
      onChange={onChange}
      onFailure={setFailure}
      renaming={renaming === topicKey(view)}
      onRenaming={(next) => setRenaming(next ? topicKey(view) : undefined)}
      onRestart={(opener) => askLifecycle('restart', view, opener)}
      onRecreate={(opener) => askLifecycle('recreate', view, opener)}
      onChangeImage={(opener) => askLifecycle('image', view, opener)}
      onDelete={(opener) => askLifecycle('delete', view, opener)}
      onArchive={() => archive(view)}
    />
  )

  return (
    <nav
      className="flex w-full shrink-0 flex-col border-r border-line bg-surface"
      aria-label="Topics"
    >
      <div className="shrink-0 p-3">
        <ShortcutTooltip id="topic.new">
          <button
            type="button"
            className="btn btn-primary w-full justify-center"
            onClick={() => setStarting(true)}
          >
            New topic
          </button>
        </ShortcutTooltip>
      </div>

      <Scrolled
        className="flex-1"
        content="space-y-2 px-2.5 pb-3"
        remember={{ key: 'topics', ready: read }}
      >
        {failure ? (
          <p role="alert" className="px-1 text-xs text-bad-ink">
            {failure}
          </p>
        ) : null}

        {overview.unreachable.map((node) => (
          <p key={node.id} className="px-1 font-mono text-2xs text-bad-ink">
            {node.name}: {node.reason}
          </p>
        ))}

        {/*
          Hub-owned topics remain visible while their node is away. Name the unreachable machine beside those rows.
        */}
        {nodes
          .filter((node) => !node.connected)
          .map((node) => (
            <p key={node.id} className="px-1 font-mono text-2xs text-bad-ink">
              {machineName(node)} is unreachable
            </p>
          ))}

        <ul>{shown.map(draw)}</ul>
      </Scrolled>

      {/*
        The stopped lane: topics the operator stopped, until they start them.
        Below the active list with a stretch of its own
        — capped so it never crowds out the work that is live — and only there
        when something is in it: an empty lane is a stripe of chrome explaining
        nothing. The archived view replaces the whole sidebar, this lane included.
      */}
      {stopped.length === 0 || showArchived ? null : (
        <section
          aria-label="Stopped topics"
          className="flex max-h-[30%] shrink-0 flex-col border-t border-line"
        >
          <button
            type="button"
            aria-label={`Stopped, ${number(stopped.length)} topic${stopped.length === 1 ? '' : 's'}`}
            aria-expanded={!laneShut}
            className="relative shrink-0 cursor-pointer border-0 bg-transparent px-3 py-1.5
              text-left font-mono text-2xs text-dim hover:bg-wash hover:text-ink"
            onClick={() => setLaneShut(!laneShut)}
          >
            stopped · {number(stopped.length)}
          </button>
          {laneShut ? null : (
            <Scrolled content="px-2.5 pb-2">
              <ul>{stopped.map(draw)}</ul>
            </Scrolled>
          )}
        </section>
      )}

      {starting ? (
        <NewTopic
          catalog={catalog}
          onConnections={
            onConnections
              ? () => {
                  setStarting(false)
                  onConnections()
                }
              : undefined
          }
          nodes={nodes}
          api={api}
          overview={overview}
          repositories={repositories}
          icons={icons}
          favorites={favorites}
          projectNodes={projectNodes}
          onProjectNode={onProjectNode}
          onCancel={() => setStarting(false)}
          onStarted={(selection) => {
            setStarting(false)
            onChoose(selection, null)
            void onChange()
          }}
        />
      ) : null}

      {lifecycle ? (
        <TopicLifecycleDialog
          api={api}
          asked={lifecycle}
          view={overview.topics.find(
            (candidate) =>
              candidate.nodeId === lifecycle.nodeId && candidate.topic.id === lifecycle.topicId,
          )}
          onCancel={() => setLifecycle(undefined)}
          onAct={(work) => {
            setLifecycle(undefined)
            void act(work)
          }}
          onRefresh={() => void act(Promise.resolve())}
          onMaintenance={() =>
            onChoose({ nodeId: lifecycle.nodeId, topicId: lifecycle.topicId }, null)
          }
        />
      ) : null}

      {/*
        Work the operator deleted that its machine has not been told about.

        It is here because deleting a topic does not wait for the machine — the
        row goes at once, so without this the operator would have no way of
        knowing a process is still running somewhere on their behalf. A hub that
        has given up asking says so differently: that one is not "not yet".
      */}
      {overview.ending.map((stuck) => (
        <p
          key={`${stuck.nodeId}${stuck.gaveUp ? ':gaveup' : ''}`}
          className={`flex shrink-0 items-baseline gap-2 border-t border-line px-3 py-2
            font-mono text-2xs ${stuck.gaveUp ? 'text-bad-ink' : 'text-dim'}`}
        >
          <span className="flex-1">
            {stuck.gaveUp
              ? `${stuck.nodeName} was never told to end ${count(stuck.topics)}, and this hub has stopped asking. It may still be running.`
              : `waiting to tell ${stuck.nodeName} to end ${count(stuck.topics)}`}
            {stuck.trouble ? ` ${stuck.trouble}` : ''}
          </span>
          {/*
            Dismissable only once the hub has given up. While it is still
            trying, the line is a description of something in progress and
            there is nothing to acknowledge; after that it is a warning nobody
            can act on, and one that cannot be taken down is one that stops
            being read — with another added for every machine it happens to.
          */}
          {stuck.gaveUp ? (
            <button
              type="button"
              className="shrink-0 cursor-pointer rounded border-0 bg-transparent px-1 py-0.5
                font-mono text-2xs text-bad-ink hover:bg-wash"
              onClick={() =>
                void api
                  .acknowledgeEnding(stuck.nodeId)
                  .then(onChange)
                  .catch((error: Error) => setFailure(error.message))
              }
            >
              dismiss
            </button>
          ) : null}
        </p>
      ))}

      {/*
        Archived topics are not gone, so there has to be a way back to them.
        It is the footer rather than a screen of its own: this is the only
        thing in the sidebar that is not a topic. Drawn like the stopped lane's
        header above it, so the two labels line up.
      */}
      <button
        type="button"
        className="shrink-0 cursor-pointer border-0 border-t border-line bg-transparent px-3
          py-1.5 text-left font-mono text-2xs text-dim hover:bg-wash hover:text-ink"
        onClick={() => setShowArchived(!showArchived)}
      >
        {showArchived ? 'back to topics' : `archived · ${number(archived.length)}`}
      </button>
    </nav>
  )
}

/** "a topic" or "3 topics", for a sentence about work that is being ended. */
function count(topics: number): string {
  return topics === 1 ? 'a topic' : `${topics} topics`
}

/**
 * The machine on a topic's metadata line.
 *
 * An operator who gave the machine a picture gets the picture here, in place of
 * the name: the name is what hovering it says, and what a screen reader reads
 * off the image, because a node whose picture is a glyph still has to answer
 * "where is this running".
 */
export function SidebarNode({
  name,
  icon,
  tight = false,
}: {
  name: string
  icon: string | undefined
  /**
   * Whether something on this line outranks the machine's name. A row
   * reporting an operation is about the step it is on, so there the name
   * gives way — everywhere else it never does, because a machine's name cut
   * in half answers nothing.
   */
  tight?: boolean
}) {
  if (icon === undefined) {
    return (
      <span data-node="" className={tight ? 'min-w-6 truncate' : 'shrink-0'}>
        {name}
      </span>
    )
  }

  return (
    <Tooltip content={name}>
      <StoredIcon
        icon={icon}
        alt={name}
        data-node-icon=""
        className="size-3.5 shrink-0 self-center rounded-xs"
      />
    </Tooltip>
  )
}

function TopicRow({
  view,
  approvalPending,
  browserBadge,
  icon,
  nodeIcon,
  chosen,
  api,
  onChoose,
  onChange,
  onFailure,
  renaming,
  onRenaming,
  onRestart,
  onRecreate,
  onChangeImage,
  onDelete,
  onArchive,
}: {
  view: TopicView
  /** An agent in this topic waits for a Fleet connection or MCP approval. */
  approvalPending: boolean
  browserBadge: ReactNode
  /** This topic's project's picture, if it has one and its project does. */
  icon: string | undefined
  /** This topic's machine's picture, if the operator gave it one. */
  nodeIcon: string | undefined
  chosen: Selection | undefined
  api: HubClient
  onChoose: (selection: Selection, focusFrom: Element | null) => void
  onChange: () => Promise<unknown>
  /** Undefined clears whatever the sidebar was last complaining about. */
  onFailure: (message: string | undefined) => void
  renaming: boolean
  onRenaming: (renaming: boolean) => void
  onRestart: (opener: RefObject<HTMLElement | null>) => void
  onRecreate: (opener: RefObject<HTMLElement | null>) => void
  onChangeImage: (opener: RefObject<HTMLElement | null>) => void
  onDelete: (opener: RefObject<HTMLElement | null>) => void
  onArchive: () => void
}) {
  const within = chosen?.nodeId === view.nodeId && chosen.topicId === view.topic.id

  const rowButton = useRef<HTMLButtonElement>(null)
  const chrome = useRef<HTMLDivElement>(null)
  const wasRenaming = useRef(renaming)
  useLayoutEffect(() => {
    // Defend the caller's chosen blur destination; restore only focus lost with the rename input.
    const focused = document.activeElement
    if (wasRenaming.current && !renaming && (focused === document.body || !focused?.isConnected)) {
      rowButton.current?.focus()
    }
    wasRenaming.current = renaming
  }, [renaming])
  const selection: Selection = { nodeId: view.nodeId, topicId: view.topic.id }

  const act = (work: Promise<unknown>, after?: () => void) =>
    work
      .then(() => {
        // Cleared on the way through, so that a message about something that
        // has since worked does not sit above the list until a reload.
        onFailure(undefined)
        after?.()

        return onChange()
      })
      .catch((error: Error) => onFailure(error.message))

  /**
   * The variant this row wears, and what it says while it does.
   *
   * While an operation runs the row is about the environment and nothing else:
   * there is no command in the menu that would not be a second answer to what
   * the node is already doing. A failed environment keeps a `⋯` cut down to
   * the way out.
   */
  const record = view.lifecycle
  const stage = operationShown(record)
  const operation = record?.operation
  const steps = stepsFor(operation?.kind)
  const coarse = coarseOf(operation?.phase ?? '', operation?.kind)
  const operating = stage === 'running'
  // Rename belongs to the selected topic's chrome, never a different focused row.
  useHotkey(
    'topic.rename',
    within && stage === undefined && !renaming ? () => onRenaming(true) : undefined,
    { element: chrome },
  )
  const recovery =
    stage === 'failed' && record !== undefined
      ? {
          kind: recoveryFor({ status: 'failed' as const, kind: operation?.kind }),
          // The same request the inline failure view makes, from the same
          // record: an environment that never became anybody's is thrown away
          // and built again.
          onTryAgain: () => act(api.resetTopic(view.topic.id, 'hard', record.revision)),
        }
      : undefined

  /**
   * The one-shot green wash a row plays when its environment becomes ready
   * while the operator is looking at something else. Not gated on reduced
   * motion: it is the only thing that says the work finished for somebody who
   * is not on the topic, and it moves nothing on the page.
   *
   * In an effect rather than during render: a render React throws away must
   * not be the one that noticed the transition.
   */
  const [flash, setFlash] = useState(false)
  const wore = useRef(stage)
  const watched = useRef(within)
  watched.current = within
  useEffect(() => {
    const left = wore.current !== undefined && stage === undefined
    wore.current = stage
    if (left && !watched.current) setFlash(true)
  }, [stage])

  return (
    // A stopped topic is still on the list and still says what it is; what it
    // stops doing is asking, so the whole row goes quiet — including the dots
    // that would otherwise be the thing your eye lands on.
    <li
      data-topic={view.topic.id}
      aria-current={within}
      className={`group/row relative mb-3.5 ${view.stopped ? 'opacity-55' : ''}`}
    >
      {/*
        The row's own buttons sit beside the one that selects it rather than
        inside it, because a button inside a button is not a thing a browser
        will render — and positioned over it rather than beside it, so that the
        name and the metadata keep the full width when nothing is pointing at
        the row.
      */}
      <div
        ref={chrome}
        data-topic-flash={flash ? '' : undefined}
        onAnimationEnd={() => setFlash(false)}
        className={`relative flex items-start rounded-md pl-2 hover:bg-wash
          ${within ? 'bg-wash-2' : ''}`}
      >
        {renaming ? (
          <RenameHere
            was={view.topic.name}
            onCancel={() => onRenaming(false)}
            onRename={(name) => {
              onRenaming(false)
              void act(api.renameTopic(view.topic.id, name))
            }}
          />
        ) : (
          <>
            <button
              ref={rowButton}
              type="button"
              className="min-w-0 flex-1 cursor-pointer border-0 bg-transparent py-1.5 pr-2 pl-1
                text-left"
              onClick={() => onChoose(selection, document.activeElement)}
              // Double-click to rename, which is the gesture a list of things you
              // live with has always had. The form in the rail still does the same
              // thing; this is the one that does not make you look away from the
              // row you are already pointing at.
              onDoubleClick={() => onRenaming(true)}
            >
              {/*
                The waiting dot and name tint mark a pending approval. Selecting
                the row shows the topic's queues.
              */}
              <span
                data-attention={approvalPending ? 'approval' : undefined}
                className="block truncate pr-12 text-sm text-ink-2
                  data-[attention=approval]:text-waiting-ink"
              >
                {approvalPending ? (
                  <Tooltip content="Approval pending">
                    <span
                      role="img"
                      aria-label="Approval pending"
                      data-approval-pending=""
                      data-state="waiting"
                      className="dot mr-1.5 inline-block align-middle"
                    />
                  </Tooltip>
                ) : null}
                {view.topic.name}
              </span>
              {/*
                Clipped at the row's edge as the last word on it. Everything
                below decides what gives way and in what order, and all of it is
                arithmetic about text nobody measured — a name long enough beats
                any of it, and a line that spills is a line that pushes the list
                itself sideways.
              */}
              <span
                data-line=""
                className="flex min-w-0 items-baseline gap-1.5 overflow-hidden pt-0.5 font-mono
                  text-2xs text-faint"
              >
                {/*
                  The picture, then the project, then the machine — because the
                  project is what the operator is thinking about and the machine
                  is where it happens to be. All of it quiet: this is metadata on
                  a row, not a group heading.

                  This is what project icons are for. The Projects screen is where
                  one is set and is looked at a few times; this is the list
                  somebody scans all day, and a picture is what makes scanning
                  work.
                */}
                {icon === undefined ? null : (
                  <StoredIcon
                    icon={icon}
                    data-project-icon=""
                    className="size-3 shrink-0 self-center rounded-xs"
                  />
                )}
                {/*
                  What gives way, and what does not. A machine's name is what
                  answers "where is this running" — cut in half it answers
                  nothing, so it never shrinks; the project before it does. An
                  operator who gave the machine a picture gave the row that
                  instead: the picture takes the name's place on the line, and
                  the name is what hovering it says.
                */}
                {view.topic.repo === '' ? (
                  <span data-project="" className="min-w-6 truncate">
                    ad-hoc
                  </span>
                ) : (
                  <Tooltip content={view.topic.repo}>
                    <span data-project="" className="min-w-6 truncate">
                      {view.topic.repo}
                    </span>
                  </Tooltip>
                )}
                <span className="shrink-0 text-fainter">·</span>
                <SidebarNode name={view.nodeName} icon={nodeIcon} tight={stage !== undefined} />
                {view.nodeAway === true ? <span className="shrink-0">· away</span> : null}
                {stage === 'failed' ? (
                  <span data-environment="" className="shrink-0 text-bad-ink">
                    · failed
                  </span>
                ) : stage === 'running' ? (
                  /*
                    The step, with the rest of the line's room: it is what the
                    row is about while the node works, so the project and the
                    machine beside it are what give way rather than this.
                  */
                  <span data-environment="" className="shrink-0">
                    · {coarse}
                  </span>
                ) : environmentNote(view) === undefined ? null : (
                  <span data-environment="" className="shrink-0">
                    · {environmentNote(view)}
                  </span>
                )}
              </span>
              {stage === undefined ? null : (
                <OperationBar
                  steps={steps}
                  at={steps.indexOf(coarse)}
                  failed={stage === 'failed'}
                  // Named after the topic: a list of bars is a list of
                  // progressbars to a screen reader, and "cloning" alone says
                  // which step without saying whose.
                  label={
                    stage === 'failed'
                      ? `${view.topic.name}: ${coarse} failed`
                      : `${view.topic.name}: ${coarse}`
                  }
                />
              )}
            </button>
            {/*
              Topic badges sit outside the selection button so their popover
              controls remain valid siblings.
            */}
            <span className="mr-2 mb-1.5 flex shrink-0 self-end items-center gap-1.5">
              <SandboxHealthBadge
                health={view.health}
                onGo={(key) => onChoose(focused(view, 'dashboard', key), null)}
              />
              {browserBadge}
              {view.nodeAway !== true ? (
                <ConfigDriftBadge
                  api={api}
                  view={view}
                  rowButton={rowButton}
                  onRestart={onRestart}
                  onRecreate={onRecreate}
                  onStart={() =>
                    void act(api.setTopicView(view.nodeId, view.topic.id, { stopped: false }))
                  }
                />
              ) : null}
              {(view.notices ?? 0) > 0 ? (
                <NoticesBadge api={api} view={view} count={view.notices ?? 0} onChoose={onChoose} />
              ) : null}
              {showsDenials(view) ? (
                <DenialsBadge api={api} view={view} count={view.denials ?? 0} onChoose={onChoose} />
              ) : null}
            </span>
          </>
        )}

        {/*
          Always there, quiet rather than hidden. Hiding them until hover made
          the row cleaner and the two things you do most often invisible until
          you went looking — and on a touch screen there is no hover to go
          looking with. They darken on hover instead.
        */}
        {renaming ? null : (
          <span
            className="absolute top-1 right-1 flex items-center gap-0.5 text-fainter
              transition-colors group-hover/row:text-dim"
          >
            {/*
              Labelled without the topic's name in it. The row is a list item
              that already says which topic this is, so repeating it here buys
              a screen reader nothing — and it would put every topic's name on
              three buttons instead of one, which is a list nothing can be
              found in by name.
            */}
            <TopicMenu
              selected={within}
              view={view}
              api={api}
              operating={operating}
              recovery={recovery}
              onRename={() => onRenaming(true)}
              onAct={act}
              onRestart={onRestart}
              onRecreate={onRecreate}
              onChangeImage={onChangeImage}
              onDelete={onDelete}
              onArchive={onArchive}
            />
          </span>
        )}
      </div>
    </li>
  )
}

/**
 * Changed configuration or unknown historical build inputs earns the badge.
 * Successful Prepare/Recreate establishes a known build declaration.
 * An unprepared topic has no recorded environment; its unknown build state is not drift.
 */
export function showsConfigChanged(drift: TopicConfigDrift | undefined): boolean {
  return (
    drift?.changed === true ||
    drift?.buildChanged === true ||
    (drift?.recorded === true && drift.buildKnown === false)
  )
}

/**
 * How often a row re-asks whether its topic's config drifted. Slow on
 * purpose: the answer is a proxied git read on the node, drift is something
 * an operator reacts to in minutes rather than seconds. Observed SSH changes
 * and lifecycle transitions invalidate immediately, independently of this poll.
 */
const DRIFT_POLL_MS = 60_000

/** Fresh comparisons own drift; accepting a reset does not clear it. */
export function useTopicConfigDrift(
  api: Pick<HubClient, 'topicConfigDrift' | 'onSSHSettingsChanged'>,
  topicId: string,
  observation: string,
) {
  const [result, setResult] = useState<{
    api: typeof api
    topicId: string
    drift: TopicConfigDrift | undefined
  }>()

  // The observation is an invalidation key, not evidence that config was applied.
  // biome-ignore lint/correctness/useExhaustiveDependencies: observation invalidates in-flight comparisons.
  useLayoutEffect(() => {
    let gone = false
    let request = 0
    const look = () => {
      const current = ++request
      return (
        api
          .topicConfigDrift(topicId)
          .then((answer) => {
            // Fence the caller's older poll, lifecycle and topic/hub observations.
            if (!gone && current === request) setResult({ api, topicId, drift: answer })
          })
          // An unanswerable comparison — the node went away, the hub could not
          // read it — is no badge, never a stale one: the last honest answer
          // may be about a checkout that has since been reset.
          .catch(() => {
            if (!gone && current === request) setResult({ api, topicId, drift: undefined })
          })
      )
    }
    const unsubscribe = api.onSSHSettingsChanged(() => void look())
    void look()
    const timer = setInterval(() => void look(), DRIFT_POLL_MS)

    return () => {
      gone = true
      unsubscribe()
      clearInterval(timer)
    }
  }, [api, topicId, observation])

  // A previous hub or topic's comparison never describes the current caller.
  return result?.api === api && result.topicId === topicId ? result.drift : undefined
}

export function ConfigDriftBadge({
  api,
  view,
  rowButton,
  onRestart,
  onRecreate,
  onStart,
}: {
  api: HubClient
  view: TopicView
  rowButton: RefObject<HTMLButtonElement | null>
  onRestart: (opener: RefObject<HTMLElement | null>) => void
  onRecreate: (opener: RefObject<HTMLElement | null>) => void
  /** Starts a stopped topic, which restarts its sandbox with the current configuration. */
  onStart: () => void
}) {
  const lifecycle = view.lifecycle
  // A stopped topic runs again through Start, never Restart, and an archived
  // one is offered no restart at all (IDL 0106).
  const stopped = topicStopped(view)
  const drift = useTopicConfigDrift(
    api,
    view.topic.id,
    `${lifecycle?.revision}/${lifecycle?.operation?.id}/${lifecycle?.operation?.status}`,
  )
  const [open, setOpen] = useState(false)
  const handingOff = useRef(false)
  const trigger = useRef<HTMLButtonElement | null>(null)
  const attachTrigger = useCallback(
    (element: HTMLButtonElement | null) => {
      // A fresh comparison can remove the focused trigger without opening a popup.
      if (!element && document.activeElement === trigger.current) rowButton.current?.focus()
      trigger.current = element
    },
    [rowButton],
  )
  const changed = showsConfigChanged(drift)
  useEffect(() => {
    if (!changed) setOpen(false)
  }, [changed])

  return (
    <Popover.Root
      open={open && changed}
      onOpenChange={(next) => {
        if (next) handingOff.current = false
        setOpen(next)
      }}
    >
      {changed ? (
        <Popover.Trigger
          ref={attachTrigger}
          aria-label={
            drift?.changed || drift?.buildChanged
              ? 'Sandbox configuration changed'
              : 'Build history unknown'
          }
          className="grid size-5 shrink-0 place-items-center rounded text-waiting-ink outline-none hover:bg-wash-2 focus-visible:ring-1 focus-visible:ring-accent"
        >
          <WarningIcon />
        </Popover.Trigger>
      ) : null}
      <Popover.Portal>
        <Popover.Positioner sideOffset={4} align="end" className="z-40">
          <Popover.Popup
            finalFocus={() => (handingOff.current ? false : (trigger.current ?? rowButton.current))}
            className="grid w-72 max-w-[calc(100vw-2rem)] gap-3 rounded-lg border border-line bg-card p-3 text-xs shadow-lg outline-none"
          >
            <HeldInDialog />
            <Popover.Title className="font-medium text-waiting-ink">
              {drift?.changed || drift?.buildChanged
                ? 'Sandbox configuration changed'
                : 'Build history unknown'}
            </Popover.Title>
            {drift?.buildKnown === false && (
              <span className="text-dim">Build history · Unknown</span>
            )}
            {drift?.buildChanged || !view.archived ? (
              <button
                type="button"
                className="btn justify-self-start"
                onClick={() => {
                  handingOff.current = true
                  flushSync(() => setOpen(false))
                  // The row survives both the popup and a successful comparison removing its icon.
                  if (drift?.buildChanged) onRecreate(rowButton)
                  else if (stopped) onStart()
                  else onRestart(rowButton)
                }}
              >
                {drift?.buildChanged
                  ? 'Destroy & recreate…'
                  : stopped
                    ? 'Start topic'
                    : 'Restart Sandbox…'}
              </button>
            ) : null}
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  )
}

/**
 * Whether the `denied` badge shows: the hub durably stores a topic's denials,
 * so any at all earn the badge — recency refinement is deliberately deferred,
 * and nothing ever clears them but the topic's own deletion. Shown for an
 * away node too: the store is the hub's, and durable visibility while nobody
 * watched is the point.
 */
export function showsDenials(view: TopicView): boolean {
  return (view.denials ?? 0) > 0
}

/** How many of what a badge counts its popup lists before counting the rest. */
const BADGE_LINES = 2

/** The badge itself: an icon, its count, and the popup it opens. */
const BADGE = `grid shrink-0 cursor-pointer grid-flow-col items-center gap-1 rounded border-0
  bg-transparent px-0.5 font-mono text-2xs outline-none hover:bg-wash-2
  focus-visible:ring-1 focus-visible:ring-accent`

/** What every line in a badge's popup is, before what it holds decides more. */
const LINE_BASE = `w-full cursor-pointer rounded-md border-0 bg-transparent p-1.5 text-left
  outline-none hover:bg-wash focus-visible:ring-1 focus-visible:ring-accent`

/** One line in a badge's popup: the whole line, because the whole line leads. */
const LINE = `${LINE_BASE} grid min-w-0 grid-cols-[minmax(0,1fr)] gap-px`

/** The last line: the rest of the list, and the only line when there is none. */
const REST = `${LINE_BASE} mt-0.5 flex items-center gap-1.5 rounded-t-none border-t border-line
  pt-2 font-mono text-2xs text-dim`

/*
  No exit transition here, and this is where that is decided: Base UI holds the
  popup mounted until one finishes, and with it the focus it gives back to this
  trigger. A line hands the keyboard to the topic view — the screen, then the
  row it named — and a fade would put the trigger's restore after both, taking
  the keyboard back to the rail. The browser specs' `toBeFocused()` on the
  landed row is what would say so.
*/
const POPUP = `grid w-[32rem] max-w-[calc(100vw-2rem)] grid-cols-[minmax(0,1fr)] gap-0.5 rounded-lg border border-line bg-card
  p-1.5 text-xs shadow-lg outline-none`

/**
 * What a badge's popup lists, read when the popup opens.
 *
 * The rail carries counts and nothing else, and it carries them for every
 * topic the fleet has. Reading each topic's notices and denials on every poll
 * to fill popups nobody opened is a request per topic per poll, so the list is
 * asked for on the click that opens one — the popup mounts, and this reads.
 * Denials keep polling while mounted so remote silence changes reach an open popup.
 */
function useBadgeList<T>(
  load: () => Promise<T[]>,
  every?: number,
): { entries: T[] | undefined; failed: boolean } {
  const [entries, setEntries] = useState<T[]>()
  const [failed, setFailed] = useState(false)

  useEffect(() => {
    let live = true
    const refresh = () =>
      load().then(
        (answer) => {
          if (live) {
            setEntries(answer)
            setFailed(false)
          }
        },
        () => {
          if (live) setFailed(true)
        },
      )
    // Denial popups follow remote silence changes even when the badge count is unchanged.
    const stop = every === undefined ? undefined : poll(refresh, every)
    if (every === undefined) void refresh()

    return () => {
      live = false
      stop?.()
    }
  }, [load, every])

  return { entries, failed }
}

/**
 * The popup behind either counted badge: the freshest few of what the badge
 * counts, then the rest of them.
 *
 * Nothing in here acts on what it lists. A notice is dismissed where the
 * notice bar is and a destination is allowed on the Network tab, so every line
 * is the same thing — the way to the row it names.
 */
function BadgeLines({
  entries,
  failed,
  count,
  rest,
  all,
  onRest,
}: {
  /** The lines themselves, or nothing while the read is still out. */
  entries: ReactNode[] | undefined
  failed: boolean
  /** How many the badge counts, which is what the rest line counts down from. */
  count: number
  /** What the last line says under a list that does not hold all of them. */
  rest: (more: number) => string
  /** What it says with no list above it to count against: loading, or failed. */
  all: string
  onRest: () => void
}) {
  const more = count - (entries?.length ?? 0)

  return (
    <>
      {failed ? <p className="px-1.5 pb-1 text-dim">The hub could not be reached.</p> : null}
      {entries === undefined && !failed ? (
        // The two lines a settled popup has, in their places.
        <div aria-busy="true" className="grid gap-2 p-1.5">
          <span className="sr-only">Loading…</span>
          <Skeleton className="h-3 w-40" />
          <Skeleton className="h-3 w-28" />
        </div>
      ) : null}
      {entries}
      {entries !== undefined && more <= 0 ? null : (
        <button type="button" className={REST} onClick={onRest}>
          {entries === undefined ? all : rest(more)}
          <span className="ml-auto text-faint">›</span>
        </button>
      )}
    </>
  )
}

/**
 * The topic has something a node wants said about it. The two freshest are on
 * the badge; the dashboard's notice bar has them all.
 */
export function NoticesBadge({
  api,
  view,
  count,
  onChoose,
}: {
  api: HubClient
  view: TopicView
  count: number
  onChoose: (selection: Selection, focusFrom: Element | null) => void
}) {
  const label = count === 1 ? '1 notice' : `${number(count)} notices`
  const [open, setOpen] = useState(false)
  const go = (landing?: string) => {
    setOpen(false)
    onChoose(focused(view, 'dashboard', landing), null)
  }

  return (
    <Popover.Root open={open} onOpenChange={setOpen}>
      <Popover.Trigger aria-label={label} className={`${BADGE} text-waiting-ink`}>
        <WarningIcon />
        {number(count)}
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Positioner sideOffset={4} align="end" className="z-40">
          <Popover.Popup className={POPUP}>
            <HeldInDialog />
            <Popover.Title className="px-1.5 pt-1 pb-0.5 font-medium text-waiting-ink">
              {label}
            </Popover.Title>
            <NoticeLines api={api} view={view} count={count} onGo={go} />
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  )
}

function NoticeLines({
  api,
  view,
  count,
  onGo,
}: {
  api: HubClient
  view: TopicView
  count: number
  onGo: (landing?: string) => void
}) {
  const topicId = view.topic.id
  // The badge counts the topic's notices; the hub's answer
  // carries the node's own as well, and a popup listing one the badge did not
  // count is a popup that disagrees with the number it hangs under.
  const load = useCallback(
    () =>
      api
        .topicNotices(topicId)
        .then((report) => report.notices.filter((notice) => notice.topicId === topicId)),
    [api, topicId],
  )
  const { entries, failed } = useBadgeList(load)
  return (
    <BadgeLines
      entries={entries
        ?.slice(0, BADGE_LINES)
        .map((notice) => (
          <NoticeLine key={notice.id} notice={notice} onGo={() => onGo(notice.id)} />
        ))}
      failed={failed}
      count={count}
      rest={(more) => (more === 1 ? '1 more notice' : `${number(more)} more notices`)}
      all="All notices"
      onRest={() => onGo()}
    />
  )
}

function NoticeLine({ notice, onGo }: { notice: NoticeView; onGo: () => void }) {
  return (
    <button type="button" className={LINE} onClick={onGo}>
      <span className="flex min-w-0 items-baseline gap-2 font-mono text-2xs text-dim">
        <span className="truncate">
          {scopeOf(notice)} · {notice.source}
        </span>
        <span className="ml-auto shrink-0 text-faint">{ago(notice.lastAt)}</span>
      </span>
      <span className="line-clamp-2 wrap-anywhere text-ink">{notice.title}</span>
    </button>
  )
}

/**
 * Where this topic's sandbox has been stopped from reaching. The two freshest
 * are on the badge; the Network tab has them all, and is where one is allowed.
 */
export function DenialsBadge({
  api,
  view,
  count,
  onChoose,
}: {
  api: HubClient
  view: TopicView
  count: number
  onChoose: (selection: Selection, focusFrom: Element | null) => void
}) {
  const label = count === 1 ? '1 denied destination' : `${number(count)} denied destinations`
  const [open, setOpen] = useState(false)
  const silenceRevision = useSilenceRevision(api)
  const go = (landing?: string) => {
    setOpen(false)
    onChoose(focused(view, 'network', landing), null)
  }

  return (
    <Popover.Root open={open} onOpenChange={setOpen}>
      <Popover.Trigger aria-label={label} className={`${BADGE} text-bad`}>
        <DeniedIcon />
        {number(count)}
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Positioner sideOffset={4} align="end" className="z-40">
          <Popover.Popup className={POPUP}>
            <HeldInDialog />
            <Popover.Title className="px-1.5 pt-1 pb-0.5 font-medium text-bad-ink">
              {label}
            </Popover.Title>
            <DenialLines key={silenceRevision} api={api} view={view} count={count} onGo={go} />
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  )
}

const DENIAL_BADGE_REFRESH = 2000

function DenialLines({
  api,
  view,
  count,
  onGo,
}: {
  api: HubClient
  view: TopicView
  count: number
  onGo: (landing?: string) => void
}) {
  const topicId = view.topic.id
  const load = useCallback(
    () =>
      api
        .topicDenials(topicId)
        .then((report) => report.denials.filter((denial) => !isSilenced(denial))),
    [api, topicId],
  )
  const { entries, failed } = useBadgeList(load, DENIAL_BADGE_REFRESH)

  return (
    <BadgeLines
      entries={entries
        ?.slice(0, BADGE_LINES)
        .map((denial) => (
          <DenialLine
            key={denialKey(denial)}
            denial={denial}
            onGo={() => onGo(denialKey(denial))}
          />
        ))}
      failed={failed}
      count={count}
      rest={(more) =>
        more === 1 ? '1 more denied destination' : `${number(more)} more denied destinations`
      }
      all="All denied destinations"
      onRest={() => onGo()}
    />
  )
}

function DenialLine({ denial, onGo }: { denial: TopicDenial; onGo: () => void }) {
  return (
    <button type="button" className={LINE} onClick={onGo}>
      <span className="font-mono text-xs break-all text-ink-2">{deniedDestination(denial)}</span>
      <span className="flex items-baseline gap-2 font-mono text-2xs text-dim">
        {/*
          The badge counts every destination the hub has stored for the topic,
          including the ones a rule now allows — so the popup lists them too,
          and says which they are rather than calling an allowed destination
          blocked. The Network tab files them under their own heading.
        */}
        <span>
          {denial.state === 'rule-active'
            ? 'rule active'
            : `blocked ${denial.count === 1 ? 'once' : `${number(denial.count)} times`}`}
        </span>
        <span className="ml-auto shrink-0 text-faint">{ago(denial.lastSeen)}</span>
      </span>
    </button>
  )
}

/** Selecting this topic, with the tab and the row a popup's line named. */
function focused(view: TopicView, pane: TopicPane, landing: string | undefined): Selection {
  return {
    nodeId: view.nodeId,
    topicId: view.topic.id,
    // A fresh object per click: the topic view tells one landing from the next
    // by identity, and a shared one would land only the first time.
    focus: { pane, landing },
  }
}

/**
 * Everything else a topic can be told, behind one glyph.
 *
 * Rename is the topic itself, which the hub keeps. Delete and archive both
 * reach a machine — delete ends and forgets the work, archive suspends a
 * sandbox — so each asks first when there is something running to lose.
 */
function TopicMenu({
  selected,
  view,
  api,
  operating,
  recovery,
  onRename,
  onAct,
  onRestart,
  onRecreate,
  onChangeImage,
  onDelete,
  onArchive,
}: {
  selected: boolean
  view: TopicView
  api: HubClient
  /**
   * Whether an operation is running on this topic. Then Delete is the only
   * topic command. Renaming, archiving and resetting would interrupt or
   * duplicate the operation.
   */
  operating?: boolean
  /**
   * What a failed environment leaves to be done, when that is what this row
   * is. Renaming and archiving are not offered while the environment needs
   * recovery.
   */
  recovery?: {
    kind: 'try-again' | 'recreate' | undefined
    onTryAgain: () => void
  }
  onRename: () => void
  onAct: (work: Promise<unknown>, after?: () => void) => void
  onRestart: (opener: RefObject<HTMLElement | null>) => void
  onRecreate: (opener: RefObject<HTMLElement | null>) => void
  onChangeImage: (opener: RefObject<HTMLElement | null>) => void
  onDelete: (opener: RefObject<HTMLElement | null>) => void
  onArchive: () => void
}) {
  // The glyph itself, because the menu item that opened the dialog is gone by
  // the time the dialog gives the keyboard back — see `Modal`.
  const glyph = useRef<HTMLButtonElement>(null)

  /**
   * The commands, under named sections.
   *
   * A section label is what makes a boundary say something: where a separator
   * only marked a change, the label names what kind of command is behind it,
   * so an operator scanning the menu knows which part to look in.
   *
   * Delete topic sits at the end of Topic because ending the topic is what it
   * does, rather than in a section of its own that ever held one command.
   */
  type Command = {
    shortcut?: CommandId
    label: string
    icon: ReactNode
    run: () => void
    destructive?: boolean
    disabled?: boolean
    /** The quiet word at the right, saying why a disabled item cannot be used. */
    note?: string
  }
  const deleteTopic: Command = {
    shortcut: 'topic.delete',
    label: 'Delete topic',
    icon: <DeleteIcon />,
    run: () => onDelete(glyph),
    destructive: true,
  }
  const sections: { label: string; commands: Command[] }[] = operating
    ? [{ label: 'Topic', commands: [deleteTopic] }]
    : recovery
      ? [
          {
            label: 'Environment',
            commands:
              recovery.kind === 'try-again'
                ? [{ label: 'Try again', icon: <ResetIcon />, run: recovery.onTryAgain }]
                : recovery.kind === 'recreate'
                  ? [
                      {
                        label: 'Destroy & recreate',
                        shortcut: 'topic.recreate' as const,
                        icon: <ResetIcon />,
                        run: () => onRecreate(glyph),
                        destructive: true,
                      },
                    ]
                  : [],
          },
          { label: 'Topic', commands: [deleteTopic] },
        ].filter((section) => section.commands.length > 0)
      : [
          {
            label: 'Topic',
            commands: [
              {
                shortcut: 'topic.rename' as const,
                label: 'Rename topic',
                icon: <PencilIcon />,
                run: onRename,
              },
              {
                label: topicStopped(view) ? 'Start topic' : 'Stop topic',
                shortcut: 'topic.stop' as const,
                icon: topicStopped(view) ? <StartIcon /> : <StopTopicIcon />,
                run: () =>
                  onAct(
                    api.setTopicView(view.nodeId, view.topic.id, { stopped: !topicStopped(view) }),
                  ),
              },
              {
                label: view.archived ? 'Unarchive topic' : 'Archive topic',
                shortcut: 'topic.archive' as const,
                icon: view.archived ? <UnarchiveIcon /> : <ArchiveIcon />,
                run: onArchive,
              },
              deleteTopic,
            ],
          },
          // Only a reachable node can rebuild a VM — the same rule the row's
          // `+` follows.
          ...(view.nodeAway !== true
            ? [
                {
                  label: 'Sandbox',
                  commands: [
                    // A stopped topic runs again through Start topic and an
                    // archived one through Unarchive; hubd refuses to restart
                    // either.
                    ...(topicRestartable(view)
                      ? [
                          {
                            shortcut: 'topic.restart' as const,
                            label: 'Restart',
                            icon: <ResetIcon />,
                            run: () => onRestart(glyph),
                          },
                        ]
                      : []),
                    {
                      label: 'Change image version…',
                      shortcut: 'topic.changeImage' as const,
                      icon: <ResetIcon />,
                      run: () => onChangeImage(glyph),
                    },
                    {
                      label: 'Destroy & recreate',
                      shortcut: 'topic.recreate' as const,
                      icon: <ResetIcon />,
                      run: () => onRecreate(glyph),
                      destructive: true,
                    },
                  ],
                },
              ]
            : []),
        ].filter((section) => section.commands.length > 0)

  // The selected topic exposes exactly its current menu commands, including recovery-only menus.
  const handler = (id: CommandId) =>
    selected
      ? sections
          .flatMap((section) => section.commands)
          .find((command) => command.shortcut === id && !command.disabled)?.run
      : undefined
  useHotkey('topic.stop', handler('topic.stop'))
  useHotkey('topic.archive', handler('topic.archive'))
  useHotkey('topic.restart', handler('topic.restart'))
  useHotkey('topic.recreate', handler('topic.recreate'))
  useHotkey('topic.changeImage', handler('topic.changeImage'))
  useHotkey('topic.delete', handler('topic.delete'))

  return (
    // Not modal: the press that closes this menu should also reach whatever it
    // landed on, which is how clicking another row's `⋯` swaps one menu for the
    // other in a single click rather than two.
    <Menu.Root modal={false}>
      <Menu.Trigger
        nativeButton
        render={
          <IconButton label="More" tooltip={null} ref={glyph}>
            ⋯
          </IconButton>
        }
      />

      <Surface width="w-52">
        {sections.map(({ label: section, commands }) => (
          <Menu.Group key={section} className={menuGroup}>
            <Menu.GroupLabel className={menuGroupLabel}>{section}</Menu.GroupLabel>
            {commands.map(({ label, icon, run, destructive, disabled, note, shortcut }) => (
              <Menu.Item
                key={label}
                className={`${destructive ? gravely : itemClass} ${disabled ? 'opacity-55' : ''}`}
                disabled={disabled}
                onClick={run}
              >
                {icon}
                {label}
                {shortcut === undefined ? null : <ShortcutHint id={shortcut} />}
                {note === undefined ? null : (
                  <span className="ml-auto font-mono text-2xs text-faint">{note}</span>
                )}
              </Menu.Item>
            ))}
          </Menu.Group>
        ))}
      </Surface>
    </Menu.Root>
  )
}
