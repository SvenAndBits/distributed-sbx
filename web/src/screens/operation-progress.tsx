import { type RefObject, useEffect, useRef, useState } from 'react'

import { type HubClient, lifecycleFromConflict } from '../api/client.ts'
import type { OperationKind, OperationOutputEvent, TopicLifecycle } from '../api/protocol.ts'
import { Modal } from '../ui/kit.tsx'
import { poll } from '../ui/poll.ts'
import { Scrolled } from '../ui/scroll-area.tsx'

/**
 * One lifecycle operation, on screen: what was asked for, which step it is on,
 * what that step is writing, and — once it has settled — how it ended and the
 * one thing the operator may do next.
 *
 * Every lifecycle action shows this one view, in the middle of the screen,
 * and nothing about it depends on who started the operation. The record
 * decides everything: the operation's kind picks the steps, its status picks
 * what is offered, and the one recovery the transition table allows is worked
 * out from the record rather than told by the caller — so a failed preparation
 * looks the same on the screen that started it and on the one that found it a
 * day later.
 */

/**
 * The coarse steps a preparation moves through before its environment is
 * ready, in order — the wire's own words for its coarse phases. `coarseOf`
 * below is a deliberate second copy of the daemon's folding (`coarsePhase`,
 * `daemon/node/sandbox.go`): the durable record carries the fine phase, so
 * this side folds for itself. A fine phase neither side knows folds to running
 * setup on both.
 *
 * The strings are held to the daemon's by the `operation-phases` golden, which
 * `protocol.CoarsePhases` writes and this file's test reads: a rename on one
 * side alone fails there rather than silently drawing every operation's last
 * step from the first frame.
 */
export const PREP_STEPS = [
  'preparing the image',
  'creating the VM',
  'cloning',
  'running setup',
] as const

/**
 * The coarse steps a restart moves through. A restart fills nothing in — the
 * disk already holds the clone and the setup — so it walks its own steps, and
 * the VM's stop, snapshot and boot are the fine detail beneath the last of
 * them (`softResetSandbox`, `daemon/node/sandbox.go`).
 *
 * Held to the daemon's strings by the same golden as `PREP_STEPS`. The node's
 * own side is pinned by `TestARestartReportsItsPhasesAndWritesThem`, which
 * asserts the exact six it reports.
 */
export const RESTART_STEPS = [
  'updating the checkout',
  'reading the configuration',
  'restarting the VM',
] as const

export const STORAGE_OPERATIONS = {
  suspend: 'Suspend and reclaim',
  activate: 'Cleanup cancellation',
  'delete-docker-data': 'Delete Docker data',
  'force-stop': 'Force stop',
} as const

/**
 * What calls a filing off, in the words the storage card used to carry them
 * in. The suspend a stop or an archive starts is the one operation an operator
 * can still stop — nothing else here can be cancelled — and it is stopped by
 * undoing the filing that asked for it.
 */
export function cancelCleanupLabel(archived: boolean): string {
  return archived ? 'Unarchive and cancel cleanup' : 'Start and cancel cleanup'
}

export function storageOperation(kind: OperationKind | undefined): string | undefined {
  return kind !== undefined && kind in STORAGE_OPERATIONS
    ? STORAGE_OPERATIONS[kind as keyof typeof STORAGE_OPERATIONS]
    : undefined
}

/** The step list an operation of this kind walks. */
export function stepsFor(kind: OperationKind | undefined): readonly string[] {
  const storage = storageOperation(kind)
  if (storage) return [storage]

  return kind === 'restart' ? RESTART_STEPS : PREP_STEPS
}

/** How much of the live tail the view keeps — the node's own bound. */
export const OUTPUT_TAIL_CAP = 4096

/**
 * Assembles the view's output tail from the stream's typed events, with the
 * node's own discipline: a line appends, a replace upserts the one transient
 * line (a progress bar redrawing itself), a reset clears for the redraw that
 * follows. Exported for its test; the hook below is the thin part.
 */
