import { Terminal } from '@xterm/headless'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { type WebSocket as NodeWebSocket, type RawData, WebSocketServer } from 'ws'

import type { ExitFrame, SnapshotFrame } from '../api/protocol.ts'
import { type Attachment, attach, backoff, type KeptAttachment, keepAttached } from './terminal.ts'

/**
 * A real terminal and a real socket. `@xterm/headless` is the same emulator the
 * browser renders with, minus the rendering, so what the assertions read is the
 * screen the operator would have seen.
 */

const TIMEOUT = 5000

let node: WebSocketServer
let url: string
let sockets: NodeWebSocket[]
let received: { data: Buffer; isBinary: boolean }[]
let attachment: Attachment | undefined
let kept: KeptAttachment | undefined
let screen: Terminal

/** greet is what the session sends the moment a viewer arrives. */
let greet: (ws: NodeWebSocket) => void

async function until(what: () => boolean, whatFor: string): Promise<void> {
  const deadline = Date.now() + TIMEOUT
  while (!what()) {
    if (Date.now() > deadline) throw new Error(`gave up waiting for ${whatFor}`)
    await new Promise((resolve) => setTimeout(resolve, 10))
  }
}

/** shown is the terminal's screen as text, trailing blanks trimmed. */
function shown(): string {
  const buffer = screen.buffer.active
  const lines: string[] = []
  for (let row = 0; row < screen.rows; row++) {
    lines.push(buffer.getLine(row)?.translateToString(true) ?? '')
  }

  return lines.join('\n').trimEnd()
}

function contents(): string {
  const buffer = screen.buffer.active
  const lines: string[] = []
  for (let row = 0; row < buffer.length; row++) {
    lines.push(buffer.getLine(row)?.translateToString(true) ?? '')
  }
  return lines.join('\n')
}

/** typed is every keystroke the session was sent, in the order it got them. */
function typed(): string {
  return received
    .filter((message) => message.isBinary)
    .map((message) => message.data.toString('utf8'))
    .join('')
}

beforeEach(async () => {
  sockets = []
  received = []
  greet = () => {}
  screen = new Terminal({ cols: 80, rows: 24, allowProposedApi: true })

  node = new WebSocketServer({ port: 0, host: '127.0.0.1' })
  await new Promise<void>((resolve) => node.once('listening', resolve))
  node.on('connection', (ws) => {
    sockets.push(ws)
    ws.on('message', (data: RawData, isBinary: boolean) =>
      received.push({ data: data as Buffer, isBinary }),
    )
    greet(ws)
  })

  const address = node.address()
  if (address === null || typeof address === 'string') throw new Error('no port')
  url = `ws://127.0.0.1:${address.port}/runtimes/rnt_1/attach`
})

afterEach(async () => {
  attachment?.close()
  attachment = undefined
  kept?.close()
  kept = undefined
  screen.dispose()
  await new Promise<void>((resolve) => node.close(() => resolve()))
})

