import { ContextMenu } from '@base-ui/react/context-menu'
import { Menu } from '@base-ui/react/menu'
import {
  createRef,
  type KeyboardEvent as ReactKeyboardEvent,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import {
  Cell,
  Collection,
  Column,
  type DropItem,
  type DropTarget,
  isDirectoryDropItem,
  isFileDropItem,
  isTextDropItem,
  Row,
  type SortDescriptor,
  Table,
  TableBody,
  TableHeader,
  useDragAndDrop,
} from 'react-aria-components'

import type { FileEntry, FileList } from '../api/protocol.ts'
import {
  back,
  canBack,
  canForward,
  crumbs,
  forward,
  type History,
  here,
  PATH_HELPER,
  pathTrouble,
  push,
} from '../ui/browsing.ts'
import { chooseClipboard } from '../ui/clipboard.ts'
import { DragHandle } from '../ui/drag-handle.tsx'
import {
  acceptsFileDrag,
  FILE_DRAG_TYPE,
  fileDragEnded,
  fileDragInFlight,
  fileDragStarted,
  moveRoot,
  parseFileDrag,
  serialiseFileDrag,
} from '../ui/file-drag.ts'
import { FileIcon } from '../ui/file-icons/icon.tsx'
import { StatusMark } from '../ui/file-status.tsx'
import { arranged, baseName, childPath, humanSize, parentPath, type Sort } from '../ui/files.ts'
import { stamp, when } from '../ui/format.ts'
import { Field, IconButton, Input } from '../ui/kit.tsx'
import { item, Surface } from '../ui/menu.tsx'
import { Notice } from '../ui/notice.tsx'
import { Scrolled } from '../ui/scroll-area.tsx'
import {
  type EntryActions,
  EntryMenuItems,
  menuHasTheKeyboard,
  NameDialog,
  RemoveDialog,
  type Removing,
  ReplaceDialog,
  type Replacing,
  truncated,
  useUploadPicker,
} from './file-actions.tsx'
import { type Creating, CreationInput } from './file-create.tsx'
import type { FileFace } from './file-pane.tsx'
import type { FilesModel } from './files-model.ts'

/**
 * The file browser in the tab bar: one directory at a time, in the details
 * view a rail four inches wide has no room for.
 *
 * It is the second view of the workspace's filesystem model, not a second
 * filesystem: the tree in the rail and this pane read the same listings and
 * change them through the same calls, so a folder made here appears there
 * without either of them being told. What is here is the table — which
 * directory is on screen, and the dialogs that ask before something is
 * destroyed or renamed.
 *
 * **Every request it makes is rooted at the directory it is showing**, never
 * at the topic's directory. That is what lets it go anywhere on the
 * machine: the node confines a listing to the root it is given, so a browser
 * whose root is its own current directory is confined to exactly what it is
 * already looking at, and stepping up out of the topic's checkout is a
 * request like any other. The rail's tree stays rooted at the topic, which
 * is what keeps it a tree of the work rather than of the disk.
 *
 * The paths mean the guest's filesystem — the node re-aims them into the
 * topic's VM — so "anywhere" is anywhere inside that machine.
 *
 * Getting somewhere is three gestures over the one directory it shows: the
 * breadcrumbs above the table, which are the ancestors of that directory and
 * so are always somewhere real; a path field that takes any absolute path,
 * which is what "anywhere" means in practice; and back and forward over the
 * places visited since the tab opened. The trail and the column sort are held
 * by the hub screen rather than here, per topic and in memory only: this
 * pane is unmounted every time the operator looks at the terminal, and a back
 * button emptied by glancing away is not one anybody would use. Neither is
 * stored, so a reload starts the trail again at the directory that was
 * remembered.
 *
 * It loads the directory it is shown and reloads it when that changes, and
 * never on the hub's 2-second poll. What is on screen is as fresh as the last
 * thing the operator did to it, and the refresh button is the answer when an
 * agent has been writing underneath.
 */
export function BrowserPane({
  model,
  dir,
  onDir,
  history,
  onHistory,
  sorting,
  onSorting,
  onOpen,
}: {
  /** The workspace's filesystem: its listings, and everything that changes them. */
  model: FilesModel
  /** The directory on screen, absolute. Also the root of every request. */
  dir: string
  /** Goes somewhere else, which the tab remembers for the next visit. */
  onDir: (dir: string) => void
  /** Where this topic's browser has been, held above the pane — see below. */
  history: History
  /** Says the trail has moved. Paired with `onDir` on every navigation. */
  onHistory: (next: History) => void
  /** Which column the table is ordered by, held above the pane for the same reason. */
  sorting: SortDescriptor
  onSorting: (next: SortDescriptor) => void
  /**
   * Opens a file in a tab of its own, under the root that could see it — this
   * directory, which can be outside the topic's own.
   */
  onOpen: (
    root: string,
    path: string,
    face?: FileFace,
    preview?: boolean,
    focusEditor?: boolean,
  ) => void
}) {
  // The model rides through a ref so that it can never decide when a fetch
  // happens: a fresh one arrives with every one of the hub's 2-second polls,
  // and the effect below is keyed by where the pane looks and nothing else.
  // Everything a gesture does goes through `model` directly, where being the
  // current one is exactly what is wanted.
  const modelRef = useRef(model)
  useLayoutEffect(() => {
    modelRef.current = model
  })

  // The directory whose last load came back with nothing, when that has
  // happened. The model's trouble line belongs to the workspace rather than to
  // this table — any successful listing anywhere clears it, including one the
  // tree in the rail made — so whether *this* directory could be read is
  // remembered here. Held as the path rather than as a flag so that an answer
  // arriving after the operator has moved on cannot describe the folder they
  // moved to.
  const [refused, setRefused] = useState<string>()
  // The shared trouble line, or the node's words about this directory when it
  // was refused and a listing elsewhere has cleared the shared line since.
  const trouble = model.trouble ?? (refused === dir ? model.refusals.get(dir) : undefined)
  const load = useCallback(() => {
    setRefused((previous) => (previous === dir ? undefined : previous))
    // Rooted at the directory itself. See this module's doc comment.
    void modelRef.current.list(dir, dir).then((answer) => {
      if (answer === undefined) setRefused(dir)
    })
  }, [dir])
  // On mount, and again whenever the directory changes — a workspace change is
  // a remount, because the hub keys this pane by the workspace. The rows
  // already cached for `dir` stay on screen while the answer comes back, which
  // is what makes stepping back up feel instant rather than blank.
  useEffect(() => {
    load()
  }, [load])

  /* ------------------------------------------------------------- sorting -- */

  // React Aria's descriptor carries a `Key`, which is every column id
  // including the `⋯` one — and that column does not allow sorting, so it can
  // never be here. Name is the default and the answer for anything else.
  const column: Sort['column'] =
    sorting.column === 'size' || sorting.column === 'modified' ? sorting.column : 'name'
  const descending = sorting.direction === 'descending'

  const list = model.lists.get(dir)
  const rows = useMemo(
    () =>
      arranged(list?.entries ?? [], { column, descending }).map((entry) => ({
        id: childPath(dir, entry.name),
        entry,
      })),
    [list, dir, column, descending],
  )

  /* ---------------------------------------------------------- navigation -- */

  // The pane is the only thing that changes the directory — `onDir` and
  // `onHistory` are what tell the hub screen about it, and they are always
  // called together — so the trail and the directory on screen cannot come
  // apart.

  /** Somewhere new: the trail grows, and the workspace is told. */
  const go = (next: string) => {
    setCreating(undefined)
    onHistory(push(history, next))
    onDir(next)
  }

  /** One step along the trail, or nothing at all at either end of it. */
  const step = (moved: History) => {
    if (moved === history) return
    setCreating(undefined)
    onHistory(moved)
    onDir(here(moved))
  }

  /* ------------------------------------------------------------ the goto -- */

  // What is typed into the path field, or undefined while the breadcrumbs are
  // showing instead. The empty string is a field that has been emptied, which
  // is not the same as no field at all.
  const [typed, setTyped] = useState<string>()
  // Why the last attempt to go there did not happen. Cleared as soon as the
  // field is touched again, so it describes what is in the field.
  const [wrong, setWrong] = useState<string>()
  /** The ✎, which is where the keyboard goes when it opened the field itself. */
  const goingTo = useRef<HTMLButtonElement>(null)
  const field = useRef<HTMLInputElement>(null)
  /**
   * Whatever had the keyboard when the field opened — the ✎ under a click, or
   * the row Ctrl+L was pressed on — so that dismissing the field puts it back
   * there, the way the dialogs do.
   */
  const opener = useRef<HTMLElement>(null)
  const editing = typed !== undefined

  const openGoto = () => {
    const active = document.activeElement
    // `document.body` is what "nothing has the keyboard" looks like — where a
    // browser that does not focus a button on click leaves it — and handing
    // the keyboard back to the body is dropping it rather than returning it.
    opener.current = active instanceof HTMLElement && active !== document.body ? active : null
    setTyped(dir)
    setWrong(undefined)
  }

  const closeGoto = () => {
    asked.current = null
    setTyped(undefined)
    setWrong(undefined)
  }

  // Whether the field was there on the last render, so that the keyboard is
  // handed over once each way rather than on every render.
  const wasEditing = useRef(false)
  // The field and the ✎ replace each other, and neither exists while the
  // other does — so the keyboard cannot be moved by whatever opened or closed
  // it, only afterwards, from here.
  useEffect(() => {
    if (editing) {
      field.current?.select()
    } else if (wasEditing.current) {
      // The row the chord was pressed on can have gone while the field was
      // open — a successful goto replaces every row in the table — and
      // focusing a detached element puts the keyboard back on the document.
      const previous = opener.current
      if (previous?.isConnected === true) previous.focus()
      else goingTo.current?.focus()
    }
    wasEditing.current = editing
  }, [editing])

  /**
   * The path a goto is waiting on an answer about, or nothing while no goto
   * is in flight. It is what makes the answer land on the question that is
   * still being asked: see `travel`.
   */
  const asked = useRef<string>(null)

  /**
   * Goes where the field says, if the node will have it.
   *
   * The listing is asked for *before* the pane moves, which is the whole of
   * how a bad path behaves: a directory that cannot be read never becomes the
   * directory on screen, so the table still shows what it showed, the trail
   * still says where it has been, and the node's own words are on the trouble
   * line above. It costs the pane a request — the move reloads the directory
   * like any other, and the second load finds the rows already on screen
   * because the model cached this one.
   *
   * The answer is dropped unless the field is still waiting on that same
   * path. Escape clears what was asked, so a goto abandoned mid-flight cannot
   * navigate afterwards; a second Enter on a different path replaces it, so
   * the slower of two overlapping answers cannot land on top of the faster.
   * Two Enters on the *same* path are one question asked twice: both may
   * arrive, and both say to go to the directory that is by then already on
   * screen, which `push` does not record twice.
   */
  const travel = async () => {
    if (typed === undefined) return
    const path = typed.trim()
    const trouble = pathTrouble(path)
    if (trouble !== undefined) {
      setWrong(trouble)

      return
    }
    asked.current = path
    // Rooted at itself, like every other request this pane makes.
    const answer = await model.list(path, path)
    if (asked.current !== path) return
    asked.current = null
    if (answer === undefined) {
      setWrong('That directory could not be read.')

      return
    }
    setTyped(undefined)
    setWrong(undefined)
    go(path)
  }

  /* --------------------------------------------------------------- copy -- */

  // A refusal lands on the trouble line — a copy that silently did nothing is
  // one the operator pastes the wrong thing after.
  const copy = (text: string) => {
    chooseClipboard()(text).catch((error: unknown) =>
      model.say(error instanceof Error ? error.message : 'Could not copy to the clipboard'),
    )
  }

  /* ------------------------------------------------------------- upload -- */

  // One file waiting on "replace it?", holding the resolver of the upload loop
  // that is paused on the answer — per name, because a choice can carry
  // several files and only some of them collide.
  const [replacing, setReplacing] = useState<Replacing>()

  const upload = async (into: string, dropped: { files: File[]; folders: string[] }) => {
    // Rooted at the directory on screen, which contains `into`: a row of this
    // table, or the table's own root, which is that directory itself.
    await model.upload(dir, into, dropped, (name) =>
      new Promise<boolean>((resolve) => setReplacing({ name, resolve })).finally(() =>
        setReplacing(undefined),
      ),
    )
  }

  // The picker behind the header's `Upload…` and every directory row's, shared
  // with the rail's tree because both offer the same item. Folders are never
  // among what it answers with — an operating system's file picker does not
  // offer them — so nothing here has to be refused by name.
  const { askUpload, picker } = useUploadPicker(
    (into, files) => void upload(into, { files, folders: [] }),
    dir,
  )

  /* ------------------------------------------------------------- delete -- */

  const [removing, setRemoving] = useState<Removing>()

  const askRemove = async (
    entry: FileEntry,
    path: string,
    opener: RefObject<HTMLButtonElement | null>,
    recoverFocus: () => void,
  ) => {
    if (!entry.dir) {
      setRemoving({ path, name: entry.name, dir: false, opener, recoverFocus })

      return
    }
    // The dialog counts what goes with the folder, so the count has to be
    // asked for before it opens — a recursive delete promised on an unread
    // directory would be a number made up. Rooted at the folder itself, which
    // is where this pane could navigate to anyway.
    const contents = await model.list(path, path)
    if (contents === undefined) return
    setRemoving({ path, name: entry.name, dir: true, contents, opener, recoverFocus })
  }

  const remove = async (recursive: boolean) => {
    if (removing === undefined) return
    const target = removing
    setRemoving(undefined)
    await model.remove(dir, target.path, recursive, target.recoverFocus)
  }

  /* ------------------------------------------------------- rename, mkdir -- */

  const [renaming, setRenaming] = useState<{
    path: string
    name: string
    opener: RefObject<HTMLButtonElement | null>
  }>()

  const rename = async (name: string) => {
    if (renaming === undefined) return
    const target = renaming
    setRenaming(undefined)
    await model.move(dir, target.path, childPath(dir, name))
  }

  const [creating, setCreating] = useState<Creating>()

  const askCreate = (
    folder: string,
    directory: boolean,
    opener: RefObject<HTMLButtonElement | null>,
  ) => {
    // Another create gesture returns to the caller's draft instead of replacing it.
    if (creating !== undefined) {
      creating.input.current?.focus()
      return
    }
    if (folder !== dir) go(folder)
    setCreating({ dir: folder, folder: directory, opener, input: createRef<HTMLInputElement>() })
  }

  const cancelCreate = () => {
    const opener = creating?.opener.current
    setCreating(undefined)
    if (opener?.isConnected) opener.focus()
    else adding.current?.focus()
  }

  const create = async (name: string) => {
    if (creating === undefined) return
    const target = creating
    const path = childPath(target.dir, name)
    if (!(await model.create(target.dir, path, target.folder))) return
    setCreating((previous) => (previous === target ? undefined : previous))
    // The caller may navigate while the filesystem request is in flight.
    if (target.input.current?.isConnected !== true) return
    if (target.folder) {
      go(parentPath(path))
      wantedRow.current = path
    } else {
      onOpen(target.dir, path, 'source', false, true)
    }
  }

  const wantedRow = useRef<string | undefined>(undefined)
  const table = useRef<HTMLTableElement>(null)
  useLayoutEffect(() => {
    const wanted = wantedRow.current
    if (wanted === undefined) return
    const row = [...(table.current?.querySelectorAll<HTMLElement>('[data-file-path]') ?? [])].find(
      (row) => row.dataset.filePath === wanted,
    )
    if (row !== undefined) {
      wantedRow.current = undefined
      row.focus()
      row.scrollIntoView({ block: 'nearest' })
    }
  })

  /** The header's own `+`, where the keyboard goes back from its dialog. */
  const adding = useRef<HTMLButtonElement>(null)

  /* ------------------------------------------------------- drag and drop -- */

  // Which workspace a drag out of this table belongs to, and which one a drop
  // into it has to have come from. The directory on screen is not part of it:
  // two views of one workspace can be looking at different directories and
  // still be the same filesystem.
  const placed = {
    nodeId: model.target.nodeId,
    topicId: model.target.topic.id,
  }

  /**
   * Whether a row on screen is a directory — the only kind of row a drop can
   * land in. Read from the listing the row came from rather than from the
   * collection, which knows a key and not what is behind it.
   */
  const isDirectory = (path: string) => rows.find((one) => one.id === path)?.entry.dir === true

  /** Where a drop would land: the directory of the row, or the one on screen. */
  const landing = (target: DropTarget) => (target.type === 'root' ? dir : String(target.key))

  const drop = async (target: DropTarget, items: DropItem[]) => {
    const into = landing(target)
    const carried = items.filter(isTextDropItem).find((held) => held.types.has(FILE_DRAG_TYPE))
    if (carried !== undefined) {
      // A move within this filesystem, decided on the payload itself. What the
      // highlight was drawn from is the drag this page started; a drag wearing
      // this type that came from another tab, or from a page that is not this
      // one at all, is only readable here, at the drop.
      const dragged = parseFileDrag(await carried.getText(FILE_DRAG_TYPE))
      if (dragged === undefined || !acceptsFileDrag(dragged, { ...placed, dir: into })) return
      const to = childPath(into, baseName(dragged.path))
      await model.move(moveRoot(dragged, 'browser', dir, into), dragged.path, to)

      return
    }

    const folders = items.filter(isDirectoryDropItem).map((folder) => folder.name)
    const files = await Promise.all(items.filter(isFileDropItem).map((file) => file.getFile()))
    if (files.length === 0 && folders.length === 0) {
      // A drag from somewhere else in the browser — a selection, a link. The
      // table took it as a target because the browser would not say what was
      // on it until now, so the refusal is said rather than swallowed.
      model.say('only files can be dropped here.')

      return
    }
    await upload(into, { files, folders })
  }

  const { dragAndDropHooks } = useDragAndDrop({
    getItems: (keys) =>
      [...keys].map((key) => ({
        [FILE_DRAG_TYPE]: serialiseFileDrag({ ...placed, path: String(key), view: 'browser' }),
      })),
    // Moving is all this can do: the node renames, and there is no route that
    // copies a file into a second place on the same machine.
    getAllowedDropOperations: () => ['move'],
    onDragStart: (event) => {
      const [key] = [...event.keys]
      if (key !== undefined) fileDragStarted({ ...placed, path: String(key), view: 'browser' })
    },
    onDragEnd: () => fileDragEnded(),
    // Everything is offered to `getDropOperation`, which is the one place that
    // decides — the same arrangement as the tree, for the same reason: the
    // browser will not say whether a drag from outside carries files until it
    // is dropped, so narrowing by type here would refuse real uploads.
    acceptedDragTypes: 'all',
    getDropOperation: (target, types, allowed) => {
      // Only into a folder: between two rows is not a place on a filesystem,
      // and a file is not a directory to land in.
      if (target.type === 'item') {
        if (target.dropPosition !== 'on') return 'cancel'
        if (!isDirectory(String(target.key))) return 'cancel'
      }
      if (types.has(FILE_DRAG_TYPE)) {
        const dragged = fileDragInFlight()
        if (dragged === undefined) return 'cancel'
        if (!acceptsFileDrag(dragged, { ...placed, dir: landing(target) })) return 'cancel'

        return allowed.includes('move') ? 'move' : 'cancel'
      }

      // A drag from outside the page: an upload, which takes a copy of
      // whatever it came from and leaves it where it was. Nothing here can
      // honour a source that will only be moved or linked from.
      return allowed.includes('copy') ? 'copy' : 'cancel'
    },
    // One handler for both, rather than `onRootDrop` and `onItemDrop`: React
    // Aria refuses a drag that started inside the collection on its root, and
    // an entry that can be dragged into a folder has to be draggable back out
    // of it.
    onDrop: (event) => {
      // Reading a dropped item is the browser's answer and can fail — a file
      // gone from the disk between the drag and the drop. It lands on the
      // trouble line, where every other gesture's refusal lands.
      drop(event.target, event.items).catch((error: unknown) =>
        model.say(error instanceof Error ? error.message : 'the drop could not be read'),
      )
    },
  })

  /* ----------------------------------------------------------- the table -- */

  // Every row's `⋯`, so a key pressed on one can be told from a key pressed on
  // the row it sits in. See `menuHasTheKeyboard`.
  const triggers = useRef(new Set<HTMLElement>()).current

  const actions: EntryActions = {
    onOpen: (path, face) => onOpen(dir, path, face),
    onDownload: (path, name) => void model.download(dir, path, name),
    onAskRename: (entry, path, opener) => setRenaming({ path, name: entry.name, opener }),
    onAskFolder: (folder, opener) => askCreate(folder, true, opener),
    onAskFile: (folder, opener) => askCreate(folder, false, opener),
    creationActive: creating !== undefined,
    onCopy: copy,
    onAskDelete: (entry, path, opener, recoverFocus) =>
      void askRemove(entry, path, opener, recoverFocus),
    onAskUpload: askUpload,
  }

  const activate = (path: string, entry: FileEntry) => {
    if (menuHasTheKeyboard(triggers)) return
    // Stepping into a folder is a place visited, like every other move: it is
    // what back is for.
    if (entry.dir) go(path)
    else onOpen(dir, path, undefined, true)
  }

  const up = parentPath(dir)
  const atTop = up === dir
  const trail = crumbs(dir)

  // A path deep enough to overflow overflows on the left, where the crumbs
  // nobody is looking for are: the directory itself is the last of them, and
  // it is the one that has to be on screen without being scrolled to. Redone
  // when the field closes as well, because the trail is a new element then.
  const crumbRow = useRef<HTMLElement>(null)
  // Before the paint rather than after it: an effect that scrolled afterwards
  // would show the trail at its left edge for a frame every time the browser
  // moved, which reads as the path jumping.
  // biome-ignore lint/correctness/useExhaustiveDependencies: these two are why the trail is redrawn, not values the body reads
  useLayoutEffect(() => {
    const row = crumbRow.current
    if (row !== null) row.scrollLeft = row.scrollWidth
  }, [dir, editing])

  /**
   * The pane's own chords, on the section so that they answer wherever the
   * keyboard is inside it and nowhere else — a terminal in another tab keeps
   * every key it has.
   *
   * Alt+← and Alt+→ are the browser's own back and forward, which is why they
   * are preventDefault'd: without that a step back through the trail would
   * also take the page out of the app. They are the same chord on every
   * platform, macOS included — Chromium's macOS back is ⌘←, so nothing is
   * taken there, and in Electron the window has no history to lose. Ctrl+L and
   * ⌘L are the address bar for the same reason, and this is a path field, so
   * the chord means here what it means there.
   *
   * Nothing fires while the path field is open, Ctrl+L included: Alt+← in a
   * text field is a word backwards, and taking that away would make the field
   * the one place in the app where editing a path does not work — and the
   * chord that opens the field would otherwise throw away a half-typed path
   * to prefill it with the directory again.
   */
  const chord = (event: ReactKeyboardEvent<HTMLElement>) => {
    if (editing) return
    // Lower-cased because the key is `L` while shift is down, and a shifted
    // Ctrl+L is the same chord as far as anybody pressing it is concerned.
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'l') {
      event.preventDefault()
      openGoto()

      return
    }
    if (!event.altKey) return
    if (event.key === 'ArrowLeft') {
      event.preventDefault()
      step(back(history))
    } else if (event.key === 'ArrowRight') {
      event.preventDefault()
      step(forward(history))
    }
  }

  return (
    <section
      aria-label="File browser"
      className="flex min-h-0 flex-1 flex-col bg-card"
      onKeyDown={chord}
    >
      <header className="flex shrink-0 items-center gap-1.5 border-b border-line px-2 py-1.5">
        {editing ? (
          <div className="min-w-0 flex-1">
            <Field control label="Go to" helper={wrong ?? PATH_HELPER} wrong={wrong !== undefined}>
              <Input
                ref={field}
                aria-label="Go to"
                value={typed}
                onChange={(event) => {
                  setTyped(event.target.value)
                  setWrong(undefined)
                }}
                onKeyDown={(event) => {
                  if (event.key === 'Enter') void travel()
                  else if (event.key === 'Escape') closeGoto()
                }}
              />
            </Field>
          </div>
        ) : (
          <>
            <IconButton
              label="Back"
              tooltip={null}
              disabled={!canBack(history)}
              onClick={() => step(back(history))}
            >
              ←
            </IconButton>
            <IconButton
              label="Forward"
              tooltip={null}
              disabled={!canForward(history)}
              onClick={() => step(forward(history))}
            >
              →
            </IconButton>
            <IconButton label="Up one folder" disabled={atTop} onClick={() => go(up)}>
              ↑
            </IconButton>
            {/*
              The absolute path, one button per ancestor. It is the one fact the
              pane cannot be read without — the rows say what is in a directory
              and nothing else says which one — and every segment of it is a
              directory that exists, so the trail doubles as the way up through
              them. It scrolls sideways on its own rather than pushing the page
              wide, because a path deep enough to overflow is normal and a page
              that scrolls horizontally is not.
            */}
            <nav ref={crumbRow} aria-label="Path" className="min-w-0 flex-1 overflow-x-auto">
              <ol className="flex items-center gap-0.5 whitespace-nowrap font-mono text-xs">
                {trail.map((crumb, index) => (
                  <li key={crumb.path} className="flex items-center gap-0.5">
                    {index > 1 ? (
                      <span aria-hidden="true" className="text-fainter">
                        /
                      </span>
                    ) : null}
                    {index === trail.length - 1 ? (
                      // The last crumb is the directory on screen: a fact,
                      // not a control. Somewhere it would take you is the one
                      // thing a button here cannot offer, and the ✎ beside
                      // the trail is the single way into the path field.
                      <span aria-current="page" className="px-0.5 text-ink">
                        {crumb.name}
                      </span>
                    ) : (
                      <button
                        type="button"
                        className="cursor-pointer rounded border-0 bg-transparent px-0.5 font-mono
                          text-xs text-ink-2 hover:bg-wash-2 hover:text-ink"
                        onClick={() => go(crumb.path)}
                      >
                        {crumb.name}
                      </button>
                    )}
                  </li>
                ))}
              </ol>
            </nav>
            <IconButton label="Go to a directory" ref={goingTo} onClick={openGoto}>
              ✎
            </IconButton>
            <IconButton label="Upload…" onClick={() => askUpload(dir)}>
              ⬆
            </IconButton>
            <Menu.Root modal={false}>
              <Menu.Trigger
                render={
                  <IconButton label="New file or folder" ref={adding}>
                    ＋
                  </IconButton>
                }
              />
              <Surface width="w-40" finalFocus={creating === undefined}>
                <Menu.Item className={item} onClick={() => askCreate(dir, false, adding)}>
                  New file
                </Menu.Item>
                <Menu.Item className={item} onClick={() => askCreate(dir, true, adding)}>
                  New folder
                </Menu.Item>
              </Surface>
            </Menu.Root>
            <IconButton label="Refresh files" onClick={load}>
              ↻
            </IconButton>
          </>
        )}
        {/*
          Mounted whichever half of the header is on screen: the path field
          replaces the buttons, and an input that went with them would never
          see files chosen while it was open.
        */}
        {picker}
      </header>

      {trouble === undefined ? null : <Notice severity="error">{trouble}</Notice>}

      <Scrolled className="flex-1" axis="both">
        <Table
          ref={table}
          aria-label="Files"
          // No selection, exactly like the tree: a click or Enter on a row
          // acts on it, and there is nothing to pick out first. React Aria's
          // single-selection mode looked closer to a file manager and is not —
          // it takes the toggle behaviour, where a click navigates while
          // nothing is selected, a double-click never reaches the action at
          // all, and Enter goes dead on a row that Space has selected.
          selectionMode="none"
          // Tab, like the tree. The arrow keys walk rows and then cells;
          // this is what makes Tab step from a focused cell into what is in
          // it rather than out of the table altogether, which is the only way
          // the `⋯` — and so Rename, Delete and the rest — is reachable
          // without a pointer. Measured: with the default, Enter on that
          // button does nothing at all.
          keyboardNavigationBehavior="tab"
          // Client side, over a listing that is already whole: sorting a
          // directory is not a request, and the node's order — by name — is
          // what the table opens on. `arranged` keeps directories first in
          // every column.
          sortDescriptor={sorting}
          onSortChange={onSorting}
          onRowAction={(key) => {
            const found = rows.find((one) => one.id === String(key))
            if (found !== undefined) activate(found.id, found.entry)
          }}
          dragAndDropHooks={dragAndDropHooks}
          // The whole table is the directory's own drop zone: a drop that
          // lands on none of the rows lands in the directory they are all in.
          className={({ isDropTarget }) =>
            `w-full border-collapse text-xs${
              isDropTarget ? ' bg-accent/10 outline-1 outline-accent' : ''
            }`
          }
        >
          <TableHeader>
            <Column isRowHeader allowsSorting id="name" className={head}>
              Name
            </Column>
            <Column allowsSorting id="size" className={`${head} w-24 text-right`}>
              Size
            </Column>
            <Column allowsSorting id="modified" className={`${head} w-48`}>
              Modified
            </Column>
            {/* What git says about the row, in its own narrow column — the
                tree draws the same letter beside the name, which a table with
                a Name column of its own has no room for. */}
            <Column id="status" className={`${head} w-10`}>
              Git
            </Column>
            {/* The `⋯` column. Named for screen readers and blank on screen:
                a heading over a column of menus says nothing a menu does not. */}
            <Column id="actions" className={`${head} w-8`}>
              <span className="sr-only">Actions</span>
            </Column>
          </TableHeader>

          <TableBody
            renderEmptyState={() => (
              <p className="px-2 py-2 text-xs text-faint">{nothing(list, refused === dir)}</p>
            )}
          >
            {creating === undefined || creating.dir !== dir ? null : (
              <Row id={`${dir}\0creating`} textValue={creating.folder ? 'New folder' : 'New file'}>
                <Cell className="px-2 py-1">
                  <CreationInput creating={creating} onCancel={cancelCreate} onSubmit={create} />
                </Cell>
                <Cell />
                <Cell />
                <Cell />
                <Cell />
              </Row>
            )}
            <Collection items={rows} dependencies={[dir, creating]}>
              {(item) => (
                <EntryRow
                  id={item.id}
                  entry={item.entry}
                  root={dir}
                  actions={actions}
                  triggers={triggers}
                />
              )}
            </Collection>
          </TableBody>
        </Table>

        {list?.truncated === true ? (
          <p className="px-2 py-1 text-2xs text-bad-ink">{truncated()}</p>
        ) : null}
      </Scrolled>

      {renaming === undefined ? null : (
        <NameDialog
          title="Rename"
          subtitle={renaming.path}
          label="New name"
          action="Rename"
          initial={renaming.name}
          opener={renaming.opener}
          onCancel={() => setRenaming(undefined)}
          onSubmit={(name) => void rename(name)}
        />
      )}

      {removing === undefined ? null : (
        <RemoveDialog
          removing={removing}
          onCancel={() => setRemoving(undefined)}
          onRemove={(recursive) => void remove(recursive)}
        />
      )}

      {/* An upload that collides while Rename or Remove is open waits for that dialog to close. */}
      {replacing === undefined || renaming !== undefined || removing !== undefined ? null : (
        <ReplaceDialog replacing={replacing} />
      )}
    </section>
  )
}

