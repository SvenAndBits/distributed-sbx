import { useCallback, useEffect, useState } from 'react'

import type { NoticesReport, NoticeView } from '../api/types.ts'
import { ago, number } from '../ui/format.ts'
import { type Landing, useLanding } from '../ui/landing.ts'
import { Notice } from '../ui/notice.tsx'
import { NoticeActions, type NoticeTopicActions } from './notice-actions.tsx'

/**
 * What a node wants the operator told about, where the operator looks. One
 * line per open notice, stacked; nothing here toasts, moves or hides on its
 * own. A notice leaves the bar when the operator dismisses it, when the node
 * says the condition cleared, or when the hub knows it cannot hold any more
 * — the topic restarted, the node reconnected.
 */

/**
 * The open notices behind one page, read when the page mounts and again
 * whenever `count` — the overview's own count for this scope, which the app
 * polls anyway — changes, so the bar follows the hub without a poll of its
 * own. A dismissal re-reads at once rather than trusting the next count.
 * What the count cannot carry — a recurrence that only grew a row's count —
 * waits for the next mount; the row is still the same condition.
 */
export function useNotices(
  load: () => Promise<NoticesReport>,
  count: number,
): { notices: NoticeView[]; refresh: () => void } {
  const [notices, setNotices] = useState<NoticeView[]>([])
  const [tick, setTick] = useState(0)
  const refresh = useCallback(() => setTick((now) => now + 1), [])
  // biome-ignore lint/correctness/useExhaustiveDependencies: count and tick are the signals to re-read, not values the read uses
  useEffect(() => {
    let live = true
    load()
      .then((report) => {
        if (live) setNotices(report.notices)
      })
      .catch(() => {
        // The bar is not the place the failure is reported: an unreadable
        // list reads as the last one, and the next count re-asks.
      })

    return () => {
      live = false
    }
  }, [load, count, tick])

  return { notices, refresh }
}

/** Where a notice came from, in the words the bar puts before its title. */
export function scopeOf(notice: NoticeView): string {
  if (notice.topicId) return 'topic'

  return 'node'
}

export function NoticeBar({
  notices,
  landing,
  onLanded,
  onDismiss,
  topicActions,
}: {
  notices: NoticeView[]
  /** The notice a badge's popover line led here for, if it is one of these. */
  landing?: Landing
  /** The landing is over: the row has been marked and has the keyboard. */
  onLanded?: () => void
  onDismiss: (notice: NoticeView) => void
  topicActions?: NoticeTopicActions
}) {
  const land = useLanding(landing, onLanded)
  if (notices.length === 0) return null

  return (
    <ul aria-label="Notices" className="grid gap-px border-b border-line bg-line">
      {notices.map((notice) => (
        <li
          key={notice.id}
          data-notice-key={notice.key}
          ref={landing?.id === notice.id ? land : undefined}
        >
          <Notice
            announce={false}
            severity="warning"
            dismissLabel={`Dismiss: ${notice.title}`}
            onDismiss={() => onDismiss(notice)}
          >
            <p className="m-0 flex flex-wrap items-baseline gap-x-2">
              <span className="font-mono text-2xs text-dim">
                {scopeOf(notice)} · {notice.source}
              </span>
              <span className="text-ink">{notice.title}</span>
              <span className="font-mono text-2xs text-faint">
                {notice.count > 1 ? `×${number(notice.count)} · ` : ''}
                {ago(notice.lastAt)}
              </span>
            </p>
            {notice.detail ? (
              <pre className="m-0 mt-1 font-mono text-2xs whitespace-pre-wrap break-all text-ink-3">
                {notice.detail}
              </pre>
            ) : null}
            <NoticeActions notice={notice} topic={topicActions} />
          </Notice>
        </li>
      ))}
    </ul>
  )
}
