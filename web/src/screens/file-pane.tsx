import { Radio } from '@base-ui/react/radio'
import { RadioGroup } from '@base-ui/react/radio-group'
import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react'

import { ApiError, type CommittedFile, type HubClient } from '../api/client.ts'
import { downloadThrough } from '../ui/download.ts'
import { FileHeader } from '../ui/file-header.tsx'
import { FilePreview, type FilePreviewState } from '../ui/file-preview.tsx'
import { storedFileViews } from '../ui/file-tabs.ts'
import { type Decided, decide, diffable, editable, sized } from '../ui/file-view.ts'
import { baseName } from '../ui/files.ts'
import { languageFor } from '../ui/highlight.ts'
import { useHotkey } from '../ui/hotkeys.tsx'
import { Modal } from '../ui/kit.tsx'
import { markdownLink, renderMarkdown } from '../ui/markdown.ts'
import type { MergePosition } from '../ui/merge-view.tsx'
import { Notice } from '../ui/notice.tsx'
import { pageCount } from '../ui/pdf-preview.tsx'
import { Scrolled } from '../ui/scroll-area.tsx'
import { useScrollPosition, type ViewPosition } from '../ui/view-position.ts'
import {
  applyReload,
  applySave,
  type DraftOf,
  type Drafts,
  dirty,
  draftKey,
  type Editing,
  edited,
  type FileStore,
  opened,
  overwrite,
  reload,
  restored,
  save,
} from './file-editor.ts'

/** Node whole reads are limited independently of the operator's preview cap. */
const NODE_WHOLE_LIMIT = 32 * 1024 * 1024

/**
 * A file where the terminal usually is: what a file tab shows, and what an
 * operator edits it in.
 *
 * Details are fetched once, on mount — the pane is keyed by the file, so
 * coming back to its tab is what refetches, and there is no polling for a
 * file nobody is looking at. That fetch is also the existence check: a 404
 * means the file was deleted underneath the tab, and the pane hands the fact
 * up so the tab can say so and close, rather than sitting on stale bytes as
 * if nothing happened.
 *
 * A tab with unsaved edits is the exception, and `drafts` is how: the
 * document was lifted out to the screen when the tab was left, so coming back
 * restores what was typed instead of fetching over it. Nothing typed is ever
 * refetched away.
 *
 * Server details select rich previews before any whole read. Text keeps the
 * editor.
 */
