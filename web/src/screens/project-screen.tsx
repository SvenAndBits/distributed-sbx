import { useCallback, useEffect, useRef, useState } from 'react'

import type { HubClient } from '../api/client.ts'
import type { SandboxCapability } from '../api/protocol.ts'
import type {
  NodeView,
  Overview,
  ProjectCredentialStatus,
  ProjectDenial,
  ProjectDenials,
  ProjectIcon,
  ProjectMove,
  Repository,
  SandboxProbe,
} from '../api/types.ts'
import { ago, when } from '../ui/format.ts'
import { GithubIcon } from '../ui/icons.tsx'
import { Input } from '../ui/kit.tsx'
import { KnownGroups } from '../ui/known-domains.tsx'
import { machineName } from '../ui/machines.ts'
import { isSilenced, SilenceAction, SilencedDestinations } from '../ui/network-silence.tsx'
import { poll } from '../ui/poll.ts'
import { moveOf, underHubNames } from '../ui/project-moves.ts'
import { EXPIRING_DAYS } from '../ui/projects.ts'
import { Scrolled } from '../ui/scroll-area.tsx'
import { Tooltip } from '../ui/tooltip.tsx'
import { ProjectConfiguration } from './project-config.tsx'
import { ProjectDockerCache } from './project-docker-cache.tsx'
import { ProjectMoveNotices } from './project-moves.tsx'
import { SilenceManagement } from './project-silence.tsx'
import { ProjectIconField } from './projects-screen.tsx'
import { deniedDestination, deniedRule } from './topic-dashboard.tsx'

/**
 * One project, in full.
 *
 * The Projects screen is a grid of cards, and a card can carry a picture, a
 * name and a line about the state of things. Everything else a project has — whether a
 * sandboxed topic could start on each machine, the token that lets it clone,
 * what the firewall has been
 * refusing, the work already under way — used to live behind two dialogs on a
 * list row, which meant nothing about a project could be read beside anything
 * else about it. It is one page now, the same move the topic dashboard is.
 *
 * Docker cache reports, denials and silence rules follow the hub's current state on a poll.
 * The other sections ask on demand: a token and a
 * checkout all change because somebody changed them, and the two that this page
 * changes are re-asked by the writes that change them. The readiness probe is
 * re-asked when the set of connected nodes changes — a row about a machine that
 * has since gone is a row about nothing. The fleet and the topics are the hub
 * screen's own polled state, handed down as props, and do follow the clock.
 */

const PENDING_REFRESH = 2000

/** How a verdict reads: the word, and whether it is good news, bad or neither. */
export interface Verdict {
  word: string
  tone: 'good' | 'bad' | 'plain'
}

/**
 * Whether a sandboxed topic of this project could start on one node, right now.
 *
 * Two answers make it: the probe, which is about this project on this machine,
 * and the node's own health, which is about the machine. They fail in a fixed
 * order — a machine with no sandbox at all has nothing to say about a checkout
 * it never looked at — and the order is the whole of this function.
 *
 * `probe` undefined is a node the hub is not talking to: not asked, which is
 * neither a yes nor a no.
 */
