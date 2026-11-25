import { useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import type { FleetDecision, FleetRequest, NodeView, TopicView } from '../api/types.ts'
import { ApprovalReview } from '../ui/approval-review.tsx'
import { clock, when } from '../ui/format.ts'
import { machineName } from '../ui/machines.ts'
import { FleetLoading, fleetAddress } from './fleet.tsx'
import { usePendingReviews } from './pending-reviews.ts'

type Names = { nodes: NodeView[]; topics: TopicView[] }
type ConnectionsProps = { api: HubClient; topicId?: string; compact?: boolean } & Names
type RequestList = {
  requests: FleetRequest[] | undefined
  failure: string
  refresh: () => Promise<void>
}

async function readFleetRequests(api: HubClient) {
  return (await api.fleetRequests()).requests
}

export function useFleetRequests(api: HubClient): RequestList {
  const { items: requests, ...status } = usePendingReviews(
    api,
    readFleetRequests,
    'Could not load Fleet connections',
  )
  return { requests, ...status }
}

/** The inventory screen and topic dashboard each own their poll. */
export function PolledFleetConnections(props: Omit<ConnectionsProps, 'compact'>) {
  const list = useFleetRequests(props.api)
  return <FleetConnections {...props} {...list} />
}

/** Review state belongs to the panel; the pending list belongs to its caller. */
export function FleetConnections(props: ConnectionsProps & RequestList) {
  const scope = useMemo(() => ({ api: props.api, key: crypto.randomUUID() }), [props.api])
  return <Connections key={`${scope.key}/${props.topicId ?? ''}`} {...props} api={scope.api} />
}

function Connections({
  api,
  topicId,
  nodes,
  topics,
  compact = false,
  requests,
  failure,
  refresh,
}: ConnectionsProps & RequestList) {
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [deciding, setDeciding] = useState<Set<string>>(new Set())
  const [reviewing, setReviewing] = useState<FleetRequest>()
  const pending = useRef(new Set<string>())
  const current = useRef(requests)
  const live = useRef(false)
  useLayoutEffect(() => {
    live.current = true
    return () => {
      live.current = false
    }
  }, [])
  useLayoutEffect(() => {
    // Async decisions validate against the latest committed list, not their opening snapshot.
    current.current = requests
    setErrors((previous) => {
      const entries = Object.entries(previous)
      const kept = entries.filter(([id]) => requests?.some((request) => request.requestId === id))
      return kept.length === entries.length ? previous : Object.fromEntries(kept)
    })
  }, [requests])
  const visible = requests?.filter(
    (request) => topicId === undefined || request.topicId === topicId,
  )
  const decide = async (requestId: string, decision: FleetDecision) => {
    // Caller validation: a request has one in-flight decision, and detached controls cannot submit.
    if (
      !live.current ||
      pending.current.has(requestId) ||
      failure ||
      !visible?.some((request) => request.requestId === requestId)
    )
      return
    pending.current.add(requestId)
    setDeciding(new Set(pending.current))
    try {
      await api.decideFleetRequest(requestId, decision)
      // A 204 accepts the decision, not an SSH connection. Only hubd's next reading removes rows.
      await refresh()
      if (live.current)
        setReviewing((current) => (current?.requestId === requestId ? undefined : current))
    } catch (error) {
      // Expiry or withdrawal during a write must not resurrect a removed request's error.
      if (live.current && current.current?.some((request) => request.requestId === requestId))
        setErrors((previous) => ({
          ...previous,
          [requestId]: error instanceof Error ? error.message : 'Could not decide Fleet connection',
        }))
    } finally {
      pending.current.delete(requestId)
      if (live.current) setDeciding(new Set(pending.current))
    }
  }
  const reviewed = visible?.find((request) => request.requestId === reviewing?.requestId)
  // hubd omits expired, withdrawn and already-decided requests without a reason field.
  // Keep an open review read-only, but never infer why its request disappeared.
  const gone = reviewing !== undefined && requests !== undefined && reviewed === undefined
  // Caller validation: only a successful empty reading hides the section; preserve an open review.
  if (!reviewing && !failure && (visible?.length === 0 || (compact && visible === undefined)))
    return null
  return (
    <section
      aria-label="Pending connections"
      className={
        compact
          ? 'border-b border-line bg-surface px-3 py-2'
          : topicId === undefined
            ? 'rounded-xl border border-line bg-card p-4'
            : 'mt-3 border-t border-line pt-3'
      }
    >
      <h2 className="mb-3 text-sm font-medium">Pending connections</h2>
      {failure && (
        <div className="mb-3 flex items-center justify-between gap-3">
          <span role="alert" className="text-xs text-bad-ink">
            {failure}
          </span>
          <button type="button" className="btn" onClick={() => void refresh()}>
            Retry
          </button>
        </div>
      )}
      {!requests ? (
        failure ? null : (
          <FleetLoading />
        )
      ) : (
        <div className="divide-y divide-line">
          {visible?.map((request) => {
            const topic = topics.find((topic) => topic.topic.id === request.topicId)
            const node = nodes.find((node) => node.id === request.nodeId)
            return (
              <div key={request.requestId} className="grid gap-2 py-3 first:pt-0 last:pb-0">
                <div className="flex flex-wrap items-center gap-3">
                  <span className="min-w-0 flex-1">
                    <span className="block text-xs">{request.machine}</span>
                    <span className="break-all font-mono text-2xs text-dim">
                      {request.account}@
                      {fleetAddress({ endpoint: request.address, port: request.port })}
                    </span>
                  </span>
                  <span className="font-mono text-2xs text-dim" title={when(request.deadline)}>
                    Expires {clock(request.deadline)}
                  </span>
                  <button
                    type="button"
                    className="btn"
                    aria-label={`Review ${request.machine} connection`}
                    disabled={deciding.has(request.requestId) || !!failure}
                    onClick={() => setReviewing(request)}
                  >
                    Review
                  </button>
                </div>
                <span className="text-xs text-dim">
                  {topic?.topic.name || request.topicId} ·{' '}
                  {node ? machineName(node) : topic?.nodeName || request.nodeId}
                </span>
                {errors[request.requestId] && reviewing?.requestId !== request.requestId && (
                  <p role="alert" className="text-xs text-bad-ink">
                    {errors[request.requestId]}
                  </p>
                )}
              </div>
            )
          })}
        </div>
      )}
      {reviewing && (
        <Review
          key={reviewing.requestId}
          request={reviewed ?? reviewing}
          nodes={nodes}
          topics={topics}
          busy={!gone && deciding.has(reviewing.requestId)}
          disabled={!!failure || gone}
          gone={gone}
          failure={
            gone
              ? 'Authentication request is no longer pending'
              : errors[reviewing.requestId] || failure
          }
          onClose={() => setReviewing(undefined)}
          decide={(decision) => void decide(reviewing.requestId, decision)}
        />
      )}
    </section>
  )
}

function Review({
  request,
  nodes,
  topics,
  busy,
  disabled,
  failure,
  gone,
  onClose,
  decide,
}: {
  request: FleetRequest
  busy: boolean
  disabled: boolean
  failure: string | undefined
  gone: boolean
  onClose: () => void
  decide: (decision: FleetDecision) => void
} & Names) {
  const topic = topics.find((topic) => topic.topic.id === request.topicId)
  const node = nodes.find((node) => node.id === request.nodeId)
  return (
    <ApprovalReview<'once' | 'timed' | 'topic'>
      title="SSH connection approval"
      subtitle={topic?.topic.name || request.topicId}
      busy={busy}
      disabled={disabled}
      gone={gone}
      failure={failure}
      onClose={onClose}
      decide={decide}
      choices={[
        { value: 'once', label: 'Once', action: 'Allow once' },
        { value: 'timed', label: '15 minutes', action: 'Allow for 15 minutes' },
        { value: 'topic', label: 'Topic', action: 'Allow for this topic' },
      ]}
    >
      <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-2 font-mono text-xs">
        <dt className="text-dim">machine</dt>
        <dd>{request.machine}</dd>
        <dt className="text-dim">account</dt>
        <dd>{request.account}</dd>
        <dt className="text-dim">address</dt>
        <dd className="break-all">
          {fleetAddress({ endpoint: request.address, port: request.port })}
        </dd>
        <dt className="text-dim">topic</dt>
        <dd>{topic?.topic.name || request.topicId}</dd>
        <dt className="text-dim">node</dt>
        <dd>{node ? machineName(node) : topic?.nodeName || request.nodeId}</dd>
        <dt className="text-dim">expires</dt>
        <dd>{when(request.deadline)}</dd>
      </dl>
    </ApprovalReview>
  )
}
