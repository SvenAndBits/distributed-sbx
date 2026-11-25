import { useRef } from 'react'

import { useHotkey } from '../ui/hotkeys.tsx'
import type { FileFace } from './file-pane.tsx'
import type { FilesModel } from './files-model.ts'
import { FilesTab } from './files-tab.tsx'

/**
 * Everything about what is on screen that is not the screen itself.
 *
 * The terminal in the middle is frameless — no header, no breadcrumb, no status
 * line — because a terminal that is wrapped in chrome is a terminal you keep
 * having to look away from. What sits beside it instead is the one thing worth
 * a pane of its own: the selected topic's files. The facts the rail used to
 * carry live behind Details on the `⋯` menus now, where they can be asked for
 * rather than always on.
 */

export function Rail({
  files,
  onOpenFile,
  onBrowse,
  fileRoots,
  onFileRoot,
  selectedFile,
}: {
  /**
   * The workspace the file browser shows, and everything it can do to it.
   * Held above the rail so its listings outlive this pane, and absent when
   * nothing on the left says where to look.
   */
  files?: FilesModel
  /**
   * Opens a file in the tab bar beside the terminals. Absent when no topic
   * is chosen.
   */
  onOpenFile?: (path: string, face?: FileFace, preview?: boolean, focusEditor?: boolean) => void
  /**
   * Opens the details view of the same filesystem in the tab bar. Absent for
   * the same reason `onOpenFile` is.
   */
  onBrowse?: () => void
  fileRoots: string[]
  onFileRoot: (root: string) => void
  selectedFile?: { path: string }
}) {
  useHotkey('pane.browseFiles', files ? onBrowse : undefined)

  // Which directories are open, per workspace and root. Held here rather than in the tab so
  // it survives the tab unmounting: switching topics and back
  // must not collapse the tree. In memory only; which folders are open is
  // where the operator is looking, not something the fleet has an opinion
  // about.
  const memory = useRef(new Map<string, Set<string>>())

  return (
    <aside
      className="flex w-full shrink-0 flex-col overflow-hidden border-l border-line bg-surface"
      aria-label="Detail"
    >
      <div className="flex shrink-0 border-b border-line px-2.5 pt-2.5">
        <h2 className="-mb-px border-b-2 border-accent px-2.5 py-1.5 text-xs font-normal text-ink">
          Files
        </h2>
      </div>
      <div className="flex min-h-0 flex-1 flex-col">
        {files === undefined ? (
          <p className="p-1 text-xs text-dim">
            Pick a topic that has a directory, and its files appear here.
          </p>
        ) : (
          <FilesTab
            // Keyed by what it looks at: the workspace and the root. The
            // root alone is not enough — two topics of one project share a
            // checkout, so switching between them keeps the root while the
            // model empties its cache, and a tab that only fetched on mount
            // would sit there blank until something asked it to refresh.
            key={`${files.identity}:${files.target.root}`}
            model={files}
            memory={memory.current}
            onOpen={onOpenFile}
            onBrowse={onBrowse}
            roots={fileRoots}
            onRoot={onFileRoot}
            selectedFile={selectedFile}
          />
        )}
      </div>
    </aside>
  )
}
