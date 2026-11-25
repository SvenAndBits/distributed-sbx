import { useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { MCPApproval, MCPClient, MCPDecision } from '../api/mcp.ts'
import { ApprovalReview } from '../ui/approval-review.tsx'
import { clock, when } from '../ui/format.ts'
import { usePendingReviews } from './pending-reviews.ts'

type ApprovalProps = {
  api: MCPClient
  topicId?: string
  onDecision?: () => Promise<void>
  compact?: boolean
}

async function readMCPApprovals(api: MCPClient) {
  return (await api.mcpApprovals()).approvals
}

export function useMCPApprovals(api: MCPClient) {
  const { items: approvals, ...status } = usePendingReviews(
    api,
    readMCPApprovals,
    'Could not load MCP approvals',
  )
  return { approvals, ...status }
}

/** The MCP page and topic dashboard each own their poll. */
export function PolledMCPApprovals(props: Omit<ApprovalProps, 'compact'>) {
  const list = useMCPApprovals(props.api)
  return <MCPApprovals {...props} {...list} />
}

type ReviewProps = ApprovalProps & ReturnType<typeof useMCPApprovals>

export function MCPApprovals(props: ReviewProps) {
  const scope = useMemo(() => ({ api: props.api, key: crypto.randomUUID() }), [props.api])
  return <Approvals key={`${scope.key}/${props.topicId ?? ''}`} {...props} api={scope.api} />
}

function Approvals({
  api,
  topicId,
  onDecision,
  compact = false,
  approvals,
  failure,
  refresh,
}: ReviewProps) {
  const [review, setReview] = useState<MCPApproval>()
  const [decisionFailure, setDecisionFailure] = useState('')
  const [busy, setBusy] = useState(false)
  const live = useRef(false)
  const writing = useRef(false)
  useLayoutEffect(() => {
    live.current = true
    return () => {
      live.current = false
    }
  }, [])
  const visible = approvals?.filter(
    (approval) => topicId === undefined || approval.topicId === topicId,
  )
  const current = visible?.find((approval) => approval.id === review?.id)
  // An unread list cannot establish that a review disappeared; a known deadline can.
  const gone =
    review !== undefined &&
    ((approvals !== undefined && current === undefined) ||
      Date.parse(review.expiresAt) <= Date.now())
  const decide = async (decision: MCPDecision) => {
    // Caller validation: stale or detached reviews and duplicate submits cannot release a call.
    if (!review || gone || failure || !live.current || writing.current) return
    writing.current = true
    setBusy(true)
    setDecisionFailure('')
    try {
      await api.decideMCPApproval(review.id, decision)
      if (live.current) setReview(undefined)
      await refresh()
      if (live.current) await onDecision?.()
    } catch (error) {
      if (live.current) setDecisionFailure(error instanceof Error ? error.message : String(error))
    } finally {
      writing.current = false
      if (live.current) setBusy(false)
    }
  }
  // Compact workspace panels show only pending work, a read failure, or an open review.
  if (compact && !visible?.length && !failure && !review) return null
  return (
    <section
      aria-label="Pending MCP approvals"
      className={compact ? 'space-y-3 border-b border-line bg-surface px-3 py-2' : 'space-y-3'}
    >
      {(compact || topicId === undefined || !!visible?.length) && (
        <h2 className="text-sm font-medium">Pending approvals</h2>
      )}
      {failure && (
        <div className="flex items-center justify-between gap-3">
          <span role="alert" className="text-xs text-bad-ink">
            {failure}
          </span>
          {compact && (
            <button type="button" className="btn" onClick={() => void refresh()}>
              Retry
            </button>
          )}
        </div>
      )}
      {visible && visible.length > 0 && (
        <div className={compact ? 'divide-y divide-line' : 'flex flex-col gap-3'}>
          {visible.map((approval) => (
            <div
              key={approval.id}
              className={`flex flex-wrap items-center gap-3 py-3 ${compact ? 'first:pt-0 last:pb-0' : 'border-b border-line'}`}
            >
              <span className="min-w-0 flex-1">
                <span className="block text-xs">{approval.tool}</span>
                <span className="text-2xs text-dim">{approval.topicName || approval.topicId}</span>
              </span>
              <span className="font-mono text-2xs text-dim">
                Expires {clock(approval.expiresAt)}
              </span>
              <button
                type="button"
                className="btn"
                aria-label={`Review ${approval.tool} call`}
                disabled={!!failure || busy}
                onClick={() => {
                  setReview(approval)
                  setDecisionFailure('')
                }}
              >
                Review
              </button>
            </div>
          ))}
        </div>
      )}
      {review && (
        <ApprovalReview<'once' | 'always'>
          title="MCP tool approval"
          subtitle={review.topicName || review.topicId}
          busy={!gone && busy}
          disabled={gone || !!failure}
          gone={gone}
          failure={gone ? 'MCP call is no longer pending' : decisionFailure || failure}
          onClose={() => setReview(undefined)}
          decide={(decision) => void decide(decision)}
          choices={[
            { value: 'once', label: 'Once', action: 'Allow once' },
            { value: 'always', label: 'Always', action: 'Always allow' },
          ]}
        >
          <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-2 font-mono text-xs">
            <dt className="text-dim">tool</dt>
            <dd>{review.tool}</dd>
            <dt className="text-dim">calling topic</dt>
            <dd>{review.topicName || review.topicId}</dd>
            {review.target && (
              <>
                <dt className="text-dim">target</dt>
                <dd>
                  <pre className="whitespace-pre-wrap break-all">
                    {JSON.stringify(review.target, null, 2)}
                  </pre>
                </dd>
              </>
            )}
            <dt className="text-dim">expires</dt>
            <dd>{when(review.expiresAt)}</dd>
          </dl>
          <h3 className="text-xs font-medium">Arguments</h3>
          <pre className="whitespace-pre-wrap break-all font-mono text-xs">
            {JSON.stringify(review.arguments, null, 2)}
          </pre>
        </ApprovalReview>
      )}
    </section>
  )
}
