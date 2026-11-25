import { Collapsible } from '@base-ui/react/collapsible'
import { useEffect, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import type { NetworkSilenceMatch, ProjectDenial, TopicDenial } from '../api/types.ts'
import { number } from './format.ts'
import { Tooltip } from './tooltip.tsx'

export function isSilenced(denial: { silenceMatches?: NetworkSilenceMatch[] }): boolean {
  return (denial.silenceMatches?.length ?? 0) > 0
}

/** Invalidate mounted readers only after hubd accepts a global change. */
export function useSilenceRevision(api: HubClient): number {
  const [revision, setRevision] = useState(0)
  useEffect(() => api.onNetworkSilenceChanged(() => setRevision((n) => n + 1)), [api])
  return revision
}

export function SilenceAction({
  api,
  rule,
  remove = false,
}: {
  api: HubClient
  rule: string
  remove?: boolean
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const label = remove ? `Remove global silence rule ${rule}` : `Silence ${rule} · all projects`
  return (
    <span className="inline-flex flex-wrap items-center gap-2">
      <Tooltip content={label}>
        <button
          type="button"
          className="btn-quiet"
          aria-label={label}
          disabled={busy}
          onClick={() => {
            setBusy(true)
            setError('')
            void (remove ? api.removeNetworkSilence(rule) : api.addNetworkSilence(rule))
              .catch((failure: Error) => setError(failure.message))
              .finally(() => setBusy(false))
          }}
        >
          {busy ? 'Saving…' : remove ? 'Remove global rule' : 'Silence'}
        </button>
      </Tooltip>
      {error ? (
        <span role="alert" className="text-xs text-bad-ink">
          {error}
        </span>
      ) : null}
    </span>
  )
}

export function SilencedDestinations({
  api,
  denials,
}: {
  api: HubClient
  denials: (TopicDenial | ProjectDenial)[]
}) {
  const rows = denials.filter(isSilenced)
  // No disclosure when the hub returned no silenced destinations.
  if (rows.length === 0) return null
  return (
    <Collapsible.Root className="mt-4 border-t border-line pt-3">
      <Collapsible.Trigger className="flex cursor-pointer items-center gap-2 font-mono text-2xs text-dim">
        ▸ Silenced destinations <span>{number(rows.length)}</span>
      </Collapsible.Trigger>
      <Collapsible.Panel>
        <ul className="divide-y divide-line">
          {rows.map((d) => (
            <li
              key={JSON.stringify([
                'silenced',
                d.direction,
                d.protocol,
                d.peerKind,
                d.peer,
                d.port,
                d.hostname,
              ])}
              className="flex flex-wrap items-center gap-2.5 py-3"
            >
              <div className="min-w-48 flex-1 font-mono text-2xs text-dim">
                <div className="text-xs">
                  {d.hostname || d.peer}
                  {d.port ? `:${d.port}` : ''} · {d.protocol}
                </div>
                <div className="mt-1">
                  blocked {'count' in d ? d.count : d.packets} times ·{' '}
                  {'state' in d ? d.state.replaceAll('-', ' ') : `${d.topics} topics`}
                </div>
                {d.reason ? <div>{d.reason}</div> : null}
                {d.silenceMatches?.map((match) => (
                  <div
                    key={`${match.source}:${match.rule}`}
                    className="mt-1 flex flex-wrap items-center gap-2"
                  >
                    <span>
                      {match.rule} · {match.source === 'global' ? 'Global' : 'Project config'}
                    </span>
                    {match.source === 'global' ? (
                      <SilenceAction api={api} rule={match.rule} remove />
                    ) : null}
                  </div>
                ))}
              </div>
            </li>
          ))}
        </ul>
      </Collapsible.Panel>
    </Collapsible.Root>
  )
}