export function outputAssembler(cap = OUTPUT_TAIL_CAP) {
  let lines: string[] = []
  let transient: string | undefined

  return {
    apply(event: OperationOutputEvent): string {
      if (event.kind === 'reset') {
        lines = []
        transient = undefined
      } else if (event.kind === 'replace') {
        transient = event.line ?? ''
      } else if (event.kind === 'line') {
        transient = undefined
        lines.push(event.line ?? '')
      }
      let tail = [...lines, ...(transient === undefined ? [] : [transient])].join('\n')
      while (tail.length > cap && lines.length > 0) {
        lines.shift()
        tail = [...lines, ...(transient === undefined ? [] : [transient])].join('\n')
      }
      // One line longer than the whole cap keeps its end — the informative
      // half of a long error — rather than vanishing.
      if (tail.length > cap) tail = tail.slice(-cap)

      return tail
    },
  }
}

/**
 * The live output tail of one operation, as a string the view renders. An
 * absent operation is an empty tail; the watch follows the stream's own
 * discipline — replay, live lines, resume across cuts — and closes when the
 * operation, the ids, or the component go away. A stream that cannot serve —
 * the node away, the output already replaced or expired — says so as the
 * pane's last line, because an empty pane and an unreachable one are
 * different answers (SBX-07.5's away-node clause).
 */
export function useOperationOutput(
  api: Pick<HubClient, 'operationOutput'>,
  topicId: string | undefined,
  operationId: string | undefined,
): string {
  const [view, setView] = useState({ topicId, operationId, tail: '', aside: '' })
  useEffect(() => {
    setView({ topicId, operationId, tail: '', aside: '' })
    if (topicId === undefined || operationId === undefined) return

    let closed = false
    const assembler = outputAssembler()
    const aside = (message: string) => {
      // A caller may change operations while a transport callback is queued.
      if (!closed) setView((current) => ({ ...current, aside: message }))
    }
    const watch = api.operationOutput(topicId, operationId, {
      onEvent: (event) => {
        // Only this subscription's operation may write the pane.
        if (closed) return
        // Live data supersedes any away note: the stream is back.
        setView({ topicId, operationId, tail: assembler.apply(event), aside: '' })
      },
      onPending: () => aside(''),
      onUnavailable: aside,
      onGone: aside,
      // The stream completed; nothing is unavailable any more.
      onEnded: () => aside(''),
    })

    return () => {
      closed = true
      watch.close()
    }
  }, [api, topicId, operationId])

  // A new caller identity renders before effect cleanup: never paint the
  // previous attempt's output or availability note in that frame.
  if (view.topicId !== topicId || view.operationId !== operationId) return ''
  const { tail, aside } = view
  if (aside === '') return tail
  return tail === '' ? `[${aside}]` : `${tail}\n[${aside}]`
}

/**
 * What the view knows about one operation from the hub's durable record —
 * read rather than asked of the node: the coarse step, the fine phase beneath
 * it, the failure — and the operation whose output stream carries the tail.
 * The output itself is not here; it is live, and the watch above is where it
 * comes from.
 */
export interface PreparationView {
  topicId: string
  status: 'preparing' | 'ready' | 'failed' | 'archived'
  phase: string
  detail: string
  output: string
  failure: string
  operationId?: string
  revision?: number
  /** The operation's kind, which decides the step list. */
  kind?: OperationKind
}

/**
 * Folds the durable fine phase into the view's steps, the way the node's own
 * coarsePhase folds — with two divergences of this side's own: an empty phase
 * (a record between operations) reads as the first step, and the image work
 * the node reports only as fine detail — a pull or a build — folds onto the
 * image step.
 */
export function coarseOf(fine: string, kind?: OperationKind): string {
  const storage = storageOperation(kind)
  if (storage) return storage
  // Named through the step lists rather than retyped, so a rename that the
  // golden catches in the lists cannot leave the fold pointing at a step
  // nothing reports any more.
  const [preparingImage, creatingVM, cloning, runningSetup] = PREP_STEPS
  const [updatingCheckout, , restartingVM] = RESTART_STEPS

  if (kind === 'restart') {
    if (fine === '') return updatingCheckout
    if ((RESTART_STEPS as readonly string[]).includes(fine)) return fine

    return restartingVM
  }
  if (fine === '' || fine === 'building the image' || fine.startsWith('pulling ')) {
    return preparingImage
  }
  if (fine === 'checking the image') return creatingVM
  // The SSH bootstrap runs after the boot and before the clone.
  if (fine === 'configuring SSH access and signing') return cloning
  if ((PREP_STEPS as readonly string[]).includes(fine)) return fine

  return runningSetup
}

