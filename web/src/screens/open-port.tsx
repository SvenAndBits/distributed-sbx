import { Switch } from '@base-ui/react/switch'
import { useState } from 'react'
import type { HubClient } from '../api/client.ts'
import type { RelaySettingsStatus } from '../api/types.ts'
import { Modal } from '../ui/kit.tsx'
import { useTopicPageOpener } from '../ui/topic-pages.tsx'

export function OpenPort({
  api,
  topicId,
  topicName,
  nodeName,
  port,
  settings,
  onCancel,
}: {
  api: HubClient
  topicId: string
  topicName: string
  nodeName: string
  port: number
  settings: RelaySettingsStatus
  onCancel: () => void
}) {
  const [rewriteHost, setRewriteHost] = useState(settings.rewriteHost)
  const [failure, setFailure] = useState('')
  const [busy, setBusy] = useState(false)
  const openPage = useTopicPageOpener(api)

  return (
    <Modal
      title="Open port"
      subtitle={`${topicName} · ${nodeName} · port ${port}`}
      onCancel={onCancel}
      sealed={busy}
      footer={
        <>
          <button type="button" className="btn" disabled={busy} onClick={onCancel}>
            Cancel
          </button>
          <button
            type="button"
            className="btn btn-primary"
            disabled={busy || !settings.enabled}
            onClick={(event) => {
              setBusy(true)
              setFailure('')
              void openPage({
                source: {
                  kind: 'port',
                  topicId,
                  request: { port, rewriteHost },
                  path: '/',
                  title: `${topicName} :${port}`,
                },
                modifiers: event,
              }).then(onCancel, (error: Error) => {
                setFailure(error.message)
                setBusy(false)
              })
            }}
          >
            {busy ? 'Opening...' : 'Open in browser'}
          </button>
        </>
      }
    >
      <div className="grid gap-4 text-sm text-dim">
        <p>
          The node selects this topic's owned listener and detects HTTP or HTTPS. The relay opens it
          in your browser, not on this machine's localhost.
        </p>
        <div className="flex items-center gap-3">
          <Switch.Root
            aria-label="Rewrite Host header"
            checked={rewriteHost}
            disabled={busy}
            onCheckedChange={setRewriteHost}
            className="relative h-5 w-9 shrink-0 rounded-full border border-line-2 bg-surface data-[checked]:border-accent data-[checked]:bg-accent"
          >
            <Switch.Thumb className="absolute top-0.5 left-0.5 size-3.5 rounded-full bg-ink-3 data-[checked]:translate-x-4 data-[checked]:bg-on-accent" />
          </Switch.Root>
          <span>Rewrite Host header</span>
        </div>
        <p className="text-xs">
          Starts with the global default ({settings.rewriteHost ? 'on' : 'off'}). When on, sends the
          local target's Host header instead of the public relay host. This choice applies only to
          this opening.
        </p>
        <p className="text-xs">
          Matching lease settings reuse the origin. Different Host or scheme settings replace the
          lease and disconnect its existing tabs.
        </p>
        {!settings.enabled ? (
          <p role="status">Relay is off. Configure the hub's relay host to open ports.</p>
        ) : null}
        {failure ? (
          <p role="alert" className="text-bad-ink">
            {failure}
          </p>
        ) : null}
      </div>
    </Modal>
  )
}
