import { Popover } from '@base-ui/react/popover'
import type { BrowserRequest, TopicView } from '../api/types.ts'
import { number } from '../ui/format.ts'
import { WebIcon } from '../ui/icons.tsx'
import { HeldInDialog } from '../ui/kit.tsx'
import { Notice } from '../ui/notice.tsx'
import { type BrowserRequests, browserRequestAddress } from './browser-requests.ts'

export function BrowserRequestsBadge({
  view,
  requests,
  processor,
}: {
  view: TopicView
  requests: BrowserRequest[]
  processor: BrowserRequests
}) {
  if (requests.length === 0) return null // An empty topic has no browser attention badge.
  return (
    <Popover.Root>
      <Popover.Trigger
        aria-label={`${number(requests.length)} browser requests for ${view.topic.name}`}
        className="grid shrink-0 cursor-pointer grid-flow-col items-center gap-1 rounded border-0 bg-transparent px-0.5 font-mono text-2xs text-waiting-ink outline-none hover:bg-wash-2 focus-visible:ring-1 focus-visible:ring-accent"
      >
        <WebIcon />
        {number(requests.length)}
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Positioner sideOffset={4} align="end" className="z-40">
          <Popover.Popup className="grid w-80 max-w-[calc(100vw-2rem)] gap-0.5 rounded-lg border border-line bg-card p-1.5 text-xs shadow-lg outline-none">
            <HeldInDialog />
            <Popover.Title className="px-1.5 pt-1 pb-0.5 font-medium text-waiting-ink">
              Browser requests for {view.topic.name}
            </Popover.Title>
            {requests.map((request) => {
              const status = processor.status(request.id)
              return (
                <div key={request.id} className="grid gap-2 rounded-md p-1.5">
                  <div className="break-all font-mono text-2xs text-dim">
                    {browserRequestAddress(request)}
                  </div>
                  {status.error ? (
                    <Notice
                      severity={status.error === 'Popup blocked' ? 'warning' : 'error'}
                      className="rounded px-2"
                    >
                      {status.error}
                    </Notice>
                  ) : null}
                  <div className="flex items-center gap-2">
                    <button
                      type="button"
                      className="btn"
                      disabled={status.busy || status.handedOff}
                      onClick={(event) => void processor.open(request, event)}
                    >
                      {status.busy ? (status.handedOff ? 'Acknowledging…' : 'Opening…') : 'Open'}
                    </button>
                    <button
                      type="button"
                      className="btn"
                      disabled={status.busy}
                      onClick={() => void processor.dismiss(request)}
                    >
                      Dismiss
                    </button>
                  </div>
                </div>
              )
            })}
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  )
}