/**
 * The view of one durable lifecycle snapshot. Stopped reads as
 * archived — the VM is a snapshot and nothing is preparing it — and the
 * failure is the operation's own when it has one, the reconciled evidence
 * otherwise.
 *
 * The operation outranks the state, because a failed operation is not always a
 * failed environment: a restart that dies before the stop keeps a `ready`
 * topic, and one that dies after the snapshot keeps a `stopped` one (SBX-18.9).
 * The screen reporting that operation has to say it failed and why — the state
 * is what the toolbar's actions read, and it stays what it is.
 */
export function preparationOf(lifecycle: TopicLifecycle): PreparationView {
  // A failed operation keeps the phase it died at — the node's failure
  // report carries it, pinned by the node's failed-preparation test — so a
  // failed view shows the step preparation actually stopped on.
  const fine = lifecycle.operation?.phase ?? ''
  const kind = lifecycle.operation?.kind
  const phase = coarseOf(fine, kind)
  const failed = lifecycle.operation?.status === 'failed'
  // An operation the hub has not settled is a preparation whatever the state
  // says. A reset moves the state to `preparing` and this would agree with it
  // anyway; a storage operation does not — a suspend runs against a `ready`
  // topic — and without this its step would be drawn as one already walked.
  const moving =
    lifecycle.operation?.status === 'accepted' || lifecycle.operation?.status === 'running'

  return {
    topicId: lifecycle.topicId,
    status: failed
      ? 'failed'
      : moving
        ? 'preparing'
        : lifecycle.state === 'stopped'
          ? 'archived'
          : lifecycle.state,
    phase,
    detail: fine === phase ? '' : fine,
    output: '',
    failure: lifecycle.operation?.failure?.message ?? lifecycle.failure?.message ?? '',
    operationId: lifecycle.operation?.id,
    revision: lifecycle.revision,
    kind,
  }
}

/**
 * The one thing the transition table allows from where an operation settled.
 *
 * A failed preparation or recreate is tried again with a hard reset, and that
 * is offered as plainly as it is: the VM it destroys never became anybody's —
 * a preparation that failed handed nothing over, and a recreate had already
 * thrown the old disk away before it began. A failed restart is the other
 * case: the VM it was restarting survived it, work and all, so the hard reset
 * that recovers it destroys something, and is offered as Destroy & recreate
 * behind the same question the dashboard asks. Anything else has nothing to
 * offer: a stopped topic is started again by the Start its `⋯` and its
 * dashboard already carry.
 */
export function recoveryFor(
  preparation: Pick<PreparationView, 'status' | 'kind'>,
): 'try-again' | 'recreate' | undefined {
  // Storage lifecycle recovery belongs to its card; a generic hard reset
  // would destroy a retained root merely because suspension failed.
  if (storageOperation(preparation.kind) || preparation.kind === 'rearm-relay') return undefined
  if (preparation.status !== 'failed') return undefined

  return preparation.kind === 'restart' ? 'recreate' : 'try-again'
}

/**
 * Whether a topic's environment is what the screen is about rather than the
 * work in it — the one rule the hub screen and the sidebar both read, so that
 * a row and the pane beside it can never disagree about *whether* an operation
 * is on. What they draw from there is their own: the pane draws the step list
 * the operation reported, the row always draws the whole of it (`stepsFor`).
 *
 * `running` is an operation the hub has accepted and not settled: every
 * selection inside the topic is that operation while its environment is being
 * made. `failed` is the environment itself: the topic's own selection is the
 * failure.
 *
 * A failed operation on a ready or stopped environment is neither: the
 * environment is usable, and its status card carries the cause.
 */
export function operationShown(
  lifecycle: { state: string; operation?: { status: string; kind?: OperationKind } } | undefined,
): 'running' | 'failed' | undefined {
  const status = lifecycle?.operation?.status
  // Proxy maintenance leaves the environment and its active terminals usable.
  if (lifecycle?.operation?.kind === 'rearm-relay' && lifecycle.state !== 'failed') return undefined
  if (status === 'accepted' || status === 'running') return 'running'
  if (lifecycle?.state === 'failed') return 'failed'

  return undefined
}

/** The topic an operation view is about, as the caller already knows it. */
export interface OperationTopic {
  id: string
  name: string
  /** The `owner/name` of the project, empty for an ad-hoc topic. */
  repo: string
  nodeName: string
}