export function FilePane({
  api,
  nodeId,
  root,
  path,
  topicId,
  face,
  onGone,
  drafts,
  onDirty,
  onEditor,
  views,
  focusEditor = false,
  fragment,
  onOpenLink,
  onNavigated,
}: {
  api: HubClient
  nodeId: string
  /** What the fetch is confined to — the root the file was opened under. */
  root: string
  path: string
  /**
   * The topic the file belongs to. It rides the request so the node reads it
   * from that topic's VM.
   *
   * A scalar rather than the object the client takes, because it is this
   * effect's dependency: an object rebuilt by the screen would refetch the
   * whole file on every poll round.
   */
  topicId: string
  /**
   * Which face to open on, when the gesture that opened the tab asked for one
   * — Show changes, in the entry menu both file views share. Otherwise the
   * file's own default: a document for markdown, the source for everything
   * else.
   */
  face?: FileFace
  /** The file answered 404: it was deleted on the machine. */
  onGone: () => void
  /** Where an unsaved document waits while its tab is not the one on screen. */
  drafts: Drafts
  /** Whether this file now has unsaved edits, for the marker on its tab. */
  onDirty: (key: string, unsaved: boolean) => void
  /**
   * The way to save from outside the pane — the tab's own menu — or nothing
   * while what is on screen is not a file that can be edited. Handed up on
   * mount and taken back on unmount, so the screen never holds a saver for a
   * pane that is gone.
   */
  onEditor: (editor: { save: () => void } | undefined) => void
  views: Map<string, FileMemory>
  /** Creation hands the keyboard straight to the new file's source. */
  focusEditor?: boolean
  fragment?: string
  onOpenLink?: (path: string, preview: boolean, fragment: string) => void
  /** Consume a heading destination after applying it, preserving later scroll memory. */
  onNavigated?: () => void
}) {
  // Which tab's draft this pane owns. Built here from the props that are
  // already the file's identity, so the screen and the pane cannot disagree
  // about where a document was left. Memoised on the parts rather than rebuilt
  // each render: the screen redraws on every poll, and an object with a fresh
  // identity would take the callbacks below with it.
  const where = useMemo<DraftOf>(
    () => ({ nodeId, topicId, root, path }),
    [nodeId, topicId, root, path],
  )
  const key = useMemo(() => draftKey(where), [where])
  const [memory] = useState<FileMemory>(() => {
    const existing = views.get(key)
    if (existing !== undefined) return existing

    // A tab opened on an earlier load comes back where it was read.
    const stored = storedFileViews(topicId)[path]
    return {
      where,
      face: FACES.find((one) => one === stored?.face),
      preview: { ...stored?.preview },
      source: { ...stored?.source },
      changes: {},
    }
  })
  useEffect(() => {
    views.set(key, memory)
  }, [views, key, memory])

  const [got, setGot] = useState<{ shown: Decided; bytes: Uint8Array<ArrayBuffer> }>()
  const [edit, setEdit] = useState<Editing>()
  const [trouble, setTrouble] = useState<string>()
  const [preview, setPreview] = useState<FilePreviewState>()
  const [attempt, setAttempt] = useState(0)
  const [downloadError, setDownloadError] = useState<string>()
  // A previewed PDF's page count, for the header.
  const [pages, setPages] = useState<number>()
  // The editing state as the handlers see it, updated in the same breath as
  // the render's copy: a save started from the keyboard has to send what was
  // typed a moment ago, not what the last render closed over.
  const live = useRef<Editing>(undefined)
  // Save belongs to this pane, including its source editor and preview.
  const pane = useRef<HTMLDivElement>(null)

  // What was typed into this file before its tab was left, if anything. Read
  // once, at mount: the pane is keyed by the file, so a mount is an opening
  // and the map cannot change under it.
  const held = useRef(drafts.get(key)?.state)

  /** The editing state, everywhere it is held: the render, the handlers, the screen. */
  const apply = useCallback(
    (next: Editing) => {
      live.current = next
      setEdit(next)
      const unsaved = dirty(next)
      // A clean tab leaves no draft behind, which is what makes it refetch
      // when it is next opened — an edit saved is an edit the machine has.
      if (unsaved) drafts.set(key, { where, state: next })
      else drafts.delete(key)
      onDirty(key, unsaved)
    },
    [drafts, key, where, onDirty],
  )

  /** The client bound to this one file, which is all the editing needs of it. */
  const store = useMemo<FileStore>(() => {
    const topic = { id: topicId }

    return {
      read: async () => {
        const content = await api.readFile(nodeId, root, path, topic)

        return { text: await content.bytes.text(), etag: content.etag }
      },
      // An empty version is a write with no precondition, and the only thing
      // that asks for one is recreating a file that has vanished — which is
      // an overwrite of nothing.
      write: (text, etag) =>
        api.writeFile(
          nodeId,
          root,
          path,
          new Blob([text]),
          etag === '' ? { overwrite: true } : { etag },
          topic,
        ),
    }
  }, [api, nodeId, root, path, topicId])

  // biome-ignore lint/correctness/useExhaustiveDependencies: Retry reloads this file's details.
  useEffect(() => {
    const draft = held.current
    if (draft !== undefined) {
      // The document is the operator's; the bytes behind it are the file as
      // the machine last confirmed it, which is enough to decide what it is
      // drawn as — the same answer it got when the tab was first opened.
      const bytes = new TextEncoder().encode(draft.saved) as Uint8Array<ArrayBuffer>
      setGot({ shown: decide(baseName(path), bytes, ''), bytes })
      // Through `restored`, which drops what was in flight when the tab was
      // left: a document that came back still claiming a save was running
      // would never be saved again.
      const taken = restored(draft)
      live.current = taken
      setEdit(taken)

      return
    }

    // Answers arriving after the pane moved on are dropped rather than shown:
    // the fetch cannot be abandoned mid-body, but its result can be ignored.
    let wanted = true
    const load = async () => {
      setTrouble(undefined)
      setPreview({ status: 'loading' })
      const topic = { id: topicId }
      const name = baseName(path)
      // Source filenames stay editable even when their text resembles malformed binary headers.
      const textName = languageFor(name, '') !== undefined || /\.(md|markdown|txt)$/i.test(name)
      let result: Awaited<ReturnType<HubClient['nodeFileDetails']>> | undefined
      try {
        result = await api.nodeFileDetails(nodeId, root, path, topic)
      } catch (error) {
        if (error instanceof ApiError && error.status === 404) throw error
        // A rich parser failure does not prevent reading a recognized source file as text.
        else if (!textName) {
          if (wanted) {
            setPreview({
              status: 'error',
              error: error instanceof Error ? error.message : 'Could not load file details',
            })
          }
          return
        }
      }
      if (!wanted) return
      if (
        result &&
        !(
          result.size === 0 ||
          ((result.details.kind === 'other' || textName) && result.size <= NODE_WHOLE_LIMIT)
        )
      ) {
        try {
          const settings = await api.settings()
          if (wanted) setPreview({ status: 'ready', ...result, capBytes: settings.previewCap })
        } catch (error) {
          // Settings are required for whole previews; retain the known size and recovery controls.
          if (wanted)
            setPreview({
              status: 'error',
              size: result.size,
              error: error instanceof Error ? error.message : 'Could not load settings',
            })
        }
        return
      }
      setPreview(undefined)
      const content = await api.readFile(nodeId, root, path, topic)
      const bytes = new Uint8Array(await content.bytes.arrayBuffer())
      if (!wanted) return
      const shown = decide(baseName(path), bytes, content.bytes.type)
      setGot({ shown, bytes })
      const text = charactersOf(shown)
      if (text !== undefined) {
        const state = opened(text, content.etag)
        live.current = state
        setEdit(state)
      }
    }
    void load().catch((error: unknown) => {
      if (!wanted) return
      if (error instanceof ApiError && error.status === 404) onGone()
      else setTrouble(error instanceof Error ? error.message : 'reading failed')
    })

    return () => {
      wanted = false
    }
  }, [api, nodeId, root, path, topicId, onGone, attempt])

  const readImage = useCallback(
    async () => (await api.readFile(nodeId, root, path, { id: topicId })).bytes,
    [api, nodeId, root, path, topicId],
  )
  const mediaLink = useCallback(
    () => api.mediaLink({ nodeId, topic: topicId, root, path, disposition: 'inline' }),
    [api, nodeId, topicId, root, path],
  )
  const downloadMedia = () => {
    setDownloadError(undefined)
    void api
      .mediaLink({ nodeId, topic: topicId, root, path, disposition: 'attachment' })
      .then((link) => downloadThrough(link.url, baseName(path)))
      .catch((error: Error) => setDownloadError(error.message))
  }

  const saveNow = useCallback(async () => {
    const state = live.current
    if (state === undefined || state.saving || !dirty(state)) return
    apply({ ...state, saving: true })
    const result = await save(store, state)
    // Onto the latest state rather than the one the save started from: the
    // operator can have typed while it was in flight, and that text is not on
    // the machine yet.
    if (live.current !== undefined) apply(applySave(live.current, result))
  }, [apply, store])

  const takeTheirs = useCallback(async () => {
    const state = live.current
    if (state === undefined) return
    apply({ ...state, saving: true })
    const result = await reload(store)
    if (live.current !== undefined) apply(applyReload(live.current, result))
  }, [apply, store])

  const keepMine = useCallback(async () => {
    const state = live.current
    if (state === undefined) return
    apply({ ...state, saving: true })
    const result = await overwrite(store, state)
    if (live.current !== undefined) apply(applySave(live.current, result))
  }, [apply, store])

  const writable = got !== undefined && editable(got.shown, got.bytes.length)

  useEffect(() => {
    if (!writable) return
    onEditor({ save: () => void saveNow() })

    return () => onEditor(undefined)
  }, [writable, onEditor, saveNow])

  useHotkey('file.save', writable ? () => void saveNow() : undefined, {
    element: pane,
    allowInEditable: true,
    allowBody: true,
  })

  const name = baseName(path)

  // The committed copy, fetched only if the Changes face is actually asked
  // for: most files are opened to be read, and a diff nobody looked at is a
  // round trip and a git fork on the machine for nothing. Memoised on what
  // identifies the file, so the face can hold it as a dependency.
  const head = useCallback(
    () => api.headFile(nodeId, root, path, { id: topicId }),
    [api, nodeId, root, path, topicId],
  )

  // The faces of a text file, in the header: which there are is the file's
  // kind and size, and which one shows is the tab's.
  const markdown = got?.shown.kind === 'markdown'
  const offered: FileFace[] =
    preview === undefined && got !== undefined && charactersOf(got.shown) !== undefined
      ? [
          ...(markdown ? (['preview'] as const) : []),
          'source',
          ...(diffable(got.bytes.length) ? (['changes'] as const) : []),
        ]
      : []
  // The asked-for face, when the file has it: over the cap there is no Changes
  // to open on, and a tab that answered a gesture with a blank pane would be
  // worse than one that shows the file. An explicit Show changes gesture takes
  // precedence over the face remembered from the tab's previous visit.
  const [chosen, choose] = useState<FileFace | undefined>(face ?? memory.face)
  const showing: FileFace =
    chosen !== undefined && offered.includes(chosen) ? chosen : markdown ? 'preview' : 'source'
  const hasFaces = offered.length > 0
  useEffect(() => {
    if (hasFaces) memory.face = showing
  }, [memory, hasFaces, showing])

  return (
    <div ref={pane} className="relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
      <FileHeader
        path={path}
        state={edit?.saving ? 'saving' : pageCount(pages)}
        // A file with only one face needs no switch.
        faces={
          offered.length > 1 ? (
            <FaceSwitch faces={offered} showing={showing} onShow={choose} />
          ) : undefined
        }
        onDownload={downloadMedia}
      />
      {downloadError === undefined ? null : (
        <Notice severity="error" onDismiss={() => setDownloadError(undefined)}>
          {downloadError}
        </Notice>
      )}
      <div className="relative min-h-0 flex-1">
        {trouble !== undefined ? (
          <p role="alert" className="p-4 text-sm text-bad-ink">
            {trouble}
          </p>
        ) : preview !== undefined ? (
          <FilePreview
            name={name}
            state={preview}
            readImage={readImage}
            mediaLink={mediaLink}
            onPages={setPages}
            wholeFileLimit={NODE_WHOLE_LIMIT}
            onRetry={() => setAttempt((value) => value + 1)}
          />
        ) : got === undefined ? (
          // The moment between the click and the bytes. No spinner: on a
          // loopback hub it would be a flicker, and on a slow one the word is
          // calmer.
          <p className="p-4 text-sm text-faint">loading…</p>
        ) : (
          <Body
            navigation={{ path, root, fragment, open: onOpenLink, done: onNavigated }}
            focusEditor={focusEditor}
            shown={got.shown}
            bytes={got.bytes}
            name={name}
            showing={showing}
            memory={memory}
            head={head}
            edit={edit}
            editable={writable}
            onChange={(doc) => {
              if (live.current !== undefined) apply(edited(live.current, doc))
            }}
            onSave={() => void saveNow()}
          />
        )}
      </div>

      {edit?.trouble === undefined ? null : (
        <p
          role="alert"
          className="absolute right-2 bottom-2 rounded-md border border-line bg-card px-2 py-1
            text-xs text-bad-ink shadow-sm"
        >
          {edit.trouble}
        </p>
      )}

      {edit?.conflict === undefined ? null : (
        <Conflicted
          name={name}
          vanished={edit.conflict.vanished}
          working={edit.saving}
          onCancel={() => {
            if (live.current !== undefined) apply({ ...live.current, conflict: undefined })
          }}
          onReload={() => void takeTheirs()}
          onOverwrite={() => void keepMine()}
          onDiscard={onGone}
        />
      )}
    </div>
  )
}

