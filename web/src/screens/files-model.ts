import { useRef, useState } from 'react'

import { ApiError, type FileContent, type SaveTerms, type Written } from '../api/client.ts'
import type { FileList } from '../api/protocol.ts'
import type { BrowsedTopic } from '../api/types.ts'
import { saveBlob } from '../ui/download.ts'
import { baseName, childPath, parentPath, relativePath } from '../ui/files.ts'
import type { FilesTarget } from './files-target.ts'

/**
 * The half of the hub's client this model uses. Named here rather than taken
 * as the whole `HubClient` so that what the model talks to is six calls a
 * test can stand in for, and so that adding a route to the hub does not add
 * one to what a filesystem is.
 */
export interface FilesApi {
  listFiles(nodeId: string, root: string, path: string, topic?: BrowsedTopic): Promise<FileList>
  readFile(nodeId: string, root: string, path: string, topic?: BrowsedTopic): Promise<FileContent>
  writeFile(
    nodeId: string,
    root: string,
    path: string,
    body: Blob,
    save: SaveTerms,
    topic?: BrowsedTopic,
  ): Promise<Written>
  deleteFile(
    nodeId: string,
    root: string,
    path: string,
    recursive: boolean,
    topic?: BrowsedTopic,
  ): Promise<void>
  moveFile(
    nodeId: string,
    root: string,
    path: string,
    to: string,
    overwrite: boolean,
    topic?: BrowsedTopic,
  ): Promise<void>
  createEntry(
    nodeId: string,
    root: string,
    path: string,
    dir: boolean,
    topic?: BrowsedTopic,
  ): Promise<void>
}

/**
 * What one workspace's filesystem looks like to the app, and everything the
 * app does to it.
 *
 * It lives above the rail rather than inside the Files tab because the tree is
 * not the only view of it: the tab unmounts whenever the operator looks at
 * Mounts and comes back to the same directories, and a second view of the same
 * workspace — a browser pane beside the terminals — reads the same listings.
 * A component's own cache would go with it and leave the tab with nothing to
 * draw until the round trips came back, and two views of one directory could
 * disagree about what is in it. The directories are still read again when the
 * tab comes back — an agent writes files while nobody is looking at them —
 * but the rows the operator left are on screen while that happens.
 *
 * Keyed by absolute directory path and nothing else. A listing is a fact about
 * a directory, not about which root the request that fetched it named — the
 * tree asks rooted at the topic's directory, and a view that roots
 * its requests somewhere else gets the same answer for the same directory. So
 * the root is an argument to every call rather than a property of the model,
 * and only the node and the topic — the workspace itself — identify it.
 *
 * Nothing here polls. The hub's 2-second poll re-renders everything above this
 * and hands it a fresh target object each time; that must never walk a
 * directory again, least of all on a machine that just became unreachable. The
 * model therefore starts no work of its own, and its callers keep their
 * fetching out of anything that re-runs on that poll.
 */
