import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { StreamRequest, StreamSink, StreamTransport } from './output.ts'
import type { TopicStats } from './protocol.ts'
import {
  HISTORY,
  memoryCeiling,
  remember,
  type TopicStatsHandlers,
  watchTopicStats,
} from './stats.ts'

/** A transport the test drives by hand: each connection is handed back. */
function scriptedTransport() {
  const connections: { request: StreamRequest; sink: StreamSink; closed: boolean }[] = []
  const transport: StreamTransport = (request, sink) => {
    const connection = { request, sink, closed: false }
    connections.push(connection)

    return {
      close() {
        connection.closed = true
      },
    }
  }
  const at = (index: number) => {
    const connection = connections[index]
    if (connection === undefined) throw new Error(`no connection ${index}`)

    return connection
  }

  return { transport, connections, at }
}

function collect() {
  const seen: TopicStats[] = []
  const notes: string[] = []
  const handlers: TopicStatsHandlers = {
    onStats: (stats) => seen.push(stats),
    onUnavailable: (message) => notes.push(`unavailable: ${message}`),
    onRefused: (message) => notes.push(`refused: ${message}`),
  }

  return { seen, notes, handlers }
}

function snapshot(at: string, cpu = 1.5, memory = { resident: 4096, total: 8192 }): TopicStats {
  return {
    at,
    cpu,
    memory,
    processes: [{ pid: 11, ppid: 1, cpu, resident: 4096, elapsed: 30, command: 'bash' }],
    ports: [
      {
        port: 4321,
        protocol: 'tcp',
        address: '127.0.0.1',
        pid: 11,
        command: 'bash',
        cwd: '.',
        container: '',
      },
    ],
  }
}

const MiB = 1024 * 1024
const GiB = 1024 * MiB

const frame = (payload: unknown) => `event: stats\ndata: ${JSON.stringify(payload)}\n\n`

describe('watching a topic’s stats', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('delivers whole snapshots, assembled across chunks', () => {
    const { transport, at } = scriptedTransport()
    const { seen, handlers } = collect()
    watchTopicStats(transport, { url: 'http://hub/stats', headers: { a: 'b' } }, handlers)

    expect(at(0).request.headers.a).toBe('b')
    at(0).sink.status(200, '')
    const one = frame(snapshot('2026-09-06T12:00:00Z', 4))
    const two = frame(snapshot('2026-09-06T12:00:02Z', 9))
    at(0).sink.chunk(one.slice(0, 15))
    at(0).sink.chunk(one.slice(15) + two)

    expect(seen.map((stats) => stats.cpu)).toEqual([4, 9])
    expect(seen[0]?.ports[0]?.port).toBe(4321)
  })

  it('drops an event that is not a whole snapshot', () => {
    const { transport, at } = scriptedTransport()
    const { seen, handlers } = collect()
    watchTopicStats(transport, { url: 'http://hub/stats', headers: {} }, handlers)

    at(0).sink.status(200, '')
    // No `ports`: half a snapshot drawn as a whole one would be a page saying
    // this topic is listening on nothing.
    const { ports: _ports, ...missing } = snapshot('2026-09-06T12:00:00Z')
    at(0).sink.chunk(frame(missing))
    at(0).sink.chunk('event: stats\ndata: not json\n\n')
    at(0).sink.chunk(frame(snapshot('2026-09-06T12:00:02Z', 7)))

    expect(seen.map((stats) => stats.cpu)).toEqual([7])
  })

  it('treats any end as the node going away, and keeps asking', () => {
    const { transport, connections, at } = scriptedTransport()
    const { notes, handlers } = collect()
    watchTopicStats(transport, { url: 'http://hub/stats', headers: {} }, handlers)

    // A clean close is not a completion: this stream has no `end` event and
    // never will, so the server closing means the node or the tunnel went.
    at(0).sink.status(200, '')
    at(0).sink.end()
    expect(notes).toEqual(['unavailable: The connection carrying live resources ended.'])
    expect(connections).toHaveLength(1)
    vi.advanceTimersByTime(5_000)
    expect(connections).toHaveLength(2)

    // A cut is the same event and gets the same pace.
    at(1).sink.status(200, '')
    at(1).sink.fail('network error')
    vi.advanceTimersByTime(5_000)
    expect(connections).toHaveLength(3)

    // And so is the hub's away answer.
    at(2).sink.status(502, '{"error":"that topic\'s node is not connected"}')
    expect(notes.at(-1)).toBe("unavailable: that topic's node is not connected")
    vi.advanceTimersByTime(5_000)
    expect(connections).toHaveLength(4)
  })

  it('keeps asking a sandbox that is not ready, which is a state that passes', () => {
    const { transport, connections, at } = scriptedTransport()
    const { seen, notes, handlers } = collect()
    watchTopicStats(transport, { url: 'http://hub/stats', headers: {} }, handlers)

    // A restart the operator pressed on this very dashboard spends its whole
    // length answering this. A watcher that stopped here would show a dead
    // card until the operator selected something else and came back.
    at(0).sink.status(409, '{"error":"the sandbox for this topic is not ready"}')
    expect(notes).toEqual(['unavailable: the sandbox for this topic is not ready'])
    vi.advanceTimersByTime(5_000)
    expect(connections).toHaveLength(2)

    // And when it is ready, the same watch picks the readings up.
    at(1).sink.status(200, '')
    at(1).sink.chunk(frame(snapshot('2026-09-06T12:00:04Z', 3)))
    expect(seen.map((stats) => stats.cpu)).toEqual([3])
  })

  it('stops for good on a refusal', () => {
    const { transport, connections, at } = scriptedTransport()
    const { notes, handlers } = collect()
    watchTopicStats(transport, { url: 'http://hub/stats', headers: {} }, handlers)

    // 410: the VM's read-only layer has never heard of the verb and never
    // will, so there is nothing to come back for.
    at(0).sink.status(410, '{"error":"this sandbox predates live stats; restart the topic"}')
    expect(notes).toEqual(['refused: this sandbox predates live stats; restart the topic'])
    // The socket closing behind the refusal says nothing new, and nothing
    // retries toward an answer that will not change.
    at(0).sink.end()
    vi.advanceTimersByTime(60_000)
    expect(notes).toHaveLength(1)
    expect(connections).toHaveLength(1)
  })

  it('is final on a 404 too', () => {
    const { transport, connections, at } = scriptedTransport()
    const { notes, handlers } = collect()
    watchTopicStats(transport, { url: 'http://hub/stats', headers: {} }, handlers)

    at(0).sink.status(404, '{"error":"no such topic"}')
    vi.advanceTimersByTime(60_000)
    expect(notes).toEqual(['refused: no such topic'])
    expect(connections).toHaveLength(1)
  })

  it('close ends the connection and every retry', () => {
    const { transport, connections, at } = scriptedTransport()
    const { handlers } = collect()
    const watch = watchTopicStats(transport, { url: 'http://hub/stats', headers: {} }, handlers)

    at(0).sink.status(200, '')
    at(0).sink.end()
    watch.close()
    vi.advanceTimersByTime(60_000)

    expect(connections).toHaveLength(1)
    expect(at(0).closed).toBe(true)
  })
})