/** The text of a file the pane draws as characters, or nothing for the rest. */
function charactersOf(shown: Decided): string | undefined {
  switch (shown.kind) {
    case 'text':
    case 'code':
      return shown.text
    case 'markdown':
      return shown.source
    default:
      return undefined
  }
}

/**
 * The decided bytes, drawn. One switch on the kind: the three that are
 * characters go to CodeMirror, and the two that are not have a face of their
 * own.
 */
function Body({
  navigation,
  focusEditor,
  shown,
  bytes,
  name,
  showing,
  head,
  edit,
  editable,
  onChange,
  onSave,
  memory,
}: {
  navigation: FileNavigation
  focusEditor: boolean
  shown: Decided
  memory: FileMemory
  bytes: Uint8Array<ArrayBuffer>
  name: string
  showing: FileFace
  head: () => Promise<CommittedFile>
  /** The document, for the kinds that have one. */
  edit: Editing | undefined
  editable: boolean
  onChange: (doc: string) => void
  onSave: () => void
}) {
  if (shown.kind === 'image') return <Picture bytes={bytes} mime={shown.mime} name={name} />
  if (shown.kind === 'other') {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-2 p-4">
        <p className="font-mono text-sm text-ink-2">{name}</p>
        <p className="text-xs text-dim">
          {shown.type === '' ? 'not something this pane can show' : shown.type} ·{' '}
          {sized(shown.size)}
        </p>
      </div>
    )
  }

  // Every remaining kind is characters, and the pane makes the editing state
  // for it in the same commit it decides that — so this is the narrowing, not
  // a state the pane can be found in.
  if (edit === undefined) return null

  return (
    <Faces
      navigation={navigation}
      focusEditor={focusEditor}
      name={name}
      // The document as it stands, edits included: what the operator is
      // typing is what the preview renders and what the diff compares, so a
      // change shows as a change before it is saved.
      text={edit.current}
      language={
        shown.kind === 'markdown' ? 'markdown' : shown.kind === 'code' ? shown.language : undefined
      }
      markdown={shown.kind === 'markdown'}
      showing={showing}
      memory={memory}
      head={head}
      editable={editable}
      onChange={onChange}
      onSave={onSave}
    />
  )
}

