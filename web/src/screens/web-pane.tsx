import { type RefObject, useLayoutEffect, useRef, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import type { DesktopBrowserAction } from '../api/desktop.ts'
import { CodeIcon, ExternalWindowIcon, ResetIcon, StopIcon } from '../ui/icons.tsx'
import { IconButton } from '../ui/kit.tsx'
import { watchNativePage } from '../ui/native-page.ts'
import { Notice } from '../ui/notice.tsx'
import { openPageExternally, type TopicPage } from '../ui/topic-pages.tsx'

export function WebPane({
  page,
  api,
  focusRequested,
}: {
  page: TopicPage
  api: Pick<HubClient, 'origin' | 'openRelayLease'>
  focusRequested: RefObject<boolean>
}) {
  const browser = globalThis.distributedDesktop?.browser
  const content = useRef<HTMLDivElement>(null)
  const [failure, setFailure] = useState('')
  const { state } = page
  const usable = page.ready && !state.closed
  const error = failure || state.error || (state.closed ? 'The browser page was closed.' : '')
  useLayoutEffect(() => {
    if (!browser || !content.current || !usable || error) return
    const watch = watchNativePage(
      content.current,
      page.id,
      browser,
      () => setFailure('Could not display the browser page'),
      () => {
        if (!focusRequested.current) return // Only explicit selection transfers keyboard ownership.
        focusRequested.current = false
        void browser
          .command(page.id, 'focus')
          .catch(() => setFailure('Could not focus the browser page'))
      },
    )
    return () => watch.stop()
  }, [browser, page.id, usable, error, focusRequested])

  const command = (action: DesktopBrowserAction) => {
    setFailure('')
    void browser?.command(page.id, action).catch(() => setFailure('The browser command failed'))
  }
  return (
    <div className="flex min-h-0 flex-1 flex-col bg-card">
      <div className="flex shrink-0 items-center gap-1 border-b border-line bg-surface px-2 py-1">
        <IconButton
          label="Back"
          tooltip={null}
          disabled={!usable || !state.canGoBack}
          onClick={() => command('back')}
        >
          ←
        </IconButton>
        <IconButton
          label="Forward"
          tooltip={null}
          disabled={!usable || !state.canGoForward}
          onClick={() => command('forward')}
        >
          →
        </IconButton>
        <IconButton
          label={state.loading ? 'Stop loading' : 'Reload page'}
          disabled={!usable}
          onClick={() => command(state.loading ? 'stop' : 'reload')}
        >
          {state.loading ? <StopIcon /> : <ResetIcon />}
        </IconButton>
        <input
          aria-label="Page address"
          readOnly
          value={state.url}
          className="min-w-0 flex-1 rounded border border-line bg-card px-2 py-1 font-mono text-2xs text-dim"
        />
        <IconButton
          label="Open in system browser"
          onClick={() =>
            void openPageExternally(api, page.source).catch(() =>
              setFailure('Could not open the page in the system browser'),
            )
          }
        >
          <ExternalWindowIcon />
        </IconButton>
        <IconButton label="Developer tools" disabled={!usable} onClick={() => command('devtools')}>
          <CodeIcon />
        </IconButton>
      </div>
      {error ? (
        <Notice severity="error">{error}</Notice>
      ) : state.loading ? (
        <Notice label="Page loading">Loading…</Notice>
      ) : null}
      <div ref={content} className="min-h-0 flex-1" />
    </div>
  )
}
