import { afterEach, beforeEach, describe, expect, it } from 'vitest'

import {
  closedFile,
  keptFile,
  openedFile,
  storeBrowserDir,
  storedBrowserDir,
  storedFileTabs,
  storedFileViews,
  storeFileTabs,
  storeFileViews,
} from './file-tabs.ts'

/**
 * The open files behind the tab bar: what opening and closing do to the set,
 * and what this browser remembers of it per topic. The bar itself only maps
 * over the answer, which is what makes the set worth testing alone.
 */

const A = { root: '/work', path: '/work/notes.md' }
const B = { root: '/work', path: '/work/logo.png' }

describe('opening a file', () => {
  it('appends it to the set', () => {
    expect(openedFile([], A)).toEqual([A])
    expect(openedFile([A], B)).toEqual([A, B])
  })

  it('leaves the set alone when its path is already open', () => {
    const tabs = [A, B]
    expect(openedFile(tabs, A)).toBe(tabs)
    // By path, deliberately: the same file reopened after the topic's
    // directory moved keeps its one tab rather than gaining a twin.
    expect(openedFile(tabs, { root: '/work/deeper', path: A.path })).toBe(tabs)
  })
})

describe('closing a file', () => {
  it('removes exactly the one closed', () => {
    expect(closedFile([A, B], A.path)).toEqual([B])
  })

  it('does nothing for a path that was not open', () => {
    expect(closedFile([A], '/work/other.txt')).toEqual([A])
  })
})

describe('preview files', () => {
  it('does not change retained tabs on repeated promotion', () => {
    const tabs = [A, B]
    expect(keptFile(tabs, A.path)).toBe(tabs)
    expect(keptFile(tabs, '/work/absent.txt')).toBe(tabs)
  })
  it('replaces the preview in place without moving retained files', () => {
    const c = { root: '/work', path: '/work/c.txt' }
    expect(
      openedFile([A, { ...B, preview: true }, c], { ...c, path: '/work/d.txt', preview: true }),
    ).toEqual([A, { ...c, path: '/work/d.txt', preview: true }, c])
  })

  it('selects an existing retained file without demoting it or replacing the preview', () => {
    const tabs = [A, { ...B, preview: true }]
    expect(openedFile(tabs, { ...A, preview: true })).toBe(tabs)
    expect(openedFile(tabs, { ...B, preview: true })).toBe(tabs)
  })

  it('keeps a preview at its position and original root, then opens a separate preview', () => {
    const tabs = openedFile([{ ...A, preview: true }], { ...A, root: '/work/deeper' })
    expect(tabs).toEqual([A])
    expect(openedFile(tabs, { ...B, preview: true })).toEqual([A, { ...B, preview: true }])
    expect(keptFile([{ ...A, preview: true }, B], A.path)).toEqual([A, B])
  })
})

describe('what a topic remembers', () => {
  afterEach(() => {
    Reflect.deleteProperty(globalThis, 'localStorage')
  })

  it('is nothing before anything was opened', () => {
    remember()
    expect(storedFileTabs('s1')).toEqual([])
  })

  it('comes back per topic, from its own key', () => {
    const store = remember()
    storeFileTabs('s1', [A, B])
    storeFileTabs('s2', [B])

    expect(store.has('distributed.files.s1')).toBe(true)
    expect(storedFileTabs('s1')).toEqual([A, B])
    expect(storedFileTabs('s2')).toEqual([B])
  })

  it('drops its key when the last tab closes', () => {
    const store = remember()
    storeFileTabs('s1', [A])
    storeFileTabs('s1', [])
    // No entry rather than an empty list: one fewer key left behind when the
    // topic itself is eventually forgotten.
    expect(store.has('distributed.files.s1')).toBe(false)
    expect(storedFileTabs('s1')).toEqual([])
  })

  it('remembers only retained files, including a preview after it is kept', () => {
    const store = remember()
    storeFileTabs('s1', [A, { ...B, preview: true }])
    expect(storedFileTabs('s1')).toEqual([A])
    storeFileTabs('s1', [{ ...B, preview: true }])
    expect(store.has('distributed.files.s1')).toBe(false)
    storeFileTabs('s1', keptFile([{ ...B, preview: true }], B.path))
    expect(storedFileTabs('s1')).toEqual([B])
  })

  it('starts over rather than trusting an entry that lost its shape', () => {
    const store = remember()
    store.set('distributed.files.s1', 'not json')
    expect(storedFileTabs('s1')).toEqual([])
    store.set('distributed.files.s1', JSON.stringify([{ path: '/work/a' }]))
    expect(storedFileTabs('s1')).toEqual([])
    store.set('distributed.files.s1', JSON.stringify({ root: '/w', path: '/w/a' }))
    expect(storedFileTabs('s1')).toEqual([])
  })

  it('opens nothing lasting in a browser with storage switched off', () => {
    // No stub at all: touching `localStorage` throws, which is what a browser
    // that refuses storage looks like from here.
    expect('localStorage' in globalThis).toBe(false)
    expect(storedFileTabs('s1')).toEqual([])
    expect(() => storeFileTabs('s1', [A])).not.toThrow()
  })
})

