import { useEffect, useState } from 'react'

import type { HubClient } from '../api/client.ts'
import { Input } from '../ui/kit.tsx'

/**
 * The way in: the password the hub printed on its first run.
 *
 * There was a passkey button here too. It is gone with the rest of that
 * subsystem — a passkey is bound to a domain, and neither of the two places
 * this app actually runs has one to offer: the desktop shell is served from a
 * custom scheme, and a hub on a bare address is not a domain either.
 */

export function LoginScreen({
  api,
  onLogIn,
  onElsewhere,
}: {
  api: HubClient
  onLogIn: () => void
  /** Point the app at a different hub. Offered because this screen is where an
   * operator finds out they are talking to the wrong one. The desktop shell
   * passes none: there a profile is bound to its hub for life. */
  onElsewhere?: () => void
}) {
  const [password, setPassword] = useState('')
  const [failure, setFailure] = useState<string>()
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    api
      .authState()
      .then((state) => {
        // A token that is still good means there is nothing to do here. It
        // happens on a reload, and on a tab that was left open overnight.
        if (state.authenticated) onLogIn()
      })
      .catch((error: Error) => setFailure(error.message))
  }, [api, onLogIn])

  const attempt = (login: () => Promise<void>): void => {
    setBusy(true)
    setFailure(undefined)
    login()
      .then(onLogIn)
      .catch((error: Error) => {
        setFailure(error.message)
        setBusy(false)
      })
  }

  return (
    <main className="grid min-h-dvh place-items-center px-6 py-12">
      <div className="grid w-full max-w-sm gap-4 rounded-xl border border-line bg-card p-6">
        <h1 className="text-lg font-semibold tracking-tight">Distributed</h1>

        <form
          className="grid gap-2"
          onSubmit={(event) => {
            event.preventDefault()
            attempt(() => api.logIn(password))
          }}
        >
          <Input
            type="password"
            value={password}
            onChange={(event) => setPassword(event.target.value)}
            placeholder="Password"
            aria-label="Password"
            autoComplete="current-password"
            className="w-full"
          />
          <button
            type="submit"
            className="btn btn-primary w-full justify-center"
            disabled={busy || password === ''}
          >
            Log in
          </button>
        </form>

        {failure ? (
          <p role="alert" className="text-xs text-bad-ink">
            {failure}
          </p>
        ) : null}

        {/*
          Which hub this is, and a way to change it where there is one. The app is shipped apart
          from the daemon and can be pointed anywhere, so the address is a fact
          about this screen rather than something the operator can read off the
          address bar.
        */}
        <p className="font-mono text-2xs text-faint">
          {api.origin}
          {onElsewhere ? (
            <>
              {' '}
              <button type="button" className="btn-quiet" onClick={onElsewhere}>
                not this hub?
              </button>
            </>
          ) : null}
        </p>
      </div>
    </main>
  )
}