/**
 * The editor, fetched when a file is actually opened.
 *
 * CodeMirror is a few hundred kilobytes and the hub opens on a fleet, not on
 * a file: a visit that never clicks a name — most of them — should never
 * pay for it. `lazy` puts the whole of it, the view and the colours alike,
 * behind the same kind of chunk the grammars are already behind. The word
 * while it arrives is the one the pane already says while it is fetching the
 * bytes, so a slow hub reads the same at both steps.
 */
const CodeView = lazy(async () => ({ default: (await import('../ui/code-view.tsx')).CodeView }))

function Source({
  focusEditor,
  text,
  language,
  editable,
  onChange,
  onSave,
  position,
}: {
  focusEditor: boolean
  position: ViewPosition
  text: string
  language?: string
  editable: boolean
  onChange: (doc: string) => void
  onSave: () => void
}) {
  return (
    <Suspense fallback={<p className="p-4 text-sm text-faint">loading…</p>}>
      <CodeView
        focusOnMount={focusEditor}
        text={text}
        language={language}
        editable={editable}
        onChange={onChange}
        onSave={onSave}
        managedSave
        position={position}
      />
    </Suspense>
  )
}

/**
 * The faces a file has. Every text file is its source and what changed in it;
 * markdown adds the rendered document, and leads with it.
 */