export function sandboxVerdict(
  probe: SandboxProbe | undefined,
  health: SandboxCapability | undefined,
): Verdict {
  if (probe === undefined) return { word: 'not asked', tone: 'plain' }
  if ('failure' in probe) return { word: probe.failure.error, tone: 'bad' }

  // No sandbox manager wired on this node. The node's own capability report
  // says why, and that sentence is the whole value of this row: "this build has
  // no sandbox support" is something to fix — install the sandbox-capable
  // package — and an unsupported platform is not. Collapsing both to
  // "unsupported" would hide the actionable one behind the hopeless one, so the
  // reason is used whenever there is one and the bare word only when there is
  // not.
  //
  // Health rather than the probe's own `reason`: the probe only fills that in
  // for an *eligible* project, and this page probes with `clone: false`, where
  // eligibility is unknown for every project nobody has checked out. Health is
  // the answer that is always there, and it is about the machine, which is what
  // this branch is about.
  if (!probe.capable) {
    return health !== undefined && health.reason !== ''
      ? { word: health.reason, tone: 'plain' }
      : { word: 'unsupported', tone: 'plain' }
  }

  if (probe.dir === '') return { word: 'unknown until checked out', tone: 'plain' }
  if (!probe.eligible) return { word: 'not configured', tone: 'plain' }
  // The reason, or the fact on its own when the node gave none: an unhealthy
  // machine with a blank cell would read as a healthy one.
  if (health?.healthy === false) {
    return { word: health.reason === '' ? 'the sandbox is unhealthy' : health.reason, tone: 'bad' }
  }

  return { word: 'ready', tone: 'good' }
}

/** Where the checkout is, for the same node and the same probe. */
export function checkoutOf(probe: SandboxProbe | undefined): string {
  if (probe === undefined) return 'not asked'
  if ('failure' in probe) return '—'

  return probe.dir === '' ? 'not checked out' : probe.dir
}

/** What the stored token can be spent on, in the order a sandbox needs them. */
export function tokenCan(status: ProjectCredentialStatus | undefined): string {
  if (status === undefined || !status.present) return '—'
  const can = [
    status.read ? 'read' : undefined,
    status.write ? 'write' : undefined,
    status.pr ? 'open pull requests' : undefined,
  ].filter((one) => one !== undefined)

  return can.length === 0 ? 'nothing' : can.join(', ')
}

/**
 * When the token stops working, and whether that is close enough to be a
 * problem. GitHub not saying is not a problem: a classic token with no expiry
 * never stops.
 */
export function tokenExpiry(
  status: ProjectCredentialStatus | undefined,
  provider: 'github' | 'gitlab' = 'github',
): {
  word: string
  wrong: boolean
} {
  if (status === undefined || !status.present) return { word: '—', wrong: false }
  if (status.expiry === '')
    return { word: provider === 'gitlab' ? 'unknown' : 'never', wrong: false }

  const days = (Date.parse(status.expiry) - Date.now()) / 86_400_000

  return { word: when(status.expiry), wrong: days < EXPIRING_DAYS }
}

/** The one word the pill carries: what the stored token is worth right now. */
export function tokenValidity(
  status: ProjectCredentialStatus | undefined,
): 'valid' | 'invalid' | 'expiring' | 'none' | undefined {
  if (status === undefined) return undefined
  if (!status.present) return 'none'
  if (!status.valid) return 'invalid'

  return tokenExpiry(status).wrong ? 'expiring' : 'valid'
}

