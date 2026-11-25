import type { ReactNode } from 'react'
import { WarningIcon } from './icons.tsx'

export type NoticeSeverity = 'info' | 'success' | 'warning' | 'error'

const colors: Record<NoticeSeverity, string> = {
  info: 'bg-surface text-ink-2',
  success: 'bg-surface text-ink-2',
  warning: 'bg-waiting/5 text-ink-2',
  error: 'bg-bad-wash text-bad-ink',
}

/** Keep mounted with empty children when a caller needs a persistent live region. */
export function Notice({
  children,
  severity = 'info',
  onDismiss,
  dismissLabel = 'Dismiss',
  label,
  className = '',
  announce = true,
}: {
  children?: ReactNode
  severity?: NoticeSeverity
  onDismiss?: () => void
  dismissLabel?: string
  label?: string
  className?: string
  /** Server condition lists are static facts, not local action announcements. */
  announce?: boolean
}) {
  const visible = Boolean(children)
  const role = severity === 'error' ? 'alert' : 'status'
  return (
    <div
      className={
        visible
          ? `flex shrink-0 items-start gap-2.5 px-4 py-2 text-xs ${colors[severity]} ${className}`
          : undefined
      }
    >
      {visible && severity === 'warning' ? (
        <span aria-hidden="true" className="mt-0.5 shrink-0 text-waiting-ink [&_svg]:size-3.5">
          <WarningIcon />
        </span>
      ) : null}
      {/* biome-ignore lint/a11y/useAriaPropsSupportedByRole: both computed roles (alert and status) support accessible names. */}
      <div
        role={announce ? role : undefined}
        // Base UI preserves explicit live regions when a modal hides the page.
        aria-live={announce ? (severity === 'error' ? 'assertive' : 'polite') : undefined}
        aria-label={announce ? label : undefined}
        aria-atomic={announce ? true : undefined}
        className="min-w-0 flex-1 whitespace-pre-wrap [overflow-wrap:anywhere]"
      >
        {children}
      </div>
      {visible && onDismiss ? (
        <button
          type="button"
          aria-label={dismissLabel}
          className="shrink-0 cursor-pointer rounded border-0 bg-transparent px-1 text-fainter hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-2"
          onClick={onDismiss}
        >
          ×
        </button>
      ) : null}
    </div>
  )
}
