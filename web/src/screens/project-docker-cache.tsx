import { Collapsible } from '@base-ui/react/collapsible'
import { useEffect, useMemo, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import type { DockerCacheReport } from '../api/protocol.ts'
import type { NodeView } from '../api/types.ts'
import { number, stamp } from '../ui/format.ts'
import { Modal } from '../ui/kit.tsx'
import { machineName } from '../ui/machines.ts'
import { poll } from '../ui/poll.ts'
import { Card, Row } from '../ui/settings-row.tsx'
import { Skeleton } from '../ui/skeleton.tsx'
import { storageBytes } from './topic-storage.tsx'

const CACHE_REFRESH_MS = 2000
type Action = 'rebuild' | 'delete'
type CacheAPI = Pick<HubClient, 'dockerCache' | 'rebuildDockerCache' | 'deleteDockerCache'>

/** Project caches belong to nodes, independent of the project's topics. */
export function ProjectDockerCache({
  repo,
  projectName,
  api,
  nodes,
}: {
  repo: string
  projectName: string
  api: CacheAPI
  nodes: NodeView[]
}) {
  const [reports, setReports] = useState<DockerCacheReport[]>()
  const [readError, setReadError] = useState('')
  const [pending, setPending] = useState<Record<string, Action>>({})
  const [failures, setFailures] = useState<Record<string, string>>({})
  const [deleting, setDeleting] = useState<DockerCacheReport>()
  const scope = useMemo(
    () => ({ api, repo, active: false, generation: 0, writes: new Set<string>() }),
    [api, repo],
  )

  useEffect(() => {
    scope.active = true
    setReports(undefined)
    setReadError('')
    setFailures({})
    setPending({})
    setDeleting(undefined)
    const stop = poll(async () => {
      // A mutation and its refresh own the displayed report until they complete.
      if (scope.writes.size > 0) return
      const generation = scope.generation
      try {
        const answer = await api.dockerCache(repo)
        // A previous project or pre-mutation read must not replace current data.
        if (!scope.active || generation !== scope.generation) return
        setReports(answer)
        setReadError('')
      } catch (error) {
        if (scope.active && generation === scope.generation)
          setReadError(error instanceof Error ? error.message : String(error))
      }
    }, CACHE_REFRESH_MS)
    return () => {
      scope.active = false
      scope.generation++
      stop()
    }
  }, [api, repo, scope])

  const change = async (node: string, action: Action) => {
    // UI caller validation: a confirmation can outlive the target's connection.
    if (!nodes.some((one) => one.id === node && one.connected)) return
    // Reject a second submission before React has disabled this node's controls.
    if (scope.writes.has(node)) return
    scope.writes.add(node)
    scope.generation++
    setPending((previous) => ({ ...previous, [node]: action }))
    setFailures((previous) => ({ ...previous, [node]: '' }))
    try {
      if (action === 'delete') await api.deleteDockerCache(repo, node)
      else await api.rebuildDockerCache(repo, node)
      // The dispatch is accepted, not completed. Only reports describe its result.
      if (!scope.active) return
      if (action === 'delete') setDeleting(undefined)
      const generation = ++scope.generation
      try {
        const answer = await api.dockerCache(repo)
        // Concurrent node actions can finish their refreshes in a different order.
        if (scope.active && generation === scope.generation) {
          setReports(answer)
          setReadError('')
        }
      } catch (error) {
        if (scope.active && generation === scope.generation)
          setReadError(error instanceof Error ? error.message : String(error))
      }
    } catch (error) {
      if (scope.active)
        setFailures((previous) => ({
          ...previous,
          [node]: error instanceof Error ? error.message : String(error),
        }))
    } finally {
      scope.generation++
      scope.writes.delete(node)
      if (scope.active)
        setPending((previous) => {
          const next = { ...previous }
          delete next[node]
          return next
        })
    }
  }

  const nodeName = (id: string) => {
    const node = nodes.find((one) => one.id === id)
    // Reports can arrive before the hub refreshes its node list.
    return node === undefined ? id : machineName(node)
  }
  const deleteBusy = deleting !== undefined && pending[deleting.node] === 'delete'
  const connected = (id: string) => nodes.some((one) => one.id === id && one.connected)
  return (
    <section aria-label="Docker cache" className="@container grid min-w-0 gap-2 p-4">
      <h3 className="text-sm font-medium">Docker cache</h3>
      {readError ? (
        <p role="alert" className="text-xs text-bad-ink">
          {readError}
        </p>
      ) : null}
      {reports === undefined && !readError ? (
        <div role="status" aria-label="Loading Docker cache" className="grid gap-2">
          <Skeleton className="h-4 w-full" />
          <Skeleton className="h-8 w-full" />
        </div>
      ) : null}
      <div className="grid min-w-0 gap-2">
        {reports?.map((row) => (
          <Card key={row.node}>
            <Row
              aria-label={`Docker cache on ${nodeName(row.node)}`}
              line={
                <span className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1">
                  <span className="[overflow-wrap:anywhere]">{nodeName(row.node)}</span>
                  {!connected(row.node) ? <span className="text-dim">disconnected</span> : null}
                  <span
                    className={
                      row.state === 'failed'
                        ? 'text-bad-ink'
                        : connected(row.node) && row.state === 'current' && row.goldenId !== ''
                          ? 'text-running'
                          : 'text-dim'
                    }
                  >
                    {row.state === 'current' && row.goldenId === '' ? 'empty' : row.state}
                  </span>
                </span>
              }
              actions={
                <div className="flex w-full flex-wrap justify-end gap-1 @sm:w-auto">
                  <button
                    type="button"
                    className="btn btn-quiet"
                    aria-label={`Rebuild Docker cache on ${nodeName(row.node)}`}
                    disabled={
                      !connected(row.node) ||
                      pending[row.node] !== undefined ||
                      row.state === 'building'
                    }
                    onClick={() => void change(row.node, 'rebuild')}
                  >
                    Rebuild
                  </button>
                  <button
                    type="button"
                    className="btn btn-quiet text-bad-ink"
                    aria-label={`Delete Docker cache on ${nodeName(row.node)}`}
                    disabled={!connected(row.node) || pending[row.node] !== undefined}
                    onClick={() => {
                      setFailures((previous) => ({ ...previous, [row.node]: '' }))
                      setDeleting(row)
                    }}
                  >
                    Delete…
                  </button>
                </div>
              }
            />
            <div className="grid min-w-0 gap-2 px-3 pb-3 font-mono text-2xs">
              <dl className="flex flex-wrap gap-x-4 gap-y-1 text-dim">
                <div className="flex flex-wrap gap-x-1">
                  <dt>Built</dt>
                  <dd>{row.builtAt === null ? '—' : stamp(row.builtAt)}</dd>
                </div>
                <div className="flex flex-wrap gap-x-1">
                  <dt>Size</dt>
                  <dd>{row.goldenId === '' ? '—' : storageBytes(row.sizeBytes)}</dd>
                </div>
                <div className="flex flex-wrap gap-x-1">
                  <dt>Allocated</dt>
                  <dd>{row.goldenId === '' ? '—' : storageBytes(row.allocatedBytes)}</dd>
                </div>
              </dl>
              <Collapsible.Root>
                <Collapsible.Trigger
                  className="group cursor-pointer rounded border-0 bg-transparent p-0 text-left text-dim hover:text-ink"
                  aria-label={`Image refs for ${nodeName(row.node)}`}
                >
                  <span className="inline-flex flex-wrap items-baseline gap-x-2 gap-y-1">
                    <span
                      aria-hidden="true"
                      className="inline-block group-data-panel-open:rotate-90"
                    >
                      ▸
                    </span>
                    <span>{number(row.refs?.length ?? 0)} refs</span>
                    <span className={row.skipped?.length ? 'text-bad-ink' : ''}>
                      {number(row.skipped?.length ?? 0)} skipped
                    </span>
                  </span>
                </Collapsible.Trigger>
                <Collapsible.Panel>
                  <div className="grid gap-2 pt-2">
                    {row.refs?.length ? (
                      <section aria-label={`Refs on ${nodeName(row.node)}`} className="grid gap-1">
                        <h4 className="text-dim">Refs</h4>
                        <ul className="grid gap-1 text-ink-2 [overflow-wrap:anywhere]">
                          {row.refs.map((ref) => (
                            <li key={ref}>{ref}</li>
                          ))}
                        </ul>
                      </section>
                    ) : null}
                    {row.skipped?.length ? (
                      <section
                        aria-label={`Skipped refs on ${nodeName(row.node)}`}
                        className="grid gap-1"
                      >
                        <h4 className="text-bad-ink">Skipped</h4>
                        <ul className="grid gap-1 text-bad-ink [overflow-wrap:anywhere]">
                          {row.skipped.map((ref) => (
                            <li key={ref}>{ref}</li>
                          ))}
                        </ul>
                      </section>
                    ) : null}
                  </div>
                </Collapsible.Panel>
              </Collapsible.Root>
              {row.failure ? (
                <p className="text-bad-ink [overflow-wrap:anywhere]">{row.failure}</p>
              ) : null}
              {pending[row.node] ? (
                <span role="status" className="text-dim">
                  {pending[row.node] === 'delete' ? 'Delete pending…' : 'Rebuild pending…'}
                </span>
              ) : null}
              {failures[row.node] && deleting?.node !== row.node ? (
                <p role="alert" className="text-bad-ink">
                  {failures[row.node]}
                </p>
              ) : null}
            </div>
          </Card>
        ))}
      </div>
      {deleting ? (
        <Modal
          title="Delete Docker cache?"
          subtitle={`${projectName} · ${nodeName(deleting.node)}`}
          insists
          sealed={deleteBusy}
          onCancel={() => setDeleting(undefined)}
          footer={
            <>
              <button
                type="button"
                className="btn"
                disabled={deleteBusy}
                onClick={() => setDeleting(undefined)}
              >
                Cancel
              </button>
              <button
                type="button"
                className="btn btn-danger"
                aria-label={`Confirm deletion of Docker cache on ${nodeName(deleting.node)}`}
                disabled={deleteBusy || !connected(deleting.node)}
                onClick={() => void change(deleting.node, 'delete')}
              >
                {deleteBusy ? 'Deleting…' : 'Delete cache'}
              </button>
            </>
          }
        >
          {!connected(deleting.node) ? (
            <p className="mb-3 font-mono text-xs text-dim">disconnected</p>
          ) : null}
          <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 font-mono text-xs">
            <dt>Size</dt>
            <dd>{storageBytes(deleting.sizeBytes)}</dd>
            <dt>Allocated</dt>
            <dd>{storageBytes(deleting.allocatedBytes)}</dd>
            <dt>Refs</dt>
            <dd>{number(deleting.refs?.length ?? 0)}</dd>
            <dt>Topic disks</dt>
            <dd>Retained</dd>
          </dl>
          {failures[deleting.node] ? (
            <p role="alert" className="mt-3 text-xs text-bad-ink">
              {failures[deleting.node]}
            </p>
          ) : null}
        </Modal>
      ) : null}
    </section>
  )
}
