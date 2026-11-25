/**
 * The client end of the operation-output stream: the hub relays the node's
 * server-sent events, and this turns them back into typed events with the
 * reconnect discipline the design names — resume from the last sequence seen,
 * and let the node's replay-or-reset answer redraw whatever a gap cost.
 *
 * Reading is a loop, not a single request. A cut stream reconnects with
 * `Last-Event-ID`; a node that is away is said to be, and retried gently; an
 * `end` event, a 204, a 404 and a 410 are final. A 202 is pending output,
 * polled until the node opens the current operation's log. Nothing buffers more than the
 * frame being assembled.
 */

import { isOperationOutputEvent, type OperationOutputEvent } from './protocol.ts'

/** One streaming request: everything a transport needs to open it. */
export interface StreamRequest {
  url: string
  headers: Record<string, string>
}

/** Where a transport delivers what it reads, in order, exactly once each. */
export interface StreamSink {
  /**
   * The response's arrival: its status, and — only when it is not 200 — the
   * whole small body, which is the hub's or the node's JSON refusal.
   */
  status(code: number, body: string): void
  /** A piece of the stream, cut wherever the network cut it. */
  chunk(text: string): void
  /** The stream's clean end: the server closed it. */
  end(): void
  /** The stream's unclean end: the network, not the server. */
  fail(message: string): void
}

/**
 * How bytes are fetched. A seam because the desktop shell cannot stream
 * through its buffering request bridge and substitutes its own (see
 * `desktop.ts`), and because a test substitutes a script.
 */
export type StreamTransport = (request: StreamRequest, sink: StreamSink) => { close(): void }

/**
 * The browser's transport: fetch with the credential included, read as the
 * chunks arrive. EventSource is deliberately not used — it cannot carry the
 * bearer header a jar-less login holds, hides the status codes the design
 * gives meaning to, and reconnects on its own schedule when the reader owns
 * that decision.
 */
export function browserStream(
  send: typeof fetch = globalThis.fetch?.bind(globalThis),
): StreamTransport {
  return (request, sink) => {
    const controller = new AbortController()
    void (async () => {
      try {
        const response = await send(request.url, {
          headers: request.headers,
          credentials: 'include',
          signal: controller.signal,
        })
        if (response.status !== 200 || response.body === null) {
          sink.status(response.status, await response.text())

          return
        }
        sink.status(200, '')
        const reader = response.body.getReader()
        const decoder = new TextDecoder()
        for (;;) {
          const { done, value } = await reader.read()
          if (done) break
          sink.chunk(decoder.decode(value, { stream: true }))
        }
        sink.end()
      } catch (error) {
        if (controller.signal.aborted) return
        sink.fail(error instanceof Error ? error.message : String(error))
      }
    })()

    return { close: () => controller.abort() }
  }
}

/** What a watcher hears. Every handler is optional but the events themselves. */
export interface OperationOutputHandlers {
  /** One typed event: line, replace, or reset — in the node's order. */
  onEvent(event: OperationOutputEvent): void
  /** The current operation has not opened its log yet. Not an error. */
  onPending?(): void
  /**
   * The stream cannot exist: the topic has no output, or a later operation
   * replaced this one. Final — the watcher stops.
   */
  onGone?(message: string): void
  /**
   * The topic's node is away: its durable lifecycle is still readable, the
   * output is not. Not final — the watcher keeps trying, gently.
   */
  onUnavailable?(message: string): void
  /** The operation ended and the stream is complete. Final. */
  onEnded?(): void
}

/** A live watch; closing it ends the connection and every retry. */
export interface OperationOutputWatch {
  close(): void
}

// How long a cut stream waits before resuming, and how much longer an away
// node gets: reconnecting faster than a tunnel re-establishes is asking the
// same question louder. A connection that keeps failing without ever opening
// backs off to the away pace after a few tries — a URL that will never
// resolve should not be asked once a second for as long as a dialog is open.
const resumeDelay = 1_000
const awayDelay = 5_000
const promptRetries = 3

/**
 * Watches one operation's output until it ends, cannot exist, or is closed.
 */
export function watchOperationOutput(
  transport: StreamTransport,
  request: StreamRequest,
  handlers: OperationOutputHandlers,
): OperationOutputWatch {
  let closed = false
  let connection: { close(): void } | undefined
  let timer: ReturnType<typeof setTimeout> | undefined
  // The resume position: the highest sequence seen, sent as Last-Event-ID so
  // the node replays from there or answers with a reset. Zero — nothing seen
  // — sends no header and gets the whole retained view.
  let lastSeq = 0
  // Consecutive attempts that never reached a 200, for the backoff above.
  let refusals = 0

  const later = (delay: number) => {
    if (closed) return
    timer = setTimeout(connect, delay)
  }

  function connect(): void {
    if (closed) return
    const headers: Record<string, string> = { ...request.headers }
    if (lastSeq > 0) headers['last-event-id'] = String(lastSeq)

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
      if (!isOperationOutputEvent(parsed)) return
      if (parsed.seq !== undefined && parsed.seq > lastSeq) lastSeq = parsed.seq
      if (parsed.kind === 'end') {
        closed = true
        connection?.close()
        handlers.onEnded?.()

        return
      }
      handlers.onEvent(parsed)
    }

    connection = transport(
      { url: request.url, headers },
      {
        status(code, body) {
          if (closed) return
          if (code === 200) {
            refusals = 0

            return
          }
          if (code === 202) {
            // The hub identifies this as the current, unfinished operation;
            // its output file is not ready, rather than permanently missing.
            handlers.onPending?.()
            later(resumeDelay)
            return
          }
          if (code === 204) {
            closed = true
            handlers.onEnded?.()
            return
          }
          const message = refusal(body)
          if (code === 502) {
            // The node is away. The lifecycle above this stream stays readable;
            // the bytes come back when the machine does.
            handlers.onUnavailable?.(message)
            later(awayDelay)

            return
          }
          // 404, 410 and everything else that is not a stream: final. A watcher
          // for output that cannot exist has nothing to retry toward.
          closed = true
          handlers.onGone?.(message)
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
          // The server closed without an `end` event: the relay or the node
          // went away mid-stream. Resume from where this got to.
          later(resumeDelay)
        },
        fail() {
          refusals += 1
          later(refusals > promptRetries ? awayDelay : resumeDelay)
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

/**
 * The message inside a JSON refusal, or the raw body when it is not one.
 *
 * Exported for `stats.ts`, the other reader over this transport: both are
 * reading the same hub's Problem bodies, and a second copy of this would be a
 * second place to fix when it changes.
 */
export function refusal(body: string): string {
  try {
    const parsed: unknown = JSON.parse(body)
    if (
      typeof parsed === 'object' &&
      parsed !== null &&
      'error' in parsed &&
      typeof parsed.error === 'string'
    ) {
      return parsed.error
    }
  } catch {
    // The body was not JSON; it speaks for itself.
  }

  // A plain body is the node's own `http.Error`, which ends every message
  // with a newline; kept, it breaks the line the aside is set on.
  return body.trim()
}
