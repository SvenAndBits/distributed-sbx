import { describe, expect, it } from 'vitest'

import type { Written } from '../api/client.ts'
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
  forgottenDrafts,
  opened,
  overwrite,
  reload,
  restored,
  save,
} from './file-editor.ts'

/**
 * Editing one file, without a screen or a node.
 *
 * The component only carries the answers around, so the answers are what gets
 * tested: what dirty means while a save is in flight, what a refused
 * precondition leaves behind, and which of the two texts each way out of a
 * conflict keeps.
 */

/** A file on a machine, and every call the editor makes against it. */
function machine(text: string, etag: string) {
  const disk = { text, etag }
  const calls: { text: string; etag: string }[] = []

  const store: FileStore = {
    read: () => Promise.resolve({ text: disk.text, etag: disk.etag }),
    write: (written, against) => {
      calls.push({ text: written, etag: against })
      // The node's own rule: an etag is a precondition, no etag is a write
      // that replaces whatever is there.
      if (against !== '' && against !== disk.etag) {
        return Promise.resolve<Written>({ kind: 'stale', etag: disk.etag, message: 'it moved on' })
      }
      disk.text = written
      disk.etag = `${disk.etag}+`

      return Promise.resolve<Written>({ kind: 'written', etag: disk.etag })
    },
  }

  return {
    store,
    calls,
    disk,
    /** Somebody else — an agent in the same checkout — writes to the file. */
    behindOurBack: (now: string) => {
      disk.text = now
      disk.etag = 'theirs'
    },
    /** The file is deleted, which a save learns as a precondition on nothing. */
    deleted: () => {
      disk.text = ''
      disk.etag = ''
    },
  }
}

/** Saves and folds the answer back in, the way the pane does. */
async function saved(store: FileStore, state: Editing): Promise<Editing> {
  return applySave(state, await save(store, state))
}

describe('what is dirty', () => {
  it('is the document differing from what the machine has', () => {
    const open = opened('one\n', '"1-4"')
    expect(dirty(open)).toBe(false)
    expect(dirty(edited(open, 'two\n'))).toBe(true)
  })

  // Undo is not a special case: the comparison is with the machine's text, so
  // typing a letter and taking it away again leaves nothing to save.
  it('goes away when the document is typed back to what was saved', () => {
    const open = opened('one\n', '"1-4"')
    expect(dirty(edited(edited(open, 'one!\n'), 'one\n'))).toBe(false)
  })

  it('clears the last save complaint when the document changes, but not a conflict', () => {
    const troubled: Editing = { ...opened('one\n', '"1-4"'), trouble: 'the hub was away' }
    expect(edited(troubled, 'two\n').trouble).toBeUndefined()

    const asked: Editing = {
      ...opened('one\n', '"1-4"'),
      conflict: { theirEtag: '"9-9"', vanished: false },
    }
    expect(edited(asked, 'two\n').conflict).toEqual({ theirEtag: '"9-9"', vanished: false })
  })
})

describe('saving', () => {
  it('lands the document and takes the version the write made', async () => {
    const file = machine('one\n', '"1-4"')
    const after = await saved(file.store, edited(opened('one\n', '"1-4"'), 'two\n'))

    expect(file.calls).toEqual([{ text: 'two\n', etag: '"1-4"' }])
    expect(file.disk.text).toBe('two\n')
    expect(dirty(after)).toBe(false)
    expect(after.etag).toBe('"1-4"+')
    expect(after.saving).toBe(false)
  })

  // The operator keeps typing while the round trip is out. What the machine
  // has is the text that went to it, and what is on screen is newer than that.
  it('leaves the tab dirty when the document moved on during the save', async () => {
    const file = machine('one\n', '"1-4"')
    const sending = edited(opened('one\n', '"1-4"'), 'two\n')
    const result = await save(file.store, sending)
    const after = applySave(edited(sending, 'two and a half\n'), result)

    expect(after.saved).toBe('two\n')
    expect(after.current).toBe('two and a half\n')
    expect(dirty(after)).toBe(true)
  })

  it('reports a refusal that is not a conflict without losing the document', async () => {
    const store: FileStore = {
      read: () => Promise.reject(new Error('unused')),
      write: () => Promise.reject(new Error('the node is 500ing')),
    }
    const after = await saved(store, edited(opened('one\n', '"1-4"'), 'two\n'))

    expect(after.trouble).toBe('the node is 500ing')
    expect(after.current).toBe('two\n')
    expect(dirty(after)).toBe(true)
    expect(after.conflict).toBeUndefined()
  })
})