/** Where a topic runs, in the words the view puts under its name. */
export function locationOf(topic: Pick<OperationTopic, 'repo' | 'nodeName'>) {
  const where = `Sandbox on ${topic.nodeName}`

  return topic.repo === '' ? where : `${where} · ${topic.repo}`
}

/** How long between reads of the record while an operation is on screen. */
const PROGRESS_POLL_MS = 700

/**
 * SBX-18's words for what a hard reset costs, and SBX-07's for a restart —
 * asked once, in the question, and never repeated on the progress screen.
 */
export const RESTART_CONSEQUENCE =
  'Terminals, their processes and screens end. The guest disk, work, dependencies and Docker disks are retained while the Sandbox restarts with current configuration.'
export const RECREATE_CONSEQUENCE =
  'The guest VM, snapshots, root disk, work, dependencies, the conversation history of Claude Code and OpenCode on the guest disk, and Docker working data are destroyed, then the Sandbox is rebuilt from image, clone, and setup. Docker volumes are retained.'

/**
 * The rebuild sentence, naming the image the rebuild moves to when it moves
 * one. A recreate that keeps the version says nothing about it: the version is
 * on the dashboard, and the operator did not come here to change it.
 */
export function recreateConsequence(imageTag?: { to: string }): string {
  return imageTag === undefined
    ? RECREATE_CONSEQUENCE
    : RECREATE_CONSEQUENCE.replace('from image', `from image ${imageTag.to}`)
}

/**
 * The line under a lifecycle question's title: the record the answer is about,
 * and the version move when the answer carries one.
 */
export function lifecycleSubtitle(
  name: string,
  snapshot: Pick<TopicLifecycle, 'state' | 'revision'> | undefined,
  imageTag?: { from: string; to: string },
): string {
  if (snapshot === undefined) return name

  const record = `${name} · ${snapshot.state} · revision ${snapshot.revision}`

  return imageTag === undefined ? record : `${record} · image ${imageTag.from} → ${imageTag.to}`
}

/**
 * The question before a restart or a rebuild: what it costs, and one button.
 *
 * The one place that prose lives. The progress view that follows explains
 * nothing, because by then the operator has answered. The record is read
 * first so the reset can name the revision it expects, and a stale answer —
 * somebody else moved the topic meanwhile — comes back as the current record
 * rather than as a second attempt.
 */
export function LifecycleQuestion({
  api,
  kind,
  topic,
  imageTag,
  opener,
  onBack,
  onCancel,
  onAccepted,
}: {
  api: Pick<HubClient, 'topicLifecycle' | 'resetTopic'>
  kind: 'restart' | 'recreate'
  topic: Pick<OperationTopic, 'id' | 'name'>
  /**
   * The version move this rebuild carries out, for the rebuild that is one:
   * the reset sends `to`, and the question says which version it is leaving.
   */
  imageTag?: { from: string; to: string }
  opener?: RefObject<HTMLElement | null>
  /** Back to where the move was chosen, for a question that was asked in two steps. */
  onBack?: () => void
  onCancel: () => void
  /** The hub accepted the operation; it is running now. */
  onAccepted: () => void
}) {
  const [snapshot, setSnapshot] = useState<TopicLifecycle>()
  const [failure, setFailure] = useState<string>()
  const [acting, setActing] = useState(false)

  useEffect(() => {
    let stale = false
    api
      .topicLifecycle(topic.id)
      .then((lifecycle) => {
        if (stale) return
        if (lifecycle === undefined) setFailure('that topic has no lifecycle record')
        else setSnapshot(lifecycle)
      })
      .catch((error: Error) => {
        if (!stale) setFailure(error.message)
      })

    return () => {
      stale = true
    }
  }, [api, topic.id])

  const reset = async () => {
    if (snapshot === undefined) return

    setActing(true)
    setFailure(undefined)
    try {
      await api.resetTopic(
        topic.id,
        kind === 'restart' ? 'soft' : 'hard',
        snapshot.revision,
        imageTag?.to,
      )
      onAccepted()
    } catch (error) {
      const current = lifecycleFromConflict(error)
      if (current !== undefined) setSnapshot(current)
      setFailure(error instanceof Error ? error.message : 'that did not work')
    } finally {
      setActing(false)
    }
  }

  const restart = kind === 'restart'

  return (
    <Modal
      title={restart ? 'Restart Sandbox?' : 'Destroy & recreate Sandbox?'}
      // The record the answer is about, as read: a stale answer comes back
      // with the current one, and this line is where it lands.
      subtitle={lifecycleSubtitle(topic.name, snapshot, imageTag)}
      insists
      opener={opener}
      onCancel={onCancel}
      footer={
        <>
          {failure === undefined ? (
            snapshot === undefined ? (
              <span className="mr-auto min-w-0 font-mono text-2xs text-dim">
                reading the record…
              </span>
            ) : null
          ) : (
            <span role="alert" className="mr-auto min-w-0 font-mono text-2xs text-bad-ink">
              {failure}
            </span>
          )}
          {onBack === undefined ? null : (
            <button type="button" className="btn" onClick={onBack}>
              Back
            </button>
          )}
          <button type="button" className="btn" onClick={onCancel}>
            Keep it
          </button>
          <button
            type="button"
            className={restart ? 'btn btn-primary' : 'btn btn-danger'}
            disabled={acting || snapshot === undefined}
            onClick={() => void reset()}
          >
            {restart ? 'Restart' : 'Destroy & recreate'}
          </button>
        </>
      }
    >
      <p className="text-xs text-dim">
        {restart ? RESTART_CONSEQUENCE : recreateConsequence(imageTag)}
      </p>
    </Modal>
  )
}