export type FileFace = 'preview' | 'source' | 'changes'
const FACES: FileFace[] = ['preview', 'source', 'changes']

export interface FileMemory {
  where: DraftOf
  face?: FileFace
  preview: ViewPosition
  source: ViewPosition
  changes: MergePosition
}

/**
 * The merge view, fetched when a diff is actually looked at.
 *
 * Its own lazy import beside the code view's: the two share the extensions
 * the app draws a file with, so the bundler puts what they have in common in
 * one chunk, and a visit that only ever reads files never fetches the diff
 * algorithm.
 */
const MergeView = lazy(async () => ({ default: (await import('../ui/merge-view.tsx')).MergeView }))

/**
 * The face of a text file that is showing; the switch between them is in the
 * pane's header.
 *
 * Which faces there are is the file: markdown is previewed by default because
 * that is what markdown is for — an agent's notes are read, not proofread —
 * and its source face is for the moment the document is suspected of hiding
 * something the renderer ate. Changes is the file against what is committed,
 * which is the question an operator watching an agent work has all day.
 *
 * Past the highlight cap there is no Changes face at all — see `diffable`.
 * The diff is computed and drawn on the main thread the same way the
 * highlighter parses, and a megabyte of lockfile against its committed self
 * would freeze the tab for as long as that takes.
 *
 * The tab remembers each face's position.
 */
