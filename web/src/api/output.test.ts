import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import {
  browserStream,
  type OperationOutputHandlers,
  type StreamRequest,
  type StreamSink,
  type StreamTransport,
  watchOperationOutput,
} from './output.ts'
import type { OperationOutputEvent } from './protocol.ts'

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
  const events: OperationOutputEvent[] = []
  const notes: string[] = []
  const handlers: OperationOutputHandlers = {
    onEvent: (event) => events.push(event),
    onGone: (message) => notes.push(`gone: ${message}`),
    onUnavailable: (message) => notes.push(`unavailable: ${message}`),
    onEnded: () => notes.push('ended'),
    onPending: () => notes.push('pending'),
  }
  return { events, notes, handlers }
}

const frame = (event: Record<string, unknown>, id?: number) =>
  `${id === undefined ? '' : `id: ${id}\n`}event: ${String(event.kind)}\ndata: ${JSON.stringify(event)}\n\n`

describe('watching operation output', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('turns frames into typed events, splitting on the blank line only', () => {
    const { transport, at } = scriptedTransport()
    const { events, handlers } = collect()
    watchOperationOutput(transport, { url: 'http://hub/stream', headers: {} }, handlers)

    const connection = at(0)
    connection.sink.status(200, '')
    // Chunks cut mid-frame assemble; two frames in one chunk both land.
    const one = frame({ operationId: 'opn_1', seq: 1, kind: 'line', line: 'one' }, 1)
    const two = frame({ operationId: 'opn_1', seq: 2, kind: 'replace', line: '10%' }, 2)
    connection.sink.chunk(one.slice(0, 12))
    connection.sink.chunk(one.slice(12) + two)

    expect(events.map((event) => `${event.kind}:${event.line ?? ''}`)).toEqual([
      'line:one',
      'replace:10%',
    ])
  })

  it('resumes a cut stream from the last sequence it saw', () => {
    const { transport, connections, at } = scriptedTransport()
    const { events, handlers } = collect()
    watchOperationOutput(transport, { url: 'http://hub/stream', headers: { a: 'b' } }, handlers)

    // The first connection carries no resume position.
    expect(at(0).request.headers['last-event-id']).toBeUndefined()
    at(0).sink.status(200, '')
    at(0).sink.chunk(frame({ operationId: 'opn_1', seq: 5, kind: 'line', line: 'x' }, 5))
    at(0).sink.fail('cut')

    expect(connections).toHaveLength(1)
    vi.advanceTimersByTime(1_000)
    expect(connections).toHaveLength(2)
    expect(at(1).request.headers['last-event-id']).toBe('5')
    expect(at(1).request.headers.a).toBe('b')
    expect(events).toHaveLength(1)
  })

  it('stops for good on the end event', () => {
    const { transport, connections, at } = scriptedTransport()
    const { notes, handlers } = collect()
    watchOperationOutput(transport, { url: 'http://hub/stream', headers: {} }, handlers)

    at(0).sink.status(200, '')
    at(0).sink.chunk(frame({ operationId: 'opn_1', kind: 'end' }))
    // The server closing afterwards schedules nothing.
    at(0).sink.end()
    vi.advanceTimersByTime(60_000)

    expect(notes).toEqual(['ended'])
    expect(connections).toHaveLength(1)
    expect(at(0).closed).toBe(true)
  })

  it('is gone on a refusal and unavailable on an away node', () => {
    const { transport, connections, at } = scriptedTransport()
    const { notes, handlers } = collect()
    watchOperationOutput(transport, { url: 'http://hub/stream', headers: {} }, handlers)

    at(0).sink.status(502, '{"error":"that topic\'s node is not connected"}')
    expect(notes).toEqual(["unavailable: that topic's node is not connected"])
    vi.advanceTimersByTime(5_000)
    expect(connections).toHaveLength(2)

    // A plain-text refusal is a Go http.Error: it ends with a newline the
    // aside must not carry.
    at(1).sink.status(410, 'replaced by a later operation\n')
    expect(notes).toEqual([
      "unavailable: that topic's node is not connected",
      'gone: replaced by a later operation',
    ])
    // Final: nothing retries past a refusal.
    vi.advanceTimersByTime(60_000)
    expect(connections).toHaveLength(2)
  })

  it('close ends the connection and every retry', () => {
    const { transport, connections, at } = scriptedTransport()
    const { handlers } = collect()
    const watch = watchOperationOutput(
      transport,
      { url: 'http://hub/stream', headers: {} },
      handlers,
    )

    at(0).sink.status(200, '')
    at(0).sink.fail('cut')
    watch.close()
    vi.advanceTimersByTime(60_000)

    expect(connections).toHaveLength(1)
    expect(at(0).closed).toBe(true)
  })

  it('waits for a pending log and receives its output without a gone notice', () => {
    const { transport, connections, at } = scriptedTransport()
    const { events, notes, handlers } = collect()
    watchOperationOutput(transport, { url: 'http://hub/stream', headers: {} }, handlers)
    at(0).sink.status(202, '')
    expect(notes).toEqual(['pending'])
    vi.advanceTimersByTime(1_000)
    expect(connections).toHaveLength(2)
    at(1).sink.status(200, '')
    at(1).sink.chunk(
      frame({ operationId: 'opn_retry', seq: 1, kind: 'line', line: 'fresh output' }),
    )
    at(1).sink.chunk(frame({ operationId: 'opn_retry', kind: 'end' }))
    expect(events.map((event) => event.line)).toEqual(['fresh output'])
    expect(notes).toEqual(['pending', 'ended'])
    vi.advanceTimersByTime(60_000)
    expect(connections).toHaveLength(2)
  })

  it('finishes a log-free operation and cancels pending polling when closed', () => {
    const { transport, connections, at } = scriptedTransport()
    const { notes, handlers } = collect()
    watchOperationOutput(transport, { url: 'http://hub/stream', headers: {} }, handlers)
    at(0).sink.status(204, '')
    vi.advanceTimersByTime(60_000)
    expect(notes).toEqual(['ended'])
    expect(connections).toHaveLength(1)

    const watch = watchOperationOutput(
      transport,
      { url: 'http://hub/retry', headers: {} },
      handlers,
    )
    at(1).sink.status(202, '')
    watch.close()
    vi.advanceTimersByTime(60_000)
    expect(connections).toHaveLength(2)
    expect(at(1).closed).toBe(true)
  })
})

