import { Menu } from '@base-ui/react/menu'
import { type RefObject, useCallback, useEffect, useRef, useState } from 'react'

import type { HubClient, Probe } from '../api/client.ts'
import type { Hub, IssuedToken, NodeIcon, NodeView, Overview } from '../api/types.ts'
import { canCopy, copyText } from '../ui/copy.ts'
import { number, when } from '../ui/format.ts'
import { IconField } from '../ui/icon-field.tsx'
import { IconButton, Modal } from '../ui/kit.tsx'
import { machineName } from '../ui/machines.ts'
import { gravely, item, Surface, separator } from '../ui/menu.tsx'
import { RenameHere } from '../ui/rename-here.tsx'
import { Scrolled } from '../ui/scroll-area.tsx'
import { NoticeBar, useNotices } from './notice-bar.tsx'
import { NodeStorageReserve } from './storage-settings.tsx'

/**
 * The machines, and the two things an operator ever does to them: add one, and
 * forget one.
 *
 * It is a separate screen rather than a panel on the front page because the
 * front page is about the work, and this is about what the work runs on.
 *
 * Adding one is a dialog over it, rather than the bare input that used to sit
 * along the top of the list, in the way of the fleet on every visit that was not
 * about adding to it. What comes out is a line to paste on a machine that is not
 * this one.
 *
 * Nothing on it folds. The card used to be a line with a disclosure, on the
 * theory that a node is looked at twice — once when it is enrolled, once when it
 * breaks — and that turned out to be wrong: the build, the
 * sandbox disk and what is checked out on the machine are read whenever
 * anything about a machine is in question, and every one of them was a click
 * away. A fleet is a handful of machines, so all of it fits.
 */
export function NodesScreen({
  nodes,
  nodeIcons,
  overview,
  hub,
  api,
  onNodeIcons,
  onChange,
  read,
}: {
  nodes: NodeView[]
  /**
   * Whether the node list has been read. The remembered offset is applied once
   * it has.
   */
  read: boolean
  /** The pictures the operator chose for machines, if any. */
  nodeIcons: NodeIcon[]
  /** What is on each machine, which is the other half of what a node is. */
  overview: Overview
  hub: Hub | undefined
  api: HubClient
  /** The icon was set or cleared, folded into the list the app draws from. */
  onNodeIcons: (icons: NodeIcon[]) => void
  onChange: () => Promise<unknown>
}) {
  const [adding, setAdding] = useState(false)
  const [failure, setFailure] = useState<string>()

  return (
    <Scrolled
      render={<main aria-label="Nodes" />}
      className="flex-1 bg-surface"
      remember={{ key: 'nodes', ready: read }}
    >
      <div className="mx-auto grid max-w-3xl gap-2 px-8 py-8">
        <div className="mb-2 flex justify-end">
          <button
            type="button"
            aria-haspopup="dialog"
            className="btn btn-primary"
            onClick={() => setAdding(true)}
          >
            Add node
          </button>
        </div>

        {failure ? (
          <p role="alert" className="text-xs text-bad-ink">
            {failure}
          </p>
        ) : null}

        {adding ? <AddNode hub={hub} api={api} onClose={() => setAdding(false)} /> : null}

        {nodes.length === 0 ? (
          <p
            className="rounded-xl border border-dashed border-line-2 px-6 py-6 text-center text-xs
            text-dim"
          >
            No nodes yet. Add one, and run the line it gives you on the machine.
          </p>
        ) : (
          <ul className="grid gap-2">
            {nodes.map((node) => (
              <NodeCard
                key={node.id}
                node={node}
                icon={nodeIcons.find((chosen) => chosen.nodeId === node.id)?.icon}
                nodeIcons={nodeIcons}
                noticeCount={overview.nodeNotices[node.id] ?? 0}
                topics={topicsOn(overview, node.id)}
                projects={projectsOn(overview, node.id)}
                api={api}
                onNodeIcons={onNodeIcons}
                onChange={onChange}
                onFailure={setFailure}
              />
            ))}
          </ul>
        )}
      </div>
    </Scrolled>
  )
}

/**
 * One machine, open: whether it is up along the top, and everything it is below
 * that.
 *
 * The header carries the two things that are about the machine as a whole —
 * whether it answers a probe, and the menu of things done *to* it — and the
 * body carries what it is: the facts on the left, what is checked out on it on
 * the right. The node's id is on neither, because it is a hash nobody reads;
 * copying it is a menu item for the one time somebody needs it in a request.
 *
 * Forgetting is in the menu and behind a question, rather than a button in the
 * body. It destroys the machine's credential, so it is a thing you go to,
 * twice, rather than a thing you brush past.
 */