export function ProjectScreen({
  repo,
  repositories,
  icons,
  api,
  onIcons,
  nodes,
  overview,
  onBack,
  onTopic,
  moves,
  moving,
  onMove,
  onRetry,
  onConfiguration,
}: {
  repo: string
  repositories: Repository[] | undefined
  icons: ProjectIcon[]
  api: HubClient
  onIcons: (icons: ProjectIcon[]) => void
  /**
   * Every node, connected or not: the readiness table has a row for each.
   * Undefined until the hub has listed them.
   */
  nodes: NodeView[] | undefined
  /** Every topic on every node, for the ones that belong to this project. */
  overview: Overview
  onBack: () => void
  onTopic: (nodeId: string, topicId: string) => void
  /** Repositories GitHub moved that the hub found, and how far each move got. */
  moves: ProjectMove[]
  /** The moves this screen asked for and has not heard back about. */
  moving: string[]
  onMove: (from: string) => void
  /** Asks GitHub again about a refused move. */
  onRetry: (from: string) => void
  onConfiguration: () => void
}) {
  const repository =
    repositories === undefined
      ? undefined
      : underHubNames(repositories, moves).find((one) => String(one.projectId) === repo)
  const move = moveOf(moves, repo)
  return (
    <Scrolled
      render={<main />}
      className="flex-1 bg-surface"
      // The page is drawn once the hub has said whether an account is linked,
      // and, when one is, once its repositories are read.
      remember={{
        key: `project.${repo}`,
        ready: repositories !== undefined,
      }}
    >
      <div className="mx-auto grid min-w-0 max-w-3xl gap-4 px-8 py-8 [overflow-wrap:anywhere]">
        <ProjectMoveNotices
          projects={repositories}
          moves={move === undefined ? [] : [move]}
          nodes={nodes ?? []}
          moving={moving}
          onMove={onMove}
          onRetry={onRetry}
        />
        <Header
          repo={repo}
          repository={repository}
          icons={icons}
          api={api}
          onIcons={onIcons}
          onBack={onBack}
        />

        <div className="min-w-0 divide-y divide-line rounded-xl border border-line bg-card shadow-sm">
          <Readiness repo={repo} nodes={nodes} api={api} />
          <ProjectDockerCache
            key={repo}
            repo={repo}
            projectName={repository?.namespace ?? repo}
            nodes={nodes ?? []}
            api={api}
          />
          <Token repo={repo} api={api} repository={repository} />
          <ProjectConfiguration onEdit={onConfiguration} disabled={moving.includes(repo)} />
          <Denials repo={repo} api={api} />
          <SilenceManagement key={repo} repo={repo} api={api} />
          <Topics repo={repo} overview={overview} onTopic={onTopic} />
        </div>
      </div>
    </Scrolled>
  )
}

/** A titled section of the one card. */
function Section({
  title,
  aside,
  busy,
  children,
}: {
  title: string
  /** Something that belongs on the title line rather than under it — a pill. */
  aside?: React.ReactNode
  /** Whether content that changes the section's height is still loading. */
  busy?: boolean
  children?: React.ReactNode
}) {
  return (
    <section aria-label={title} aria-busy={busy} className="grid gap-2 p-4">
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        <h3 className="text-sm font-medium">{title}</h3>
        <span className="flex-1" />
        {aside}
      </div>
      {children}
    </section>
  )
}

/** The colour a verdict wears, which is the only place tone is spent. */
function toneClass(tone: Verdict['tone']): string {
  return tone === 'good' ? 'text-running' : tone === 'bad' ? 'text-bad-ink' : 'text-dim'
}

function Header({
  repo,
  repository,
  icons,
  api,
  onIcons,
  onBack,
}: {
  repo: string
  repository: Repository | undefined
  icons: ProjectIcon[]
  api: HubClient
  onIcons: (icons: ProjectIcon[]) => void
  onBack: () => void
}) {
  return (
    <div className="flex items-start gap-3">
      <button type="button" className="btn shrink-0" onClick={onBack}>
        ← Projects
      </button>
      <ProjectIconField
        repo={repo}
        namespace={repository?.namespace}
        icon={icons.find((chosen) => String(chosen.projectId) === repo)?.icon}
        icons={icons}
        api={api}
        onIcons={onIcons}
      />
      <div className="grid min-w-0 flex-1 gap-1">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="min-w-0 truncate font-mono text-base font-medium">
            {repository?.namespace ?? repo}
          </h2>
          {repository === undefined || repository.webUrl === '' ? null : (
            <span className="rounded border border-line px-1.5 py-0.5 font-mono text-2xs text-dim">
              {repository.private ? 'private' : 'public'}
            </span>
          )}
        </div>
        {repository?.description ? (
          <p className="text-xs text-ink-3 text-pretty">{repository.description}</p>
        ) : null}
        <p className="flex flex-wrap items-center gap-2 font-mono text-2xs text-faint">
          {repository === undefined || repository.webUrl === '' ? null : (
            <a
              href={repository.webUrl}
              target="_blank"
              rel="noreferrer"
              className="inline-flex items-center gap-1 text-link hover:text-accent-deep"
            >
              {repository.provider === 'github' ? <GithubIcon /> : null}
              {repository.namespace}
            </a>
          )}
          {repository?.activityAt ? (
            <span>· last activity {ago(repository.activityAt)}</span>
          ) : null}
        </p>
      </div>
    </div>
  )
}