function Faces({
  navigation,
  focusEditor,
  name,
  text,
  language,
  markdown = false,
  showing,
  head,
  editable,
  onChange,
  onSave,
  memory,
}: {
  navigation: FileNavigation
  focusEditor: boolean
  name: string
  memory: FileMemory
  text: string
  language?: string
  /** The text is a markdown document, so it has a rendered face as well. */
  markdown?: boolean
  showing: FileFace
  head: () => Promise<CommittedFile>
  /** The source face is where the file is typed; the other two are read. */
  editable: boolean
  onChange: (doc: string) => void
  onSave: () => void
}) {
  const html = useMemo(() => (markdown ? renderMarkdown(text) : ''), [markdown, text])

  return (
    <div className="relative h-full min-w-0">
      {showing === 'changes' ? (
        <Changes
          name={name}
          working={text}
          language={language}
          head={head}
          position={memory.changes}
        />
      ) : showing === 'source' ? (
        <Source
          focusEditor={focusEditor}
          text={text}
          language={language}
          editable={editable}
          onChange={onChange}
          onSave={onSave}
          position={memory.source}
        />
      ) : (
        <Preview html={html} position={memory.preview} navigation={navigation} />
      )}
    </div>
  )
}

interface FileNavigation {
  path: string
  root: string
  fragment?: string
  open?: (path: string, preview: boolean, fragment: string) => void
  done?: () => void
}

function Preview({
  html,
  position,
  navigation,
}: {
  html: string
  position: ViewPosition
  navigation: FileNavigation
}) {
  const viewport = useRef<HTMLDivElement>(null)
  const [trouble, setTrouble] = useState<string>()
  useScrollPosition(viewport, position, html)
  // A fresh payload makes React replace the text nodes on unrelated hub polls,
  // destroying the browser's selection even when the HTML has not changed.
  const content = useMemo(() => ({ __html: html }), [html])
  const scrollTo = useCallback((fragment: string) => {
    if (fragment === '') {
      if (viewport.current) viewport.current.scrollTop = 0
      return
    }
    const target = [...(viewport.current?.querySelectorAll('[id]') ?? [])].find(
      (element) => element.id === fragment,
    )
    if (target) target.scrollIntoView({ block: 'start' })
    else if (fragment !== '') setTrouble(`Heading “${fragment}” was not found.`)
  }, [])
  useEffect(() => {
    if (html && navigation.fragment) {
      scrollTo(navigation.fragment)
      navigation.done?.()
    }
  }, [html, navigation.fragment, navigation.done, scrollTo])

  useEffect(() => {
    const element = viewport.current
    if (!element) return
    const follow = (event: MouseEvent) => {
      if (event.type === 'auxclick' && event.button !== 1) return
      const anchor = event.target instanceof Element ? event.target.closest('a[href]') : null
      if (!anchor) return
      const link = markdownLink(anchor.getAttribute('href') ?? '', navigation.path, navigation.root)
      if (link.kind === 'external') return
      event.preventDefault()
      setTrouble(undefined)
      const preview = !(event.ctrlKey || event.metaKey || event.shiftKey || event.button === 1)
      if (link.kind === 'error') setTrouble(link.message)
      else if (
        preview &&
        link.path === navigation.path &&
        (link.fragment || anchor.getAttribute('href')?.startsWith('#'))
      )
        scrollTo(link.fragment)
      else navigation.open?.(link.path, preview, link.fragment)
    }
    // Native anchors emit click on Enter as well as pointer activation.
    element.addEventListener('click', follow)
    element.addEventListener('auxclick', follow)
    return () => {
      element.removeEventListener('click', follow)
      element.removeEventListener('auxclick', follow)
    }
  }, [navigation.path, navigation.root, navigation.open, scrollTo])

  return (
    <Scrolled viewportRef={viewport} className="h-full" axis="both">
      {/* biome-ignore lint/security/noDangerouslySetInnerHtml: sanitised by renderMarkdown */}
      <div className="markdown-body max-w-3xl p-4" dangerouslySetInnerHTML={content} />
      {trouble ? (
        <p role="alert" className="p-4 text-sm text-bad-ink">
          {trouble}
        </p>
      ) : null}
    </Scrolled>
  )
}

