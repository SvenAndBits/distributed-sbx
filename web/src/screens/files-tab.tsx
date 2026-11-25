import { ContextMenu } from '@base-ui/react/context-menu'
import { Menu } from '@base-ui/react/menu'
import {
  createRef,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import {
  Button as AriaButton,
  Collection,
  type DragAndDropHooks,
  type DropItem,
  type DropTarget,
  isDirectoryDropItem,
  isFileDropItem,
  isTextDropItem,
  type Key,
  Tree,
  TreeItem,
  TreeItemContent,
  type TreeState,
  useDragAndDrop,
} from 'react-aria-components'

import type { FileEntry, FileList } from '../api/protocol.ts'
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
import { baseName, childPath, ordered, parentPath } from '../ui/files.ts'
import { ShortcutHint } from '../ui/hotkeys.tsx'
import { IconButton } from '../ui/kit.tsx'
import { item, Surface } from '../ui/menu.tsx'
import { Notice } from '../ui/notice.tsx'
import { Scrolled } from '../ui/scroll-area.tsx'
import { Tooltip } from '../ui/tooltip.tsx'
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
 * The file browser in the rail: a lazy tree of the selected topic's directory,
 * drawn over the workspace's filesystem model.
 *
 * What is on the machine — the listings, and every mutation of them — belongs
 * to `files-model.ts`, above the rail, so it outlives this component and can
 * be looked at from more than one place. What is here is the tree: which
 * folders are open, which row a menu belongs to, and the dialogs that ask
 * before something is destroyed or replaced.
 *
 * It refreshes on expand, after any mutation, and by the button in its header
 * — never on the 2-second poll, which would walk a directory on every node
 * every two seconds for nobody. What is on screen is therefore as fresh as
 * the last thing the operator did to it, and the button is the answer when an
 * agent has been writing underneath.
 *
 * The mutations are deliberately few: drop a file on a folder to upload it or
 * choose one through `Upload…`, drag an entry onto a folder to move it there,
 * and download, rename, create files and folders or delete from a row's menu.
 * New text files open in the editor. Deleting a folder with contents asks for its name
 * typed back, because recursion is the one gesture here whose blast radius is
 * not on screen.
 */

export function FilesTab({
  model,
  memory,
  onOpen,
  onBrowse,
  roots,
  onRoot,
  selectedFile,
}: {
  /**
   * The workspace's filesystem: its listings, and everything that changes
   * them. Rooted, for this tree, at `model.target.root` — the model itself
   * takes the root on every call, because it answers to more than this view.
   */
  model: FilesModel
  /**
   * Which directories are open, per root, owned by the rail so it outlives
   * this component: switching topics and back must not collapse the tree.
   *
   * It stays out of the model on purpose. Which folders are open is a fact
   * about one tree on screen — the model has no tree, and a second view of
   * the same workspace has no folders to open.
   */
  memory: Map<string, Set<string>>
  /**
   * Opens a file in the tab bar beside the terminals. Absent when there is
   * nowhere to open one.
   */
  onOpen?: (path: string, face?: FileFace, preview?: boolean, focusEditor?: boolean) => void
  /**
   * Opens the details view of this workspace in the tab bar, at the directory
   * it was last left at or at this root. Absent for the same reason `onOpen`
   * is.
   */
  onBrowse?: () => void
  roots: string[]
  onRoot: (root: string) => void
  selectedFile?: { path: string }
}) {
  // Fixed for this component's life: the rail rebuilds the tab when the root
  // moves, so that the new root's tree is not drawn under the old one's rows.
  const root = model.target.root
  const boundary = root.replace(/\/+$/, '') || '/'
  // What the rail remembers this tree by: the workspace and the root, the same
  // pair the tab itself is keyed by. Not the root alone — two topics of one
  // project share it, and each VM's folders are its own.
  const remembered = `${model.identity}\0${root}`
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(
    () => memory.get(remembered) ?? new Set(),
  )
  // Collection rows are cached across the hub's poll renders. Keep their
  // dispatcher stable while directing it at the currently selected topic.
  const openRef = useRef(onOpen)
  useLayoutEffect(() => {
    openRef.current = onOpen
  }, [onOpen])
  const open = useCallback(
    (path: string, face?: FileFace, preview?: boolean, focusEditor?: boolean) =>
      openRef.current?.(path, face, preview, focusEditor),
    [],
  )

  // The model rides through a ref for the same reason onOpen does: it must
  // never decide when a fetch happens. A fresh one arrives with every one of
  // the hub's 2-second polls, and the effect below is keyed by where the tree
  // looks and nothing else — a node dropping off the hub is not a reason to
  // walk a directory again, least of all on a machine that just became
  // unreachable. Everything a gesture does goes through `model` directly,
  // where being the current one is exactly what is wanted.
  const modelRef = useRef(model)
  useLayoutEffect(() => {
    modelRef.current = model
  })

  const load = useCallback(
    (dir: string) => {
      void modelRef.current.list(root, dir)
    },
    [root],
  )

  // The root and every directory remembered as open, once on mount. The
  // remembered set can be deep inside the tree; loading it eagerly is what
  // makes coming back to a topic show the tree as it was left.
  const opened = useRef(expanded)
  useEffect(() => {
    load(root)
    for (const dir of opened.current) load(dir)
  }, [load, root])

  useEffect(() => {
    // The selected tab may be outside a manually chosen root. Never expand
    // ancestors outside this tree's request boundary.
    if (
      selectedFile === undefined ||
      !selectedFile.path.startsWith(boundary === '/' ? '/' : `${boundary}/`)
    ) {
      return
    }
    const ancestors: string[] = []
    for (let dir = parentPath(selectedFile.path); dir !== boundary; dir = parentPath(dir)) {
      ancestors.push(dir)
    }
    setExpanded((previous) => {
      const next = new Set([...previous, ...ancestors])
      memory.set(remembered, next)
      return next
    })
    for (const dir of ancestors) load(dir)
  }, [selectedFile, boundary, load, memory, remembered])

  const refresh = () => {
    load(root)
    for (const dir of expanded) load(dir)
  }

  const changeExpanded = (keys: Set<Key>) => {
    // Enter on a row's `⋯` reaches the tree as well, and React Aria answers it
    // by toggling that row: a folder closed as the menu over it opened.
    if (menuHasTheKeyboard(triggers)) return
    const next = new Set([...keys].map(String))
    // Collapsing an ancestor retires its draft, including a pending request.
    // Re-expanding must not reuse that request's ref for a fresh input.
    if (creating !== undefined) {
      for (
        let dir = creating.dir.replace(/\/+$/, '') || '/';
        dir !== boundary;
        dir = parentPath(dir)
      ) {
        if (!next.has(dir)) {
          setCreating(undefined)
          break
        }
      }
    }
    for (const path of next) {
      // Refresh on expand: what is behind a closed folder may have changed
      // since it was last open, and expanding is the moment somebody looks.
      if (!expanded.has(path)) load(path)
    }
    memory.set(remembered, next)
    setExpanded(next)
  }

  /** Opens a folder, so that what has just landed in it is on screen. */
  const show = (dir: string) => {
    if (dir === root) return
    // A functional update rather than one over the set captured when the
    // gesture began: the round trips since are time in which the operator can
    // have expanded something.
    setExpanded((previous) => {
      if (previous.has(dir)) return previous
      const next = new Set(previous)
      next.add(dir)
      memory.set(remembered, next)

      return next
    })
  }

  /**
   * Forgets what a path that is no longer there left open, and — when it went
   * because it was renamed — carries that open state to its new name.
   */
  const prune = (path: string, renamedTo?: string) => {
    const inside = (dir: string) => dir === path || dir.startsWith(`${path}/`)
    setExpanded((previous) => {
      const next = new Set([...previous].filter((dir) => !inside(dir)))
      if (renamedTo !== undefined && previous.has(path)) next.add(renamedTo)
      memory.set(remembered, next)

      return next
    })
  }

  /* ------------------------------------------------------------- upload -- */

  // One file waiting on "replace it?", holding the resolver of the upload
  // loop that is paused on the answer. A queue in state rather than a
  // window.confirm, so the dialog can say what it is about to do in the app's
  // own words — and per name, because a drop can carry several files and only
  // some of them collide.
  const [replacing, setReplacing] = useState<Replacing>()

  const upload = async (dir: string, dropped: { files: File[]; folders: string[] }) => {
    await model.upload(root, dir, dropped, (name) =>
      new Promise<boolean>((resolve) => setReplacing({ name, resolve })).finally(() =>
        setReplacing(undefined),
      ),
    )
    // Landing a file in a closed folder and showing nothing would look like a
    // drop that did not work, so the folder opens on what it received.
    show(dir)
  }

  // The picker behind the header's `Upload…` and every directory row's, shared
  // with the browser tab because both offer the same item.
  const { askUpload, picker } = useUploadPicker(
    (dir, files) => void upload(dir, { files, folders: [] }),
    root,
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
    // directory would be a number made up.
    const contents = await model.list(root, path)
    if (contents === undefined) return
    setRemoving({ path, name: entry.name, dir: true, contents, opener, recoverFocus })
  }

  const remove = async (recursive: boolean) => {
    if (removing === undefined) return
    const target = removing
    setRemoving(undefined)
    await model.remove(root, target.path, recursive, () => {
      target.recoverFocus()
      prune(target.path)
    })
  }

  /* ------------------------------------------------------- rename, mkdir -- */

  const [renaming, setRenaming] = useState<{
    path: string
    name: string
    opener: RefObject<HTMLButtonElement | null>
  }>()

  const rows = useRef(new Map<string, HTMLElement>()).current
  const reveal = useRef<string | undefined>(undefined)
  useLayoutEffect(() => {
    reveal.current = selectedFile?.path
    const row = selectedFile === undefined ? undefined : rows.get(selectedFile.path)
    // A selected file can still be waiting for its ancestors to load. The
    // row registration below completes that reveal when it reaches the DOM.
    if (row !== undefined) {
      row.scrollIntoView({ block: 'nearest', inline: 'nearest' })
      reveal.current = undefined
    }
  }, [selectedFile, rows])
  // Every row's `⋯`, so that a key pressed on one can be told from a key
  // pressed on the row it sits in. See `menuHasTheKeyboard`.
  const triggers = useRef(new Set<HTMLElement>()).current
  // The row that should take the keyboard as soon as it exists, and every
  // row's element by path. A rename replaces the row it was asked from — the
  // collection is keyed by path, so the old key and every DOM node under it go
  // — which leaves the `⋯` the dialog would have handed the keyboard back to
  // nowhere at all.
  const wanted = useRef<string | undefined>(undefined)

  /**
   * Hands the keyboard to the row that was waited for, at the moment it says
   * it exists.
   *
   * Called by the row itself rather than watched for from here: React Aria
   * renders a collection twice and fills a row's ref on the second pass, so
   * the row arrives after the listing that carries it, and a ref is not
   * something an effect can wait on.
   */
  const offerKeyboard = useCallback((path: string, node: HTMLElement) => {
    if (wanted.current !== path) return
    wanted.current = undefined
    // The row, not its `⋯`: this is the tree's own focus, so the arrow keys
    // work from the renamed entry the way they worked from the old one, and
    // React Aria adopts it as the collection's focused key on the way in.
    node.focus()
  }, [])

  const rowArrived = useCallback(
    (path: string, node: HTMLElement) => {
      // Only the latest selection may scroll a lazily loaded row into view;
      // later polls and manual scrolling must not keep snapping back to it.
      if (reveal.current === path) {
        node.scrollIntoView({ block: 'nearest', inline: 'nearest' })
        reveal.current = undefined
      }
      offerKeyboard(path, node)
    },
    [offerKeyboard],
  )

  // Stop waiting for a row the tree is never going to show: the directory it
  // would be in has been read, and the name is not in it.
  useEffect(() => {
    const path = wanted.current
    if (path === undefined) return
    const held = model.lists.get(parentPath(path))
    if (held?.entries.some((entry) => entry.name === baseName(path)) === false) {
      wanted.current = undefined
    }
  }, [model.lists])

  // Folders that were open and are not there any more stop being open. A
  // directory dragged out of this tree and into the browser tab is moved by
  // the pane that took the drop, so nothing here saw it go — and the refresh
  // button walks every open folder, which would then ask the node for a
  // directory that no longer exists and put its refusal on the trouble line.
  // Only judged where the parent has actually been read: an open folder whose
  // parent listing is not in memory is not evidence of anything.
  useEffect(() => {
    setExpanded((previous) => {
      const kept = [...previous].filter((dir) => {
        const held = model.lists.get(parentPath(dir))

        return held === undefined || held.entries.some((entry) => entry.name === baseName(dir))
      })
      if (kept.length === previous.size) return previous
      const next = new Set(kept)
      memory.set(remembered, next)

      return next
    })
  }, [model.lists, memory, remembered])

  /**
   * Moves one entry, and brings the tree with it: what was open under the old
   * path is open under the new one, and the keyboard lands on the row that
   * replaces the one the gesture started on. Renaming and dropping onto a
   * folder are the same move — only the destination differs.
   *
   * `within` is what the move is rooted at, which is this tree's own root for
   * everything it does to itself and something wider for a drop that came from
   * the browser tab — see `moveRoot`.
   */
  const relocate = async (path: string, to: string, within: string): Promise<boolean> => {
    const reopen = expanded.has(path)
    if (!(await model.move(within, path, to))) return false
    prune(path, to)
    // The listing under the old name went with it; a folder that was open
    // stays open, so what is under the new name has to be read.
    if (reopen) load(to)
    wanted.current = to
    // Usually the row is still to come — the listing that carries it is in the
    // same batch as this — but a commit that has already happened would leave
    // nothing to wait for, so the one that is there is taken now.
    const already = rows.get(to)
    if (already !== undefined) offerKeyboard(to, already)

    return true
  }

  const rename = async (name: string) => {
    if (renaming === undefined) return
    const target = renaming
    setRenaming(undefined)
    await relocate(target.path, childPath(parentPath(target.path), name), root)
  }

  const [creating, setCreating] = useState<Creating>()

  const askCreate = (dir: string, folder: boolean, opener: RefObject<HTMLButtonElement | null>) => {
    // Preserve a visible draft. A collapsed/deleted parent has unmounted its input.
    if (creating?.input.current?.isConnected === true) {
      creating.input.current.focus()
      return
    }
    show(dir)
    load(dir)
    setCreating({ dir, folder, opener, input: createRef<HTMLInputElement>() })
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
    // The caller may switch roots or collapse this branch during the request.
    if (target.input.current?.isConnected !== true) return
    for (let dir = parentPath(path); dir !== boundary; dir = parentPath(dir)) show(dir)
    if (!target.folder && openRef.current !== undefined) {
      open(path, 'source', false, true)
    } else {
      wanted.current = path
      const row = rows.get(path)
      if (row !== undefined) offerKeyboard(path, row)
    }
  }

  /** The header's own `+`, where the keyboard goes back from its dialog. */
  const adding = useRef<HTMLButtonElement>(null)

  /* --------------------------------------------------------------- copy -- */

  // A refusal lands on the trouble line — a copy that silently did nothing is
  // one the operator pastes the wrong thing after.
  const copy = (text: string) => {
    chooseClipboard()(text).catch((error: unknown) =>
      model.say(error instanceof Error ? error.message : 'Could not copy to the clipboard'),
    )
  }

  /* ------------------------------------------------------- drag and drop -- */

  // Which workspace a drag out of this tree belongs to, and which one a drop
  // into it has to have come from. The root is not part of it: two views of
  // one workspace can be rooted differently and still be the same filesystem.
  const placed = {
    nodeId: model.target.nodeId,
    topicId: model.target.topic.id,
  }

  /**
   * Whether a row on screen is a directory — the only kind of row a drop can
   * land in. Read from the listing the row came from rather than from the
   * collection, which knows a key and not what is behind it.
   */
  const isDirectory = (path: string) =>
    model.lists
      .get(parentPath(path))
      ?.entries.some((entry) => entry.dir && entry.name === baseName(path)) === true

  /** Where a drop would land: the directory of the row, or the tree's root. */
  const landing = (target: DropTarget) => (target.type === 'root' ? root : String(target.key))

  const drop = async (target: DropTarget, items: DropItem[]) => {
    const dir = landing(target)
    const carried = items.filter(isTextDropItem).find((held) => held.types.has(FILE_DRAG_TYPE))
    if (carried !== undefined) {
      // A move within this filesystem, decided on the payload itself. What
      // the highlight was drawn from is the drag this page started; a drag
      // wearing this type that came from another tab, or from a page that is
      // not this one at all, is only readable here, at the drop.
      const dragged = parseFileDrag(await carried.getText(FILE_DRAG_TYPE))
      if (dragged === undefined || !acceptsFileDrag(dragged, { ...placed, dir })) return
      const landed = childPath(dir, baseName(dragged.path))
      if (await relocate(dragged.path, landed, moveRoot(dragged, 'tree', root, dir))) show(dir)

      return
    }

    const folders = items.filter(isDirectoryDropItem).map((folder) => folder.name)
    const files = await Promise.all(items.filter(isFileDropItem).map((file) => file.getFile()))
    if (files.length === 0 && folders.length === 0) {
      // A drag from somewhere else in the browser — a selection, a link. The
      // tree took it as a target because the browser would not say what was on
      // it until now, so the refusal is said rather than swallowed.
      model.say('only files can be dropped here.')

      return
    }
    await upload(dir, { files, folders })
  }

  const { dragAndDropHooks } = useDragAndDrop({
    getItems: (keys) =>
      [...keys].map((key) => ({
        [FILE_DRAG_TYPE]: serialiseFileDrag({ ...placed, path: String(key), view: 'tree' }),
      })),
    // Moving is all this can do: the node renames, and there is no route that
    // copies a file into a second place on the same machine.
    getAllowedDropOperations: () => ['move'],
    onDragStart: (event) => {
      const [key] = [...event.keys]
      if (key !== undefined) fileDragStarted({ ...placed, path: String(key), view: 'tree' })
    },
    onDragEnd: () => fileDragEnded(),
    // Everything is offered to `getDropOperation`, which is the one place that
    // decides. The browser will not say whether a drag from outside carries
    // files until it is dropped — only what mime types are on it, which a
    // dragged selection has too — so narrowing by type here would refuse real
    // uploads rather than the drags that have nothing to give.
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
      // honour a source that will only be moved or linked from, so a drag
      // offering neither copy nor anything this tree does is refused.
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

  const tree: TreeContext = {
    root,
    selectedFile: selectedFile?.path,
    lists: model.lists,
    expanded,
    onExpandedChange: changeExpanded,
    onOpen: onOpen === undefined ? undefined : open,
    onCopy: copy,
    onAskUpload: askUpload,
    onDownload: (path, name) => void model.download(root, path, name),
    onAskDelete: (entry, path, opener, recoverFocus) =>
      void askRemove(entry, path, opener, recoverFocus),
    onAskRename: (entry, path, opener) => setRenaming({ path, name: entry.name, opener }),
    onAskFolder: (dir, opener) => askCreate(dir, true, opener),
    onAskFile: (dir, opener) => askCreate(dir, false, opener),
    creating,
    onCreate: create,
    onCancelCreate: cancelCreate,
    rows,
    triggers,
    onRow: rowArrived,
  }

  return (
    // Only the tree scrolls; its root and actions stay within reach.
    <div className="flex min-h-0 flex-1 flex-col">
      <header className="flex shrink-0 items-center gap-1.5 px-3 pt-3 pb-2">
        <FileIcon name={baseName(root)} dir open />
        <Menu.Root modal={false}>
          <Tooltip content={root}>
            <Menu.Trigger
              aria-label="Base directory"
              className="flex min-w-0 flex-1 items-center gap-1 border-0 bg-transparent p-0 font-mono text-xs text-ink-2"
            >
              <span className="truncate">{root}</span>
              <span aria-hidden="true">▾</span>
            </Menu.Trigger>
          </Tooltip>
          <Surface width="max-w-[min(40rem,90vw)]">
            <Menu.RadioGroup value={root} onValueChange={onRoot}>
              {roots.map((path) => (
                <Menu.RadioItem key={path} value={path} className={`${item} break-all font-mono`}>
                  <span className="w-3 shrink-0">
                    <Menu.RadioItemIndicator>✓</Menu.RadioItemIndicator>
                  </span>
                  <span className="min-w-0 flex-1">{path}</span>
                </Menu.RadioItem>
              ))}
            </Menu.RadioGroup>
          </Surface>
        </Menu.Root>
        <Menu.Root modal={false}>
          <Menu.Trigger
            render={
              <IconButton label="Add files or folder" ref={adding}>
                ＋
              </IconButton>
            }
          />
          <Surface width="w-40" finalFocus={creating === undefined}>
            <Menu.Item className={item} onClick={() => askUpload(root)}>
              Upload…
            </Menu.Item>
            <Menu.Item className={item} onClick={() => askCreate(root, false, adding)}>
              New file
            </Menu.Item>
            <Menu.Item className={item} onClick={() => askCreate(root, true, adding)}>
              New folder
            </Menu.Item>
          </Surface>
        </Menu.Root>
        {/* The same directories, in a pane wide enough to say what is in
            them. The rail is where files are found; the browser tab is where
            they are looked at. */}
        {onBrowse === undefined ? null : (
          <IconButton
            label="Browse files"
            tooltip={
              <span className="flex items-center gap-2">
                Browse files
                <ShortcutHint id="pane.browseFiles" />
              </span>
            }
            onClick={onBrowse}
          >
            <svg
              aria-hidden="true"
              width="14"
              height="14"
              viewBox="0 0 24 24"
              fill="none"
              stroke="currentColor"
              strokeWidth="1.5"
              strokeLinecap="round"
              strokeLinejoin="round"
            >
              <path d="M14 3h7v7M21 3l-11 11M10 3H5a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-5" />
            </svg>
          </IconButton>
        )}
        <IconButton label="Refresh files" onClick={refresh}>
          ↻
        </IconButton>
        {picker}
      </header>

      {model.trouble === undefined ? null : <Notice severity="error">{model.trouble}</Notice>}

      <Scrolled className="flex-1" content="px-3 pb-3">
        <FileTree tree={tree} dragAndDropHooks={dragAndDropHooks} />
      </Scrolled>

      {/* An upload that collides while Rename or Remove is open waits for that dialog to close. */}
      {replacing === undefined || renaming !== undefined || removing !== undefined ? null : (
        <ReplaceDialog replacing={replacing} />
      )}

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
    </div>
  )
}

/** Everything a row needs from the tab, passed as one bag to keep rows dumb. */
interface TreeContext extends EntryActions {
  creating?: Creating
  onCreate: (path: string) => Promise<void>
  onCancelCreate: () => void
  /** What the tree is rooted at, which is what a relative path is relative to. */
  root: string
  selectedFile?: string
  lists: ReadonlyMap<string, FileList>
  expanded: ReadonlySet<string>
  onExpandedChange: (keys: Set<Key>) => void
  /**
   * Where each row registers its element, by path, so the tab can put the
   * keyboard on a row that only appears after the gesture that made it.
   */
  rows: Map<string, HTMLElement>
  /** Where each row registers its `⋯`. See `menuHasTheKeyboard`. */
  triggers: Set<HTMLElement>
  /**
   * Said by a row as it registers its element, so a row that was waited for
   * can be given the keyboard the moment it is there.
   */
  onRow: (path: string, node: HTMLElement) => void
}

/** One React Aria collection, recursively populated from the listings already in memory. */
function FileTree({
  tree,
  dragAndDropHooks,
}: {
  tree: TreeContext
  dragAndDropHooks: DragAndDropHooks
}) {
  const items = useMemo(
    () => branchItems(tree.root, tree.lists, tree.creating),
    [tree.root, tree.lists, tree.creating],
  )

  return (
    <Tree
      aria-label="Files"
      items={items}
      selectionMode="single"
      // Folders activate on one press without becoming the selected file.
      disabledBehavior="selection"
      disabledKeys={[
        ...(tree.creating === undefined ? [] : [`${tree.creating.dir}\0creating`]),
        ...[...tree.lists].flatMap(([dir, list]) =>
          list.entries.filter((entry) => entry.dir).map((entry) => childPath(dir, entry.name)),
        ),
      ]}
      selectedKeys={tree.selectedFile === undefined ? [] : [tree.selectedFile]}
      onSelectionChange={(keys) => {
        const path = [...keys][0]
        // Only files are selectable; a press on the selected row can clear the set.
        if (path !== undefined) tree.onOpen?.(String(path), undefined, true)
      }}
      keyboardNavigationBehavior="tab"
      dragAndDropHooks={dragAndDropHooks}
      dependencies={[tree.expanded, tree.onOpen, tree.creating]}
      expandedKeys={tree.expanded}
      onExpandedChange={tree.onExpandedChange}
      // The whole tree is the root's drop zone: a drop that lands on none of
      // the rows lands in the directory they are all inside.
      className={({ isDropTarget }) =>
        isDropTarget ? 'rounded bg-accent/10 outline-1 outline-accent' : ''
      }
      renderEmptyState={() => <p className="px-1 text-xs text-faint">loading…</p>}
    >
      {(item) => renderBranchItem(item, tree)}
    </Tree>
  )
}

type BranchItem =
  | { kind: 'entry'; id: string; entry: FileEntry }
  | { kind: 'creating'; id: string; creating: Creating }
  | { kind: 'loading' | 'empty' | 'truncated'; id: string }

/**
 * The keyed collection items for one directory in any loading state. Callers
 * memoize these by the listing map because React Aria caches item objects.
 */
function branchItems(
  dir: string,
  lists: ReadonlyMap<string, FileList>,
  creating?: Creating,
): BranchItem[] {
  const draft: BranchItem[] =
    creating?.dir === dir ? [{ kind: 'creating', id: `${dir}\0creating`, creating }] : []
  const list = lists.get(dir)
  if (list === undefined) {
    // This child keeps an unloaded directory expandable, then appears while
    // its listing is in flight.
    return [...draft, { kind: 'loading', id: `${dir}\0loading` }]
  }

  const items: BranchItem[] = ordered(list.entries).map((entry) => ({
    kind: 'entry',
    id: childPath(dir, entry.name),
    entry,
  }))
  if (list.entries.length === 0 && draft.length === 0)
    items.push({ kind: 'empty', id: `${dir}\0empty` })
  if (list.truncated) items.push({ kind: 'truncated', id: `${dir}\0truncated` })

  return [...draft, ...items]
}

/** Render one keyed collection item, shared by the root and nested branches. */
function renderBranchItem(item: BranchItem, tree: TreeContext) {
  if (item.kind === 'creating') {
    return (
      <TreeItem
        id={item.id}
        textValue={item.creating.folder ? 'New folder' : 'New file'}
        className="flex min-w-0 items-center gap-1 pr-1"
        style={({ level }) => ({ paddingLeft: pad(level - 1) })}
      >
        <TreeItemContent>
          <span className="w-2 shrink-0" />
          <CreationInput
            creating={item.creating}
            onSubmit={tree.onCreate}
            onCancel={tree.onCancelCreate}
          />
        </TreeItemContent>
      </TreeItem>
    )
  }
  if (item.kind === 'entry') {
    return <Row id={item.id} entry={item.entry} tree={tree} />
  }
  if (item.kind === 'loading') {
    return (
      <TreeItem
        id={item.id}
        textValue="loading"
        aria-label="loading"
        isDisabled
        className="py-0.5 text-xs text-faint"
        style={({ level }) => ({ paddingLeft: pad(level - 1) })}
      >
        <TreeItemContent>
          <DragHandle placeholder />
          loading…
        </TreeItemContent>
      </TreeItem>
    )
  }
  if (item.kind === 'empty') {
    return (
      <TreeItem
        id={item.id}
        textValue="empty"
        aria-label="empty"
        isDisabled
        className="py-0.5 font-mono text-2xs text-faint"
        // One level deeper than this branch's own rows: the word stands in for
        // the folder's children, not for a sibling of them.
        style={({ level }) => ({ paddingLeft: pad(level) })}
      >
        <TreeItemContent>
          <DragHandle placeholder />
          empty
        </TreeItemContent>
      </TreeItem>
    )
  }

  const text = truncated()
  return (
    <TreeItem
      id={item.id}
      textValue={text}
      aria-label={text}
      isDisabled
      className="py-0.5 text-2xs text-bad-ink"
      style={({ level }) => ({ paddingLeft: pad(level - 1) })}
    >
      <TreeItemContent>
        <DragHandle placeholder />
        {text}
      </TreeItemContent>
    </TreeItem>
  )
}

/** One nested directory, using the same collection shape as the root. */
function Branch({ dir, tree }: { dir: string; tree: TreeContext }) {
  const items = useMemo(
    () => branchItems(dir, tree.lists, tree.creating),
    [dir, tree.lists, tree.creating],
  )

  return (
    <Collection items={items} dependencies={[tree.expanded, tree.onOpen, tree.creating]}>
      {(item) => renderBranchItem(item, tree)}
    </Collection>
  )
}

/** How far a depth is indented, in px on the row's left padding. */
function pad(depth: number): number {
  return 4 + depth * 14
}

/** Move React Aria's managed focus to a row that will survive this deletion. */
function recoverTreeFocus(state: TreeState<unknown>, path: string) {
  const inside = (key: Key) => String(key).startsWith(`${path}/`)
  const unavailable = (key: Key) =>
    inside(key) ||
    state.selectionManager.isDisabled(key) ||
    state.collection.getItem(key)?.type !== 'item'
  let key = state.collection.getKeyAfter(path)
  while (key !== null && unavailable(key)) {
    key = state.collection.getKeyAfter(key)
  }
  key ??= state.collection.getKeyBefore(path)
  while (key !== null && unavailable(key)) {
    key = state.collection.getKeyBefore(key)
  }
  if (key !== null) {
    state.selectionManager.setFocusedKey(key)
    state.selectionManager.setFocused(true)
  }
}

/**
 * One entry: a directory that expands, or a file. Both carry a `⋯` that is
 * keyboard-reachable — copy, download and delete live on it, and a context menu is
 * the same menu for whoever right-clicks instead. A gesture with no keyboard
 * equivalent is an operation half the people using it cannot perform.
 *
 * Two roots, one item list: a `Menu` hung off the `⋯` and a `ContextMenu` hung
 * off the name. They are separate popups and they cannot both be open, because
 * the press that opens either dismisses whatever was open before it.
 */
function Row({ id: path, entry, tree }: { id: string; entry: FileEntry; tree: TreeContext }) {
  const open = entry.dir && tree.expanded.has(path)
  // Held once so the narrowing survives into the click closures below.
  const opens = tree.onOpen
  // The `⋯` itself, because the menu item that opens the delete dialog is
  // gone by the time the dialog gives the keyboard back — see Modal.
  const dots = useRef<HTMLButtonElement>(null)
  // Held and registered in one: the ref is where a dialog hands the keyboard
  // back, and the registry is how a key pressed here is told from one pressed
  // on the row.
  const menus = tree.triggers
  const holdDots = useCallback(
    (node: HTMLButtonElement | null) => {
      if (dots.current !== null) menus.delete(dots.current)
      dots.current = node
      if (node !== null) menus.add(node)
    },
    [menus],
  )
  // The tab's registry of rows by path. Stable, so React fills it once when
  // the row's node arrives rather than on every render.
  const registry = tree.rows
  const arrived = tree.onRow
  const register = useCallback(
    (node: HTMLElement | null) => {
      if (node === null) {
        registry.delete(path)
      } else {
        registry.set(path, node)
        arrived(path, node)
      }
    },
    [path, registry, arrived],
  )
  const activate = () => {
    if (menuHasTheKeyboard(tree.triggers)) return
    if (!entry.dir) {
      opens?.(path, undefined, true)
      return
    }
    const next = new Set(tree.expanded)
    if (next.has(path)) next.delete(path)
    else next.add(path)
    tree.onExpandedChange(next)
  }
  const items = (recoverFocus: () => void) => (
    <EntryMenuItems
      entry={entry}
      path={path}
      root={tree.root}
      opener={dots}
      recoverFocus={recoverFocus}
      actions={tree}
    />
  )

  return (
    <TreeItem
      ref={register}
      id={path}
      textValue={entry.name}
      aria-label={entry.name}
      hasChildItems={entry.dir}
      onAction={entry.dir || opens !== undefined ? activate : undefined}
      onDoubleClick={() => {
        if (!entry.dir) opens?.(path)
      }}
      data-ignored={entry.ignored || undefined}
      data-status={entry.status}
      className={({ isFocusVisible, isDropTarget, isDragging, isSelected }) =>
        `group relative flex items-center gap-1 rounded py-0.5 pr-1 outline-none hover:bg-wash${
          isFocusVisible ? ' ring-1 ring-accent ring-inset' : ''
        }${isDropTarget ? ' bg-accent/10 outline-1 outline-accent' : ''}${
          isDragging ? ' opacity-50' : ''
        }${isSelected ? ' bg-accent/10' : ''}`
      }
      style={({ level }) => ({ paddingLeft: pad(level - 1) })}
    >
      <TreeItemContent>
        {({ hasChildItems, isExpanded, state }) => {
          const menuItems = items(() => recoverTreeFocus(state, path))

          return (
            <>
              {hasChildItems ? (
                <AriaButton
                  slot="chevron"
                  className="flex w-2 shrink-0 items-center justify-center border-0 bg-transparent p-0
                  text-2xs text-faint outline-none data-[focus-visible]:ring-1 data-[focus-visible]:ring-accent"
                >
                  <span aria-hidden="true">{isExpanded ? '▾' : '▸'}</span>
                </AriaButton>
              ) : (
                <span className="w-2 shrink-0" />
              )}
              {/*
        The right-click half. React Aria owns row activation, so this is a native,
        nonfocusable name surface. Base UI composes its ref and pointer handlers
        onto that span rather than adding another interactive root.
      */}
              <ContextMenu.Root>
                <ContextMenu.Trigger
                  render={
                    <span
                      className="flex min-w-0 flex-1 cursor-pointer items-center gap-1.5 font-mono
                      text-xs text-ink-2"
                    />
                  }
                >
                  <FileIcon name={entry.name} dir={entry.dir} open={open} dimmed={entry.ignored} />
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
                  {/* What git says about the row, in the letter `git status`
                    has always used. A directory carries the strongest status
                    below it, so a change deep in a tree shows on the folder. */}
                  <StatusMark
                    name={entry.name}
                    status={entry.status}
                    className="shrink-0 text-2xs"
                  />
                </ContextMenu.Trigger>

                <Surface width="w-40" finalFocus={tree.creating === undefined}>
                  {menuItems}
                </Surface>
              </ContextMenu.Root>

              <DragHandle />

              {/*
        The `⋯` half, and the keyboard's way in. A sibling root rather than a
        nested one: a menu inside a context menu's root would be read as its
        submenu.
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

                <Surface width="w-40" finalFocus={tree.creating === undefined}>
                  {menuItems}
                </Surface>
              </Menu.Root>
            </>
          )
        }}
      </TreeItemContent>
      {entry.dir ? <Branch dir={path} tree={tree} /> : null}
    </TreeItem>
  )
}