describe('the chart’s window', () => {
  it('keeps the last HISTORY snapshots, oldest first', () => {
    let window: TopicStats[] = []
    for (let index = 0; index < HISTORY + 12; index += 1) {
      window = remember(window, snapshot(`2026-09-06T12:00:00Z`, index))
    }

    expect(window).toHaveLength(HISTORY)
    expect(window[0]?.cpu).toBe(12)
    expect(window.at(-1)?.cpu).toBe(HISTORY + 11)
  })

  it('does not mutate the window it was given', () => {
    const first = remember([], snapshot('2026-09-06T12:00:00Z', 1))
    const second = remember(first, snapshot('2026-09-06T12:00:02Z', 2))

    expect(first).toHaveLength(1)
    expect(second).toHaveLength(2)
  })
})

describe('the memory axis', () => {
  const holding = (...resident: number[]) =>
    resident.map((bytes) =>
      snapshot('2026-09-06T12:00:00Z', 0, { resident: bytes, total: 30 * GiB }),
    )

  it('rests on the floor while the topic is small', () => {
    // 48 MiB of a 30 GiB machine drawn against the machine is a flat line on
    // zero. Against the floor it is a line near the bottom of a readable axis,
    // and it is still flat — which is what the topic is doing.
    expect(memoryCeiling(holding(48 * MiB, 47 * MiB))).toBe(64 * MiB)
  })

  it('follows the window’s peak, rounded up to a size worth reading', () => {
    expect(memoryCeiling(holding(300 * MiB))).toBe(384 * MiB)
    expect(memoryCeiling(holding(48 * MiB, 700 * MiB, 120 * MiB))).toBe(768 * MiB)
    expect(memoryCeiling(holding(2.5 * GiB))).toBe(3 * GiB)
  })

  it('never claims the machine has more than it has', () => {
    // Rounding 900 MiB up lands on 1 GiB, which this machine does not have.
    const small = [snapshot('2026-09-06T12:00:00Z', 0, { resident: 900 * MiB, total: 950 * MiB })]

    expect(memoryCeiling(small)).toBe(950 * MiB)
  })

  it('is the floor before the first snapshot', () => {
    expect(memoryCeiling([])).toBe(64 * MiB)
  })
})
