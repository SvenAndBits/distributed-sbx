import type { Written } from '../api/client.ts'

/**
 * An open file being edited: what the machine has, what the operator has
 * typed, and what happened the last time the two were reconciled.
 *
 * The pure half of the file pane's editing, kept out of the component so the
 * hard parts — what "dirty" means while a save is in flight, what a refused
 * precondition leaves behind, what Reload and Overwrite each do to the state
 * — can be tested without a screen or a network.
 *
 * The shape is deliberately three values and not two: `saved` is the last
 * text the machine confirmed, `current` is the document, and `etag` is the
 * version `saved` carries. Dirty is the comparison of the first two, so it
 * survives typing during a save, an undo back to the saved text (which is
 * clean again, correctly), and a reload.
 */

/** The version a file carries, quoted as the node's ETag spells it. */
export type Version = string

export interface Editing {
  /** The content validator `saved` carries. */
  etag: Version
  /** The file as the machine last confirmed it. */
  saved: string
  /** The document, as typed. */
  current: string
  /** A save is in flight. */
  saving: boolean
  /** A save the machine refused because the file had moved on. */
  conflict?: Conflict
  /** What went wrong that was not a conflict — a network away, a refusal. */
  trouble?: string
}

/** A save the file's own version refused. */
export interface Conflict {
  /** The version the file carries now, for the save that overrides this one. */
  theirEtag: Version
  /** Nothing is at the path any more: saving would recreate the file. */
  vanished: boolean
}

/**
 * The client, narrowed to the two calls an editor makes. A seam: the pane
 * binds it to one node, root, path and topic, and the tests bind it to a
 * stub, so nothing in here knows which workspace it reads.
 */
export interface FileStore {
  /** The file as it stands now, and the version it carries. */
  read(): Promise<{ text: string; etag: Version }>
  /**
   * Lands `text` in place of version `etag`. An empty `etag` is a write with
   * no precondition — which is what recreating a file that has vanished is,
   * and the only thing that asks for it.
   */
  write(text: string, etag: Version): Promise<Written>
}

/** A file just read, with nothing typed into it yet. */
export function opened(text: string, etag: Version): Editing {
  return { etag, saved: text, current: text, saving: false }
}

/**
 * The document, changed. Trouble is cleared with it: a message about the last
 * save is about text that no longer exists, and leaving it up would have the
 * pane complaining about something the operator has already moved past. A
 * conflict is not — it is a question still waiting for an answer, and typing
 * on is one of the things somebody does while deciding.
 */
export function edited(state: Editing, current: string): Editing {
  return { ...state, current, trouble: undefined }
}

/** Whether the document differs from what the machine has. */
export function dirty(state: Editing): boolean {
  return state.current !== state.saved
}

/** What a save came back as. `sent` is the text it was about. */
export type SaveResult =
  | { kind: 'saved'; sent: string; etag: Version }
  | { kind: 'conflict'; theirEtag: Version }
  | { kind: 'failed'; message: string }

/** Saves the document against the version the file was read at. */
export async function save(store: FileStore, state: Editing): Promise<SaveResult> {
  try {
    return landed(state.current, await store.write(state.current, state.etag))
  } catch (error) {
    return failed(error)
  }
}

/**
 * Saves over whatever the file carries now: the answer to a conflict when the
 * operator's own text is the one to keep. The version comes from the refusal,
 * so the precondition matches by construction and no second race is opened —
 * and when the refusal said the file had vanished there is no version to name,
 * which is a write with no precondition at all: the file is recreated.
 */
export async function overwrite(store: FileStore, state: Editing): Promise<SaveResult> {
  if (state.conflict === undefined) return { kind: 'failed', message: 'nothing to overwrite' }

  try {
    return landed(state.current, await store.write(state.current, state.conflict.theirEtag))
  } catch (error) {
    return failed(error)
  }
}

function landed(sent: string, written: Written): SaveResult {
  if (written.kind === 'stale') return { kind: 'conflict', theirEtag: written.etag }

  return { kind: 'saved', sent, etag: written.etag }
}

function failed(error: unknown): SaveResult {
  return { kind: 'failed', message: error instanceof Error ? error.message : 'saving failed' }
}

