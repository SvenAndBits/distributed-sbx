import { useCallback, useEffect, useMemo, useState } from 'react'
import { poll } from '../ui/poll.ts'

const REFRESH = 2000

export function usePendingReviews<Api, T>(
  api: Api,
  readList: (api: Api) => Promise<T[]>,
  loadFailure: string,
) {
  const scope = useMemo(() => ({ api, live: false, generation: 0 }), [api])
  const [result, setResult] = useState<{ scope: typeof scope; items?: T[]; failure: string }>()
  const refresh = useCallback(async () => {
    // A completed decision cannot start a read on behalf of a detached client.
    if (!scope.live) return
    const read = ++scope.generation
    try {
      const items = await readList(scope.api)
      // Detached or superseded reads cannot replace the active client's list.
      if (scope.live && read === scope.generation) setResult({ scope, items, failure: '' })
    } catch (error) {
      if (scope.live && read === scope.generation)
        setResult((previous) => ({
          scope,
          items: previous?.scope === scope ? previous.items : undefined,
          failure: error instanceof Error ? error.message : loadFailure,
        }))
    }
  }, [scope, readList, loadFailure])
  useEffect(() => {
    scope.live = true
    const stop = poll(refresh, REFRESH)
    return () => {
      scope.live = false
      scope.generation++
      stop()
    }
  }, [refresh, scope])
  // Reset on the first render after a client switch, before effects run.
  const current = result?.scope === scope ? result : undefined
  return { items: current?.items, failure: current?.failure ?? '', refresh }
}
