import { Menu } from '@base-ui/react/menu'
import { type ReactNode, type RefObject, useRef, useState } from 'react'

import type { FileEntry, FileList } from '../api/protocol.ts'
import { nameTrouble, relativePath } from '../ui/files.ts'
import { number } from '../ui/format.ts'
import { Field, Input, Modal } from '../ui/kit.tsx'
import { gravely, item } from '../ui/menu.tsx'
import type { FileFace } from './file-pane.tsx'

/**
 * What the two views of the workspace's filesystem both do to it: the same
 * menu on an entry, and the same three questions asked before something is
 * replaced, renamed or destroyed.
 *
 * The tree in the rail and the browser tab beside the terminals show the same
 * directories through the same model, and an operator who learned "Rename" in
 * one and found it worded differently — or missing — in the other would be
 * looking at two features rather than two views. So the menu and the dialogs
 * live here and the views own only what is theirs: which folders are open,
 * which row a menu belongs to, and where the keyboard goes afterwards.
 *
 * There is deliberately no state here. Each view already tracks the row a
 * gesture came from in the shape its own collection needs, and a hook holding
 * that for both would have to be told about rows, keys and focus recovery in
 * two different collection APIs to hand back what neither of them wanted.
 */

/**
 * Mirrors files.MaxEntries on the node: a listing stops there, and both views
 * say so rather than presenting the slice as everything there is.
 */
const LISTING_CAP = 1000

/** What a view puts on screen when a listing came back cut short. */
export function truncated(): string {
  return `only the first ${number(LISTING_CAP)} entries are shown`
}

/** What a folder holds, said for the delete dialog. */
function held(contents: FileList | undefined): string {
  const count = contents?.entries.length ?? 0
  if (contents?.truncated) return `at least ${number(LISTING_CAP)} entries`

  return count === 1 ? '1 entry' : `${number(count)} entries`
}

/**
 * Whether the keyboard is on a row's `⋯` rather than on a row.
 *
 * Enter on that button is answered by the row as well as by the button: React
 * Aria's row action and, for a directory in the tree, its expansion both fire,
 * so the menu opened while the folder under it closed, or while a file it named
 * opened a tab nobody asked for.
 *
 * Stopping the key on its way past did not work, twice. An `onKeyDown` and an
 * `onKeyUp` calling `stopPropagation` on `Menu.Trigger`, and the same pair on
 * the `IconButton` it renders, each left the row acting on the key — the
 * browser suite watched the folder close in both. So the two gestures are told
 * apart by where the keyboard is instead: while it is on the `⋯`, the key is
 * the menu's, and every real activation of a row — a click on it, or a key
 * pressed while it has focus — happens with the row itself focused. A menu
 * that is open has moved focus into its own popup, so a click on another row
 * while one is open is a row's gesture and is answered as one.
 */
export function menuHasTheKeyboard(triggers: Set<HTMLElement>): boolean {
  const at = document.activeElement

  return at instanceof HTMLElement && triggers.has(at)
}

/** Everything one entry's menu can do, whichever view the row is in. */
export interface EntryActions {
  creationActive?: boolean
  /**
   * Opens the file in a tab. Absent where there is nowhere to open one.
   */
  onOpen?: (path: string, face?: FileFace, preview?: boolean) => void
  onDownload: (path: string, name: string) => void
  /** Asks for a new name. The row's `⋯` takes the keyboard back. */
  onAskRename: (entry: FileEntry, path: string, opener: RefObject<HTMLButtonElement | null>) => void
  /** Asks for the name of a folder to create inside a directory. */
  onAskFolder: (dir: string, opener: RefObject<HTMLButtonElement | null>) => void
  onAskFile: (dir: string, opener: RefObject<HTMLButtonElement | null>) => void
  /** Puts text on the clipboard, saying so on the trouble line when refused. */
  onCopy: (text: string) => void
  onAskDelete: (
    entry: FileEntry,
    path: string,
    opener: RefObject<HTMLButtonElement | null>,
    recoverFocus: () => void,
  ) => void
  /**
   * Opens the file picker for one directory — `useUploadPicker` is what a view
   * gets it from. The keyboard's way to upload, where dragging is the
   * pointer's.
   */
  onAskUpload: (dir: string) => void
}

/**
 * One entry's menu items, for both the `⋯` and the right-click menu the row
 * hangs off its name — they are the same list, rendered into two popups that
 * cannot both be open.
 */
