/**
 * The client end of a topic's live stats stream — its processes, its listening
 * ports, its cpu and its memory, one whole snapshot every couple of seconds.
 *
 * A sibling of `output.ts` rather than a generalisation of it, because the two
 * streams disagree about what an ending means. Operation output finishes: it
 * has an `end` event, a resume position and a replay behind it, and a reader
 * that stops is a reader that saw the work complete. Stats never finish. There
 * is no `end` event and never will be — every number in a snapshot is a
 * reading or a rate, and both stop meaning anything the moment nobody is
 * sampling — so there is nothing to resume from and no gap to replay. Any end
 * at all, clean or cut, is the node going away or the connection going with
 * it, and the only thing to do about it is say so and try again.
 *
 * So almost every no here is temporary, and this keeps asking through all of
 * them: a cut, an unreachable node, a VM that is not running yet. The one
 * exception is a VM whose read-only layer has never heard of the verb, which
 * is 410 and is the same answer for as long as that VM exists.
 *
 * It reads through the same `StreamTransport` seam, so the desktop shell's
 * `shellStream` serves this stream with no second bridge.
 */

import { refusal, type StreamRequest, type StreamTransport } from './output.ts'
import { isTopicStats, type TopicStats } from './protocol.ts'

/** What a watcher hears. */
export interface TopicStatsHandlers {
  /** One whole snapshot, replacing its predecessor. */
  onStats(stats: TopicStats): void
  /**
   * No snapshot is arriving, and the reason may pass: the hub cannot reach the
   * node, the connection was cut, or the topic's VM is not running — which is
   * every moment of a restart the operator started from this very dashboard.
   * Not final; the watcher keeps trying at the away pace until it is closed,
   * and the message is what the banner says while it does.
   */
  onUnavailable(message: string): void
  /**
   * The answer will not change: a VM whose read-only layer predates the stats
   * verb, or a topic that is gone. Final, and the message is what the
   * dashboard shows instead of the cards.
   */
  onRefused(message: string): void
}

/** A live watch; closing it ends the connection and every retry. */
export interface TopicStatsWatch {
  close(): void
}

// How long a stream that ended waits before it is opened again. One pace for
// every reason: a cut, an away node and a VM that is not running yet are the
// same event from here — no snapshot is arriving — and asking again faster
// than a tunnel re-establishes or a VM boots is asking the same question
// louder.
const retryDelay = 5_000

/** How many snapshots the resource charts keep. */
export const HISTORY = 60

/**
 * The chart's window: the last `HISTORY` snapshots, oldest first.
 *
 * The node keeps no history — sampling lives for the lifetime of one stream —
 * so the window is the browser's, and it is a window rather than a log: two
 * minutes at the stream's cadence, which is what the two charts draw.
 */
export function remember(history: readonly TopicStats[], next: TopicStats): TopicStats[] {
  const kept = [...history, next]

  return kept.length > HISTORY ? kept.slice(kept.length - HISTORY) : kept
}

/**
 * The floor under the memory chart's y axis.
 *
 * The axis follows the window rather than the machine — a topic holding 48 MiB
 * of a 30 GiB host is a flat line on the floor of an absolute axis, which says
 * nothing about whether it is growing — but an axis that follows a small number
 * exactly turns sampling noise into a mountain range. So it follows the peak
 * above a floor: below this, the line is genuinely flat and is drawn flat.
 */
const MEMORY_FLOOR = 64 * 1024 * 1024

/**
 * Where the memory axis tops out for this window: a round number above the
 * window's peak, at least `MEMORY_FLOOR`, and never above the machine's own
 * memory, which is the one ceiling the reading cannot pass.
 *
 * Round rather than exact so the axis does not jump on every sample: the
 * ladder is the binary sizes an operator already reads memory in, so the ticks
 * land on numbers rather than on whatever the peak happened to be.
 */
export function memoryCeiling(history: readonly TopicStats[]): number {
  let peak = MEMORY_FLOOR
  let total = 0
  for (const stats of history) {
    peak = Math.max(peak, stats.memory.resident)
    total = Math.max(total, stats.memory.total)
  }

  const unit = 1024 ** Math.max(0, Math.floor(Math.log2(peak) / 10))
  const ladder = [1, 2, 3, 4, 6, 8, 12, 16, 24, 32, 48, 64, 96, 128, 192, 256, 384, 512, 768, 1024]
  const rounded = ladder.map((step) => step * unit).find((candidate) => candidate >= peak) ?? peak

  // A machine cannot hold more than it has, so the axis never claims it could.
  // Guarded on `total`, which is zero only before the first snapshot.
  return total > 0 ? Math.min(rounded, Math.max(total, peak)) : rounded
}

/**
 * What the banner says when the stream itself went, rather than when somebody
 * answered. Nobody wrote a sentence for this, so this is the sentence.
 */
const CUT = 'The connection carrying live resources ended.'

/** Watches one topic's stats until it is refused or the watch is closed. */
export function watchTopicStats(
  transport: StreamTransport,
  request: StreamRequest,
  handlers: TopicStatsHandlers,
): TopicStatsWatch {
  let closed = false
  let connection: { close(): void } | undefined
  let timer: ReturnType<typeof setTimeout> | undefined

  const later = () => {
    if (closed) return
    timer = setTimeout(connect, retryDelay)
  }

  function connect(): void {
    if (closed) return

    // Frames assemble across chunks; a frame is complete at its blank line.
    let buffer = ''

    const frame = (raw: string) => {
      let data = ''
      for (const line of raw.split('\n')) {
        if (line.startsWith('data: ')) data += line.slice('data: '.length)
      }
      if (data === '') return
      let parsed: unknown
      try {
        parsed = JSON.parse(data)
      } catch {
        return
      }
      // Strictly this shape or nothing. A snapshot is drawn as numbers and
      // process rows; half of one would be drawn as though it were whole.
      if (!isTopicStats(parsed)) return
      handlers.onStats(parsed)
    }

    connection = transport(
      { url: request.url, headers: { ...request.headers } },
      {
        status(code, body) {
          if (closed) return
          if (code === 200) return
          const message = refusal(body)
          if (code === 502 || code === 409) {
            // Two answers that pass. 502 is the hub with no connection to the
            // node, which comes back when the machine does. 409 is the node
            // saying the topic's VM is not running — which is a preparing VM,
            // a stopped one, and every second of the restart the operator
            // pressed on this dashboard. Locking the cards for the life of the
            // mount over either would mean an operator watching a restart
            // finish and a screen that never notices.
            handlers.onUnavailable(message)
            later()

            return
          }
          // 410 — a VM whose layer has never heard of the verb and never will
          // — 404, and everything else that is not a stream: asking again gets
          // the same answer for as long as this topic exists.
          closed = true
          handlers.onRefused(message)
        },
        chunk(text) {
          if (closed) return
          buffer += text
          for (;;) {
            const cut = buffer.indexOf('\n\n')
            if (cut === -1) break
            frame(buffer.slice(0, cut))
            buffer = buffer.slice(cut + 2)
          }
        },
        end() {
          // A refusal already closed the watch, so the socket closing behind
          // it says nothing new.
          if (closed) return
          handlers.onUnavailable(CUT)
          later()
        },
        fail(message) {
          if (closed) return
          handlers.onUnavailable(`${CUT} ${message}`)
          later()
        },
      },
    )
  }

  connect()

  return {
    close() {
      closed = true
      if (timer !== undefined) clearTimeout(timer)
      connection?.close()
    },
  }
}
