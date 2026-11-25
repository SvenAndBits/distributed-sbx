/**
 * Work repeated on a clock, one round at a time.
 *
 * The next round is scheduled when the last one has finished, rather than every
 * `every` milliseconds whatever is still in flight. That distinction is the
 * whole of this module: a round here is five requests to the hub, each of which
 * may wait on a node that is slow to answer, and an interval that does not look
 * at the previous round starts another one anyway. Rounds then pile up — nine
 * requests outstanding against a browser's six-per-host budget was measured —
 * and the operator's own click queues behind background reads they never asked
 * for and can no longer use.
 *
 * So the cadence is "`every` after the last round finished" rather than "`every`
 * from the last round's start". On a fleet that answers quickly the two are the
 * same; on one that does not, this one waits and the other one floods.
 *
 * The round settles rather than rejects: it reports its own failures, which is
 * what the hub screen's `load` does by putting the message on the screen.
 * Nothing here catches — there is no second path for a round that went wrong,
 * and the next one is scheduled when this one is done either way.
 */
export function poll(round: () => Promise<unknown>, every: number): () => void {
  let live = true
  let timer: ReturnType<typeof setTimeout> | undefined

  const again = () => {
    void round().finally(() => {
      if (!live) return

      timer = setTimeout(again, every)
    })
  }

  again()

  return () => {
    live = false
    if (timer !== undefined) clearTimeout(timer)
  }
}
