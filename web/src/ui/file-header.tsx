import type { ReactNode } from 'react'
import { ImportIcon } from './icons.tsx'

/**
 * The bar above every file preview: the file's path on the left, then what the file is doing (`saving`,
 * a page count), the pane's face switch, Download, and the pane's own actions.
 */
export function FileHeader({
  path,
  state,
  faces,
  onDownload,
  children,
}: {
  path: string
  /** A short state word or count, such as `saving`. */
  state?: string
  /** The Files pane's face switch for text files. */
  faces?: ReactNode
  onDownload: () => void
  /** The pane's own actions, after Download. */
  children?: ReactNode
}) {
  return (
    <div className="flex shrink-0 items-center gap-1.5 border-b border-line px-3 py-1.5">
      <span className="min-w-0 grow truncate font-mono text-2xs text-faint">{path}</span>
      {state === undefined ? null : (
        <span className="shrink-0 font-mono text-2xs text-faint">{state}</span>
      )}
      {faces}
      <button type="button" className="btn" onClick={onDownload}>
        <ImportIcon />
        Download
      </button>
      {children}
    </div>
  )
}
