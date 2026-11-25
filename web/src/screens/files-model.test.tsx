// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it } from 'vitest'

import { ApiError, type Written } from '../api/client.ts'
import type { FileList } from '../api/protocol.ts'
import type { BrowsedTopic } from '../api/types.ts'
import { type FilesApi, type FilesModel, useFilesModel } from './files-model.ts'
import type { FilesTarget } from './files-target.ts'

/**
 * The model is a hook, so it is tested through a real React root in jsdom —
 * the smallest thing that renders it. What is stubbed is the hub's client and
 * nothing else: it is the one boundary out of reach here, a network away from
 * a machine this suite does not have.
 *
 * The two properties worth a test of their own are the ones a browser suite
 * cannot make happen on purpose: what the cache does when the workspace
 * underneath it changes, and what happens to a request that was already in
 * flight when it did.
 */

// React's `act` refuses to be useful without this, and says so on the console
// rather than in the failure.
Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const listing = (...names: string[]): FileList => ({
  entries: names.map((name) => ({
    name,
    dir: false,
    size: 0,
    modTime: '2026-09-06T12:00:00Z',
    symlink: false,
    ignored: false,
  })),
  truncated: false,
})

const ROOT = '/srv/work'
const where = (topic: BrowsedTopic, root = ROOT): FilesTarget => ({
  nodeId: 'nod_1',
  root,
  topic,
})
const TOPIC: BrowsedTopic = { id: 'tpc_1' }
const OTHER: BrowsedTopic = { id: 'tpc_other' }

/** A client that refuses everything, so a test says what it expects to be asked. */
function client(overrides: Partial<FilesApi>): FilesApi {
  const refuse = (call: string) => () => Promise.reject(new Error(`${call} was not expected`))

  return {
    listFiles: refuse('listFiles'),
    readFile: refuse('readFile'),
    writeFile: refuse('writeFile'),
    deleteFile: refuse('deleteFile'),
    moveFile: refuse('moveFile'),
    createEntry: refuse('createEntry'),
    ...overrides,
  }
}

const roots: (() => void)[] = []
afterEach(() => {
  for (const unmount of roots.splice(0)) unmount()
})

/** Renders the hook and hands back the latest model, and a way to re-aim it. */
async function mount(api: FilesApi, target: FilesTarget) {
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  let latest: FilesModel | undefined

  function Probe({ at }: { at: FilesTarget | undefined }) {
    latest = useFilesModel(api, at)

    return null
  }

  const aim = async (at: FilesTarget | undefined) => {
    await act(async () => {
      root.render(<Probe at={at} />)
    })
  }

  await aim(target)
  roots.push(() => {
    root.unmount()
    container.remove()
  })

  return {
    aim,
    /** The current model. Present for every target these tests use. */
    model: () => {
      if (latest === undefined) throw new Error('the model was asked for while there was none')

      return latest
    },
    /** Runs work that changes the model, inside act so React commits it. */
    run: async (work: () => Promise<unknown>) => {
      await act(async () => {
        await work()
      })
    },
  }
}

