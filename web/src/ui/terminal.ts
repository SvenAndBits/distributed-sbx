import type { ExitFrame, ResizeFrame, SnapshotFrame } from '../api/protocol.ts'

/**
 * The wire between an attach socket and a terminal.
 *
 * Kept away from React and away from xterm: what happens to a frame is the part
 * worth testing, and it is testable against a real headless terminal and a real
 * socket only as long as it does not need a browser to run.
 *
 * The socket is the platform's WebSocket, which the browser and Node both have,
 * so this is the same code in a tab and in a test.
 */

/** What a terminal has to be able to do to be driven by a session. */
interface Screen {
  cols: number
  rows: number
  resize(cols: number, rows: number): void
  write(data: string | Uint8Array, callback?: () => void): void
  onData(listener: (data: string) => void): { dispose(): void }
}

export interface AttachOptions {
  /** The initial snapshot has reached the terminal parser, not merely the socket. */
  onSnapshot?: () => void
  url: string
  screen: Screen
  /** Keys collected while obtaining this socket's ticket. */
  pendingInput?: readonly string[]
  /** Called when the harness process ends, with its exit code. */
  onExit?: (code: number) => void
  /**
   * Called when the socket goes away by itself, with the reason if there was
   * one. Detaching on purpose is not that, and does not call this: the caller
   * that closed a socket does not need telling it closed.
   */
  onClose?: (reason: string) => void
  /**
   * Called once the handshake has finished and the socket is really open,
   * after the bytes typed while it was connecting have been flushed.
   *
   * Constructed is not open. Anything written before this happens waits, and is
   * sent only if the socket opens at all — one that fails instead takes those
   * bytes with it. Typing is allowed to be hopeful like that: a keystroke lost
   * that way is one the operator watched not arrive. Text put into the terminal
   * on their behalf is not, which is what this exists for.
   */
  onOpen?: () => void
}

export interface Attachment {
  /** Tells the session how big this window is now. */
  propose(cols: number, rows: number): void
  isOpen(): boolean
  close(): void
}

const encoder = new TextEncoder()

/** The history retained by both terminal emulators for a live process. */
export const SCROLLBACK_ROWS = 10_000

/**
 * How long a hidden page keeps its socket before letting go of it.
 *
 * Long enough that a glance at another window costs nothing — a pause is paid
 * for on the way back with a ticket and a snapshot of the whole scrollback —
 * and short enough that a locked machine is not fed a session all night. A
 * hidden page's timers are throttled, but only ever to later, so the pause
 * still comes; it is merely not prompt.
 */
export const HIDDEN_GRACE_MS = 20_000

/**
 * Attaches `screen` to the session at `url` and returns a handle that detaches.
 *
 * Keystrokes are sent as binary and control frames as text, which is the
 * daemon's contract: the opcode says which of the two a message is, so terminal
 * bytes need no envelope and no escaping.
 */