/** One column heading, which is the whole of this table's chrome. */
const head = `sticky top-0 z-10 border-b border-line bg-card px-2 py-1 text-left text-2xs
  font-normal tracking-wide text-faint uppercase outline-none`

/**
 * One entry: an icon and its name, its size when it has one, when it last
 * changed, and what git says about it. A directory is activated to go into it,
 * a file to open it in a tab.
 *
 * The `⋯` and the right-click menu carry the same items the tree's rows do —
 * they are literally the same component — because an operator who learned the
 * menu in the rail should find it here rather than find it missing.
 */
function EntryRow({
  id: path,
  entry,
  root,
  actions,
  triggers,
}: {
  id: string
  entry: FileEntry
  root: string
  actions: EntryActions
  triggers: Set<HTMLElement>
}) {
  // The `⋯` itself, because the menu item that opens the delete dialog is gone
  // by the time the dialog gives the keyboard back — see Modal.
  const dots = useRef<HTMLButtonElement>(null)
  const holdDots = useCallback(
    (node: HTMLButtonElement | null) => {
      if (dots.current !== null) triggers.delete(dots.current)
      dots.current = node
      if (node !== null) triggers.add(node)
    },
    [triggers],
  )

  return (
    <Row
      id={path}
      data-file-path={path}
      textValue={entry.name}
      className={({ isFocusVisible, isDropTarget, isDragging }) =>
        `group cursor-pointer border-b border-line/50 outline-none hover:bg-wash${
          isFocusVisible ? ' ring-1 ring-accent ring-inset' : ''
        }${isDropTarget ? ' bg-accent/10 outline-1 outline-accent' : ''}${
          isDragging ? ' opacity-50' : ''
        }`
      }
    >
      <Cell className="max-w-0 px-2 py-1 outline-none">
        {/*
          The right-click half. React Aria owns row activation, so this is a
          native, nonfocusable name surface. Base UI composes its ref and
          pointer handlers onto that span rather than adding another
          interactive root.
        */}
        <ContextMenu.Root>
          <ContextMenu.Trigger
            render={<span className="flex min-w-0 items-center gap-1.5 font-mono text-ink-2" />}
          >
            <FileIcon name={entry.name} dir={entry.dir} dimmed={entry.ignored} />
            {/* A gitignored entry is muted like VSCode mutes one — still a row,
                still clickable, just visibly not part of what the repository
                keeps. */}
            <span className={`min-w-0 truncate${entry.ignored ? ' text-faint' : ''}`}>
              {entry.name}
            </span>
            {entry.symlink ? (
              <span aria-hidden="true" className="shrink-0 text-2xs text-fainter">
                ⇢
              </span>
            ) : null}
          </ContextMenu.Trigger>

          <Surface width="w-40" finalFocus={!actions.creationActive}>
            <EntryMenuItems
              entry={entry}
              path={path}
              root={root}
              opener={dots}
              recoverFocus={noRecovery}
              actions={actions}
            />
          </Surface>
        </ContextMenu.Root>
      </Cell>

      {/* A directory's size is the size of the directory file itself, which is
          a fact about the filesystem rather than about the work in it. */}
      <Cell className="px-2 py-1 text-right font-mono text-faint tabular-nums outline-none">
        {entry.dir ? '' : humanSize(entry.size)}
      </Cell>

      {/* The column's own format, with the full local timestamp behind it —
          a column of dates is compared downwards, and a tooltip is where the
          seconds and the timezone go. `tabular-nums` because `stamp` pads
          every one of these to the same twelve characters and proportional
          digits would undo that. */}
      <Cell className="px-2 py-1 whitespace-nowrap text-faint tabular-nums outline-none">
        <span title={when(entry.modTime)}>{stamp(entry.modTime)}</span>
      </Cell>

      {/* The same mark the tree draws, in the letters `git status` has always
          used. A directory carries the strongest status below it, so a change
          deep in a tree shows on the folder. Clean, unreadable and outside a
          work tree are all one blank cell. */}
      <Cell className="px-2 py-1 outline-none">
        <StatusMark name={entry.name} status={entry.status} />
      </Cell>

      <Cell className="px-1 py-1 outline-none">
        <div className="flex items-center gap-0.5">
          {/* Beside the `⋯` rather than beside the name: the name cell is the
              row's header, so a glyph in it is read out with the file's name
              every time the row is announced. */}
          <DragHandle />

          {/*
            The `⋯` half, and the keyboard's way in. A sibling root rather than
            a nested one: a menu inside a context menu's root would be read as
            its submenu.
          */}
          <Menu.Root modal={false}>
            <Menu.Trigger
              nativeButton
              render={
                <IconButton
                  label={`Actions for ${entry.name}`}
                  tooltip={null}
                  ref={holdDots}
                  className="opacity-0 focus:opacity-100 group-focus-within:opacity-100
                group-hover:opacity-100"
                >
                  ⋯
                </IconButton>
              }
            />

            <Surface width="w-40" finalFocus={!actions.creationActive}>
              <EntryMenuItems
                entry={entry}
                path={path}
                root={root}
                opener={dots}
                recoverFocus={noRecovery}
                actions={actions}
              />
            </Surface>
          </Menu.Root>
        </div>
      </Cell>
    </Row>
  )
}

/**
 * The tree has to move React Aria's focus off a row before deleting it,
 * because its rows nest and the keys under the one going away go with it. A
 * table's rows do not nest: React Aria's table moves the focus itself when a
 * row leaves the collection, and there is nothing here to do about it.
 */
function noRecovery() {}

/**
 * What stands in for the rows when there are none: a directory nobody has
 * asked about yet, one that came back empty, and one that could not be read.
 *
 * The third is why this is not a ternary on `list`. A browser tab remembers
 * the directory it was left in, and the directory can be gone by the next
 * visit — deleted by an agent, or on the other side of a sandbox that has been
 * rebuilt — so the pane opens on a listing that will never arrive. "loading…"
 * there is a spinner that never stops. What the node actually said is on the
 * trouble line above; this says only that the waiting is over.
 */
function nothing(list: FileList | undefined, refused: boolean): string {
  if (list !== undefined) return 'empty'

  return refused ? 'This directory could not be read.' : 'loading…'
}