/**
 * Whether a sandboxed topic could start here, per machine.
 *
 * One probe per connected node, asked with `clone: false`: this is a page being
 * read, and a page that cloned a repository onto every machine in the fleet
 * because somebody looked at it would be an astonishing thing for a link to do.
 * The cost is that a project nobody has checked out yet cannot be judged, which
 * the verdict says in those words rather than guessing.
 */
export function Readiness({
  repo,
  nodes,
  api,
}: {
  repo: string
  /** Undefined until the hub has listed its nodes. */
  nodes: NodeView[] | undefined
  api: HubClient
}) {
  // Answers are kept with the connected set they were asked of, so a render
  // after that set changes shows nothing from the previous round.
  const [answered, setAnswered] = useState<{
    connected: string
    probes: Record<string, SandboxProbe>
  }>()

  const connected = (nodes ?? [])
    .filter((node) => node.connected)
    .map((node) => node.id)
    .join(' ')
  const probes = answered?.connected === connected ? answered.probes : undefined

  useEffect(() => {
    // The round is abandoned when the connected set changes under it: a probe
    // asked of a fleet that has since lost a node would paint that node's
    // verdict onto the table the newer round is filling. A machine that has
    // just joined says it is being asked rather than wearing the previous
    // round's silence about it.
    let live = true
    if (connected === '') return
    const ids = connected.split(' ')

    void Promise.all(
      ids.map((id) =>
        api
          .probeSandbox(id, repo, false)
          .then((probe) => [id, probe] as const)
          // A node that would not answer at all is one this page cannot judge,
          // and its row says so rather than reporting the transport's message
          // as a verdict about the project.
          .catch(
            (error: Error) => [id, { failure: { stage: 'probe', error: error.message } }] as const,
          ),
      ),
    ).then((answers) => {
      if (live) setAnswered({ connected, probes: Object.fromEntries(answers) })
    })

    return () => {
      live = false
    }
  }, [api, repo, connected])

  // The node list and then every connected node's answer each change the
  // table in one render, and the verdicts can wrap and move every section
  // below it.
  if (nodes === undefined) return <Section title="Readiness" busy={true} />
  return (
    <Section title="Readiness" busy={connected !== '' && probes === undefined}>
      {nodes.length === 0 ? (
        <p className="font-mono text-2xs text-faint">No node is enrolled.</p>
      ) : (
        <table className="w-full border-collapse text-left">
          <thead>
            <tr className="font-mono text-2xs font-normal text-faint">
              <th className="pb-1.5 pr-2 font-normal">node</th>
              <th className="pb-1.5 pr-2 font-normal">checkout</th>
              <th className="pb-1.5 font-normal">sandbox</th>
            </tr>
          </thead>
          <tbody>
            {nodes.map((node) => {
              // The round is one request per node and lands all at once, so a
              // connected node with no answer yet is being asked — which is not
              // the same as the "not asked" a disconnected node gets, and must
              // not read as one.
              const asking = node.connected && probes === undefined
              const probe = node.connected ? probes?.[node.id] : undefined
              const verdict: Verdict = asking
                ? { word: 'asking the node…', tone: 'plain' }
                : sandboxVerdict(probe, node.health?.sandbox)
              return (
                <tr key={node.id} className="border-t border-line align-top font-mono text-2xs">
                  <td className="py-1.5 pr-2">
                    <span className="flex items-center gap-2 text-ink-2">
                      <span className="dot" data-connected={node.connected} />
                      {machineName(node)}
                    </span>
                  </td>
                  <td className="py-1.5 pr-2 break-all text-ink-2">
                    {asking ? '…' : checkoutOf(probe)}
                  </td>
                  <td className={`py-1.5 ${toneClass(verdict.tone)}`}>{verdict.word}</td>
                </tr>
              )
            })}
          </tbody>
        </table>
      )}
    </Section>
  )
}