export function attach({
  url,
  screen,
  pendingInput = [],
  onExit,
  onClose,
  onOpen,
  onSnapshot,
}: AttachOptions): Attachment {
  // The URL carries its own credential: the browser's WebSocket constructor
  // cannot set an Authorization header, so the caller buys a single-use ticket
  // and it rides in the query string. That leaves nothing to configure here.
  const socket = new WebSocket(url)
  socket.binaryType = 'arraybuffer'

  // Whatever is typed before the socket is open. A terminal is on the screen
  // and focused the moment it is drawn, which is a little before it is
  // connected, so an operator who opens a terminal and types straight into it
  // is typing into a socket that is still opening. Those bytes wait rather than
  // being dropped: the alternative loses the first characters of the first
  // command, silently, and only sometimes.
  let waiting: Uint8Array<ArrayBuffer>[] = pendingInput.map((data) => encoder.encode(data))
  let closed = false

  // Output goes to xterm the moment it arrives. xterm keeps its own write
  // queue and parses it in order, and it batches whatever has arrived since
  // its last pass — but only if it is handed the bytes. Waiting for each
  // frame's parse callback before writing the next would turn a burst of N
  // frames into N timer ticks, since xterm defers a write into an empty queue
  // to a timer — except right after a keystroke, which is why an echo never
  // showed it and a TUI redraw, dozens of frames, did.
  //
  // A repaint — a snapshot or a resize — is the one thing that has to wait:
  // `screen.resize` applies at once, and the bytes still queued in xterm were
  // drawn for the old geometry. So a repaint waits for the newest write to be
  // parsed, and output that arrives while a repaint is pending queues behind
  // it, so the order the session sent is the order the screen shows.
  //
  // xterm refuses a write once 50 MB is queued unparsed — a hidden page's
  // timers are throttled, so its parser can fall that far behind a busy
  // session inside the grace — and it refuses by throwing, discarding the
  // bytes. A screen missing bytes is wrong from then on, so the socket is
  // closed and the attachment comes back the way a dropped one does, with a
  // snapshot. Never a rejected promise: a rejection would sit in the chains
  // below and stop every later write for the life of the page.
  const write = (data: string | Uint8Array): Promise<void> =>
    new Promise((resolve) => {
      try {
        screen.write(data, resolve)
      } catch (error) {
        socket.close(1000, `output discarded: ${(error as Error).message}`)
        resolve()
      }
    })
  // The newest write's parse, which a repaint waits for.
  let parsed = Promise.resolve()
  // Resolved except while a repaint is pending; output waits on it.
  let repainting = Promise.resolve()
  const draw = (bytes: Uint8Array): void => {
    void repainting.then(() => {
      if (!closed) parsed = write(bytes)
    })
  }
  const repaint = (cols: number, rows: number, data: string, snapshot = false): void => {
    repainting = repainting
      .then(() => parsed)
      .then(() => {
        if (closed) return
        screen.resize(cols, rows)
        parsed = write(data)
        return parsed.then(() => {
          // A discarded attachment cannot claim a snapshot belongs to its successor.
          if (!closed && snapshot) onSnapshot?.()
        })
      })
  }

  const typing = screen.onData((data) => {
    const bytes = encoder.encode(data)
    if (socket.readyState === WebSocket.OPEN) socket.send(bytes)
    else if (socket.readyState === WebSocket.CONNECTING) waiting.push(bytes)
  })

  const propose = (cols: number, rows: number): void => {
    if (socket.readyState !== WebSocket.OPEN) return

    const resize: ResizeFrame = { type: 'resize', cols, rows, data: '' }
    socket.send(JSON.stringify(resize))
  }

  // There is one process and one grid, so this window says how big it is on
  // arrival and every time it changes. The last viewer to speak wins.
  socket.addEventListener('open', () => {
    propose(screen.cols, screen.rows)
    for (const bytes of waiting) socket.send(bytes)
    waiting = []
    onOpen?.()
  })

  socket.addEventListener('message', (event: MessageEvent<string | ArrayBuffer>) => {
    if (typeof event.data !== 'string') {
      draw(new Uint8Array(event.data))
      return
    }

    const frame = parse(event.data)
    if (frame?.type === 'snapshot') {
      const snapshot = frame as SnapshotFrame
      repaint(snapshot.cols, snapshot.rows, snapshot.data, true)
    }
    if (frame?.type === 'resize') {
      const resize = frame as ResizeFrame
      repaint(resize.cols, resize.rows, resize.data)
    }
    if (frame?.type === 'exit') onExit?.((frame as ExitFrame).code)
  })

  let detached = false

  socket.addEventListener('close', (event: CloseEvent) => {
    closed = true
    typing.dispose()
    if (!detached) onClose?.(event.reason)
  })

  return {
    propose,
    isOpen: () => !closed && socket.readyState === WebSocket.OPEN,
    close() {
      closed = true
      detached = true
      typing.dispose()
      socket.close()
    },
  }
}

/** How a persistent attachment is doing, for whoever is drawing the status. */
export interface Connection {
  /**
   * Whether the attachment believes it has a socket. True from the moment one
   * is constructed, and left as it was across a pause: a pause is not an
   * outage, and this is what the outage strip is drawn from.
   */
  live: boolean
  /** Why the last one closed, when it said. */
  reason: string
  /** Consecutive failures. Zero while connected. */
  attempt: number
  /** Milliseconds until the next try, or zero when one is in flight. */
  waiting: number
}

export interface KeepAttachedOptions {
  onSnapshot?: () => void
  /**
   * Where to attach, asked again for every attempt. A ticket is good once and
   * for thirty seconds, so reconnecting means minting a new one — which is why
   * this is a function and not the URL that `attach` takes. `reconnect` is
   * true for every attempt after the first: the first ask is the operator's
   * act of opening the pane, everything after is the loop's — including the
   * retries of a first handshake that never succeeded, which must not spend
   * the operator's intent on whatever state the machine is in by the time it
   * answers.
   */
  open: (reconnect: boolean) => Promise<string>
  screen: Screen
  onExit?: (code: number) => void
  /** Called on every change of state, so a UI can say what is happening. */
  onChange?: (connection: Connection) => void
  /**
   * Whether a socket is open right now — `true` when one has finished its
   * handshake, `false` the moment it is gone, whichever way it went.
   *
   * Deliberately not `Connection.live`, which every caller of `onChange`
   * already reads: that one says whether this attachment believes it has a
   * socket, and it says so from the moment one is constructed, because what it
   * drives is a red line about reconnecting and a line that flickered on every
   * handshake would be worse. This one is the narrower question — may bytes be
   * sent right now — and only what writes on the operator's behalf needs it.
   */
  onOpen?: (open: boolean) => void
  /** How long to wait before attempt `n`. A seam for tests; backoff otherwise. */
  waitFor?: (attempt: number) => number
}