describe("where a topic's browser was left", () => {
  afterEach(() => {
    Reflect.deleteProperty(globalThis, 'localStorage')
  })

  it('is nowhere until the browser is opened', () => {
    remember()
    expect(storedBrowserDir('s1')).toBeUndefined()
  })

  it('comes back per topic, under its own key', () => {
    const store = remember()
    storeBrowserDir('s1', '/work/docs')
    storeBrowserDir('s2', '/etc')

    expect(store.has('distributed.browser.s1')).toBe(true)
    // Its own prefix, so a topic with both open keeps them apart.
    expect(store.has('distributed.files.s1')).toBe(false)
    expect(storedBrowserDir('s1')).toBe('/work/docs')
    expect(storedBrowserDir('s2')).toBe('/etc')
  })

  it('drops its key when the tab closes, which is what having none means', () => {
    const store = remember()
    storeBrowserDir('s1', '/work')
    storeBrowserDir('s1', undefined)

    expect(store.has('distributed.browser.s1')).toBe(false)
    expect(storedBrowserDir('s1')).toBeUndefined()
  })

  it('survives a browser with storage switched off', () => {
    Object.defineProperty(globalThis, 'localStorage', {
      value: {
        getItem: () => {
          throw new Error('storage is off')
        },
        setItem: () => {
          throw new Error('storage is off')
        },
        removeItem: () => {
          throw new Error('storage is off')
        },
      },
      configurable: true,
    })

    expect(storedBrowserDir('s1')).toBeUndefined()
    expect(() => storeBrowserDir('s1', '/work')).not.toThrow()
  })
})

/**
 * The slice of `Storage` these tests exercise, over a real map. Node has no
 * `localStorage`; the module reads the global, so the tests put one there.
 */
function remember(): Map<string, string> {
  const store = new Map<string, string>()
  const stub: Pick<Storage, 'getItem' | 'setItem' | 'removeItem'> = {
    getItem: (name) => store.get(name) ?? null,
    setItem: (name, value) => void store.set(name, value),
    removeItem: (name) => void store.delete(name),
  }
  Object.defineProperty(globalThis, 'localStorage', { value: stub, configurable: true })

  return store
}

describe('file tab positions', () => {
  let store = new Map<string, string>()
  beforeEach(() => {
    store = remember()
  })
  afterEach(() => {
    Reflect.deleteProperty(globalThis, 'localStorage')
  })

  it('keeps the positions of tabs still open, and forgets the rest', () => {
    storeFileViews(
      'tpc_1',
      {
        [A.path]: { face: 'preview', preview: { top: 120 }, source: { top: 40, left: 8 } },
        [B.path]: { source: { top: 300 } },
      },
      [A.path],
    )
    expect(storedFileViews('tpc_1')).toEqual({
      [A.path]: {
        face: 'preview',
        preview: { top: 120, left: undefined },
        source: { top: 40, left: 8 },
      },
    })
    expect(storedFileViews('tpc_2')).toEqual({})

    storeFileViews('tpc_1', storedFileViews('tpc_1'), [])
    expect(store.has('distributed.fileviews.tpc_1')).toBe(false)
  })

  it('forgets a closed tab while others stay open', () => {
    storeFileTabs('tpc_1', [A, B])
    storeFileViews(
      'tpc_1',
      { [A.path]: { source: { top: 40 } }, [B.path]: { source: { top: 80 } } },
      [A.path, B.path],
    )
    storeFileTabs('tpc_1', [B])
    expect(Object.keys(storedFileViews('tpc_1'))).toEqual([B.path])
  })

  it('goes with the last open file', () => {
    storeFileTabs('tpc_1', [A])
    storeFileViews('tpc_1', { [A.path]: { source: { top: 40 } } }, [A.path])
    storeFileTabs('tpc_1', [])
    expect(storedFileViews('tpc_1')).toEqual({})
  })

  it('reads an entry it cannot parse as no positions', () => {
    localStorage.setItem('distributed.fileviews.tpc_1', '{')
    expect(storedFileViews('tpc_1')).toEqual({})
    localStorage.setItem(
      'distributed.fileviews.tpc_1',
      JSON.stringify({ [A.path]: { face: 3, source: { top: 'high' } }, [B.path]: 'x' }),
    )
    expect(storedFileViews('tpc_1')).toEqual({
      [A.path]: {
        face: undefined,
        preview: undefined,
        source: { top: undefined, left: undefined },
      },
    })
  })
})