export interface FilesModel {
  /** Where the rail's tree is rooted, and which workspace this model is of. */
  target: FilesTarget
  /**
   * The workspace itself, as one string: the node and the topic. Two topics of one project share a checkout, so the root does
   * not say which workspace a view is of — a view that has to start again
   * when the workspace changes under it watches this, not the root.
   */
  identity: string
  /** Every directory listed so far, by absolute path. */
  lists: ReadonlyMap<string, FileList>
  /** The one thing that went wrong, said above the tree until the next answer. */
  trouble?: string
  /**
   * What the node said about each directory it refused to list, until that
   * directory lists. The trouble line is shared, and any listing that succeeds
   * clears it; a view showing a refused directory reads its words here.
   */
  refusals: ReadonlyMap<string, string>
  /** Puts a sentence on the trouble line — what a view's own refusals use. */
  say(trouble: string | undefined): void
  /**
   * Lists one directory and caches it, answering with the listing so a caller
   * that needs its contents — the delete dialog counts them — does not have to
   * wait for a render. A refusal lands on the trouble line and answers
   * undefined.
   */
  list(root: string, dir: string): Promise<FileList | undefined>
  /** Drops what is cached at and under a path, for one that no longer exists. */
  forget(path: string): void
  /**
   * Lands files in a directory, asking `replace` per name that is already
   * taken, and reloads the directory. Dropped folders are refused by name,
   * after the reload, because the reload clears the trouble line.
   */
  upload(
    root: string,
    dir: string,
    dropped: { files: File[]; folders: string[] },
    replace: (name: string) => Promise<boolean>,
  ): Promise<void>
  /** Saves a file through the browser, under the name it has on the node. */
  download(root: string, path: string, name: string): Promise<void>
  /**
   * Deletes an entry and reloads the directory it was in.
   *
   * `gone` is called once the entry is off the machine and before anything on
   * screen changes, which is the only moment a view can move focus off the row
   * that is about to disappear with it.
   */
  remove(root: string, path: string, recursive: boolean, gone: () => void): Promise<boolean>
  /** Renames or moves an entry, reloading the directory at each end. */
  move(root: string, path: string, to: string): Promise<boolean>
  /** Creates an entry and refreshes ancestors. Failures belong to the inline input. */
  create(root: string, path: string, dir: boolean): Promise<boolean>
}

/**
 * The model for the workspace the hub is looking at, or undefined when it is
 * looking at nothing that has files.
 *
 * Its cache is emptied when the workspace changes — another node, another
 * topic — because a path means a different file there. It is not emptied when
 * the root changes: another base directory picked in the tree does not change
 * what is in a directory that was already read.
 */