describe('the browser transport', () => {
  it('reads a live response as it arrives and reports a refusal whole', async () => {
    const chunks: string[] = []
    let release: () => void = () => {}
    const held = new Promise<void>((resolve) => {
      release = resolve
    })
    const encoder = new TextEncoder()
    const body = new ReadableStream<Uint8Array>({
      async start(controller) {
        controller.enqueue(encoder.encode('data: one\n\n'))
        await held
        controller.enqueue(encoder.encode('data: two\n\n'))
        controller.close()
      },
    })
    const send = vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
      expect(String(url)).toBe('http://hub/stream')
      expect(init?.credentials).toBe('include')
      return new Response(body, { status: 200 })
    })

    const ended = new Promise<void>((resolve, reject) => {
      browserStream(send as typeof fetch)(
        { url: 'http://hub/stream', headers: {} },
        {
          status: (code) => expect(code).toBe(200),
          chunk: (text) => {
            chunks.push(text)
            // The first chunk arrives while the stream is held open: reading
            // is incremental, not a buffered body.
            if (chunks.length === 1) release()
          },
          end: resolve,
          fail: (message) => reject(new Error(message)),
        },
      )
    })
    await ended
    expect(chunks.join('')).toBe('data: one\n\ndata: two\n\n')
    expect(chunks.length).toBeGreaterThanOrEqual(2)

    const refusing = vi.fn(async () => new Response('{"error":"no such topic"}', { status: 404 }))
    const status = new Promise<[number, string]>((resolve) => {
      browserStream(refusing as typeof fetch)(
        { url: 'http://hub/stream', headers: {} },
        {
          status: (code, refusalBody) => resolve([code, refusalBody]),
          chunk: () => {},
          end: () => {},
          fail: () => {},
        },
      )
    })
    expect(await status).toEqual([404, '{"error":"no such topic"}'])
  })
})

describe('resuming across resets and quiet closes', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('a reset redraws the view and the resume position re-converges', () => {
    const { transport, at } = scriptedTransport()
    const { events, handlers } = collect()
    watchOperationOutput(transport, { url: 'http://hub/stream', headers: {} }, handlers)

    at(0).sink.status(200, '')
    at(0).sink.chunk(frame({ operationId: 'opn_1', seq: 9, kind: 'line', line: 'nine' }, 9))
    at(0).sink.fail('cut')
    vi.advanceTimersByTime(1_000)

    // The node cannot resume from 9 — evicted — so it resets and re-sends its
    // whole view: the unnumbered reset, then lines behind and beyond 9. All
    // of it is delivered for the redraw, and the position follows the
    // highest sequence, never dropping to a replayed one.
    expect(at(1).request.headers['last-event-id']).toBe('9')
    at(1).sink.status(200, '')
    at(1).sink.chunk(frame({ operationId: 'opn_1', kind: 'reset', earliest: 7, highWater: 12 }))
    at(1).sink.chunk(frame({ operationId: 'opn_1', seq: 7, kind: 'line', line: 'seven' }, 7))
    at(1).sink.chunk(frame({ operationId: 'opn_1', seq: 12, kind: 'line', line: 'twelve' }, 12))
    at(1).sink.fail('cut again')
    vi.advanceTimersByTime(1_000)

    expect(events.map((event) => event.kind)).toEqual(['line', 'reset', 'line', 'line'])
    expect(at(2).request.headers['last-event-id']).toBe('12')
  })

  it('a server that closes without the end event is resumed, and persistent failure backs off', () => {
    const { transport, connections, at } = scriptedTransport()
    const { notes, handlers } = collect()
    watchOperationOutput(transport, { url: 'http://hub/stream', headers: {} }, handlers)

    // A quiet close — the relay restarted — resumes at the prompt pace.
    at(0).sink.status(200, '')
    at(0).sink.end()
    vi.advanceTimersByTime(1_000)
    expect(connections).toHaveLength(2)

    // Failures that never reach a 200 back off to the away pace after a few
    // tries rather than asking a dead endpoint once a second forever.
    for (let attempt = 1; attempt <= 3; attempt += 1) {
      at(connections.length - 1).sink.fail('refused')
      vi.advanceTimersByTime(1_000)
    }
    expect(connections).toHaveLength(5)
    at(4).sink.fail('refused')
    vi.advanceTimersByTime(1_000)
    expect(connections).toHaveLength(5)
    vi.advanceTimersByTime(4_000)
    expect(connections).toHaveLength(6)
    expect(notes).toEqual([])
  })
})