/**
 * The save, folded back in.
 *
 * `sent` and not `current`: the operator can type while a save is in flight,
 * and what the machine now has is the text that went to it. The document is
 * left exactly as it is, and dirty comes out right on its own — clean when
 * nothing was typed, dirty again when something was.
 */
export function applySave(state: Editing, result: SaveResult): Editing {
  switch (result.kind) {
    case 'saved':
      return { ...state, saving: false, saved: result.sent, etag: result.etag, conflict: undefined }
    case 'conflict':
      return {
        ...state,
        saving: false,
        conflict: { theirEtag: result.theirEtag, vanished: result.theirEtag === '' },
      }
    case 'failed':
      return { ...state, saving: false, trouble: result.message }
  }
}

/** What a re-read came back as. */
export type ReadResult =
  | { kind: 'read'; text: string; etag: Version }
  | { kind: 'failed'; message: string }

/** The file as the machine has it now: the answer to a conflict that takes theirs. */
export async function reload(store: FileStore): Promise<ReadResult> {
  try {
    const got = await store.read()

    return { kind: 'read', text: got.text, etag: got.etag }
  } catch (error) {
    return { kind: 'failed', message: error instanceof Error ? error.message : 'reading failed' }
  }
}

/**
 * The re-read, folded back in. It replaces the document as well as the saved
 * text — that is what taking theirs means, and the operator agreed to lose
 * their edits by asking for it.
 */
export function applyReload(state: Editing, result: ReadResult): Editing {
  if (result.kind === 'failed') return { ...state, saving: false, trouble: result.message }

  return { etag: result.etag, saved: result.text, current: result.text, saving: false }
}

/**
 * Where an unsaved edit lives while its tab is not the one on screen.
 *
 * One pane is mounted at a time — switching tabs tears the old one down —
 * and a dirty tab must come back to what was typed rather than to the file on
 * disk. So the document is lifted out of the pane and held by the screen, in
 * a plain map: a remount reads its entry and carries on. Held in a ref rather
 * than in state, because a keystroke that redrew the whole hub screen would
 * be the poll's work at thirty times the rate; the dirty set the tab bar
 * draws its marker from is the small part that is state.
 *
 * View positions and selections live separately in the screen's file memory,
 * including for clean tabs. Undo history belongs to the mounted editor.
 */
export type Drafts = Map<string, { where: DraftOf; state: Editing }>

/**
 * Which file a draft is of, and whose tab it is under.
 *
 * Every one of these is part of what the tab is: two topics of one project
 * share a checkout, so the same absolute path is a different file in each
 * topic's VM, and a draft filed by path alone would be restored into the wrong
 * workspace. The topic is also what makes a deleted topic's drafts findable.
 */
export interface DraftOf {
  nodeId: string
  topicId: string
  root: string
  path: string
}

/**
 * What a draft is filed under. NUL between the parts because every other
 * separator is a legal character in a path, and two different files sharing
 * one key would be one restoring over the other.
 */
export function draftKey(where: DraftOf): string {
  return [where.nodeId, where.topicId, where.root, where.path].join('\u0000')
}

/**
 * A draft as a pane may take it up again.
 *
 * Three fields do not survive being put down, and only the document, what the
 * machine last confirmed and the version it carries do. `saving` is a request
 * that was in flight when the tab was left: nothing is waiting for it any
 * more, and a draft restored still claiming it would refuse every later save —
 * the pane declines to send one while a save is out. `conflict` is a question
 * about a version of the file that is minutes old by now; the next save asks
 * the machine again and gets a current answer, so re-raising the stale one
 * would be asking about something that may no longer be true. `trouble` is the
 * last save's complaint, which goes for the same reason it goes when the
 * document changes: it is about a moment the operator has left behind.
 */
export function restored(state: Editing): Editing {
  return { etag: state.etag, saved: state.saved, current: state.current, saving: false }
}

/**
 * The drafts whose topic the hub no longer lists, so the screen can stop
 * warning about work no tab can reach. A topic on a machine the hub is not
 * talking to stays in the overview, so an absent topic is a deleted one.
 */
export function forgottenDrafts(drafts: Drafts, topics: ReadonlySet<string>): string[] {
  const gone: string[] = []
  for (const [key, draft] of drafts) {
    if (!topics.has(draft.where.topicId)) gone.push(key)
  }

  return gone
}