/**
 * The per-repository token: what validating it found, and the two things that
 * can be done to it.
 *
 * Inline, not behind a dialog. What the operator is deciding — whether this
 * token is still worth what a sandboxed topic needs from it — is a comparison
 * between what it can do and what the project's topics are doing, and a modal
 * over that is a modal over the answer. The value is still never shown back:
 * what is here is the last four, who it authenticates as, what it can do, when
 * it stops and whether GitHub took it.
 */
function Token({
  repo,
  api,
  repository,
}: {
  repo: string
  api: HubClient
  repository: Repository | undefined
}) {
  const [status, setStatus] = useState<ProjectCredentialStatus>()
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState<string>()

  const refresh = useCallback(
    () =>
      api
        .projectCredential(repo)
        .then((answer) => {
          setStatus(answer)
          setFailure(undefined)
        })
        .catch((error: Error) => setFailure(error.message)),
    [api, repo],
  )

  useEffect(() => {
    void refresh()
  }, [refresh])

  const validity = tokenValidity(status)
  const expiry = tokenExpiry(status, repository?.provider)
  const present = status?.present === true

  return (
    <Section
      title={repository?.provider === 'gitlab' ? 'GitLab token' : 'GitHub token'}
      aside={
        validity === undefined ? null : (
          <span
            className={`rounded border px-1.5 py-0.5 font-mono text-2xs ${
              validity === 'valid'
                ? 'border-accent-edge text-running'
                : validity === 'expiring'
                  ? 'border-waiting text-waiting-ink'
                  : validity === 'invalid'
                    ? 'border-bad-fill bg-bad-wash text-bad-ink'
                    : 'border-line text-dim'
            }`}
          >
            {validity}
          </span>
        )
      }
    >
      {status === undefined ? (
        // Nothing said while a failure is on screen: a read that failed is not
        // a read still going, and saying both is saying neither.
        failure ? null : (
          <p className="font-mono text-2xs text-faint">asking the hub…</p>
        )
      ) : (
        <dl className="grid gap-x-6 gap-y-1 font-mono text-2xs sm:grid-cols-2">
          <Fact label="token">
            {present
              ? `${status.kind === '' ? '' : `${status.kind} · `}${status.login} · ····${status.last4}`
              : 'none stored'}
          </Fact>
          <Fact label="can">{tokenCan(status)}</Fact>
          <Fact label="expires" wrong={expiry.wrong}>
            {expiry.word}
          </Fact>
          <Fact label="validated">{present ? when(status.updatedAt) : '—'}</Fact>
        </dl>
      )}

      {failure ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}

      <div className="flex flex-wrap items-end gap-2">
        <Input
          className="min-w-48 flex-1"
          value={token}
          onChange={(event) => setToken(event.target.value)}
          type="password"
          placeholder={repository?.provider === 'gitlab' ? 'glpat-…' : 'github_pat_… or ghp_…'}
          aria-label="Personal access token"
        />
        <button
          type="button"
          className="btn btn-primary"
          disabled={token.trim() === '' || busy}
          onClick={() => {
            setBusy(true)
            setFailure(undefined)
            void api
              .setProjectCredential(repo, token.trim())
              .then(() => {
                setToken('')

                return refresh()
              })
              .catch((error: Error) => setFailure(error.message))
              .finally(() => setBusy(false))
          }}
        >
          Save token
        </button>
        {present ? (
          <button
            type="button"
            className="btn btn-danger"
            disabled={busy}
            onClick={() => {
              setBusy(true)
              setFailure(undefined)
              void api
                .clearProjectCredential(repo)
                .then(refresh)
                .catch((error: Error) => setFailure(error.message))
                .finally(() => setBusy(false))
            }}
          >
            Remove
          </button>
        ) : null}
      </div>
    </Section>
  )
}

