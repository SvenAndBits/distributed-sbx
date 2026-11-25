import type { BrowsedTopic, TopicView } from '../api/types.ts'

/** Where the rail's file tree looks, and which workspace it is asking about. */
export interface FilesTarget {
  nodeId: string
  root: string
  /**
   * The browsed topic. It rides every file request the tree makes, because a
   * project's topics share one checkout on the node and the root alone does
   * not say whose VM to ask.
   */
  topic: BrowsedTopic
}

/**
 * What the rail browses for the selected topic: its own directory, the host
 * checkout path re-aimed by the node at the clone in the VM. A topic without a directory has nothing to
 * browse.
 */
export function filesTarget(topic?: TopicView): FilesTarget | undefined {
  if (topic === undefined || topic.topic.dir === '') return undefined

  return {
    nodeId: topic.nodeId,
    root: topic.topic.dir,
    topic: { id: topic.topic.id },
  }
}