/**
 * The file against what is committed at HEAD.
 *
 * The committed copy is fetched here rather than with the file, and once:
 * mounting is what asks for it, and this only mounts when the face is chosen.
 *
 * Three things can come back, and they read differently on purpose. The bytes
 * are a diff. A node saying there is nothing committed is not a failure — the
 * file is new, or the directory is in no repository, and its own sentence
 * says which — and neither is a committed copy too big to diff, so both are
 * said quietly in place of the diff. Anything else went wrong, and is said
 * the way the working copy's own failure is: loudly, as an alert, because a
 * hub that cannot be reached is not a fact about this file.
 */
function Changes({
  name,
  working,
  language,
  head,
  position,
}: {
  name: string
  position: MergePosition
  working: string
  language?: string
  head: () => Promise<CommittedFile>
}) {
  const [committed, setCommitted] = useState<
    { text: string } | { note: string } | { trouble: string }
  >()

  useEffect(() => {
    // Answers arriving after the face moved on are dropped rather than shown.
    let wanted = true
    head()
      .then(async (answer) => {
        const held = !answer.tracked
          ? { note: answer.why }
          : !diffable(answer.blob.size)
            ? // The working copy passed the gate and the committed one did
              // not: the file shrank since the commit.
              { note: 'The committed version is too large to diff.' }
            : { text: await answer.blob.text() }
        if (wanted) setCommitted(held)
      })
      .catch((error: unknown) => {
        if (wanted) {
          setCommitted({ trouble: error instanceof Error ? error.message : 'reading HEAD failed' })
        }
      })

    return () => {
      wanted = false
    }
  }, [head])

  if (committed === undefined) return <p className="p-4 text-sm text-faint">loading…</p>
  if ('trouble' in committed) {
    return (
      <p role="alert" className="p-4 text-sm text-bad-ink">
        {committed.trouble}
      </p>
    )
  }
  if ('note' in committed) return <p className="p-4 text-sm text-dim">{committed.note}</p>

  return (
    <Suspense fallback={<p className="p-4 text-sm text-faint">loading…</p>}>
      <MergeView
        head={committed.text}
        working={working}
        headLanguage={language === 'markdown' ? language : languageFor(name, committed.text)}
        language={language === 'markdown' ? language : languageFor(name, working)}
        position={position}
      />
    </Suspense>
  )
}

/**
 * The face switch, sized for the pane's header: a radio group, so one of the
 * faces is what a screen reader hears and arrow keys move between them for
 * free — Base UI's, like the kit's, so this pill cannot drift from how the rest
 * of the app answers a choice.
 */
function FaceSwitch({
  faces,
  showing,
  onShow,
}: {
  faces: FileFace[]
  showing: FileFace
  onShow: (face: FileFace) => void
}) {
  const labels: Record<FileFace, string> = {
    preview: 'Preview',
    source: 'Source',
    changes: 'Changes',
  }

  return (
    <RadioGroup
      aria-label="File view"
      value={showing}
      onValueChange={(value) => onShow(value as FileFace)}
      className="flex shrink-0 gap-0.5 rounded-lg border border-line bg-card p-0.5"
    >
      {faces.map((face) => {
        const here = face === showing

        return (
          <Radio.Root
            key={face}
            value={face}
            className={`cursor-pointer rounded-md px-2.5 py-0.5 font-mono text-2xs
              ${here ? 'bg-wash-2 text-ink' : 'text-dim hover:text-ink'}`}
          >
            {labels[face]}
          </Radio.Root>
        )
      })}
    </RadioGroup>
  )
}