/** One label and its value, on the same line, in the token section's grid. */
function Fact({
  label,
  wrong,
  children,
}: {
  label: string
  wrong?: boolean
  children: React.ReactNode
}) {
  return (
    <div className="flex gap-3">
      <dt className="w-20 shrink-0 text-faint">{label}</dt>
      <dd className={`m-0 min-w-0 break-all ${wrong ? 'text-bad-ink' : 'text-ink-2'}`}>
        {children}
      </dd>
    </div>
  )
}

/**
 * One row's identity, which is the tuple the hub sums by rather than the
 * destination it prints: two rows can render the same `host:port` and differ in
 * direction, protocol or peer.
 */
export function denialKey(denial: ProjectDenial): string {
  return [
    denial.direction,
    denial.protocol,
    denial.peerKind,
    denial.peer,
    denial.port,
    denial.hostname,
  ].join(':')
}

/**
 * What this project's sandboxes have been refused, summed over every topic.
 *
 * The sum is the hub's. Allow writes the project's hub configuration.
 */
export function Denials({ repo, api }: { repo: string; api: HubClient }) {
  const [denials, setDenials] = useState<ProjectDenials>()
  const readGeneration = useRef(0)
  // A write failure survives the subsequent read of denials.
  const [trouble, setTrouble] = useState<string>()
  const [refused, setRefused] = useState<string>()
  const [busy, setBusy] = useState('')

  const refresh = useCallback(() => {
    const request = ++readGeneration.current
    return api
      .projectDenials(repo)
      .then((answer) => {
        // A mutation's newer read supersedes any poll that started before it.
        if (request !== readGeneration.current) return
        setDenials(answer)
        setTrouble(undefined)
      })
      .catch((error: Error) => {
        if (request === readGeneration.current) setTrouble(error.message)
      })
  }, [api, repo])

  useEffect(() => {
    const stop = poll(refresh, PENDING_REFRESH)
    const unsubscribe = api.onNetworkSilenceChanged(() => {
      void refresh()
    })
    return () => {
      readGeneration.current++
      stop()
      unsubscribe()
    }
  }, [api, refresh])

  const allow = (rule: string, denial: ProjectDenial) => {
    if (busy !== '') return
    setBusy(denialKey(denial))
    setRefused(undefined)
    void api
      .appendProjectAllow(repo, [rule])
      .then(refresh)
      .catch((error: Error) => setRefused(error.message))
      .finally(() => setBusy(''))
  }

  return (
    <Section title="Denied destinations">
      {/*
        Both, and the write first: what the operator just did is what they are
        waiting to read, and a re-read that failed behind it must not take its
        place — that sequence is exactly what a failing fleet produces.
      */}
      {refused ? (
        <p role="alert" className="text-xs text-bad-ink">
          {refused}
        </p>
      ) : null}
      {trouble ? (
        <p role="alert" className="text-xs text-bad-ink">
          {trouble}
        </p>
      ) : null}

      {denials === undefined ? (
        trouble ? null : (
          <p className="font-mono text-2xs text-faint">asking the hub…</p>
        )
      ) : denials.destinations.length === 0 ? (
        <p className="font-mono text-2xs text-faint">nothing denied</p>
      ) : (
        <table className="w-full border-collapse text-left">
          <thead>
            <tr className="font-mono text-2xs text-faint">
              <th className="pb-1.5 pr-2 font-normal">destination</th>
              <th className="pb-1.5 pr-2 font-normal">packets</th>
              <th className="pb-1.5 pr-2 font-normal">topics</th>
              <th className="pb-1.5 pr-2 font-normal">last seen</th>
              <th className="pb-1.5 font-normal" />
            </tr>
          </thead>
          <tbody>
            {denials.destinations
              .filter((denial) => !isSilenced(denial))
              .map((denial) => {
                const rule = denial.allow ?? ''
                const key = denialKey(denial)

                return (
                  <tr
                    key={`attention:${key}`}
                    className="border-t border-line align-top font-mono text-2xs"
                  >
                    <td className="py-1.5 pr-2 text-ink-2">
                      <span className="flex flex-wrap items-center gap-x-1.5 gap-y-1">
                        <span className="break-all">
                          {deniedDestination(denial)}
                          {deniedRule(denial) === '' ? null : (
                            <span className="text-faint"> · {deniedRule(denial)}</span>
                          )}
                        </span>
                        <KnownGroups groups={denial.known} rule={denial.allow} />
                      </span>
                    </td>
                    <td className="py-1.5 pr-2 text-ink-2">{denial.packets}</td>
                    <td className="py-1.5 pr-2 text-faint">{denial.topics}</td>
                    <td className="py-1.5 pr-2 text-faint">{ago(denial.lastSeen)}</td>
                    <td className="py-1.5 text-right">
                      <span className="inline-flex flex-wrap justify-end gap-2">
                        {rule === '' ? (
                          // No rule to write. The hub says why when it can; when it
                          // does not, an em dash is the honest amount to claim.
                          <span className="text-dim">{denial.reason ?? '—'}</span>
                        ) : (
                          // A known domain's rule can be a whole domain, said on focus.
                          <Tooltip content={rule}>
                            <button
                              type="button"
                              className="btn"
                              // Named by the rule and the row: two rows can carry the
                              // same rule, and a known domain's rule can be a whole domain.
                              aria-label={`Allow ${rule} for ${deniedDestination(denial)} (${denial.direction} ${denial.protocol} to ${denial.peer})`}
                              // Every row while one is working, because the handler
                              // takes one at a time; the working row says which.
                              disabled={busy !== ''}
                              onClick={() => allow(rule, denial)}
                            >
                              {busy === key ? 'Allowing…' : 'Allow'}
                            </button>
                          </Tooltip>
                        )}
                        {denial.silenceRule ? (
                          <SilenceAction api={api} rule={denial.silenceRule} />
                        ) : null}
                      </span>
                    </td>
                  </tr>
                )
              })}
          </tbody>
        </table>
      )}
      <SilencedDestinations api={api} denials={denials?.destinations ?? []} />
    </Section>
  )
}