describe('an attached terminal', () => {
  it('sends keys typed while the initial attachment ticket is pending', async () => {
    let releaseTicket = (_url: string) => {}
    const ticket = new Promise<string>((resolve) => {
      releaseTicket = resolve
    })
    kept = keepAttached({ open: () => ticket, screen })
    screen.input('view a pull request\r')
    expect(sockets).toHaveLength(0)
    releaseTicket(url)
    await until(() => sockets.length === 1, 'the attachment connection')
    screen.input('next command\r')
    await until(() => typed().includes('next command\r'), 'input after connection')
    expect(typed()).toBe('view a pull request\rnext command\r')
  })

  it.each(['initial-first', 'retry-first'])(
    'only the current retry owns pending-ticket input (%s)',
    async (order) => {
      let releaseInitial = (_url: string) => {}
      const initial = new Promise<string>((resolve) => {
        releaseInitial = resolve
      })
      let releaseRetry = (_url: string) => {}
      const retry = new Promise<string>((resolve) => {
        releaseRetry = resolve
      })
      let asks = 0
      let attached = 0
      kept = keepAttached({
        open: () => (asks++ === 0 ? initial : retry),
        screen,
        onChange: (state) => {
          if (state.live) attached += 1
        },
      })
      screen.input('superseded command\r')
      kept.retryNow()
      screen.input('current command\r')
      expect(asks).toBe(2)
      try {
        if (order === 'initial-first') {
          releaseInitial(url)
          await initial
          releaseRetry(url)
        } else {
          releaseRetry(url)
          await retry
          releaseInitial(url)
        }
        await Promise.all([initial, retry])
        expect(attached).toBe(1)
        await until(() => typed().includes('current command\r'), 'buffered retry input')
        expect(sockets).toHaveLength(1)
        expect(typed()).toBe('current command\r')
      } finally {
        releaseInitial(url)
        releaseRetry(url)
        // Join every socket even when the regression creates an ownerless one.
        await until(() => sockets.length === attached, 'all announced connections')
        for (const socket of sockets) socket.close()
      }
    },
  )

  it('does not replay input from a refused ticket into a later attachment', async () => {
    let rejectTicket = (_error: Error) => {}
    const ticket = new Promise<string>((_resolve, reject) => {
      rejectTicket = reject
    })
    let refused = false
    let asks = 0
    kept = keepAttached({
      open: () => (asks++ === 0 ? ticket : Promise.resolve(url)),
      screen,
      waitFor: () => TIMEOUT,
      onChange: (state) => {
        refused = !state.live
      },
    })
    screen.input('discarded command\r')
    rejectTicket(new Error('ticket refused'))
    await until(() => refused, 'the ticket refusal')
    kept.retryNow()
    await until(() => sockets.length === 1, 'the replacement connection')
    screen.input('current command\r')
    await until(() => typed().includes('current command\r'), 'current input')
    expect(typed()).toBe('current command\r')
  })

  it('discards pending-ticket input when paused, without dropping resume input', async () => {
    let releaseTicket = (_url: string) => {}
    const ticket = new Promise<string>((resolve) => {
      releaseTicket = resolve
    })
    let asks = 0
    kept = keepAttached({
      open: () => (asks++ === 0 ? ticket : Promise.resolve(url)),
      screen,
    })
    screen.input('before pause\r')
    kept.pause()
    screen.input('while paused\r')
    kept.resume()
    screen.input('after resume\r')
    releaseTicket(url)
    await until(() => sockets.length === 1, 'the resumed connection')
    screen.input('current command\r')
    await until(() => typed().includes('current command\r'), 'current input')
    expect(sockets).toHaveLength(1)
    expect(typed()).toBe('after resume\rcurrent command\r')
  })

  it('retains an ended screen until the replacement socket parses its snapshot', async () => {
    let snapshots = 0
    let exited = false
    greet = (ws) => {
      if (sockets.length !== 1) return
      ws.send(
        JSON.stringify({
          type: 'snapshot',
          cols: 80,
          rows: 24,
          data: '\x1bc\x1b[31mretained screen',
        }),
      )
    }
    kept = keepAttached({
      open: async () => url,
      screen,
      onSnapshot: () => {
        snapshots += 1
      },
      onExit: () => {
        exited = true
      },
    })
    await until(() => snapshots === 1, 'the original snapshot parser')
    sockets[0]?.send(JSON.stringify({ type: 'exit', code: 0 }))
    await until(() => exited, 'the process exit')
    expect(shown()).toBe('retained screen')
    kept.close()
    kept = keepAttached({
      open: async () => url,
      screen,
      onSnapshot: () => {
        snapshots += 1
      },
    })
    await until(() => sockets.length === 2, 'the replacement connection')
    expect(shown()).toBe('retained screen')
    expect(snapshots).toBe(1)
    sockets[1]?.send(
      JSON.stringify({ type: 'snapshot', cols: 80, rows: 24, data: '\x1bcreplacement screen' }),
    )
    await until(() => snapshots === 2, 'the replacement snapshot parser')
    expect(shown()).toBe('replacement screen')
  })

  it('renders the snapshot the session opens with', async () => {
    const snapshot: SnapshotFrame = {
      type: 'snapshot',
      data: 'mid-thought, cursor here',
      cols: 80,
      rows: 24,
    }
    greet = (ws) => ws.send(JSON.stringify(snapshot))

    attachment = attach({ url, screen })

    await until(() => shown().includes('mid-thought'), 'the snapshot to be drawn')
  })

  it('repaints from the resized server screen before parsing later output', async () => {
    screen.resize(30, 10)
    const events: string[] = []
    const tracked = {
      get cols() {
        return screen.cols
      },
      get rows() {
        return screen.rows
      },
      resize(cols: number, rows: number) {
        events.push(`resize:${cols}x${rows}`)
        screen.resize(cols, rows)
      },
      write(data: string | Uint8Array, callback?: () => void) {
        screen.write(data, () => {
          events.push('parsed:data')
          callback?.()
        })
      },
      onData(listener: (data: string) => void) {
        return screen.onData(listener)
      },
    }
    greet = (ws) => {
      ws.send(JSON.stringify({ type: 'snapshot', data: 'snapshot data', cols: 80, rows: 24 }))
      ws.send(JSON.stringify({ type: 'resize', cols: 30, rows: 10, data: 'reflowed screen' }))
      ws.send(Buffer.from('after resize'), { binary: true })
    }

    attachment = attach({ url, screen: tracked })

    await until(() => events.length === 5, 'the ordered snapshot and resize to be drawn')
    expect(screen.cols).toBe(30)
    expect(screen.rows).toBe(10)
    expect(contents().replaceAll('\n', '')).toContain('after resize')
    expect(events).toEqual([
      'resize:80x24',
      'parsed:data',
      'resize:30x10',
      'parsed:data',
      'parsed:data',
    ])
  })

  it('restores cells xterm would crop during a narrow resize', async () => {
    greet = (ws) => {
      ws.send(JSON.stringify({ type: 'snapshot', data: 'abcdefghi', cols: 8, rows: 3 }))
      ws.send(
        JSON.stringify({
          type: 'resize',
          cols: 4,
          rows: 3,
          data: '\x1bc\x1b[?25l\x1b[Habcd\r\x1bDefgh\r\x1bDi\x1b[3;2H\x1b[?25h',
        }),
      )
      ws.send(Buffer.from('Z'), { binary: true })
    }

    attachment = attach({ url, screen })

    await until(() => shown() === 'abcd\nefgh\niZ', 'the reflowed screen and later output')
  })

  it('discards queued rendering from a connection that closed', async () => {
    const rendered: string[] = []
    let finishOldWrite: (() => void) | undefined
    const controlled = {
      cols: 80,
      rows: 24,
      resize(cols: number, rows: number) {
        this.cols = cols
        this.rows = rows
      },
      write(data: string | Uint8Array, callback?: () => void) {
        const text = typeof data === 'string' ? data : new TextDecoder().decode(data)
        rendered.push(text)
        if (text === 'old snapshot') finishOldWrite = callback
        else callback?.()
      },
      onData() {
        return { dispose() {} }
      },
    }
    greet = (ws) => {
      const first = sockets.length === 1
      ws.send(
        JSON.stringify({
          type: 'snapshot',
          data: first ? 'old snapshot' : 'new snapshot',
          cols: 80,
          rows: 24,
        }),
      )
      if (first) ws.send(Buffer.from('stale output'), { binary: true })
    }

    const old = attach({ url, screen: controlled })
    await until(() => finishOldWrite !== undefined, 'the old snapshot write to begin')
    old.close()

    attachment = attach({ url, screen: controlled })
    await until(() => rendered.includes('new snapshot'), 'the new snapshot to render')
    finishOldWrite?.()
    await new Promise<void>((resolve) => setImmediate(resolve))

    expect(rendered).toEqual(['old snapshot', 'new snapshot'])
  })

  it('hands a burst of output to xterm as it arrives, not one frame per parse', async () => {
    // A screen that never finishes parsing: if the attachment waited for each
    // write's callback before the next, only the first frame would reach it.
    const issued: string[] = []
    const held = {
      cols: 80,
      rows: 24,
      resize() {},
      write(data: string | Uint8Array) {
        issued.push(typeof data === 'string' ? data : new TextDecoder().decode(data))
      },
      onData() {
        return { dispose() {} }
      },
    }
    greet = (ws) => {
      for (const frame of ['one', 'two', 'three']) ws.send(Buffer.from(frame), { binary: true })
    }

    attachment = attach({ url, screen: held })

    await until(() => issued.length === 3, 'every frame of the burst to be handed over')
    expect(issued).toEqual(['one', 'two', 'three'])
  })

  it('reattaches with a snapshot when xterm discards a write, rather than drawing on', async () => {
    // xterm throws from write once too much is queued unparsed. A screen that
    // refuses its second write stands in for that; what must follow is the
    // socket closing, with the reason, so a kept attachment comes back to a
    // snapshot — and what came before the refusal is on the screen as usual.
    const issued: string[] = []
    const refusing = {
      cols: 80,
      rows: 24,
      resize() {},
      write(data: string | Uint8Array, callback?: () => void) {
        const text = typeof data === 'string' ? data : new TextDecoder().decode(data)
        if (text === 'too much') throw new Error('write data discarded, use flow control')
        issued.push(text)
        callback?.()
      },
      onData() {
        return { dispose() {} }
      },
    }
    const reasons: string[] = []
    greet = (ws) => {
      ws.send(Buffer.from('first'), { binary: true })
      ws.send(Buffer.from('too much'), { binary: true })
      ws.send(Buffer.from('after'), { binary: true })
    }

    attachment = attach({ url, screen: refusing, onClose: (reason) => reasons.push(reason) })

    await until(() => reasons.length === 1, 'the socket to close on the discarded write')
    expect(reasons[0]).toContain('output discarded')
    expect(issued[0]).toBe('first')
  })

  it('renders output bytes, escape sequences and all', async () => {
    // Bold, a word, reset — proof that what arrives is interpreted rather than
    // printed, since the escapes themselves must not appear on screen.
    greet = (ws) => ws.send(Buffer.from('[1mattention[0m'), { binary: true })

    attachment = attach({ url, screen })

    await until(() => shown() === 'attention', 'the output to be drawn')
  })

  it('proposes the size it can show before anything else', async () => {
    attachment = attach({ url, screen: new Terminal({ cols: 120, rows: 40 }) })

    await until(() => received.length > 0, 'the first frame')
    expect(received[0]?.isBinary).toBe(false)
    expect(JSON.parse(received[0]?.data.toString('utf8') ?? '')).toEqual({
      type: 'resize',
      cols: 120,
      rows: 40,
      data: '',
    })
  })

  it('sends what is typed as terminal bytes', async () => {
    attachment = attach({ url, screen })
    await until(() => sockets.length > 0, 'the session to accept the viewer')

    screen.input('hi\r')

    await until(() => received.some((message) => message.isBinary), 'the keystrokes')
    const keystrokes = received.find((message) => message.isBinary)
    expect(keystrokes?.data.toString('utf8')).toBe('hi\r')
  })

  // The terminal is drawn and focused before it is connected, so this is the
  // ordinary case rather than a corner of one: an operator opens a terminal and
  // types. What was lost when these bytes were dropped was the first character
  // or two of the first command, which reads as a machine mangling input.
  it('keeps what was typed while the socket was still opening', async () => {
    attachment = attach({ url, screen })

    // Deliberately not waiting for the socket: that wait is the bug.
    screen.input('r')
    screen.input('est\r')

    await until(() => typed() === 'rest\r', 'the keystrokes')
  })

  it('reports the harness exiting, and its code', async () => {
    const exit: ExitFrame = { type: 'exit', code: 130 }
    greet = (ws) => ws.send(JSON.stringify(exit))

    let code: number | undefined
    attachment = attach({ url, screen, onExit: (c) => (code = c) })

    await until(() => code !== undefined, 'the exit frame')
    expect(code).toBe(130)
  })

  it('reports the socket closing, with the reason it was given', async () => {
    greet = (ws) => ws.close(4404, 'no such session')

    let reason: string | undefined
    attachment = attach({ url, screen, onClose: (r) => (reason = r) })

    await until(() => reason !== undefined, 'the close')
    expect(reason).toBe('no such session')
  })

  // Detaching is not losing a connection, and the page says something quite
  // different about the two: one is a tab that moved on, the other is a machine
  // that stopped answering.
  it('says nothing when the socket closes because it was detached from', async () => {
    let reason: string | undefined
    attachment = attach({ url, screen, onClose: (r) => (reason = r) })
    await until(() => sockets.length > 0, 'the session to accept the viewer')

    attachment.close()

    await until(() => sockets[0]?.readyState === sockets[0]?.CLOSED, 'the socket to close')
    expect(reason).toBeUndefined()
  })

  it('says nothing about being open until the handshake has finished', async () => {
    let opened = false

    attachment = attach({
      url,
      screen,
      onOpen: () => {
        opened = true
      },
    })

    // The distinction this exists for: a `WebSocket` is constructed here and
    // opens later, and anything written in between is only held.
    expect(opened, 'constructing a socket is not opening one').toBe(false)
    await until(() => opened, 'the handshake to finish')
  })

  it('ignores a control frame it does not understand', async () => {
    greet = (ws) => {
      ws.send(JSON.stringify({ type: 'something-newer', detail: {} }))
      ws.send(Buffer.from('still here'), { binary: true })
    }

    attachment = attach({ url, screen })

    await until(() => shown() === 'still here', 'the terminal to carry on')
  })

  it('stops typing into a socket it has detached from', async () => {
    attachment = attach({ url, screen })
    await until(() => sockets.length > 0, 'the session to accept the viewer')

    attachment.close()
    screen.input('after')

    await until(() => sockets[0]?.readyState === sockets[0]?.CLOSED, 'the socket to close')
    expect(received.filter((message) => message.isBinary)).toEqual([])
  })
})

