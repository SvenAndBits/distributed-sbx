import { commonAncestor, parentPath } from './files.ts'

/**
 * What one entry of a workspace's filesystem looks like while it is being
 * dragged, and the rules about where it may land.
 *
 * Its own module because two collections carry it: the rail's tree and the
 * browser's table. Both put the same type on the drag and both read it back,
 * so the shape is written once here rather than agreed twice.
 */

/**
 * The drag type the entry travels under. A custom type rather than a mime
 * type: what is dragged is a path on one machine, which means nothing to
 * anything but this app, and a `text/plain` payload would let a file manager
 * accept a drop it cannot possibly perform.
 */
export const FILE_DRAG_TYPE = 'application/x-distributed-file'

/**
 * Which of the two collections a drag started in.
 *
 * On the payload because the receiving view has to know whether the drop
 * crosses between them: a move within one view is rooted at that view's own
 * root, and a move across them cannot be — see `moveRoot`. Nothing else is
 * decided by it; a drag from the tree and a drag from the table are otherwise
 * the same gesture.
 */
export type FileView = 'tree' | 'browser'

/** One entry being dragged: which workspace it is in, and where in it. */
export interface FileDrag {
  nodeId: string
  topicId: string
  /** The absolute path of the entry in the topic's guest. */
  path: string
  view: FileView
}

/** Where a drop would put it: a workspace, and a directory in it. */
export interface FileDropTarget {
  nodeId: string
  topicId: string
  /** The absolute path of the directory the entry would land in. */
  dir: string
}

export function serialiseFileDrag(drag: FileDrag): string {
  return JSON.stringify(drag)
}

/**
 * The entry a drag carries, or undefined when the payload is not one of ours.
 *
 * Anything can put a string on a drag under any type, so the text is parsed
 * rather than trusted: a drop whose payload does not have all four fields is
 * not an entry of this app's and is refused like any other stranger.
 */
export function parseFileDrag(text: string): FileDrag | undefined {
  let parsed: unknown
  try {
    parsed = JSON.parse(text)
  } catch {
    return undefined
  }
  if (typeof parsed !== 'object' || parsed === null) return undefined
  const drag = parsed as Partial<Record<keyof FileDrag, unknown>>
  if (typeof drag.nodeId !== 'string' || drag.nodeId === '') return undefined
  if (typeof drag.topicId !== 'string' || drag.topicId === '') return undefined
  if (typeof drag.path !== 'string' || !drag.path.startsWith('/')) return undefined
  if (drag.view !== 'tree' && drag.view !== 'browser') return undefined

  return {
    nodeId: drag.nodeId,
    topicId: drag.topicId,
    path: drag.path,
    view: drag.view,
  }
}

/**
 * What a dropped move is rooted at, for the view that is taking the drop.
 *
 * A drop inside one view is rooted where that view already is: the tree's root
 * contains every row of the tree, the browser's directory contains every row of
 * its table, and a move between two of them needs nothing wider.
 *
 * A drop that crossed between the two views cannot use either root. The tree
 * stays at the topic's directory while the browser goes anywhere on
 * the machine, so the source may be somewhere the destination's view can not
 * see and the other way round — and the node confines both `path` and `to` to
 * the one root it is given. The narrowest root that contains both is their
 * longest common ancestor, which is what such a move is asked under. It can be
 * `/`, when the two are on opposite sides of the filesystem, and that grants
 * the operator nothing the browser tab's goto does not already give them: a
 * root is where the node may look, and the goto sends any absolute path as a
 * root of its own.
 *
 * One case answers with a directory that is neither view's. A topic whose in-guest harness has not yet reported a working directory leaves the
 * tree rooted at the host checkout path while the browser can already be at a
 * guest path, so the common ancestor of the two is a directory the guest does
 * not have. The node refuses the move, the trouble line says what it refused,
 * and no file moves — which is the honest end for a drag between two views
 * that are not yet looking at the same machine.
 */
export function moveRoot(drag: FileDrag, taking: FileView, root: string, dir: string): string {
  return drag.view === taking ? root : commonAncestor(drag.path, dir)
}

/**
 * Whether dropping this entry into that directory is a move worth making.
 *
 * Four refusals. Another node or another topic is a different filesystem, and a move is one `rename` on
 * one machine: nothing here can carry bytes between two of them. Its own
 * parent is where it already is. Itself, or anything under it, is a directory
 * being moved inside itself, which the node would refuse and which would take
 * the rest of the tree with it if it did not.
 */
export function acceptsFileDrag(drag: FileDrag, target: FileDropTarget): boolean {
  if (drag.nodeId !== target.nodeId) return false
  if (drag.topicId !== target.topicId) return false
  if (target.dir === parentPath(drag.path)) return false

  return target.dir !== drag.path && !target.dir.startsWith(`${drag.path}/`)
}

/**
 * The entry the pointer or the keyboard is carrying right now, if it started
 * in this page.
 *
 * The browser hands a drop target the payload only when the drop happens: for
 * the whole drag before that, all a collection can see is the *types* on the
 * drag. Deciding whether a folder is a valid target needs the path, so the
 * collection the drag started in records it here and every collection deciding
 * reads it — which is also how the rail's tree and the browser's table agree
 * about a drag that crosses between them.
 *
 * A drag from another tab of the hub therefore has no record and is refused:
 * it would be a move on a machine this page may not even be looking at, and
 * there is no honest way to show the operator where it would land.
 */
let dragging: FileDrag | undefined

export function fileDragStarted(drag: FileDrag): void {
  dragging = drag
}

export function fileDragEnded(): void {
  dragging = undefined
}

export function fileDragInFlight(): FileDrag | undefined {
  return dragging
}