export function useFilesModel(api: FilesApi, target?: FilesTarget): FilesModel | undefined {
  const [lists, setLists] = useState<ReadonlyMap<string, FileList>>(new Map())
  const [trouble, setTrouble] = useState<string>()
  const [refusals, setRefusals] = useState<ReadonlyMap<string, string>>(new Map())

  // The workspace these listings are of. Compared as a string, so the poll
  // handing over a fresh target object every two seconds is not a change.
  const identity = target === undefined ? '' : `${target.nodeId}\0${target.topic.id}`
  // What every request in flight was issued against. A request that comes
  // back after the workspace changed is about a machine or a VM nobody is
  // looking at any more: its listing would land in the new workspace's cache
  // under a path that means something else there, and its refusal would sit
  // on the new workspace's trouble line. Both are dropped instead.
  const issued = useRef(identity)
  const [listed, setListed] = useState(identity)
  if (listed !== identity) {
    setListed(identity)
    setLists(new Map())
    setTrouble(undefined)
    setRefusals(new Map())
    issued.current = identity
  }

  if (target === undefined) return undefined

  const topic = target.topic
  const nodeId = target.nodeId

  /**
   * Whether the workspace these calls belong to is still the one on screen.
   *
   * Every call below is judged against `identity` — this render's workspace,
   * which is the one whose `nodeId` and `topic` it sends — rather than against
   * whatever is current when it happens to run. A mutation reloads a directory
   * after its own round trip, and the workspace can have changed by then: that
   * reload still goes to the old machine, because that is what its closure
   * holds, so it is the old workspace's request and its answer is dropped.
   */
  const current = () => identity === issued.current

  const said = (error: unknown, fallback: string) => {
    if (!current()) return
    setTrouble(error instanceof Error ? error.message : fallback)
  }

  /** Whether a path is the given one or something beneath it. */
  const inside = (dir: string, path: string) =>
    dir === path || dir.startsWith(path.endsWith('/') ? path : `${path}/`)

  const list = async (root: string, dir: string): Promise<FileList | undefined> => {
    try {
      const answer = await api.listFiles(nodeId, root, dir, topic)
      if (!current()) return undefined
      setLists((previous) => new Map(previous).set(dir, answer))
      setTrouble(undefined)
      setRefusals((previous) => {
        if (!previous.has(dir)) return previous
        const next = new Map(previous)
        next.delete(dir)
        return next
      })

      return answer
    } catch (error) {
      if (current()) {
        const words = error instanceof Error ? error.message : 'listing failed'
        setRefusals((previous) => new Map(previous).set(dir, words))
      }
      said(error, 'listing failed')

      return undefined
    }
  }

  const forget = (path: string) => {
    setLists((previous) => new Map([...previous].filter(([dir]) => !inside(dir, path))))
  }

  return {
    target,
    identity,
    lists,
    trouble,
    refusals,
    say: setTrouble,
    list,
    forget,

    async upload(root, dir, dropped, replace) {
      for (const file of dropped.files) {
        const path = childPath(dir, file.name)
        try {
          await api.writeFile(nodeId, root, path, file, { overwrite: false }, topic)
        } catch (error) {
          if (error instanceof ApiError && error.status === 409) {
            if (!(await replace(file.name))) continue
            try {
              await api.writeFile(nodeId, root, path, file, { overwrite: true }, topic)
            } catch (again) {
              said(again, 'upload failed')
            }
          } else {
            said(error, 'upload failed')
          }
        }
      }

      await list(root, dir)

      // Said after the reload, which clears the trouble line on success — a
      // refusal the refresh quietly wiped would be a drop that looked taken.
      if (dropped.folders.length > 0 && current()) {
        const named = dropped.folders.map((name) => `“${name}”`).join(', ')
        setTrouble(
          dropped.folders.length === 1
            ? `${named} is a folder, and a folder cannot be uploaded — only files.`
            : `${named} are folders, and folders cannot be uploaded — only files.`,
        )
      }
    },

    async download(root, path, name) {
      try {
        // As a blob through the client, because the request needs the
        // credential and a bare href cannot carry one. `blob:` is in the CSP.
        const got = await api.readFile(nodeId, root, path, topic)
        saveBlob(got.bytes, name)
      } catch (error) {
        said(error, 'download failed')
      }
    },

    async remove(root, path, recursive, gone) {
      try {
        await api.deleteFile(nodeId, root, path, recursive, topic)
      } catch (error) {
        said(error, 'delete failed')

        return false
      }
      if (!current()) return false
      gone()
      forget(path)
      await list(root, parentPath(path))

      return true
    },

    async move(root, path, to) {
      try {
        // Never with overwrite: a rename that silently replaced the file next
        // to it is the one mistake this feature could make that nothing
        // undoes. The 409 is the answer, and it is shown.
        await api.moveFile(nodeId, root, path, to, false, topic)
      } catch (error) {
        if (error instanceof ApiError && error.status === 409) {
          if (current()) setTrouble(`“${baseName(to)}” is already there.`)
        } else {
          said(error, 'the move failed')
        }

        return false
      }
      if (!current()) return false
      // What was listed under the old path is at the new one now.
      forget(path)
      await list(root, parentPath(path))
      const landed = parentPath(to)
      if (landed !== parentPath(path)) await list(root, landed)

      return true
    },

    async create(root, path, dir) {
      try {
        await api.createEntry(nodeId, root, path, dir, topic)
      } catch (error) {
        if (error instanceof ApiError && error.status === 409) {
          throw new Error(`“${baseName(path)}” is already there.`)
        }
        throw error
      } finally {
        // A failed create can still have made parents. Refresh from the
        // destination root down, including cached ancestors in the other view.
        const ancestors = new Set([...lists.keys()].filter((at) => inside(root, at)))
        let at = root
        ancestors.add(at)
        const relative = relativePath(root, path)
        for (const part of relative.split('/').slice(0, -1)) {
          at = childPath(at, part)
          ancestors.add(at)
        }
        for (const ancestor of ancestors) {
          if (!current()) break
          try {
            const answer = await api.listFiles(nodeId, ancestor, ancestor, topic)
            if (current()) setLists((previous) => new Map(previous).set(ancestor, answer))
          } catch (error) {
            // The disk may contain only a prefix after failed creation. A
            // missing parent is expected here; other refresh failures are not.
            if (error instanceof ApiError && error.status === 404) break
            said(error, 'refreshing files failed')
            break
          }
        }
      }
      return current()
    },
  }
}