/**
 * Reconnecting, against a real socket that really goes away.
 *
 * The session is not on this side of the wire, so a socket that drops has lost
 * nothing but the wire. These prove the terminal comes back by itself — which
 * is the difference between an outage and an interruption.
 */
describe('an attachment that keeps itself attached', () => {
  /** No waiting: the backoff is a policy, and these are about what it does after. */
  const at_once = () => 0

  it('comes back on its own when the connection drops', async () => {
    let visits = 0
    // What the daemon actually sends: reset the pen, clear the screen, home the
    // cursor, then paint. The clear is the part that matters here — it is why a
    // reattachment restores the screen instead of appending to it.
    greet = (ws) => {
      visits += 1
      const data = `\x1b[0m\x1b[2J\x1b[Hattached ${visits}`
      ws.send(JSON.stringify({ type: 'snapshot', data, cols: 80, rows: 24 }))
    }

    kept = keepAttached({ open: async () => url, screen, waitFor: at_once })
    await until(() => shown().includes('attached 1'), 'the first attachment')

    // The node drops the viewer. Nothing on this side asked for it, which is
    // the whole point: this is the outage, not a detach.
    sockets[0]?.close()

    await until(() => visits === 2, 'a second attachment, unasked for')
    // The snapshot clears the screen before it draws, so what is on it now is
    // what the node says is on it — not the old screen with a notice appended.
    await until(() => shown() === 'attached 2', 'the screen the node has')
  })

  it('asks for a new ticket every time, because a ticket is good once', async () => {
    const asked: string[] = []
    let issued = 0
    greet = (ws) => ws.send(JSON.stringify({ type: 'snapshot', data: 'here', cols: 80, rows: 24 }))

    kept = keepAttached({
      open: async () => {
        issued += 1
        const minted = `${url}?ticket=tik_${issued}`
        asked.push(minted)

        return minted
      },
      screen,
      waitFor: at_once,
    })

    await until(() => sockets.length === 1, 'the first attachment')
    sockets[0]?.close()
    await until(() => sockets.length === 2, 'the second attachment')

    expect(asked).toEqual([`${url}?ticket=tik_1`, `${url}?ticket=tik_2`])
  })

  it("spends the operator's intent on the first ask alone", async () => {
    const askedAs: boolean[] = []
    greet = (ws) => ws.send(JSON.stringify({ type: 'snapshot', data: 'here', cols: 80, rows: 24 }))

    kept = keepAttached({
      open: async (reconnect) => {
        askedAs.push(reconnect)
        // The first two asks fail before any handshake — the node is not up
        // yet — and must already count as the loop's, not the operator's.
        if (askedAs.length < 3) throw new Error('the node is not reachable')

        return url
      },
      screen,
      waitFor: at_once,
    })

    await until(() => sockets.length === 1, 'the attachment that finally worked')
    sockets[0]?.close()
    await until(() => sockets.length === 2, 'the reattachment')

    expect(askedAs).toEqual([false, true, true, true])
  })

  it('keeps trying when the hub will not issue a ticket at all', async () => {
    let attempts = 0
    const states: string[] = []

    kept = keepAttached({
      open: async () => {
        attempts += 1
        if (attempts < 3) throw new Error('the node is not reachable')

        return url
      },
      screen,
      waitFor: at_once,
      onChange: (connection) => states.push(connection.live ? 'live' : connection.reason),
    })

    await until(() => sockets.length === 1, 'the attachment that finally worked')
    expect(attempts).toBe(3)
    // What it was told, in order, ending connected — so a UI drawing this shows
    // the reason rather than a bare failure.
    expect(states).toContain('the node is not reachable')
    expect(states.at(-1)).toBe('live')
  })

  it('stops when the harness exits, because that is not a connection problem', async () => {
    let visits = 0
    greet = (ws) => {
      visits += 1
      ws.send(JSON.stringify({ type: 'exit', code: 0 }))
      ws.close()
    }

    let code: number | undefined
    kept = keepAttached({
      open: async () => url,
      screen,
      waitFor: at_once,
      onExit: (c) => (code = c),
    })

    await until(() => code !== undefined, 'the exit to be reported')
    // Long enough that a retry would have happened, since these do not wait.
    await new Promise((resolve) => setTimeout(resolve, 100))
    expect(visits).toBe(1)
  })

  it('reports a socket opening, and going away again', async () => {
    const opens: boolean[] = []

    kept = keepAttached({
      open: async () => url,
      screen,
      // Long enough that nothing retries inside this test, so what is counted
      // is one socket's life and not a second attempt's.
      waitFor: () => 10_000,
      onOpen: (up) => opens.push(up),
    })

    await until(() => opens.length > 0, 'the socket to open')
    expect(opens).toEqual([true])

    sockets[0]?.close()
    await until(() => opens.length > 1, 'the socket to go away')
    expect(opens).toEqual([true, false])
  })

  it('says nothing at all while the first attachment is still on its way', async () => {
    const states: { live: boolean; reason: string }[] = []
    let issue = () => {}
    const held = new Promise<void>((resolve) => {
      issue = resolve
    })

    kept = keepAttached({
      open: async () => {
        await held

        return url
      },
      screen,
      waitFor: () => 10_000,
      onChange: (connection) => states.push({ live: connection.live, reason: connection.reason }),
    })

    // The ticket is still being bought and there is nothing on the other end
    // yet. Nothing has gone wrong, so nothing is reported: what the pane draws
    // from a `live: false` is a red line saying the connection to this node was
    // lost, and that line is a sibling of the terminal in a flexed column — so
    // a terminal that has merely not connected yet would both say something
    // untrue and stand shorter than the well it replaced.
    //
    // Waited on the caller's own turn rather than on a timer: `open` is
    // awaited, so anything `connect` had to say before it has been said by the
    // time a resolved promise gets its turn back.
    await Promise.resolve()
    expect(states, 'a connection was announced before one had been attempted').toEqual([])

    issue()
    await until(() => states.length > 0, 'the attachment to say something')
    // And the first thing it ever says is that it is connected.
    expect(states[0]).toEqual({ live: true, reason: '' })
  })

  it('never says open about a socket that could not connect', async () => {
    // A port nothing is listening on, taken by binding one and letting it go —
    // rather than a number chosen by hand, which is somebody else's service on
    // somebody else's machine.
    const spare = new WebSocketServer({ port: 0, host: '127.0.0.1' })
    await new Promise<void>((resolve) => spare.once('listening', resolve))
    const address = spare.address()
    if (address === null || typeof address === 'string') throw new Error('no port')
    const nowhere = `ws://127.0.0.1:${address.port}/runtimes/rnt_1/attach`
    await new Promise<void>((resolve) => spare.close(() => resolve()))

    const live: boolean[] = []
    const opens: boolean[] = []
    kept = keepAttached({
      open: async () => nowhere,
      screen,
      waitFor: () => 10_000,
      onChange: (connection) => live.push(connection.live),
      onOpen: (up) => opens.push(up),
    })

    await until(() => opens.length > 0, 'the failed connection to be reported')

    // The precondition, and the reason this pair is two questions rather than
    // one: the attachment did believe it was live, from the moment the socket
    // was constructed. Anything written on that answer would have been held
    // against a socket that never opened, and thrown away with it.
    expect(live, 'the connection reported itself live on a socket that never opened').toContain(
      true,
    )
    expect(
      opens.filter((up) => up),
      'nothing was ever open to write to',
    ).toEqual([])
  })

  it('detaching stops it coming back', async () => {
    kept = keepAttached({ open: async () => url, screen, waitFor: at_once })
    await until(() => sockets.length === 1, 'the attachment')

    kept.close()
    sockets[0]?.close()

    await new Promise((resolve) => setTimeout(resolve, 100))
    expect(sockets.length).toBe(1)
  })

  it('lets go of the socket while paused, and comes back to a fresh snapshot', async () => {
    let visits = 0
    const states: { live: boolean; reason: string }[] = []
    const opens: boolean[] = []
    // Every visit is greeted the way the daemon greets one: a snapshot that
    // clears the screen. The number says which visit painted it.
    greet = (ws) => {
      visits += 1
      const data = `\x1b[0m\x1b[2J\x1b[Hattached ${visits}`
      ws.send(JSON.stringify({ type: 'snapshot', data, cols: 80, rows: 24 }))
    }

    kept = keepAttached({
      open: async () => url,
      screen,
      waitFor: at_once,
      onChange: (connection) => states.push({ live: connection.live, reason: connection.reason }),
      onOpen: (up) => opens.push(up),
    })
    await until(() => shown().includes('attached 1'), 'the first attachment')

    kept.pause()
    // The socket is closed from this side. Pausing is not an outage, so no
    // retry is scheduled — nothing arrives, however long one would wait —
    // and nothing is written into the terminal or said to the strip about a
    // connection that was lost.
    await until(() => sockets[0]?.readyState === sockets[0]?.CLOSED, 'the socket to close')
    await new Promise((resolve) => setTimeout(resolve, 100))
    expect(sockets.length).toBe(1)
    expect(shown()).toBe('attached 1')
    expect(states.filter((state) => !state.live)).toEqual([])
    // But whoever writes on the operator's behalf is told there is nowhere to.
    expect(opens).toEqual([true, false])

    const said = received.length
    kept.resume()
    await until(() => shown() === 'attached 2', 'the screen the node has now')
    // Coming back is not a reconnection either. The only thing the strip is
    // ever told is that it is live: no "lost the connection" sentence stood
    // under the terminal while the ticket was bought.
    expect(states.filter((state) => !state.live)).toEqual([])
    expect(opens).toEqual([true, false, true])
    // And the new socket is told this window's size, which is the one thing
    // the node cannot know.
    await until(() => received.slice(said).some((m) => !m.isBinary), 'the size to be proposed')
  })

  it('opens nothing from a ticket that was being bought when the pause came', async () => {
    let issue = () => {}
    const held = new Promise<void>((resolve) => {
      issue = resolve
    })
    let asks = 0
    kept = keepAttached({
      open: async () => {
        asks += 1
        // Only the first ask is held: the one the pause interrupts.
        if (asks === 1) await held

        return url
      },
      screen,
      waitFor: at_once,
    })
    await Promise.resolve()
    expect(asks).toBe(1)

    // Paused with the ask still out, then resumed. The resume asks again, and
    // that answer is the one socket that opens. The first answer arrives into
    // a loop that has been paused since it was asked — and resumed since,
    // which is why "paused" alone cannot tell it to stand down.
    kept.pause()
    kept.resume()
    await until(() => asks === 2, 'the resume to ask for a ticket of its own')
    issue()

    await until(() => sockets.length === 1, 'the attachment')
    await new Promise((resolve) => setTimeout(resolve, 100))
    expect(sockets.length).toBe(1)
  })

  it('starts no backoff from a ticket refused after the pause it was asked before', async () => {
    let refuse = () => {}
    const held = new Promise<never>((_, reject) => {
      refuse = () => reject(new Error('the node is not reachable'))
    })
    let asks = 0
    const states: { live: boolean; reason: string }[] = []
    kept = keepAttached({
      open: async () => {
        asks += 1
        if (asks === 1) return held

        return url
      },
      screen,
      waitFor: at_once,
      onChange: (connection) => states.push({ live: connection.live, reason: connection.reason }),
    })
    await Promise.resolve()
    expect(asks).toBe(1)

    kept.pause()
    kept.resume()
    await until(() => sockets.length === 1, 'the attachment the resume asked for')
    // The first ask is refused now, into a loop that has moved on. A refusal
    // that counted would say the connection was lost — under a terminal that
    // is connected — and retry into a second socket beside the first.
    refuse()
    await new Promise((resolve) => setTimeout(resolve, 100))
    expect(states.filter((state) => !state.live)).toEqual([])
    expect(sockets.length).toBe(1)
  })

  it('opens nothing from a ticket answered into a pause', async () => {
    kept = keepAttached({ open: async () => url, screen, waitFor: at_once })
    await until(() => sockets.length === 1, 'the attachment')

    kept.pause()
    // Resumed and paused again before the resume's ask is answered: the
    // answer lands in a paused loop and must open nothing.
    kept.resume()
    kept.pause()

    await new Promise((resolve) => setTimeout(resolve, 100))
    expect(sockets.length).toBe(1)
  })

  it('does not come back from a pause when the harness has exited', async () => {
    let visits = 0
    greet = (ws) => {
      visits += 1
      ws.send(JSON.stringify({ type: 'exit', code: 0 }))
      ws.close()
    }
    let code: number | undefined
    kept = keepAttached({
      open: async () => url,
      screen,
      waitFor: at_once,
      onExit: (c) => (code = c),
    })
    await until(() => code !== undefined, 'the exit to be reported')

    kept.pause()
    kept.resume()
    await new Promise((resolve) => setTimeout(resolve, 100))
    expect(visits).toBe(1)
  })

  it('backs off, and stops backing off at fifteen seconds', () => {
    expect([1, 2, 3, 4, 5, 6, 7].map(backoff)).toEqual([500, 1000, 2000, 4000, 8000, 15000, 15000])
  })
})