/**
 * The save the machine refused, put to the operator.
 *
 * There is no merge and there is not going to be one: the two texts are the
 * operator's and somebody else's — usually the agent working in the same
 * checkout — and a three-way merge of a file nobody holds a base for is a
 * worse answer than a clear question. So the question is which copy survives,
 * and it insists on being answered rather than being dismissed by a stray
 * click, because both buttons throw something away. Escape and Cancel leave
 * the edits on screen with the file unsaved, which is where they already were.
 *
 * The vanished case is the same refusal with nothing at the path: reloading
 * would show an empty file that does not exist, so what is offered instead is
 * writing it back or letting it go.
 */
function Conflicted({
  name,
  vanished,
  working,
  onCancel,
  onReload,
  onOverwrite,
  onDiscard,
}: {
  name: string
  vanished: boolean
  /** An answer is already running; both buttons are spent. */
  working: boolean
  onCancel: () => void
  onReload: () => void
  onOverwrite: () => void
  onDiscard: () => void
}) {
  return (
    <Modal
      title={vanished ? `“${name}” is no longer there` : `“${name}” changed on the machine`}
      insists
      onCancel={onCancel}
      footer={
        <>
          <button type="button" className="btn" onClick={onCancel} disabled={working}>
            Cancel
          </button>
          {vanished ? (
            <button type="button" className="btn" onClick={onDiscard} disabled={working}>
              Discard
            </button>
          ) : (
            <button type="button" className="btn" onClick={onReload} disabled={working}>
              Reload
            </button>
          )}
          <button type="button" className="btn btn-danger" onClick={onOverwrite} disabled={working}>
            {vanished ? 'Write it back' : 'Overwrite'}
          </button>
        </>
      }
    >
      <p className="text-sm text-ink-2">
        {vanished
          ? 'It was deleted or moved since it was opened. Writing it back creates it again with ' +
            'what is on screen; discarding closes the tab and keeps nothing.'
          : 'Something wrote to it since it was opened — an agent in the same checkout, or ' +
            'another hand. Reloading takes what is on the machine and loses what is on screen; ' +
            'overwriting keeps what is on screen and loses what is on the machine.'}
      </p>
    </Modal>
  )
}

/**
 * An image from an object URL that lives exactly as long as this element,
 * for paths whose details are unavailable. Only decoded dimensions, MIME type
 * and size are shown; no client parser is used.
 */
function Picture({
  bytes,
  mime,
  name,
}: {
  bytes: Uint8Array<ArrayBuffer>
  mime: string
  name: string
}) {
  const [url, setUrl] = useState<string>()
  const [natural, setNatural] = useState<{ width: number; height: number }>()

  useEffect(() => {
    const made = URL.createObjectURL(new Blob([bytes], { type: mime }))
    setUrl(made)

    return () => URL.revokeObjectURL(made)
  }, [bytes, mime])

  const shape = mime === 'image/svg+xml' ? undefined : natural
  const caption = [
    ...(shape === undefined ? [] : [`${shape.width} × ${shape.height}`]),
    mime,
    sized(bytes.length),
  ].join(' · ')

  return url === undefined ? null : (
    <div className="flex h-full flex-col items-center justify-center gap-2 p-4">
      {/* `flex-1` gives the wrapper a definite height, so the img's
          `max-h-full` really caps a tall image inside the pane. */}
      <div className="flex min-h-0 flex-1 items-center justify-center">
        <img
          src={url}
          alt={name}
          className="max-h-full max-w-full object-contain"
          onLoad={(event) =>
            setNatural({
              width: event.currentTarget.naturalWidth,
              height: event.currentTarget.naturalHeight,
            })
          }
        />
      </div>
      <p className="text-xs text-dim">{caption}</p>
    </div>
  )
}
