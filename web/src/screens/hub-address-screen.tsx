import { useState } from 'react'

import { normalise } from '../api/hub-url.ts'
import { Field, Input } from '../ui/kit.tsx'

/**
 * The first question the app ever asks: where is your hub?
 *
 * It exists because the app and the daemon are served separately, and the place
 * the page came from does not know where the operator's hub runs.
 *
 * The address is checked before it is saved, so a typo is a sentence here rather
 * than every request failing strangely later.
 */

export function HubAddressScreen({
  initial,
  onAddress,
}: {
  initial: string
  onAddress: (url: string) => void
}) {
  const [address, setAddress] = useState(initial)
  const [failure, setFailure] = useState<string>()

  return (
    <main className="grid min-h-dvh place-items-center px-6 py-12">
      <form
        className="grid w-full max-w-sm gap-4 rounded-xl border border-line bg-card p-6"
        onSubmit={(event) => {
          event.preventDefault()
          try {
            onAddress(normalise(address))
          } catch (error) {
            setFailure(error instanceof Error ? error.message : 'that is not an address')
          }
        }}
      >
        <div>
          <h1 className="text-lg font-semibold tracking-tight">Distributed</h1>
          <p className="mt-1 text-sm text-ink-3 text-pretty">
            Where is your hub? This is the address <code>distributed-hubd</code> answers on — the
            one you reach it by, which behind a proxy is the proxy&rsquo;s.
          </p>
        </div>

        <Field control label="Hub address">
          <Input
            value={address}
            onChange={(event) => setAddress(event.target.value)}
            placeholder="https://hub.example"
            autoComplete="url"
            // Autocorrect on a URL turns a hostname into a sentence.
            autoCapitalize="off"
            autoCorrect="off"
            spellCheck={false}
          />
        </Field>

        <button type="submit" className="btn btn-primary w-full justify-center">
          Connect
        </button>

        {failure ? (
          <p role="alert" className="text-xs text-bad-ink">
            {failure}
          </p>
        ) : null}
      </form>
    </main>
  )
}
