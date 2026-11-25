import { afterEach, describe, expect, it } from 'vitest'

import {
  acceptsFileDrag,
  type FileDrag,
  fileDragEnded,
  fileDragInFlight,
  fileDragStarted,
  moveRoot,
  parseFileDrag,
  serialiseFileDrag,
} from './file-drag.ts'

const dragged: FileDrag = {
  nodeId: 'node-1',
  topicId: 'topic-1',
  path: '/srv/work/docs/inside.md',
  view: 'tree',
}

const into = (dir: string) => ({
  nodeId: 'node-1',
  topicId: 'topic-1',
  dir,
})

afterEach(() => fileDragEnded())

describe('serialiseFileDrag and parseFileDrag', () => {
  it('carries an entry there and back', () => {
    expect(parseFileDrag(serialiseFileDrag(dragged))).toEqual(dragged)
  })

  it('refuses a payload that is not JSON at all', () => {
    expect(parseFileDrag('/srv/work/docs/inside.md')).toBeUndefined()
  })

  it('refuses JSON that is missing a field, rather than moving an undefined path', () => {
    const { path: _path, ...rest } = dragged
    expect(parseFileDrag(JSON.stringify(rest))).toBeUndefined()
  })

  it('refuses a relative path, which no route here would accept', () => {
    expect(parseFileDrag(JSON.stringify({ ...dragged, path: 'docs/inside.md' }))).toBeUndefined()
  })

  it('refuses a view that is neither of the two collections', () => {
    expect(parseFileDrag(JSON.stringify({ ...dragged, view: 'rail' }))).toBeUndefined()
  })
})

describe('moveRoot', () => {
  it("keeps the taking view's own root when the drag started in it", () => {
    expect(moveRoot(dragged, 'tree', '/srv/work', '/srv/work/papers')).toBe('/srv/work')
  })

  it('roots a move out of the tree at what contains both ends of it', () => {
    const target = '/srv/other/inbox'
    expect(moveRoot(dragged, 'browser', target, target)).toBe('/srv')
  })

  it('roots a move out of the browser at what contains both ends of it', () => {
    const carried = { ...dragged, path: '/etc/nginx/nginx.conf', view: 'browser' as const }
    expect(moveRoot(carried, 'tree', '/srv/work', '/srv/work/docs')).toBe('/')
  })
})

describe('acceptsFileDrag', () => {
  it('takes an entry into another directory of the same workspace', () => {
    expect(acceptsFileDrag(dragged, into('/srv/work/papers'))).toBe(true)
  })

  it('takes an entry up to the root of the tree it came from', () => {
    expect(acceptsFileDrag(dragged, into('/srv/work'))).toBe(true)
  })

  it('refuses the directory it is already in', () => {
    expect(acceptsFileDrag(dragged, into('/srv/work/docs'))).toBe(false)
  })

  it('refuses another node, where the path means somebody else', () => {
    expect(acceptsFileDrag(dragged, { ...into('/srv/work/papers'), nodeId: 'node-2' })).toBe(false)
  })

  it('refuses another topic on the same node', () => {
    expect(acceptsFileDrag(dragged, { ...into('/srv/work/papers'), topicId: 'topic-2' })).toBe(
      false,
    )
  })

  it('refuses a folder dropped on itself', () => {
    const folder = { ...dragged, path: '/srv/work/docs' }
    expect(acceptsFileDrag(folder, into('/srv/work/docs'))).toBe(false)
  })

  it('refuses a folder dropped inside itself', () => {
    const folder = { ...dragged, path: '/srv/work/docs' }
    expect(acceptsFileDrag(folder, into('/srv/work/docs/deeper'))).toBe(false)
  })

  it('does not mistake a sibling with the same prefix for a descendant', () => {
    const folder = { ...dragged, path: '/srv/work/docs' }
    expect(acceptsFileDrag(folder, into('/srv/work/docs-archive'))).toBe(true)
  })
})

describe('the drag in flight', () => {
  it('is nothing until a drag starts, and nothing again when it ends', () => {
    expect(fileDragInFlight()).toBeUndefined()
    fileDragStarted(dragged)
    expect(fileDragInFlight()).toEqual(dragged)
    fileDragEnded()
    expect(fileDragInFlight()).toBeUndefined()
  })
})
