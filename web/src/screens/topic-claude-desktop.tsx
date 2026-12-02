import { useCallback, useEffect, useMemo, useState } from 'react'
import type { TopicClaudeDesktop as ClaudeDesktopState, HubClient } from '../api/client.ts'
import { Card } from '../ui/card.tsx'
import { Switch } from '../ui/kit.tsx'
import { NetworkPending } from '../ui/network-pending.tsx'
import { poll } from '../ui/poll.ts'

const REFRESH = 2000

type ClaudeDesktopClient = Pick<HubClient, 'topicClaudeDesktop' | 'setTopicClaudeDesktop'>

/**
 * The topic's Claude Desktop switch: whether its sandbox opens the
 * destinations Claude Desktop's own Claude Code reaches. A running sandbox
 * applies a change at its next restart, and the card says so until then.
 */
export function TopicClaudeDesktop({
  api,
  topicId,
}: {
  api: ClaudeDesktopClient
  topicId: string
}) {
  const [state, setState] = useState<ClaudeDesktopState>()
  const [failure, setFailure] = useState('')
  const [busy, setBusy] = useState(false)
  // Writes exclude polls, and a read older than a write cannot replace it.
  const scope = useMemo(
    () => ({ api, topicId, live: false, generation: 0, writing: false }),
    [api, topicId],
  )
  const refresh = useCallback(async () => {
    const generation = ++scope.generation
    try {
      const answer = await api.topicClaudeDesktop(topicId)
      if (scope.live && scope.generation === generation) {
        setState(answer)
        setFailure('')
      }
    } catch (error) {
      if (scope.live && scope.generation === generation)
        setFailure(error instanceof Error ? error.message : String(error))
    }
  }, [api, topicId, scope])
  useEffect(() => {
    scope.live = true
    const stop = poll(async () => {
      if (!scope.writing) await refresh()
    }, REFRESH)
    return () => {
      scope.live = false
      scope.generation++
      stop()
    }
  }, [refresh, scope])
  const change = async (enabled: boolean) => {
    // Caller validation: repeated clicks cannot start a second write.
    if (!scope.live || scope.writing) return
    scope.writing = true
    scope.generation++
    setBusy(true)
    try {
      await api.setTopicClaudeDesktop(topicId, enabled)
      if (scope.live) await refresh()
    } catch (error) {
      if (scope.live) {
        await refresh()
        setFailure(error instanceof Error ? error.message : String(error))
      }
    } finally {
      scope.writing = false
      if (scope.live) setBusy(false)
    }
  }

  return (
    <Card
      name="Claude Desktop"
      className=""
      title={
        <Switch
          name="topic-claude-desktop"
          label="Claude Desktop"
          checked={state?.enabled ?? false}
          disabled={state === undefined || busy}
          onChange={(enabled) => void change(enabled)}
        />
      }
    >
      {failure !== '' && (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      )}
      {state?.restartPending ? <NetworkPending /> : null}
    </Card>
  )
}