export interface KeptAttachment {
  propose(cols: number, rows: number): void
  /** Identity of this attempt's open socket, not the reconnect loop. */
  openSocket(): Attachment | undefined
  /** Tries again now, rather than when the backoff says. */
  retryNow(): void
  /**
   * Lets go of the socket, and of the loop that would open another, until
   * `resume`.
   *
   * For a screen nobody is looking at. A page the browser has hidden — the
   * machine locked, the window minimised, the tab in the background — still
   * receives every byte the harness writes, and cannot keep up with them: its
   * timers are throttled to a wake-up a minute, so xterm parses one chunk per
   * minute and the rest pile up. Unlocking then played the pile back as a
   * fast-forward of everything missed, several minutes in a few seconds. And
   * even the keeping-up would be work done for no one, on a battery.
   *
   * So the viewer leaves instead. That is how the node already treats a viewer
   * that falls behind — dropped, and recovered from a snapshot on the way back
   * — done on purpose and from this side, so no line about a lost connection
   * is written and no backoff runs.
   */
  pause(): void
  /**
   * Attaches again after `pause`. The first frame of the new attachment is a
   * snapshot, screen and scrollback, so what the operator sees is where the
   * session is now — not where it was when they left, and not the way there.
   *
   * Nothing between: a pause that was never taken makes this a no-op, and so
   * does one that ended in the harness exiting.
   */
  resume(): void
  close(): void
}

/**
 * How long to wait before the nth consecutive retry: half a second, then
 * doubling to fifteen.
 *
 * It never gives up, and the cap is what makes that reasonable. A node can be
 * asleep, rebooting, or on a train for an hour, and the operator's answer to
 * all three is the same — they want the terminal back when it is back, without
 * having gone and found the reattach button in the meantime.
 */
export function backoff(attempt: number): number {
  return Math.min(15_000, 500 * 2 ** (attempt - 1))
}

/**
 * Attaches, and keeps attaching.
 *
 * A dropped socket is not a lost session. The terminal lives on the node, the
 * hub hands out a fresh ticket for the asking, and the first frame of a new
 * attachment is a snapshot that begins by clearing the screen — so reconnecting
 * puts back exactly what was there, redrawn from the node's own copy.
 *
 * Which means a connection that drops and stays dropped is a choice, and it was
 * the wrong one: it left the operator reading a red line telling them to
 * reattach, with nothing on the screen to reattach with.
 *
 * Retrying stops for exactly one reason: the harness exited. That is not a
 * connection that broke, it is a process that ended, and reconnecting to it
 * would be a socket that opens onto nothing. Resuming is a different act and
 * lives elsewhere.
 */
