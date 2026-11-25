/** Which fields an asynchronous catalog answer is still allowed to replace. */
export function catalogAnswerScope(
  effectIsCurrent: boolean,
  startedAtRevision: number,
  currentRevision: number,
): 'discard' | 'repositories' | 'all' {
  if (!effectIsCurrent) return 'discard'
  if (startedAtRevision !== currentRevision) return 'repositories'

  return 'all'
}

/** A failed first load retries quickly; stale data returns to the refresh cadence. */
export function catalogRetryDelay(loaded: boolean, retry: number, refresh: number): number {
  return loaded ? refresh : retry
}