describe('a save the machine refused', () => {
  it('keeps the document and names the version the file carries now', async () => {
    const file = machine('one\n', '"1-4"')
    const typed = edited(opened('one\n', '"1-4"'), 'mine\n')
    file.behindOurBack('theirs\n')
    const after = await saved(file.store, typed)

    expect(after.conflict).toEqual({ theirEtag: 'theirs', vanished: false })
    expect(after.saving).toBe(false)
    expect(after.current).toBe('mine\n')
    expect(file.disk.text).toBe('theirs\n')
  })

  it('says the file vanished when there is no version to name', async () => {
    const file = machine('one\n', '"1-4"')
    const typed = edited(opened('one\n', '"1-4"'), 'mine\n')
    file.deleted()
    const after = await saved(file.store, typed)

    expect(after.conflict).toEqual({ theirEtag: '', vanished: true })
  })

  it('takes theirs on a reload, document and version together', async () => {
    const file = machine('one\n', '"1-4"')
    const typed = edited(opened('one\n', '"1-4"'), 'mine\n')
    file.behindOurBack('theirs\n')
    const asked = await saved(file.store, typed)

    const after = applyReload(asked, await reload(file.store))
    expect(after.current).toBe('theirs\n')
    expect(after.saved).toBe('theirs\n')
    expect(after.etag).toBe('theirs')
    expect(dirty(after)).toBe(false)
    expect(after.conflict).toBeUndefined()
  })

  it('keeps mine on an overwrite, against the version the refusal named', async () => {
    const file = machine('one\n', '"1-4"')
    const typed = edited(opened('one\n', '"1-4"'), 'mine\n')
    file.behindOurBack('theirs\n')
    const asked = await saved(file.store, typed)

    const after = applySave(asked, await overwrite(file.store, asked))
    // The version from the refusal, so the precondition matches by
    // construction rather than by a second read that could race again.
    expect(file.calls.at(-1)).toEqual({ text: 'mine\n', etag: 'theirs' })
    expect(file.disk.text).toBe('mine\n')
    expect(after.conflict).toBeUndefined()
    expect(dirty(after)).toBe(false)
  })

  // The file is gone, so there is no version to name and no merge to make:
  // the write goes without a precondition at all and creates it again.
  it('recreates a vanished file with no precondition', async () => {
    const file = machine('one\n', '"1-4"')
    const typed = edited(opened('one\n', '"1-4"'), 'mine\n')
    file.deleted()
    const asked = await saved(file.store, typed)

    const after = applySave(asked, await overwrite(file.store, asked))
    expect(file.calls.at(-1)).toEqual({ text: 'mine\n', etag: '' })
    expect(file.disk.text).toBe('mine\n')
    expect(dirty(after)).toBe(false)
  })

  it('refuses to overwrite when nothing was refused', async () => {
    const file = machine('one\n', '"1-4"')
    const result = await overwrite(file.store, opened('one\n', '"1-4"'))

    expect(result).toEqual({ kind: 'failed', message: 'nothing to overwrite' })
    expect(file.calls).toEqual([])
  })

  it('says so when the reload itself cannot be made', async () => {
    const store: FileStore = {
      read: () => Promise.reject(new Error('the node went away')),
      write: () => Promise.reject(new Error('unused')),
    }
    const after = applyReload(opened('one\n', '"1-4"'), await reload(store))

    expect(after.trouble).toBe('the node went away')
    expect(after.current).toBe('one\n')
  })
})

describe('a draft put down and taken up again', () => {
  const tab: DraftOf = {
    nodeId: 'nod_1',
    topicId: 'tpc_1',
    root: '/srv/work',
    path: '/srv/work/notes.txt',
  }

  it('keeps the document, the version and what the machine has', () => {
    const typed = edited(opened('one\n', '"1-4"'), 'mine\n')
    const taken = restored(typed)

    expect(taken.current).toBe('mine\n')
    expect(taken.saved).toBe('one\n')
    expect(taken.etag).toBe('"1-4"')
    expect(dirty(taken)).toBe(true)
  })

  // The tab was left with a save in flight: nothing is waiting for that answer
  // any more, and the pane refuses to start a save while one is out — so a
  // draft that came back still claiming it could never be saved again.
  it('drops a save that was in flight, so the tab can save again', async () => {
    const file = machine('one\n', '"1-4"')
    const stuck: Editing = { ...edited(opened('one\n', '"1-4"'), 'mine\n'), saving: true }
    const taken = restored(stuck)

    expect(taken.saving).toBe(false)
    const after = await saved(file.store, taken)
    expect(file.disk.text).toBe('mine\n')
    expect(dirty(after)).toBe(false)
  })

  // The question was about a version of the file that is minutes old. The next
  // save asks the machine again and gets a current answer.
  it('drops a conflict rather than re-asking a stale question', () => {
    const asked: Editing = {
      ...edited(opened('one\n', '"1-4"'), 'mine\n'),
      conflict: { theirEtag: 'theirs', vanished: false },
    }

    expect(restored(asked).conflict).toBeUndefined()
  })

  // Two topics of one project share a checkout, so this exact path is a file
  // in one VM under one and in another VM under the other. A draft filed by
  // path alone would be restored into the wrong workspace.
  it('files the same path of two topics apart', () => {
    const first = draftKey(tab)
    const second = draftKey({ ...tab, topicId: 'tpc_2' })
    expect(first).not.toBe(second)

    const drafts: Drafts = new Map()
    drafts.set(first, { where: tab, state: edited(opened('one\n', '"1"'), 'in the first guest\n') })
    drafts.set(second, {
      where: { ...tab, topicId: 'tpc_2' },
      state: edited(opened('one\n', '"2"'), 'in the second guest\n'),
    })

    expect(drafts.get(first)?.state.current).toBe('in the first guest\n')
    expect(drafts.get(second)?.state.current).toBe('in the second guest\n')
    // And the machine and the root each separate one too: every
    // part of the key is part of what the tab is.
    expect(draftKey({ ...tab, nodeId: 'nod_2' })).not.toBe(first)
    expect(draftKey({ ...tab, root: '/srv' })).not.toBe(first)
  })
})

describe('drafts of a topic that is gone', () => {
  const tab: DraftOf = {
    nodeId: 'nod_1',
    topicId: 'tpc_1',
    root: '/srv/work',
    path: '/srv/work/notes.txt',
  }
  const drafts: Drafts = new Map([
    [draftKey(tab), { where: tab, state: edited(opened('one\n', '"1"'), 'mine\n') }],
  ])

  it('are forgotten once the hub no longer lists the topic', () => {
    expect(forgottenDrafts(drafts, new Set(['tpc_2']))).toEqual([draftKey(tab)])
    expect(forgottenDrafts(drafts, new Set())).toEqual([draftKey(tab)])
  })

  it('are kept while the topic is still listed', () => {
    expect(forgottenDrafts(drafts, new Set(['tpc_1', 'tpc_2']))).toEqual([])
  })
})