function NodeCard({
  node,
  icon,
  nodeIcons,
  noticeCount,
  topics,
  projects,
  api,
  onNodeIcons,
  onChange,
  onFailure,
}: {
  node: NodeView
  /** The picture the operator gave this machine, if any. */
  icon: string | undefined
  /** Every machine's picture, for the field to fold its change into. */
  nodeIcons: NodeIcon[]
  /** The overview's count of this node's own notices, a trigger only. */
  noticeCount: number
  /** How many topics are on it, in the words `topicsOn` chose. */
  topics: string
  /** What is checked out on it, in the rows `projectsOn` chose. */
  projects: NodeProject[]
  api: HubClient
  onNodeIcons: (icons: NodeIcon[]) => void
  onChange: () => Promise<unknown>
  onFailure: (message: string) => void
}) {
  const [probe, setProbe] = useState<Probe | 'asking'>()
  const [forgetting, setForgetting] = useState(false)
  const [renaming, setRenaming] = useState(false)
  const menu = useRef<HTMLButtonElement>(null)

  // What the hub calls this machine: the operator's name when there is one, and
  // the machine's own hostname otherwise.
  const shown = machineName(node)
  // A name is the operator's, so clearing it is a decision of its own rather
  // than an empty box: one item puts the machine's own name back.
  const rename = (name: string) => {
    setRenaming(false)
    void api
      .renameNode(node.id, name)
      .then(onChange)
      .catch((error: Error) => onFailure(error.message))
  }

  const nodeId = node.id
  const loadNotices = useCallback(() => api.nodeNotices(nodeId), [api, nodeId])
  const noticed = useNotices(loadNotices, noticeCount)

  return (
    <li className="rounded-xl border border-line bg-card">
      <div className="flex flex-wrap items-center gap-3 px-4 py-3">
        <IconField
          subject={shown}
          title="Node icon"
          ariaLabel={`Change the icon for ${shown}`}
          icon={icon}
          accept="image/svg+xml"
          formats="svg"
          save={(chosen) => api.setNodeIcon(node.id, chosen)}
          clear={() => api.clearNodeIcon(node.id)}
          onSaved={(saved) =>
            onNodeIcons(
              saved === undefined
                ? nodeIcons.filter((chosen) => chosen.nodeId !== node.id)
                : [saved, ...nodeIcons.filter((chosen) => chosen.nodeId !== node.id)],
            )
          }
        />
        <span className="dot size-2" data-connected={node.connected} />
        {renaming ? (
          <RenameHere
            was={shown}
            className="text-base"
            onCancel={() => setRenaming(false)}
            onRename={rename}
          />
        ) : (
          // A pointer shortcut, not a control: the machine's name is
          // renameable from the menu beside it, which is the control and is
          // where the keyboard and a screen reader go. A button here would be
          // announced as one and do nothing when activated — double-click is
          // not something the keyboard can send.
          // biome-ignore lint/a11y/noStaticElementInteractions: the menu item beside it is the control this doubles.
          <span
            className="cursor-text font-mono text-base font-medium text-ink"
            onDoubleClick={() => setRenaming(true)}
          >
            {shown}
          </span>
        )}
        <span className={`font-mono text-2xs ${node.connected ? 'text-running' : 'text-bad-ink'}`}>
          {node.connected ? 'online' : `unreachable · last seen ${when(node.lastSeenAt)}`}
        </span>
        {/*
          The connected badge beside it is about a socket. This is about the
          machine: it asks the daemon a question and says what came back, which
          is the difference between "the tunnel is up" and "it is working".
        */}
        <button
          type="button"
          className="btn h-7 px-2.5 font-mono text-2xs lowercase"
          onClick={() => {
            setProbe('asking')
            void api.probeNode(node.id).then(setProbe)
          }}
        >
          probe
        </button>
        <Probed probe={probe} />
        <span className="flex-1" />
        <Menu.Root modal={false}>
          <Menu.Trigger
            render={
              <button
                ref={menu}
                type="button"
                className="btn h-7 px-2.5"
                aria-label={`More actions for ${shown}`}
              />
            }
          >
            ⋯
          </Menu.Trigger>
          <Surface width="w-52">
            <Menu.Item className={item} onClick={() => setRenaming(true)}>
              Rename…
            </Menu.Item>
            {node.displayName === '' ? null : (
              <Menu.Item className={item} onClick={() => rename('')}>
                Use machine name
              </Menu.Item>
            )}
            <Menu.Separator className={separator} />
            {canCopy() ? (
              <>
                <Menu.Item className={item} onClick={() => copy(node.id)}>
                  Copy node id
                </Menu.Item>
                {/* The runtime directory is only a place on a machine that sandboxes. */}
                {node.sandboxLogRoot === '' ? null : (
                  <Menu.Item className={item} onClick={() => copy(node.sandboxLogRoot)}>
                    Copy sandbox log path
                  </Menu.Item>
                )}
                <Menu.Separator className={separator} />
              </>
            ) : null}
            <Menu.Item className={gravely} onClick={() => setForgetting(true)}>
              Forget…
            </Menu.Item>
          </Surface>
        </Menu.Root>
      </div>
      {/*
        The one line that is a problem rather than a fact, and only when there
        is one — up here rather than among the facts, because a machine that
        cannot write where it was told to keep projects looks perfectly healthy
        until somebody starts a topic on it.
      */}
      {node.health?.writable === false ? (
        <p className="px-4 pb-3 font-mono text-2xs text-bad-ink">{node.health.trouble}</p>
      ) : null}
      {/* What the daemon itself wants said — a credential it cannot read. */}
      <NoticeBar
        notices={noticed.notices}
        onDismiss={(notice) =>
          void api.dismissNotice(notice.id).then(noticed.refresh, noticed.refresh)
        }
      />

      <div className="grid gap-6 border-t border-line px-4 py-3.5 sm:grid-cols-2">
        <dl className="grid gap-2 self-start">
          {nodeFacts(node, topics, canCopy()).map((fact) => (
            <div key={fact.name} className="flex items-baseline gap-2.5">
              <dt className="w-[5.25rem] shrink-0 font-mono text-2xs text-faint">{fact.name}</dt>
              <dd
                data-fact={fact.name}
                className={`min-w-0 font-mono text-xs break-all
                  ${fact.wrong ? 'text-bad-ink' : 'text-ink-2'}`}
              >
                {fact.value}
              </dd>
            </div>
          ))}
        </dl>

        <ProjectsHere projects={projects} />
      </div>

      {forgetting ? (
        <ForgetNode
          node={node}
          opener={menu}
          onCancel={() => setForgetting(false)}
          onForget={() =>
            api
              .forgetNode(node.id)
              .then(onChange)
              .catch((error: Error) => onFailure(error.message))
          }
        />
      ) : null}
      <NodeStorageReserve api={api} nodeId={node.id} />
    </li>
  )
}