/**
 * One operation, in the middle of the screen.
 *
 * It reads the hub's durable record on a clock while the operation is moving,
 * draws the step list from it, streams the operation's output under the
 * running step, and settles into whatever the record settled into. The node is
 * never asked: preparation is Hub-durable, so a reload, a second client and
 * this screen all read one record.
 *
 * Nothing seals and nothing can be cancelled, because there is nothing to
 * leave: the operator picks another topic and the work carries on. A settled
 * failure stops reading — the record is not going to move again until somebody
 * here asks it to — and the recovery the transition table allows is worked out
 * from the record rather than told by the caller, so a failed preparation looks
 * the same on the screen that started it and on the one that found it a day
 * later.
 */
export function OperationView({
  api,
  topic,
  expected,
  operation,
  onChanged,
  onDelete,
  cleanup,
}: {
  api: Pick<HubClient, 'topicLifecycle' | 'operationOutput' | 'resetTopic'>
  topic: OperationTopic
  /**
   * What the caller already read off the overview, for the frame before the
   * first lifecycle read answers: the steps are drawn for the operation that
   * is actually running rather than for another action and then redrawn.
   */
  expected?: OperationKind
  /**
   * Which operation the overview says this topic is on. A settled view has
   * stopped reading its record, so this is the only thing that can tell it
   * somebody started another one — from this topic's own row, or from another
   * client entirely.
   */
  operation?: string
  /**
   * The fleet moved because of something done here: a reset accepted, a
   * restore started. For the screen keeping its list current.
   */
  onChanged: () => void
  /**
   * The topic's own delete question, which a failure is one way out of.
   * Absent while nothing on this screen can act on the fleet, and then the
   * button says so by not pressing.
   */
  onDelete: ((opener: RefObject<HTMLElement | null>) => void) | undefined
  /**
   * The way out of a cleanup, for the topic that is being filed away: the
   * same Start or Unarchive its row and its dashboard make, handed over
   * rather than made again here. Absent while nothing can act on the fleet.
   */
  cleanup?: {
    archived: boolean
    cancel: (opener: RefObject<HTMLElement | null>) => void
  }
}) {
  const [snapshot, setSnapshot] = useState<TopicLifecycle>()
  // The accepted action while waiting for its first lifecycle read.
  const [expectedKind, setExpectedKind] = useState(expected)
  // The one dynamic line: a request that could not be made or read.
  const [failure, setFailure] = useState<string>()
  const [acting, setActing] = useState(false)
  // Whether the recreate a failed restart offers is being asked about. The
  // question opens over this screen rather than instead of it: unmounting the
  // button that opened it leaves the modal with nowhere to hand the keyboard
  // back to when it is dismissed.
  const [asking, setAsking] = useState(false)
  const rebuildButton = useRef<HTMLButtonElement>(null)
  // Whether the record has settled and is therefore not worth reading again.
  // A failed operation stays failed until somebody here asks for another one,
  // and a clock on a record nobody is moving is a request every 700ms for an
  // answer that was given once.
  const [settled, setSettled] = useState(false)
  // Bumped whenever the operator starts a new run from here. A read issued
  // before that lands after it, and would put the operation it replaced back
  // on the screen.
  const epoch = useRef(0)
  // Whether the cleanup has been called off since the last read of the
  // record. The write is the sidebar's and this screen never hears how it
  // went, so the button is quiet for one read rather than until something
  // says otherwise — long enough to answer a press, too short to stick.
  const [calledOff, setCalledOff] = useState(false)
  const deleteButton = useRef<HTMLButtonElement>(null)
  const cleanupButton = useRef<HTMLButtonElement>(null)

  const preparation = snapshot === undefined ? undefined : preparationOf(snapshot)
  const output = useOperationOutput(api, topic.id, snapshot?.operation?.id)

  // The overview has moved on to an operation this screen has not read. That
  // is somebody else's doing — a Try again from the row's menu, a second
  // client — because a run started here resets this itself. Only while
  // settled: a view that is still reading finds out on its own clock, and
  // comparing there would fight it.
  if (settled && operation !== undefined && operation !== snapshot?.operation?.id) {
    // The same drop a run started here makes: a read in flight for the
    // operation that has been replaced must not paint over the new one.
    epoch.current += 1
    setExpectedKind(expected)
    setSnapshot(undefined)
    setSettled(false)
  }

  useEffect(() => {
    if (settled) return

    return poll(() => {
      const at = epoch.current

      return api
        .topicLifecycle(topic.id)
        .then((lifecycle) => {
          if (at !== epoch.current) return
          // The hub answered that it has no record — a topic another client
          // deleted, or one that was never reconciled. Said rather than
          // waited on: no further read is going to say anything else.
          if (lifecycle === undefined) {
            setFailure('that topic has no lifecycle record')
            setSettled(true)
            return
          }
          const status = lifecycle.operation?.status
          if (status !== 'accepted' && status !== 'running') setSettled(true)
          setSnapshot(lifecycle)
          setCalledOff(false)
          // A read that answered clears whatever the last one could not: one
          // blip must not leave a red line under a healthy screen.
          setFailure(undefined)
        })
        .catch((error: Error) => {
          if (at === epoch.current) setFailure(error.message)
        })
    }, PROGRESS_POLL_MS)
  }, [api, topic.id, settled])

  /**
   * A fresh run in place, on the same screen: what this holds is the settled
   * operation's record, and it is not what is happening now. The epoch drops
   * any read still in flight for it, and the clock starts again.
   */
  const restart = (kind: OperationKind) => {
    epoch.current += 1
    setExpectedKind(kind)
    setSnapshot(undefined)
    setSettled(false)
    onChanged()
  }

  const recover = async () => {
    if (snapshot === undefined) return

    setActing(true)
    setFailure(undefined)
    try {
      await api.resetTopic(topic.id, 'hard', snapshot.revision)
      restart('recreate')
    } catch (error) {
      // A stale revision comes back as the current record, which is the
      // answer the next read would have given: shown, not waited for.
      const current = lifecycleFromConflict(error)
      if (current !== undefined) setSnapshot(current)
      setFailure(error instanceof Error ? error.message : 'that did not work')
    } finally {
      setActing(false)
    }
  }

  // Nothing is offered while the hub says the operation is still moving: a
  // record can settle between two reads, and a button drawn from a snapshot
  // that has since been replaced is a request about the previous run.
  const moving = snapshot !== undefined && operationShown(snapshot) === 'running'
  const recovery = preparation === undefined || moving ? undefined : recoveryFor(preparation)
  // An accepted or running suspend can still be called off, which is the one
  // thing any operation on this screen can be. It is the filing being undone,
  // not the operation being cancelled: the node is told to stop reclaiming
  // because nobody wants the topic put away any more.
  const callOff =
    moving && snapshot?.operation?.kind === 'suspend' && cleanup !== undefined ? cleanup : undefined

  const kind = preparation?.kind ?? expectedKind
  const steps = stepsFor(kind)

  return (
    <>
      {asking ? (
        <LifecycleQuestion
          api={api}
          kind="recreate"
          topic={topic}
          opener={rebuildButton}
          onCancel={() => setAsking(false)}
          onAccepted={() => {
            setAsking(false)
            restart('recreate')
          }}
        />
      ) : null}
      <section
        aria-label={`${topic.name} operation`}
        className="mx-auto grid w-full max-w-[44rem] content-start gap-5 overflow-y-auto px-6 py-7"
      >
        <header className="flex items-start gap-3 border-b border-line pb-4">
          <div className="min-w-0">
            <h2 className="m-0 text-base font-medium text-ink">{topic.name}</h2>
            <p className="pt-0.5 font-mono text-2xs text-faint">{locationOf(topic)}</p>
          </div>
        </header>

        <OperationSteps
          preparation={preparation === undefined ? undefined : { ...preparation, output }}
          steps={steps}
          label={`${topic.name} progress`}
        />

        {failure === undefined && recovery === undefined && callOff === undefined ? null : (
          <div className="flex flex-wrap items-center gap-2 border-t border-line pt-4">
            {failure === undefined ? null : (
              <span role="alert" className="min-w-0 font-mono text-2xs text-bad-ink">
                {failure}
              </span>
            )}
            {callOff === undefined ? null : (
              <button
                ref={cleanupButton}
                type="button"
                className="btn"
                disabled={calledOff}
                onClick={() => {
                  setCalledOff(true)
                  callOff.cancel(cleanupButton)
                }}
              >
                {cancelCleanupLabel(callOff.archived)}
              </button>
            )}
            {recovery === 'try-again' ? (
              <button
                type="button"
                className="btn btn-primary"
                disabled={acting}
                onClick={() => void recover()}
              >
                Try again
              </button>
            ) : recovery === 'recreate' ? (
              <button
                ref={rebuildButton}
                type="button"
                className="btn btn-danger"
                disabled={acting}
                onClick={() => setAsking(true)}
              >
                Destroy &amp; recreate
              </button>
            ) : null}
            {/*
            The other way out of a failed environment, and the only one the
            recovery above cannot be: a topic whose preparation will never
            work is a topic to be rid of.
          */}
            {preparation?.status === 'failed' ? (
              <button
                ref={deleteButton}
                type="button"
                className="btn ml-auto"
                disabled={onDelete === undefined}
                onClick={() => onDelete?.(deleteButton)}
              >
                Delete topic
              </button>
            ) : null}
          </div>
        )}
      </section>
    </>
  )
}