export function EntryMenuItems({
  entry,
  path,
  root,
  opener,
  recoverFocus,
  actions,
}: {
  entry: FileEntry
  /** The entry's absolute path. */
  path: string
  /** What the view is rooted at, which is what "relative" is relative to. */
  root: string
  /** The row's `⋯`, where a dialog hands the keyboard back. */
  opener: RefObject<HTMLButtonElement | null>
  /** Moves the collection's managed focus off a row about to disappear. */
  recoverFocus: () => void
  actions: EntryActions
}) {
  const opens = actions.onOpen

  return (
    <>
      {entry.dir || opens === undefined ? null : (
        <Menu.Item className={item} onClick={() => opens(path)}>
          Open
        </Menu.Item>
      )}
      {entry.dir || opens === undefined ? null : (
        // The same tab, opened on its diff against HEAD rather than on its
        // source: one gesture where the other way round is two.
        <Menu.Item className={item} onClick={() => opens(path, 'changes')}>
          Show changes
        </Menu.Item>
      )}
      {entry.dir ? null : (
        <Menu.Item className={item} onClick={() => actions.onDownload(path, entry.name)}>
          Download
        </Menu.Item>
      )}
      <Menu.Item className={item} onClick={() => actions.onAskRename(entry, path, opener)}>
        Rename
      </Menu.Item>
      {entry.dir ? (
        <>
          <Menu.Item className={item} onClick={() => actions.onAskFile(path, opener)}>
            New file
          </Menu.Item>
          <Menu.Item className={item} onClick={() => actions.onAskUpload(path)}>
            Upload…
          </Menu.Item>
          <Menu.Item className={item} onClick={() => actions.onAskFolder(path, opener)}>
            New folder
          </Menu.Item>
        </>
      ) : null}
      <Menu.Item className={item} onClick={() => actions.onCopy(relativePath(root, path))}>
        Copy relative path
      </Menu.Item>
      <Menu.Item className={item} onClick={() => actions.onCopy(path)}>
        Copy absolute path
      </Menu.Item>
      <Menu.Item
        className={gravely}
        onClick={() => actions.onAskDelete(entry, path, opener, recoverFocus)}
      >
        Delete
      </Menu.Item>
    </>
  )
}

/**
 * The dialog behind Rename: one name, checked as it is typed,
 * and a button that stays disabled until the name could work.
 *
 * Only what a name cannot be is checked here — the node decides everything
 * else and says what it refused, on the trouble line above the view. The
 * point of checking at all is that a dialog should not send a request whose
 * answer is already known.
 */
export function NameDialog({
  title,
  subtitle,
  label,
  action,
  initial,
  opener,
  onCancel,
  onSubmit,
}: {
  title: string
  subtitle: string
  /** What the field is called. */
  label: string
  /** The word on the button that does it. */
  action: string
  /** What the field starts with — the current name, for a rename. */
  initial: string
  opener: RefObject<HTMLButtonElement | null>
  onCancel: () => void
  onSubmit: (name: string) => void
}) {
  const [name, setName] = useState(initial)
  const wrong = nameTrouble(name)
  // A rename to the same name is not a rename; the node would answer 409 for
  // a file that is already exactly where it is.
  const ready = wrong === undefined && name !== initial

  return (
    <Modal
      title={title}
      subtitle={subtitle}
      // The menu item that opened this is gone by the time it closes, so the
      // keyboard goes back to the row's `⋯` — see Modal's doc comment.
      opener={opener}
      onCancel={onCancel}
      footer={
        <>
          <button type="button" className="btn" onClick={onCancel}>
            Cancel
          </button>
          <button
            type="button"
            className="btn btn-primary"
            disabled={!ready}
            onClick={() => onSubmit(name)}
          >
            {action}
          </button>
        </>
      }
    >
      <Field control label={label} helper={wrong} wrong={wrong !== undefined}>
        <Input
          aria-label={label}
          value={name}
          onChange={(event) => setName(event.target.value)}
          onKeyDown={(event) => {
            // Enter is how a one-field dialog is answered. Not a form, because
            // the button that submits it lives in the dialog's footer, outside
            // what a form here could wrap.
            if (event.key === 'Enter' && ready) onSubmit(name)
          }}
        />
      </Field>
    </Modal>
  )
}

/** The entry a view is about to delete, and what it needs to ask about it. */
export interface Removing {
  path: string
  name: string
  dir: boolean
  /** What a directory holds, listed at the moment of asking, for the count. */
  contents?: FileList
  /** The row's `⋯`, where the keyboard goes back when the dialog closes. */
  opener: RefObject<HTMLButtonElement | null>
  /** Moves the collection's managed focus away before this row disappears. */
  recoverFocus: () => void
}