/** Projects with topics on this machine. */
function ProjectsHere({ projects }: { projects: NodeProject[] }) {
  return (
    <div className="grid gap-2 self-start">
      <h4 className="font-mono text-2xs text-faint">Projects</h4>
      {projects.length === 0 ? (
        <p className="font-mono text-2xs text-dim">nothing on this machine yet</p>
      ) : (
        <table className="w-full font-mono text-2xs">
          <thead>
            <tr className="text-faint">
              <th className="pb-1 text-left font-normal">project</th>
              <th className="pb-1 text-right font-normal">topics</th>
            </tr>
          </thead>
          <tbody>
            {projects.map((project) => (
              <tr key={project.projectId} className="border-t border-line">
                <td className="py-1 break-all text-ink-2">{project.project}</td>
                <td className="py-1 text-right text-ink-2">{project.topics}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  )
}

/**
 * Forgetting, asked rather than done.
 *
 * `insists` because there is nothing behind it: the credential goes, and the
 * machine has to be enrolled again to come back. A press outside is how
 * somebody dismisses a question they had not read, and this is not a question
 * to lose that way.
 */
function ForgetNode({
  node,
  opener,
  onCancel,
  onForget,
}: {
  node: NodeView
  opener: RefObject<HTMLElement | null>
  onCancel: () => void
  onForget: () => Promise<unknown>
}) {
  return (
    <Modal
      title="Forget this node?"
      subtitle={machineName(node)}
      insists
      opener={opener}
      onCancel={onCancel}
      footer={
        <>
          <button type="button" className="btn" onClick={onCancel}>
            Keep it
          </button>
          <button
            type="button"
            className="btn btn-danger"
            onClick={() => {
              onCancel()
              void onForget()
            }}
          >
            Forget
          </button>
        </>
      }
    >
      <p className="text-xs text-dim">
        Forgetting revokes this machine's credential — it enrolls again to come back.
      </p>
    </Modal>
  )
}

/** One project on a machine. */
export interface NodeProject {
  projectId: number
  project: string
  topics: number
}

/** Ad-hoc topics have no project and are counted only by topicsOn. */
export function projectsOn(overview: Overview, nodeId: string): NodeProject[] {
  const counts = new Map<number, NodeProject>()
  for (const view of overview.topics) {
    if (view.nodeId !== nodeId || !view.projectId) continue
    counts.set(view.projectId, {
      projectId: view.projectId,
      project: view.topic.repo,
      topics: (counts.get(view.projectId)?.topics ?? 0) + 1,
    })
  }

  const rows = [...counts.values()]

  return rows.sort((one, other) => one.project.localeCompare(other.project))
}

/**
 * A menu item's copy. A refused clipboard is not worth a message here — the
 * item is only offered where `canCopy` said it could work, and there is nothing
 * for an operator to do about a browser that says no.
 */
function copy(text: string): void {
  void copyText(text).catch(() => undefined)
}

/** A name, what is true of it, and whether that truth is a problem. */
export interface NodeFact {
  name: string
  value: string
  /** The value is a fault rather than a fact. */
  wrong?: boolean
}

/**
 * The facts of one machine, one a row, down the left of its card.
 *
 * Which build, what it can run, where work goes, whether it can fetch — plus
 * the answers the machine gave just now, when it gave any. A node that did not
 * answer has no health, and its rows simply are not there: inventing "0
 * running" about a machine that said nothing would be a claim nobody made.
 *
 * "free" is only a row when there is somewhere for the work to go. A machine
 * whose project directory cannot be written to reports no room at all — and
 * "0B free" would read as a full disk rather than as the truth, which is that
 * there was nothing to measure.
 *
 * "terminal" is the one row that is a setting rather than a report, and it is
 * here because that is where it is read: what shell a machine opens is a fact
 * of the machine like the rest, and the card edits it in place.
 *
 * `copies` is whether the clipboard is available to this page. Where it is not,
 * the two strings the menu would have copied — the node's id and its sandbox
 * log path — become rows of their own, because a machine's card is then the
 * only place either of them exists.
 */
export function nodeFacts(node: NodeView, topics: string, copies = true): NodeFact[] {
  const facts: NodeFact[] = [
    // The id and the runtime directory are menu items on a page that can copy,
    // because neither is read — they are pasted into a request or a shell. On a
    // page that cannot, the menu has no such items and the only way to have
    // them is to show them: a string that can be selected is worth more than a
    // button that would do nothing.
    ...(copies ? [] : [{ name: 'id', value: node.id }]),
    // The machine's own name, once the operator's is what the card is titled.
    // It is the one name that identifies the machine on the network, so a
    // rename never takes it off the screen.
    ...(node.displayName === '' ? [] : [{ name: 'hostname', value: node.name }]),
    { name: 'platform', value: node.platform },
    { name: 'version', value: node.version },
    { name: 'last seen', value: when(node.lastSeenAt) },
    { name: 'topics', value: topics },
    {
      name: 'projects',
      value: node.projectDir === '' ? 'not configured' : `→ ${node.projectDir}`,
      wrong: !writable(node),
    },
    {
      name: 'checkout',
      value: node.canCheckout ? 'gh ✓' : 'gh missing',
      wrong: !node.canCheckout,
    },
    ...(copies || node.sandboxLogRoot === ''
      ? []
      : [{ name: 'sandbox log', value: node.sandboxLogRoot }]),
  ]

  if (node.health !== undefined) {
    if (node.health.freeBytes > 0) {
      facts.push({ name: 'free', value: room(node.health.freeBytes) })
    }
    // The sandbox storage beside the free space — SBX-17. A node with no
    // sandbox runtime has nothing to weigh and gets no rows; a collection
    // failure reads as unknown, never as a zero pretending to be empty.
    const disk = node.health.sandboxDisk
    if (disk.known) {
      if (disk.trouble === '') {
        facts.push({ name: 'snapshots', value: room(disk.snapshotBytes) })
        facts.push({ name: 'volumes', value: room(disk.volumeBytes) })
      } else {
        facts.push({ name: 'sandbox disk', value: `unknown — ${disk.trouble}`, wrong: true })
      }
    }
    // The reason is the fact when the node cannot sandbox, and it is marked
    // wrong: every topic runs in a sandbox, so such a node can host none.
    const sandbox = node.health.sandbox
    facts.push({
      name: 'sandbox',
      value: sandbox.healthy ? 'ready' : sandbox.reason,
      wrong: !sandbox.healthy,
    })
  }

  return facts
}

/**
 * Enrolling a machine: the line that claims it, and nothing else.
 *
 * Opening this is asking for a token. There used to be a confirming press
 * between the two, so that a look at what the dialog does did not spend one —
 * a token has an expiry and a use count — but the press was in the way of
 * every open that meant it, which is nearly all of them. A spent glance costs
 * the hub a row that expires on its own; the press cost the operator on every
 * machine.
 *
 * Closing the dialog discards its plaintext token; reopening issues a fresh
 * one. The hub keeps no plaintext, and the screen retains no token state.
 *
 * This used to ask where that machine keeps its checkouts. The hub has never
 * seen a node's filesystem — it is told the path at enrollment and told it
 * again on every reconnection — so the answer typed here was only ever pasted
 * back out into the command below. The node decides now, and refuses to run
 * until it has been told.
 */
function AddNode({
  hub,
  api,
  onClose,
}: {
  hub: Hub | undefined
  api: HubClient
  onClose: () => void
}) {
  const [issued, setIssued] = useState<IssuedToken>()
  const [failure, setFailure] = useState<string>()

  const issue = () => {
    // The last attempt's complaint, before making another. Left standing it
    // would sit under a token that had just been issued, saying the opposite
    // of what the dialog is showing.
    setFailure(undefined)
    void api
      .issueEnrollmentToken()
      .then(setIssued)
      .catch((error: Error) => setFailure(error.message))
  }

  // Opening the dialog is the request. `api` is the same client for the life
  // of the app, so this runs once per open.
  // biome-ignore lint/correctness/useExhaustiveDependencies: on mount, deliberately
  useEffect(issue, [])

  return (
    <Modal
      title="Add a node"
      onCancel={onClose}
      footer={
        <>
          {/*
            The next machine, or another try after a refusal. It replaces what
            is on screen, which is why it is a deliberate press down here
            rather than anything a dismissal does by accident.
          */}
          {issued || failure ? (
            <button type="button" className="btn" onClick={issue}>
              {failure ? 'Try again' : 'Add another'}
            </button>
          ) : null}
          <button type="button" className="btn btn-primary" onClick={onClose}>
            Done
          </button>
        </>
      }
    >
      {failure ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : issued === undefined ? (
        <p className="text-sm text-faint">issuing a token…</p>
      ) : (
        <>
          <div className="grid gap-2">
            <p className="font-mono text-2xs font-medium tracking-[0.07em] text-dim uppercase">
              Enrollment token
            </p>
            <div className="flex items-start gap-2">
              <code
                className="min-w-0 flex-1 rounded-lg bg-paper px-3 py-2.5 text-xs break-all
                  text-ink select-all"
              >
                {issued.token}
              </code>
              <CopyButton label="Copy token" text={issued.token} />
            </div>
            <p className="font-mono text-2xs text-dim">Expires at {when(issued.expiresAt)}</p>
          </div>
          {/*
            The token on its own is a string nobody knows what to do with. What
            is actually wanted is the line to paste on the machine, so this is
            that line with the token already in it.
          */}
          <Command enrollUrl={hub?.enrollUrl} token={issued.token} />
        </>
      )}
    </Modal>
  )
}

/**
 * Whether the project directory is usable, as far as anyone knows.
 *
 * A node that did not answer has no health, and the question is then the older
 * one the record can answer: was it ever told where projects go. Saying "not
 * writable" about a machine that simply did not reply would be inventing a
 * fault.
 */
function writable(node: NodeView): boolean {
  return node.health?.writable ?? node.projectDir !== ''
}

/**
 * Bytes, in the largest unit that leaves a number worth reading, with the
 * explicit binary suffix SBX-17 asks for — 0 is honestly '0B'.
 */
export function room(bytes: number): string {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let size = bytes
  let unit = 0
  while (size >= 1024 && unit < units.length - 1) {
    size /= 1024
    unit++
  }

  return `${number(size, size < 10 && unit > 0 ? 1 : 0)}${units[unit]}`
}

/**
 * How many topics are on a node, in the words the row uses.
 *
 * Counted from the overview rather than asked for, because the overview has
 * already asked every node this question — and a node the hub cannot reach
 * contributes nothing to it, which is the honest answer rather than a stale
 * one.
 */
export function topicsOn(overview: Overview, nodeId: string): string {
  const here = overview.topics.filter((view) => view.nodeId === nodeId)
  const archived = here.filter((view) => view.archived).length

  if (here.length === 0) return 'no topics'

  // Archived ones are counted and then said separately, because this screen is
  // about the machine rather than about the list. Everything here is on that
  // disk and goes with it when the node is forgotten, so leaving the archived
  // ones out would understate what forgetting costs — but a bare total would
  // also disagree with the header, which counts what is in the way. Both
  // numbers, and which is which.
  const total = `${number(here.length)} topic${here.length === 1 ? '' : 's'}`

  return archived === 0 ? total : `${total} · ${number(archived)} archived`
}

/**
 * What the machine said, and how long it took to say it. Nothing until it has
 * been asked: a node nobody probed has no answer, which is not the same as a
 * node that gave none.
 */
function Probed({ probe }: { probe: Probe | 'asking' | undefined }) {
  if (probe === undefined) return null
  if (probe === 'asking') return <p className="font-mono text-2xs text-dim">asking…</p>

  return (
    <p className={`font-mono text-2xs ${probe.ok ? 'text-running' : 'text-bad-ink'}`}>
      {probe.ok ? `answered in ${probe.ms}ms` : `no answer: ${probe.detail}`}
    </p>
  )
}

/**
 * The line that consumes the token, on the machine being enrolled.
 *
 * `enroll` rather than a start command. The line this used to print bound the
 * node's API port on its way up, so on a machine that already had a daemon on it
 * — every re-enrollment, and every machine whose daemon is running but broken —
 * it died with `address already in use` before enrolling anything. This binds
 * nothing, keeps the identity of a machine that already has one, and restarts
 * the daemon itself.
 *
 * The address in it is the hub's own, as its operator configured it — not the
 * one this browser happens to have reached it on. Those are routinely different
 * and only one of them is dialable from another machine: a hub behind a proxy
 * sees the proxy's address, and a hub on localhost sees an address that means
 * something else on every other computer.
 *
 * A hub that was never told says nothing, because a command that will not work
 * is worse than no command: it would be pasted, and the failure would look like
 * the node's.
 */
function Command({ enrollUrl, token }: { enrollUrl: string | undefined; token: string }) {
  if (!enrollUrl) {
    return (
      <p className="font-mono text-2xs text-bad-ink">
        this hub has not been told its own public address, so there is no line to paste — start it
        with --public-url and the command appears here
      </p>
    )
  }

  const line = `distributed-node enroll --hub ${enrollUrl} --enroll-token ${token}`

  return (
    <div className="flex items-start gap-2">
      <code
        className="min-w-0 flex-1 rounded-lg bg-paper px-3 py-2.5 text-xs break-all text-ink
          select-all"
      >
        {line}
      </code>
      <CopyButton label="Copy command" text={line} />
    </div>
  )
}

/**
 * A copy the size of an icon, beside the thing it copies.
 *
 * Copying is offered rather than assumed — `ui/copy.ts` says why. Selecting the
 * text works everywhere, so `select-all` on the code beside this is the floor
 * and copying is the bonus.
 */
function CopyButton({ label, text }: { label: string; text: string }) {
  const [copied, setCopied] = useState(false)

  // "Copied" goes away on its own, and the timer that does it belongs to an
  // effect: this component is unmounted the moment the dialog closes, which is
  // well within the two seconds.
  useEffect(() => {
    if (!copied) return

    const timer = setTimeout(() => setCopied(false), 2000)

    return () => clearTimeout(timer)
  }, [copied])

  if (!canCopy()) return null

  return (
    <IconButton
      label={copied ? 'Copied' : label}
      className="mt-2"
      onClick={() => {
        void copyText(text)
          .then(() => setCopied(true))
          // A refused clipboard is not worth a message: the text is on the
          // screen and can be selected.
          .catch(() => undefined)
      }}
    >
      {copied ? '✓' : '⧉'}
    </IconButton>
  )
}