/**
 * The step list with the current step marked, the fine phase and the live
 * tail beneath the running step, and the cause beneath the failed one — once,
 * where it happened, and nowhere else.
 *
 * The tail is the operation's stream, assembled to 4 KiB: it accumulates
 * across the whole operation rather than restarting per phase, so this renders
 * what it is given and keeps the end of it in view, which is the end anybody
 * is reading.
 */
export function OperationSteps({
  preparation,
  steps,
  label,
}: {
  /** Undefined before the first read: every step pending, nothing said. */
  preparation: PreparationView | undefined
  steps: readonly string[]
  label: string
}) {
  // A finished operation has walked every step. Without this the last one
  // keeps the running glyph after the work is over, which reads as a screen
  // that stopped updating rather than as a success. A failure stops where it
  // stopped, and its step says so rather than going on spinning. Archived
  // counts: a failed operation reads as failed whatever the state
  // (preparationOf), so a stopped topic on this screen is one whose operation
  // ended well and whose VM was put away afterwards.
  const finished = preparation?.status === 'ready' || preparation?.status === 'archived'
  const failed = preparation?.status === 'failed'
  const active = preparation === undefined ? -1 : steps.indexOf(preparation.phase)
  // A failure that names no step — a record with no phase on it — is still a
  // failure the operator has to be told about, once, after the list.
  const tail = useRef<HTMLDivElement>(null)
  const output = preparation?.output ?? ''
  useEffect(() => {
    const pre = tail.current
    // A caller's active step owns the pane. Moving to another step remounts
    // it, so follow the tail even when that phase change adds no output.
    if (pre && active >= 0 && output.length > 0) pre.scrollTop = pre.scrollHeight
  }, [output, active])

  return (
    <section
      aria-label={label}
      data-prep-status={preparation?.status ?? 'reading'}
      className="flex flex-col gap-2"
    >
      <ol className="flex flex-col">
        {steps.map((step, index) => {
          const state = finished
            ? 'done'
            : active >= 0 && index < active
              ? 'done'
              : active >= 0 && index === active
                ? failed
                  ? 'failed'
                  : 'running'
                : 'pending'
          const here = state === 'running' || state === 'failed'
          const last = index === steps.length - 1
          // The cause is the node's headline and, after a newline, the
          // machine's own words — a build's tail, a command's stderr. The two
          // are set apart: the headline reads as a sentence, the words as
          // what they are.
          const [headline, ...words] = (preparation?.failure ?? '').split('\n')

          return (
            <li
              key={step}
              data-step-state={state}
              className={`relative grid grid-cols-[1rem_minmax(0,1fr)] items-start gap-3 ${
                last ? '' : 'pb-3.5'
              }`}
            >
              {/*
                The rail: one line from this node down to the next. It starts
                just under the 16px node, runs 2px into the next row so it
                meets that node's ring, and sits on the centre of the 1rem
                column the nodes are drawn in.
              */}
              {last ? null : (
                <span
                  aria-hidden
                  className="absolute top-4.5 -bottom-0.5 left-[7.5px] w-px bg-line-2"
                />
              )}
              <StepNode state={state} />
              <div className="min-w-0">
                <div className="flex items-baseline gap-2 font-mono text-sm leading-4">
                  <span className={state === 'pending' ? 'text-faint' : 'text-ink'}>{step}</span>
                  {state === 'failed' ? (
                    <span className="text-2xs tracking-[0.07em] text-bad uppercase">failed</span>
                  ) : null}
                </div>
                {here && preparation?.detail ? (
                  <p className="mt-0.5 truncate font-mono text-2xs text-dim">
                    {preparation.detail}
                  </p>
                ) : null}
                {/*
                  An alert, because that is what it is: something that went
                  wrong, after an action, that the operator has to be told
                  about — and a screen reader should announce rather than
                  leave to be discovered.
                */}
                {state === 'failed' && preparation?.failure ? (
                  <div
                    role="alert"
                    className="mt-2 rounded-md border border-bad/25 bg-bad-wash px-2.5 py-2 text-xs
                      leading-snug text-ink-2"
                  >
                    <p className="m-0">{headline}</p>
                    {words.length > 0 ? (
                      <pre className="m-0 mt-1 font-mono text-2xs whitespace-pre-wrap break-all text-bad-ink">
                        {words.join('\n')}
                      </pre>
                    ) : null}
                  </div>
                ) : null}
                {here && output ? (
                  <Scrolled
                    viewportRef={tail}
                    // Thirteen whole 1rem text rows plus fixed padding and
                    // border. The frame and its inset stay put while the text
                    // follows the tail.
                    className="mt-2 max-h-[14.125rem] overflow-hidden rounded-md border
                      border-line bg-paper px-2.5 py-2"
                    content="font-mono text-2xs leading-4 text-ink-3"
                  >
                    <pre className="m-0 whitespace-pre-wrap break-all">{output}</pre>
                  </Scrolled>
                ) : null}
              </div>
            </li>
          )
        })}
      </ol>
      {failed && active < 0 && preparation?.failure ? (
        <p role="alert" className="text-xs text-bad-ink">
          {preparation.failure}
        </p>
      ) : null}
    </section>
  )
}