/** This project's work, and the way back to it. */
function Topics({
  repo,
  overview,
  onTopic,
}: {
  repo: string
  overview: Overview
  onTopic: (nodeId: string, topicId: string) => void
}) {
  // Archived topics are out, the way the sidebar leaves them out of its list:
  // the operator put them away, and a row saying `idle` under "this project's
  // work" would be work nobody is doing.
  const mine = overview.topics.filter((view) => String(view.projectId) === repo && !view.archived)

  return (
    <Section title="Topics">
      {mine.length === 0 ? null : (
        <table className="w-full border-collapse text-left">
          <tbody>
            {mine.map((view) => (
              <tr
                key={`${view.nodeId}:${view.topic.id}`}
                className="border-t border-line align-top font-mono text-2xs first:border-0"
              >
                <td className="py-1.5 pr-2">
                  <button
                    type="button"
                    className="cursor-pointer border-0 bg-transparent p-0 text-left font-mono
                      text-2xs text-link hover:text-accent-deep"
                    onClick={() => onTopic(view.nodeId, view.topic.id)}
                  >
                    {view.topic.name}
                  </button>
                </td>
                <td className="py-1.5 pr-2 text-faint">{view.nodeName}</td>
                <td className="py-1.5 text-dim">
                  {view.stopped ? 'stopped' : (view.lifecycle?.state ?? '—')}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </Section>
  )
}
