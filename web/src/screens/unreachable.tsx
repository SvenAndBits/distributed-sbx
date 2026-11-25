import { useState } from 'react'

/**
 * What the operator sees when the machine a topic is on stops answering.
 *
 * Retry asks the hub again — for a node that is simply slow, that is the whole
 * fix.
 */

export function Unreachable({
  node,
  reason,
  onRetry,
}: {
  node: string
  /** What the hub last said about it, when it said anything. */
  reason: string | undefined
  onRetry: () => Promise<unknown>
}) {
  const [failure, setFailure] = useState<string>()
  const [busy, setBusy] = useState(false)

  const attempt = async () => {
    setBusy(true)
    setFailure(undefined)
    try {
      await onRetry()
    } catch (error) {
      setFailure((error as Error).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div
      className="flex shrink-0 flex-wrap items-center gap-4 border-b border-bad/25
      bg-bad-wash px-4.5 py-3.5"
    >
      <div className="min-w-0 flex-1">
        <h2 className="text-sm font-medium text-bad-ink">{node} is unreachable</h2>
        {reason ? <p className="mt-1 font-mono text-2xs text-bad-ink/60">{reason}</p> : null}
        {failure ? (
          <p role="alert" className="mt-1 text-xs text-bad-ink">
            {failure}
          </p>
        ) : null}
      </div>

      <button type="button" className="btn" disabled={busy} onClick={() => void attempt()}>
        Retry connection
      </button>
    </div>
  )
}