export function keepAttached({
  onSnapshot,
  open,
  screen,
  onExit,
  onChange,
  onOpen,
  waitFor = backoff,
}: KeepAttachedOptions): KeptAttachment {
  let attachment: Attachment | undefined
  let ticketInput: { dispose(): void } | undefined
  let timer: ReturnType<typeof setTimeout> | undefined
  let closed = false
  let ended = false
  let paused = false
  /**
   * Only the current connection attempt owns input and a socket. A retry or
   * pause invalidates pending ticket responses and queued socket callbacks from
   * its predecessor, so they cannot attach twice or change the current attempt.
   */
  let generation = 0
  let attempt = 0
  let cols = screen.cols
  let rows = screen.rows
  /**
   * Whether anything has happened here yet that is worth putting on a screen.
   *
   * The very first attempt has nothing to report. `connect` says `live: false`
   * as it starts, which is right for every attempt after the first — a socket
   * was there and is not now, and the operator wants the line that says so —
   * but on the first it announced a connection that had never been made. What
   * the pane drew from it was "lost the connection to <node> · reconnecting…",
   * with a reattach button, under a terminal that was merely buying its ticket.
   *
   * It was not only a wrong sentence. That strip is a sibling of the terminal
   * inside a flexed column, so for as long as the ticket took it stood between
   * the well and the page and took its own height out of the terminal above it
   * — the browser suite measured 591 against the 632 the well had held, twice
   * in a week, under WebKit, which renders in software and is slow enough for
   * the ticket to still be in flight.
   */
  let began = false

  const say = (connection: Connection) => onChange?.(connection)

  const later = (reason: string) => {
    // Paused defends against a ticket that was being asked for when the pause
    // came and is refused while it lasts: that failure must not start a
    // backoff. One refused after a resume is `connect`'s to recognise.
    if (closed || ended || paused) return

    attempt += 1
    const delay = waitFor(attempt)
    say({ live: false, reason, attempt, waiting: delay })
    timer = setTimeout(() => void connect(reason), delay)
  }

  /**
   * `quietly` is for coming back from a pause: there was no outage to report,
   * and the line the strip would draw from `live: false` — that the connection
   * was lost and is being reconnected — would be the wrong sentence under a
   * terminal that is about to be redrawn.
   */
  async function connect(previous: string, quietly = false): Promise<void> {
    if (closed || ended || paused) return

    const asked = ++generation
    clearTimeout(timer)
    ticketInput?.dispose()
    attachment?.close()
    attachment = undefined
    const reconnect = began
    if (began && !quietly) say({ live: false, reason: previous, attempt, waiting: 0 })
    began = true

    // Selection exposes a focused terminal before its ticket arrives. Collect
    // those keys now, then let attach own input once its WebSocket exists.
    // Each attempt owns its queue: failed or superseded tickets never replay it.
    const pendingInput: string[] = []
    const typing = screen.onData((data) => pendingInput.push(data))
    ticketInput = typing

    let url: string
    try {
      url = await open(reconnect)
    } catch (error) {
      typing.dispose()
      // A superseded ticket must not schedule a retry over its current owner.
      if (asked !== generation) return

      // A ticket this hub would not issue is the same kind of outage as a
      // socket that would not open: the node is not reachable yet.
      later(error instanceof Error ? error.message : 'could not ask for a ticket')

      return
    }
    typing.dispose()
    // Only the current, active attempt may create a socket and flush its keys.
    if (closed || ended || paused || asked !== generation) return

    attachment = attach({
      onSnapshot,
      url,
      screen,
      pendingInput,
      onExit: (code) => {
        // A queued frame from a replaced socket cannot end its successor.
        if (asked !== generation) return
        ended = true
        // The viewer must know this is a process exit before losing its input socket.
        onExit?.(code)
        onOpen?.(false)
      },
      onClose: (reason) => {
        // A replaced socket cannot schedule retries or change current input.
        if (asked !== generation) return
        onOpen?.(false)
        later(reason)
      },
      onOpen: () => {
        // A replaced socket's queued open event cannot report its successor ready.
        if (closed || ended || asked !== generation) return

        onOpen?.(true)
      },
    })
    // The size this window settled on while it was away, which the session has
    // not been told about yet.
    attachment.propose(cols, rows)

    attempt = 0
    say({ live: true, reason: '', attempt: 0, waiting: 0 })
  }

  void connect('')

  return {
    openSocket: () => (attachment?.isOpen() ? attachment : undefined),
    propose(nextCols, nextRows) {
      cols = nextCols
      rows = nextRows
      attachment?.propose(nextCols, nextRows)
    },
    retryNow() {
      if (closed || ended || paused) return

      clearTimeout(timer)
      attempt = 0
      void connect('')
    },
    pause() {
      if (closed || ended || paused) return

      paused = true
      generation += 1
      clearTimeout(timer)
      ticketInput?.dispose()
      attachment?.close()
      attachment = undefined
      onOpen?.(false)
    },
    resume() {
      if (closed || ended || !paused) return

      paused = false
      attempt = 0
      void connect('', true)
    },
    close() {
      closed = true
      generation += 1
      clearTimeout(timer)
      ticketInput?.dispose()
      attachment?.close()
      // Detaching on purpose does not call `onClose` — the caller that closed a
      // socket does not need telling — but it does end the one thing this
      // answers: there is nothing open to write to any more.
      onOpen?.(false)
    },
  }
}

/**
 * A control frame the client does not understand is not a reason to tear down a
 * working terminal: the daemon may know a frame this build does not.
 */
function parse(text: string): { type: string } | undefined {
  try {
    const frame = JSON.parse(text) as { type?: unknown }

    return typeof frame.type === 'string' ? (frame as { type: string }) : undefined
  } catch {
    return undefined
  }
}
