import { useCallback, useLayoutEffect, useMemo, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import { googleRedirectURI } from '../api/google.ts'
import type { GoogleStatus } from '../api/types.ts'

export type GoogleLoginPhase = 'idle' | 'authorizing' | 'finalizing'

export interface GoogleStatusView {
  status: GoogleStatus | undefined
  redirect: string
  failure: string
  refresh: () => Promise<void>
  accept: (status: GoogleStatus) => void
  invalidate: () => void
  /** Capture this scope before asynchronous work; only an active view may publish its result. */
  scope: { api: HubClient; active: boolean; generation: number }
}

export function googleConnectionLabel(
  status: GoogleStatus | undefined,
  phase: GoogleLoginPhase = 'idle',
): string {
  if (phase === 'finalizing') return 'Finishing connection'
  if (phase === 'authorizing') return 'Waiting for Google'
  if (status === undefined) return 'Loading…'
  if (!status.secretsAvailable) return 'Credential storage unavailable'
  if (status.reconnectRequired) return 'Reconnect required'
  if (status.connected) return 'Connected'
  return status.configured ? 'Not connected' : 'Not configured'
}

export function googleConnectionChoice(
  status: GoogleStatus | undefined,
  phase: GoogleLoginPhase = 'idle',
): 'asking' | 'ended' | 'failed' | 'running' {
  if (phase !== 'idle') return 'asking'
  if (!status) return 'ended'
  if (!status.secretsAvailable) return 'failed'
  if (status.reconnectRequired) return 'asking'
  return status.connected ? 'running' : 'ended'
}

/** Per-view status reads. Accepting a mutation fences every older success and failure. */
export function useGoogleStatus(api: HubClient): GoogleStatusView {
  const scope = useMemo(() => ({ api, active: false, generation: 0 }), [api])
  const [status, setStatus] = useState<GoogleStatus>()
  const [redirect, setRedirect] = useState('')
  const [failure, setFailure] = useState('')
  const invalidate = useCallback(() => {
    scope.generation++
  }, [scope])
  const accept = useCallback(
    (current: GoogleStatus) => {
      // A previous hub/document must not publish a mutation into this view.
      if (!scope.active) return
      scope.generation++
      setStatus(current)
      setFailure('')
    },
    [scope],
  )
  const refresh = useCallback(async () => {
    const generation = ++scope.generation
    try {
      const [current, callback] = await Promise.all([api.google(), googleRedirectURI()])
      // Defend the caller from reads predating a mutation or a replacement view.
      if (!scope.active || generation !== scope.generation) return
      setStatus(current)
      setRedirect(callback)
      setFailure('')
    } catch (error) {
      // Obsolete failures are fenced exactly like obsolete successes.
      if (!scope.active || generation !== scope.generation) return
      setFailure(error instanceof Error ? error.message : String(error))
    }
  }, [api, scope])
  useLayoutEffect(() => {
    scope.active = true
    setStatus(undefined)
    setRedirect('')
    setFailure('')
    void refresh()
    return () => {
      scope.active = false
      scope.generation++
    }
  }, [scope, refresh])
  return { status, redirect, failure, refresh, accept, invalidate, scope }
}