describe('useFilesModel', () => {
  it("keeps a refused directory's words after another listing clears the trouble line", async () => {
    const gone = `${ROOT}/gone`
    let goneIsBack = false
    const api = client({
      listFiles: (_node, _root, path) =>
        path === gone && !goneIsBack
          ? Promise.reject(new Error('no such directory'))
          : Promise.resolve(listing()),
    })
    const view = await mount(api, where(TOPIC))

    await view.run(() => view.model().list(gone, gone))
    expect(view.model().trouble).toBe('no such directory')
    expect(view.model().refusals.get(gone)).toBe('no such directory')

    // The tree listing the root clears the shared line, not the refusal.
    await view.run(() => view.model().list(ROOT, ROOT))
    expect(view.model().trouble).toBeUndefined()
    expect(view.model().refusals.get(gone)).toBe('no such directory')

    goneIsBack = true
    await view.run(() => view.model().list(gone, gone))
    expect(view.model().refusals.has(gone)).toBe(false)
  })

  it('refreshes cached ancestors and every new parent after nested creation', async () => {
    const listed: string[] = []
    const api = client({
      createEntry: () => Promise.resolve(),
      listFiles: (_node, _root, path) => {
        listed.push(path)
        return Promise.resolve(listing())
      },
    })
    const view = await mount(api, where(TOPIC))
    await view.run(() => view.model().list(ROOT, ROOT))
    listed.length = 0
    await view.run(() =>
      view.model().create(`${ROOT}/docs`, `${ROOT}/docs/notes/deep/file.md`, false),
    )
    expect(listed).toEqual([ROOT, `${ROOT}/docs`, `${ROOT}/docs/notes`, `${ROOT}/docs/notes/deep`])
  })

  it('refreshes partially created parents while keeping the creation error with the caller', async () => {
    const api = client({
      createEntry: () => Promise.reject(new Error('disk full')),
      listFiles: (_node, _root, path) =>
        path === ROOT
          ? Promise.resolve(listing('docs'))
          : Promise.reject(new ApiError(404, 'missing')),
    })
    const view = await mount(api, where(TOPIC))
    await view.run(async () => {
      await expect(view.model().create(ROOT, `${ROOT}/docs/notes/file.md`, false)).rejects.toThrow(
        'disk full',
      )
    })
    expect(view.model().lists.get(ROOT)).toEqual(listing('docs'))
    expect(view.model().trouble).toBeUndefined()
  })

  it('does not refresh or open a creation whose workspace has changed', async () => {
    let finish: () => void = () => {
      throw new Error('creation was not requested')
    }
    const api = client({
      createEntry: () =>
        new Promise<void>((resolve) => {
          finish = resolve
        }),
    })
    const view = await mount(api, where(TOPIC))
    const creating = view.model().create(ROOT, `${ROOT}/file.md`, false)
    await view.aim(where(OTHER))
    await view.run(async () => {
      finish()
      expect(await creating).toBe(false)
    })
    expect(view.model().lists.size).toBe(0)
    expect(view.model().trouble).toBeUndefined()
  })

  it('is undefined when nothing on the left says where to look', async () => {
    const view = await mount(client({}), where(TOPIC))
    await view.aim(undefined)
    expect(() => view.model()).toThrow()
  })

  it('keeps its listings while only the root moves', async () => {
    const api = client({ listFiles: () => Promise.resolve(listing('notes.md')) })
    const view = await mount(api, where(TOPIC))
    await view.run(() => view.model().list(ROOT, ROOT))
    expect(view.model().lists.get(ROOT)?.entries).toHaveLength(1)

    // The tree's base directory moved. What was read is still true.
    await view.aim(where(TOPIC, '/srv/work/inner'))
    expect(view.model().identity).toBe('nod_1\0tpc_1')
    expect(view.model().lists.get(ROOT)?.entries).toHaveLength(1)
  })

  it('empties them when the workspace changes under the same root', async () => {
    const api = client({ listFiles: () => Promise.resolve(listing('notes.md')) })
    const view = await mount(api, where(TOPIC))
    await view.run(() => view.model().list(ROOT, ROOT))
    expect(view.model().lists.size).toBe(1)

    // Two topics of one project share a checkout, so this is the same node
    // and the same root — and a different machine's worth of files.
    await view.aim(where(OTHER))
    expect(view.model().identity).toBe('nod_1\0tpc_other')
    expect(view.model().lists.size).toBe(0)
  })

  it('drops a listing that arrives after the workspace changed', async () => {
    let land: (list: FileList) => void = () => {
      throw new Error('the listing was never asked for')
    }
    const api = client({
      listFiles: () =>
        new Promise<FileList>((resolve) => {
          land = resolve
        }),
    })
    const view = await mount(api, where(TOPIC))

    // Asked under one topic, answered under another. No timers: the promise
    // is resolved by hand, after the switch, which is the race exactly.
    let answered: FileList | undefined
    const asking = view.model().list(ROOT, ROOT)
    await view.aim(where(OTHER))
    await view.run(async () => {
      land(listing('notes.md'))
      answered = await asking
    })

    expect(answered).toBeUndefined()
    expect(view.model().lists.size).toBe(0)
  })

  it('drops a refusal that arrives after the workspace changed', async () => {
    let refuse: (error: Error) => void = () => {
      throw new Error('the listing was never asked for')
    }
    const api = client({
      listFiles: () =>
        new Promise<FileList>((_, reject) => {
          refuse = reject
        }),
    })
    const view = await mount(api, where(TOPIC))

    const asking = view.model().list(ROOT, ROOT)
    await view.aim(where(OTHER))
    await view.run(async () => {
      refuse(new Error('the node is not answering'))
      await asking
    })

    expect(view.model().trouble).toBeUndefined()
  })

  it('drops the reload of a mutation the workspace outlived', async () => {
    // The upload lands, the operator switches topic, and only then does the
    // node answer. The reload that follows was aimed at the old machine — its
    // listing must not become the new workspace's.
    let land: () => void = () => {
      throw new Error('nothing was uploaded')
    }
    const api = client({
      writeFile: () =>
        new Promise<Written>((resolve) => {
          land = () => resolve({ kind: 'written', etag: '"1-2"' })
        }),
      listFiles: () => Promise.resolve(listing('dropped.txt')),
    })
    const view = await mount(api, where(TOPIC))

    const uploading = view
      .model()
      .upload(ROOT, ROOT, { files: [new File(['bytes'], 'dropped.txt')], folders: [] }, () =>
        Promise.resolve(false),
      )
    await view.aim(where(OTHER))
    await view.run(async () => {
      land()
      await uploading
    })

    expect(view.model().lists.size).toBe(0)
  })

  it('forgets a path and everything under it', async () => {
    const api = client({ listFiles: () => Promise.resolve(listing()) })
    const view = await mount(api, where(TOPIC))
    await view.run(async () => {
      await view.model().list(ROOT, ROOT)
      await view.model().list(ROOT, `${ROOT}/docs`)
      await view.model().list(ROOT, `${ROOT}/docs/deep`)
      await view.model().list(ROOT, `${ROOT}/docs-elsewhere`)
    })
    expect(view.model().lists.size).toBe(4)

    await view.run(async () => {
      view.model().forget(`${ROOT}/docs`)
    })

    // The sibling that merely shares the prefix stays.
    expect([...view.model().lists.keys()].sort()).toEqual([ROOT, `${ROOT}/docs-elsewhere`])
  })

  it('says which name is taken when the node refuses a move', async () => {
    const api = client({
      moveFile: () => Promise.reject(new ApiError(409, '"/srv/work/taken.txt": already exists')),
    })
    const view = await mount(api, where(TOPIC))

    let done = true
    await view.run(async () => {
      done = await view.model().move(ROOT, `${ROOT}/draft.txt`, `${ROOT}/taken.txt`)
    })

    expect(done).toBe(false)
    expect(view.model().trouble).toBe('“taken.txt” is already there.')
  })

  it('says which name is taken when the node refuses a folder', async () => {
    const api = client({
      createEntry: () => Promise.reject(new ApiError(409, '"/srv/work/reports": already exists')),
      listFiles: () => Promise.resolve(listing('reports')),
    })
    const view = await mount(api, where(TOPIC))

    await view.run(async () => {
      await expect(view.model().create(ROOT, `${ROOT}/reports`, true)).rejects.toThrow(
        '“reports” is already there.',
      )
    })

    expect(view.model().trouble).toBeUndefined()
  })

  it('carries the topic on every request it makes', async () => {
    const asked: BrowsedTopic[] = []
    const topic: BrowsedTopic = { id: 'tpc_vm' }
    const api = client({
      listFiles: (_node, _root, _path, topic) => {
        if (topic !== undefined) asked.push(topic)

        return Promise.resolve(listing())
      },
      createEntry: (_node, _root, _path, _dir, topic) => {
        if (topic !== undefined) asked.push(topic)

        return Promise.resolve()
      },
    })
    const view = await mount(api, where(topic))

    await view.run(() => view.model().create(ROOT, `${ROOT}/reports`, true))

    // The creation, then the reload of the directory it landed in.
    expect(asked).toEqual([topic, topic])
  })

  it('reloads both ends of a move, and only both', async () => {
    const listed: string[] = []
    const api = client({
      listFiles: (_node, _root, path) => {
        listed.push(path)

        return Promise.resolve(listing())
      },
      moveFile: () => Promise.resolve(),
    })
    const view = await mount(api, where(TOPIC))

    await view.run(() => view.model().move(ROOT, `${ROOT}/docs/a.txt`, `${ROOT}/b.txt`))
    expect(listed).toEqual([`${ROOT}/docs`, ROOT])

    // A rename inside one directory reloads that directory once.
    listed.length = 0
    await view.run(() => view.model().move(ROOT, `${ROOT}/b.txt`, `${ROOT}/c.txt`))
    expect(listed).toEqual([ROOT])
  })
})
