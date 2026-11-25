import { useRef, useState } from 'react'
import loginGuide from '../../../docs/provider-login-recovery.md?raw'
import type { NoticeView, TopicView } from '../api/types.ts'
import { GuideDialog } from '../ui/guide-dialog.tsx'
import { type SidebarActions, topicStopped } from './sidebar.tsx'

export interface NoticeTopicActions {
  view: TopicView
  actions: SidebarActions | null
}

/** Recovery is selected by the producer's identity, never by diagnostic text. */
export function NoticeActions({
  notice,
  topic,
}: {
  notice: NoticeView
  topic?: NoticeTopicActions
}) {
  const [guide, setGuide] = useState(false)
  const restart = useRef<HTMLButtonElement>(null)
  if (
    notice.source === 'oauth' &&
    ['grant-unavailable:', 'grant-write-failed:'].some(
      (prefix) => notice.key.startsWith(prefix) && notice.key.length > prefix.length,
    ) &&
    !notice.topicId
  ) {
    return (
      <div className="mt-2">
        <button type="button" className="btn" onClick={() => setGuide(true)}>
          Login recovery…
        </button>
        {guide ? (
          <GuideDialog
            title="Provider login recovery"
            source={loginGuide}
            onClose={() => setGuide(false)}
          />
        ) : null}
      </div>
    )
  }

  // The caller must own the notice's topic and node before offering a local action.
  if (!topic || notice.nodeId !== topic.view.nodeId || notice.topicId !== topic.view.topic.id)
    return null
  const { view, actions } = topic
  const busy =
    view.lifecycle?.state === 'preparing' ||
    view.lifecycle?.operation?.status === 'accepted' ||
    view.lifecycle?.operation?.status === 'running'
  // A stopped topic runs again through Start, which its row menu and dashboard carry.
  const unavailable = view.nodeAway === true || view.archived || topicStopped(view) || busy

  if (notice.source === 'ssh-agent' && notice.key === 'unavailable') {
    return (
      <div className="mt-2">
        <button
          ref={restart}
          type="button"
          className="btn"
          aria-haspopup="dialog"
          disabled={unavailable || actions === null}
          onClick={() => actions?.restart(view, restart)}
        >
          Restart Sandbox…
        </button>
      </div>
    )
  }
  return null
}
