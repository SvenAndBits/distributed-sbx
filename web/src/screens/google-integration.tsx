import { Menu } from '@base-ui/react/menu'
import { useLayoutEffect, useRef, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import { connectGoogle } from '../api/google.ts'
import { when } from '../ui/format.ts'
import { IconButton, Modal } from '../ui/kit.tsx'
import { gravely, item, Surface, separator } from '../ui/menu.tsx'
import { GoogleClientDialog } from './google-client-dialog.tsx'
import {
  type GoogleLoginPhase,
  googleConnectionChoice,
  googleConnectionLabel,
  useGoogleStatus,
} from './google-status.ts'
import { SettingsHeading } from './settings-sections.tsx'

export function GoogleIntegration({ api }: { api: HubClient }) {
  const {
    status,
    redirect,
    failure: readFailure,
    refresh,
    accept,
    invalidate,
    scope,
  } = useGoogleStatus(api)
  const [failure, setFailure] = useState('')
  const [editing, setEditing] = useState(false)
  const [details, setDetails] = useState(false)
  const [disconnecting, setDisconnecting] = useState(false)
  const [busy, setBusy] = useState(false)
  const [loginPhase, setLoginPhase] = useState<GoogleLoginPhase>('idle')
  const login = useRef<AbortController | undefined>(undefined)
  const working = useRef(false)
  const trigger = useRef<HTMLButtonElement>(null)
  useLayoutEffect(() => {
    setFailure('')
    setBusy(false)
    working.current = false
    setLoginPhase('idle')
    setEditing(false)
    setDetails(false)
    setDisconnecting(false)
    return () => {
      scope.generation++
      login.current?.abort()
      login.current = undefined
    }
  }, [scope])
  const run = async (work: () => Promise<unknown>) => {
    // Defend the caller from a second action before React paints the busy state.
    if (working.current) return
    working.current = true
    invalidate()
    setBusy(true)
    setFailure('')
    try {
      await work()
      if (!scope.active) return
      setDisconnecting(false)
      await refresh()
    } catch (error) {
      if (!scope.active) return
      setFailure(error instanceof Error ? error.message : String(error))
      await refresh()
    } finally {
      if (scope.active) {
        working.current = false
        setBusy(false)
        setLoginPhase('idle')
      }
    }
  }
  const connect = () => {
    void run(async () => {
      const controller = new AbortController()
      login.current = controller
      setLoginPhase('authorizing')
      try {
        const connected = await connectGoogle(api, redirect, controller.signal, () => {
          // Finalization always uses the original client; cancellation ends synchronously here.
          if (login.current === controller) login.current = undefined
          if (scope.active) setLoginPhase('finalizing')
        })
        accept(connected)
      } finally {
        if (login.current === controller) login.current = undefined
      }
    })
  }
  const label =
    status === undefined && readFailure
      ? 'Status unavailable'
      : googleConnectionLabel(status, loginPhase)
  const color = googleConnectionChoice(status, loginPhase)
  const available = status?.secretsAvailable && loginPhase === 'idle'
  const canCheck = status?.connected && !status.reconnectRequired
  const hasAuthorization = Boolean(
    status?.subject || status?.email || status?.connected || status?.reconnectRequired,
  )
  return (
    <section id="google-settings" className="grid scroll-mt-24 gap-3 border-t border-line pt-6">
      <SettingsHeading id="google-settings" />
      <div className="flex flex-wrap items-center gap-3 rounded-lg border border-line bg-card px-3 py-2.5">
        <span className="dot shrink-0" data-choice={color} aria-hidden="true" />
        <div className="min-w-0 flex-1 font-mono">
          <span className="block break-all text-xs text-ink-2">{status?.email || label}</span>
          {status?.email && (
            <span
              className={`block text-2xs ${status.reconnectRequired ? 'text-waiting-ink' : 'text-faint'}`}
            >
              {label}
            </span>
          )}
        </div>
        {busy && loginPhase === 'idle' && (
          <span role="status" className="font-mono text-2xs text-dim">
            Updating…
          </span>
        )}
        {loginPhase === 'authorizing' && (
          <button type="button" className="btn" onClick={() => login.current?.abort()}>
            Cancel login
          </button>
        )}
        {loginPhase === 'idle' && status && !status.secretsAvailable && (
          <button type="button" ref={trigger} className="btn" onClick={() => setDetails(true)}>
            View details
          </button>
        )}
        {available && !status.configured && (
          <button
            type="button"
            ref={trigger}
            className="btn btn-primary"
            disabled={busy}
            onClick={() => {
              invalidate()
              setEditing(true)
            }}
          >
            Configure OAuth client
          </button>
        )}
        {available && status.configured && (!status.connected || status.reconnectRequired) && (
          <button
            type="button"
            className="btn btn-primary"
            disabled={busy || !redirect}
            onClick={connect}
          >
            {status.reconnectRequired ? 'Reconnect Google' : 'Connect Google'}
          </button>
        )}
        {available && status.configured && (
          <Menu.Root modal={false}>
            <Menu.Trigger
              disabled={busy}
              render={
                <IconButton label="Google account actions" tooltip={null} ref={trigger}>
                  ⋯
                </IconButton>
              }
            >
              ⋯
            </Menu.Trigger>
            <Surface
              width="w-52"
              finalFocus={editing || details || disconnecting ? false : trigger}
            >
              <Menu.Item
                className={item}
                onClick={() => {
                  invalidate()
                  setEditing(true)
                }}
              >
                Configure OAuth client
              </Menu.Item>
              {canCheck && (
                <Menu.Item
                  className={item}
                  onClick={() => {
                    setDetails(true)
                    void run(() => api.checkGoogle())
                  }}
                >
                  Check connection
                </Menu.Item>
              )}
              {canCheck && (
                <Menu.Item className={item} onClick={connect}>
                  Reconnect Google
                </Menu.Item>
              )}
              <Menu.Item className={item} onClick={() => setDetails(true)}>
                View connection details
              </Menu.Item>
              {hasAuthorization && (
                <>
                  <Menu.Separator className={separator} />
                  <Menu.Item className={gravely} onClick={() => setDisconnecting(true)}>
                    Disconnect Google
                  </Menu.Item>
                </>
              )}
            </Surface>
          </Menu.Root>
        )}
        {!status && readFailure && (
          <button type="button" className="btn" onClick={() => void refresh()}>
            Retry
          </button>
        )}
      </div>
      {(failure || readFailure) && (
        <p role="alert" className="text-xs text-bad-ink">
          {failure || readFailure}
        </p>
      )}
      {editing && (
        <GoogleClientDialog
          api={api}
          opener={trigger}
          onCancel={() => setEditing(false)}
          onSaved={(saved) => {
            accept(saved)
            setFailure('')
            setEditing(false)
            void refresh()
          }}
        />
      )}
      {disconnecting && (
        <Modal
          title="Disconnect Google?"
          opener={trigger}
          sealed={busy}
          onCancel={() => setDisconnecting(false)}
          footer={
            <>
              <button
                type="button"
                className="btn"
                disabled={busy}
                onClick={() => setDisconnecting(false)}
              >
                Cancel
              </button>
              <button
                type="button"
                className="btn btn-danger"
                disabled={busy}
                onClick={() => void run(() => api.disconnectGoogle().then(accept))}
              >
                Disconnect Google
              </button>
            </>
          }
        >
          <p className="text-sm text-ink-2">
            New cloud credentials will stop being issued. Already issued tokens remain valid until
            they expire.
          </p>
          {failure && (
            <p role="alert" className="text-xs text-bad-ink">
              {failure}
            </p>
          )}
        </Modal>
      )}
      {details && (
        <Modal
          title="Google connection"
          opener={trigger}
          onCancel={() => setDetails(false)}
          footer={
            <button type="button" className="btn" onClick={() => setDetails(false)}>
              Close
            </button>
          }
        >
          <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-5 gap-y-3 font-mono text-xs">
            <dt className="text-dim">Status</dt>
            <dd>{label}</dd>
            <dt className="text-dim">Account</dt>
            <dd className="break-all">{status?.email || 'Not connected'}</dd>
            <dt className="text-dim">Client ID</dt>
            <dd className="break-all">{status?.clientId || 'Not configured'}</dd>
            <dt className="text-dim">Callback URL</dt>
            <dd className="break-all">{redirect}</dd>
            <dt className="text-dim">Last check</dt>
            <dd>{status?.lastCheck ? when(status.lastCheck.checkedAt) : 'Not checked'}</dd>
            {status?.lastCheck && (
              <>
                <dt className="text-dim">Check scope</dt>
                <dd className="break-all">
                  {status.lastCheck.stage === 'impersonation'
                    ? `Service-account impersonation: ${status.lastCheck.serviceAccount}`
                    : 'Source OAuth refresh'}
                </dd>
                <dt className="text-dim">Result</dt>
                <dd className="break-words">{status.lastCheck.error || 'Verified'}</dd>
              </>
            )}
          </dl>
          {status?.lastCheck && (
            <p className="text-xs text-ink-2">
              This check does not verify every profile’s resource IAM permissions.
            </p>
          )}
          {status && !status.secretsAvailable && (
            <p role="alert" className="text-sm text-bad-ink">
              Restore hubd’s credential storage: check the hubd service logs and its configured
              secret store access, then recheck. Do not replace or delete the existing encryption
              key.
            </p>
          )}
          {status && !status.secretsAvailable && (
            <button type="button" className="btn justify-self-start" onClick={() => void refresh()}>
              Recheck storage
            </button>
          )}
          {(failure || readFailure) && (
            <p role="alert" className="text-xs text-bad-ink">
              {failure || readFailure}
            </p>
          )}
        </Modal>
      )}
    </section>
  )
}
