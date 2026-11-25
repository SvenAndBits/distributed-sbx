import { useEffect, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import type { NetworkSilenceRules } from '../api/types.ts'
import { Input, Modal } from '../ui/kit.tsx'
import { SilenceAction } from '../ui/network-silence.tsx'
import { poll } from '../ui/poll.ts'

const REFRESH = 2000

export function SilenceManagement({ api, repo }: { api: HubClient; repo: string }) {
  const [rules, setRules] = useState<NetworkSilenceRules>()
  const [readError, setReadError] = useState('')
  const [writeError, setWriteError] = useState('')
  const [rule, setRule] = useState('')
  const [busy, setBusy] = useState(false)
  const [yaml, setYaml] = useState<string>()
  useEffect(() => {
    let live = true
    let generation = 0
    const refresh = async () => {
      const request = ++generation
      try {
        const answer = await api.projectNetworkSilence(repo)
        if (live && request === generation) {
          setRules(answer)
          setReadError('')
        }
      } catch (failure) {
        if (live && request === generation) setReadError((failure as Error).message)
      }
    }
    const stop = poll(refresh, REFRESH)
    const unsubscribe = api.onNetworkSilenceChanged(() => {
      void refresh()
    })
    return () => {
      live = false
      stop()
      unsubscribe()
    }
  }, [api, repo])
  return (
    <>
      <section
        className="grid gap-2 p-4"
        aria-label="Project silence rules"
        aria-busy={rules === undefined && readError === ''}
      >
        <div className="flex items-center justify-between">
          <h3 className="text-sm font-medium">Project silence rules</h3>
          <span className="font-mono text-2xs text-dim">Read-only</span>
        </div>
        {readError ? (
          <p role="alert" className="text-xs text-bad-ink">
            {readError}
          </p>
        ) : null}
        {rules?.projects.map((snapshot) => {
          return (
            <div key={snapshot.topicId} className="grid gap-1 font-mono text-2xs text-dim">
              <div>{snapshot.topicId}</div>
              {snapshot.error ? (
                <p role="alert" className="text-bad-ink">
                  {snapshot.error}
                </p>
              ) : null}
              {snapshot.rules.map((entry) => (
                <div key={entry} className="text-xs text-ink-2">
                  {entry}
                </div>
              ))}
            </div>
          )
        })}
      </section>
      <section className="grid gap-2 p-4" aria-label="Global silence rules">
        <div className="flex items-center justify-between">
          <h3 className="text-sm font-medium">Global silence rules</h3>
          <span className="font-mono text-2xs text-dim">All projects</span>
        </div>
        {writeError ? (
          <p role="alert" className="text-xs text-bad-ink">
            {writeError}
          </p>
        ) : null}
        <form
          className="flex gap-2"
          onSubmit={(event) => {
            event.preventDefault()
            setBusy(true)
            setWriteError('')
            void api
              .addNetworkSilence(rule)
              .then(() => setRule(''))
              .catch((failure: Error) => setWriteError(failure.message))
              .finally(() => setBusy(false))
          }}
        >
          <Input
            className="min-w-0 flex-1"
            aria-label="Global silence rule"
            placeholder=".example.com:443"
            required
            value={rule}
            onChange={(event) => setRule(event.target.value)}
            disabled={busy}
          />
          <button type="submit" className="btn" disabled={busy}>
            {busy ? 'Saving…' : 'Add global rule'}
          </button>
        </form>
        <ul className="divide-y divide-line">
          {rules?.global.map((entry) => (
            <li key={entry} className="flex flex-wrap items-center gap-2 py-2">
              <span className="min-w-40 flex-1 font-mono text-xs text-ink-2">{entry}</span>
              <button
                type="button"
                className="btn-quiet"
                aria-label={`View YAML for ${entry}`}
                onClick={() => setYaml(`network:\n  silence:\n    - ${JSON.stringify(entry)}`)}
              >
                View YAML
              </button>
              <SilenceAction api={api} rule={entry} remove />
            </li>
          ))}
        </ul>
      </section>
      {yaml ? (
        <Modal
          title="Silence rule YAML"
          onCancel={() => setYaml(undefined)}
          footer={
            <button type="button" className="btn" onClick={() => setYaml(undefined)}>
              Close
            </button>
          }
        >
          <pre className="overflow-auto font-mono text-xs">{yaml}</pre>
        </Modal>
      ) : null}
    </>
  )
}