/**
 * One node on the rail: the step's state as a mark, and nothing the list's
 * text does not already say — the `data-step-state` on the row is what a test
 * and a screen reader read, so the node is hidden from both.
 */
function StepNode({ state }: { state: 'done' | 'failed' | 'running' | 'pending' }) {
  return (
    <svg aria-hidden="true" viewBox="0 0 16 16" className="size-4 shrink-0">
      {state === 'done' ? (
        <>
          <circle cx="8" cy="8" r="7" className="fill-accent stroke-accent" strokeWidth="1.6" />
          <path
            d="M4.8 8.2l2.2 2.2 4.2-4.6"
            fill="none"
            className="stroke-on-accent"
            strokeWidth="1.6"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </>
      ) : state === 'failed' ? (
        <>
          <circle cx="8" cy="8" r="7" className="fill-bad-wash stroke-bad" strokeWidth="1.6" />
          <path d="M5.5 5.5l5 5M10.5 5.5l-5 5" className="stroke-bad" strokeWidth="1.6" />
        </>
      ) : state === 'running' ? (
        <>
          <circle cx="8" cy="8" r="7" fill="none" className="stroke-accent" strokeWidth="1.6" />
          <circle cx="8" cy="8" r="2.5" className="fill-accent motion-safe:animate-pulse" />
        </>
      ) : (
        <circle cx="8" cy="8" r="7" fill="none" className="stroke-idle" strokeWidth="1.6" />
      )}
    </svg>
  )
}