/**
 * The question asked before an entry leaves the machine.
 *
 * Deleting a folder with contents asks for its name typed back, because
 * recursion is the one gesture in either view whose blast radius is not on
 * screen. An empty folder and a file are a plain question.
 */
export function RemoveDialog({
  removing,
  onCancel,
  onRemove,
}: {
  removing: Removing
  onCancel: () => void
  /** Whether the delete has to be recursive is the dialog's own answer. */
  onRemove: (recursive: boolean) => void
}) {
  const [typed, setTyped] = useState('')
  const inside = removing.contents?.entries.length ?? 0
  const recursive = removing.dir && inside > 0

  return (
    <Modal
      title={removing.dir ? 'Delete this folder?' : 'Delete this file?'}
      subtitle={removing.path}
      // Deleting happens on the machine and nothing brings it back, so a
      // press outside is not an answer. The folder case already asks for
      // the name to be typed back; this is the same care taken about the
      // dialog itself.
      insists
      // The menu item that asked is gone by the time this closes, so the
      // keyboard goes back to the row's own `⋯` — see Modal's doc comment.
      opener={removing.opener}
      onCancel={onCancel}
      footer={
        <>
          <button type="button" className="btn" onClick={onCancel}>
            Keep it
          </button>
          <button
            type="button"
            className="btn btn-danger"
            disabled={recursive && typed !== removing.name}
            onClick={() => onRemove(recursive)}
          >
            Delete
          </button>
        </>
      }
    >
      {recursive ? (
        <>
          <p className="text-sm text-ink-2">
            “{removing.name}” holds {held(removing.contents)} — deleting it deletes them all, and
            everything beneath them, on the machine.
          </p>
          <Field control label="Type the folder's name to confirm">
            <Input
              aria-label="Type the folder's name to confirm"
              value={typed}
              placeholder={removing.name}
              onChange={(event) => setTyped(event.target.value)}
            />
          </Field>
        </>
      ) : (
        <p className="text-sm text-ink-2">
          “{removing.name}” is deleted on the machine, and nothing brings it back.
        </p>
      )}
    </Modal>
  )
}

/** An upload paused on a name that is already taken, and its answer. */
export interface Replacing {
  name: string
  resolve: (yes: boolean) => void
}

/** The question asked before an upload overwrites what is already there. */
export function ReplaceDialog({ replacing }: { replacing: Replacing }) {
  return (
    <Modal
      title="Replace this file?"
      subtitle={replacing.name}
      // Nothing brings back what an overwrite took, and this question
      // arrives under the pointer at the end of a drag — the moment an
      // operator is least likely to have read it and most likely to press
      // again. A press outside must not answer it.
      insists
      onCancel={() => replacing.resolve(false)}
      footer={
        <>
          <button type="button" className="btn" onClick={() => replacing.resolve(false)}>
            Skip it
          </button>
          <button type="button" className="btn btn-danger" onClick={() => replacing.resolve(true)}>
            Replace it
          </button>
        </>
      }
    >
      <p className="text-sm text-ink-2">
        “{replacing.name}” is already in this folder. Replacing it overwrites what is there now, and
        nothing brings that back.
      </p>
    </Modal>
  )
}

/**
 * The file picker behind every `Upload…`, and the directory the next choice
 * lands in.
 *
 * One input per view, rendered by the view rather than by the menu that opens
 * it: a menu item is gone the moment it is pressed, and an input unmounted
 * with it would never see the files chosen afterwards. Here rather than in
 * either view because both offer `Upload…` and the input is the same input —
 * the tree's header has one for its root, and the browser's rows have theirs.
 *
 * The directory rides in a ref: it is read when the files come back, which is
 * after a native dialog the app does not control, and no render in between
 * should be needed for the choice to land where it was asked for. `start` is
 * only what that ref is born with — every `Upload…` names its directory before
 * the picker opens.
 */
export function useUploadPicker(
  upload: (dir: string, files: File[]) => void,
  start: string,
): { askUpload: (dir: string) => void; picker: ReactNode } {
  const input = useRef<HTMLInputElement>(null)
  const into = useRef(start)

  return {
    askUpload: (dir) => {
      into.current = dir
      input.current?.click()
    },
    picker: (
      <input
        ref={input}
        type="file"
        multiple
        hidden
        aria-hidden="true"
        tabIndex={-1}
        onChange={(event) => {
          const chosen = [...(event.target.files ?? [])]
          // Cleared, so that choosing the same file twice in a row is two
          // uploads rather than one and a silent second nothing.
          event.target.value = ''
          if (chosen.length > 0) upload(into.current, chosen)
        }}
      />
    ),
  }
}
