import type { CatalogError } from '../api/types.ts'
import { activeCatalogErrors, catalogErrorText } from './github-status.ts'
import { Notice } from './notice.tsx'

/** The connection failures in Projects; pauses have no retry bypass. */
export function CatalogNotices({
  errors,
  onConnections,
  onRefresh,
}: {
  errors: CatalogError[]
  onConnections?: () => void
  onRefresh?: () => void
}) {
  const active = activeCatalogErrors(errors)
  if (!active.length) return null
  return (
    <div className="grid gap-2">
      {active.map((error) => (
        <Notice
          key={`${error.provider}:${error.instance}:${error.connectionId}`}
          severity={error.rateLimit ? 'warning' : 'error'}
        >
          {catalogErrorText(error)}
        </Notice>
      ))}
      <div className="flex gap-2">
        {active.some((error) => !error.rateLimit) ? (
          <button type="button" className="btn" onClick={onRefresh}>
            Retry
          </button>
        ) : null}
        <button type="button" className="btn" onClick={onConnections}>
          Connections
        </button>
      </div>
    </div>
  )
}
