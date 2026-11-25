import { Terminal } from '@xterm/headless'
import { afterEach, beforeEach, expect, it } from 'vitest'

import {
  type Clipboard,
  type ClipboardOffer,
  copyClipboardOffer,
  copying,
  routeOsc52,
} from './clipboard.ts'

/**
 * A real terminal for the half that is really about a terminal.
 *
 * The escape sequence is written into `@xterm/headless` — the same parser the
 * browser runs — so what is under test is that an OSC 52 from a harness is
 * routed to this code at all, and that what comes back out of the parser is
 * what the harness put in. Selection and keys are the browser's half of xterm
 * and headless has neither, so those are stood up here: a boolean and a string,
 * which is all this code ever asks a terminal for.
 */

let screen: Terminal
let copied: string[]
let offered: string[]
let refused: string[]
/** The clipboard's answer, so a test can make the browser refuse one. */
let answer: () => Promise<void>
let keys: (event: KeyboardEvent) => boolean
let selection: string
let handle: { dispose(): void }

function deferred(): {
  promise: Promise<void>
  resolve: () => void
  reject: (reason: Error) => void
} {
  let resolve!: () => void
  let reject!: (reason: Error) => void
  const promise = new Promise<void>((yes, no) => {
    resolve = yes
    reject = no
  })

  return { promise, resolve, reject }
}

const clipboard: Clipboard = async (text) => {
  copied.push(text)
  await answer()
}

/** A keydown as this code reads one, which is four fields and a call. */
function chord(
  code: string,
  modifiers: { ctrl?: boolean; shift?: boolean; alt?: boolean } = {},
): {
  event: KeyboardEvent
  prevented: () => boolean
} {
  let prevented = false

  const event = {
    type: 'keydown',
    code,
    ctrlKey: modifiers.ctrl ?? false,
    shiftKey: modifiers.shift ?? false,
    altKey: modifiers.alt ?? false,
    metaKey: false,
    preventDefault: () => {
      prevented = true
    },
  } as unknown as KeyboardEvent

  return { event, prevented: () => prevented }
}

/** Writes into the terminal and waits for the parser to have finished with it. */
async function arrives(data: string): Promise<void> {
  await new Promise<void>((resolve) => screen.write(data, resolve))
}

/** An OSC 52 as a harness sends one, carrying `text`. */
function osc52(text: string, selector = 'c'): string {
  return `\x1b]52;${selector};${Buffer.from(text, 'utf8').toString('base64')}\x07`
}

beforeEach(() => {
  screen = new Terminal({ cols: 80, rows: 24, allowProposedApi: true })
  copied = []
  offered = []
  refused = []
  answer = () => Promise.resolve()
  selection = ''

  handle = copying(
    {
      parser: screen.parser,
      hasSelection: () => selection !== '',
      getSelection: () => selection,
      attachCustomKeyEventHandler: (handler) => {
        keys = handler
      },
    },
    clipboard,
    (text) => offered.push(text),
    (reason) => refused.push(reason),
  )
})

afterEach(() => {
  handle.dispose()
  screen.dispose()
})

it('offers what a harness asks to copy without writing it', async () => {
  await arrives(osc52('the agent found this for you'))

  expect(offered).toEqual(['the agent found this for you'])
  expect(copied).toEqual([])
  expect(refused).toEqual([])
})

it('carries text no terminal could have carried as bytes', async () => {
  // base64 of UTF-8 is the whole reason OSC 52 has an encoding at all, and a
  // decoder that goes through latin-1 gets this wrong rather than failing.
  await arrives(osc52('résumé · 日本語 · ✳'))

  expect(offered).toEqual(['résumé · 日本語 · ✳'])
  expect(copied).toEqual([])
})

it('offers text for a harness that asks for the primary selection too', async () => {
  // X11's other buffer. This browser has one clipboard, and a harness that
  // reached for either meant the same thing by it.
  await arrives(osc52('from the other buffer', 'p'))

  expect(offered).toEqual(['from the other buffer'])
  expect(copied).toEqual([])
})

it('never tells a node what is on the clipboard', async () => {
  await arrives('\x1b]52;c;?\x07')

  // Recognised as a request and dropped there: not decoded, not copied, and —
  // the part that matters — not answered. What makes the refusal structural
  // rather than a branch is that `Copyable` has no way to write to the session
  // at all, which is why this seam is the whole terminal's parser and nothing
  // else.
  expect(refused).toEqual([])
  expect(offered).toEqual([])
  expect(copied).toEqual([])
})

it('says so when a node sends something it cannot decode', async () => {
  await arrives('\x1b]52;c;not base64 at all\x07')

  expect(copied).toEqual([])
  expect(offered).toEqual([])
  expect(refused).toEqual(['the node sent a clipboard sequence this could not decode'])
})

it('says so when the clipboard refuses a selection', async () => {
  const pending = deferred()
  answer = () => pending.promise
  selection = 'never gets there'

  keys(chord('KeyC', { ctrl: true, shift: true }).event)
  pending.reject(new Error('the document is not focused'))
  await expect(pending.promise).rejects.toThrow('the document is not focused')

  expect(refused).toEqual(['the document is not focused'])
  expect(offered).toEqual([])
})

it('copies the selection on ctrl-shift-c', async () => {
  selection = 'what the operator dragged over'

  const { event, prevented } = chord('KeyC', { ctrl: true, shift: true })
  expect(keys(event)).toBe(false)

  expect(copied).toEqual(['what the operator dragged over'])
  expect(prevented()).toBe(true)
})

it('claims the chord even when there is nothing selected', async () => {
  const { event } = chord('KeyC', { ctrl: true, shift: true })

  // False rather than true: a key bound to copying does one thing or nothing,
  // and never falls through to whatever the terminal would make of it.
  expect(keys(event)).toBe(false)

  expect(copied).toEqual([])
  expect(offered).toEqual([])
})

it('keeps its hands off both paste chords', async () => {
  // Pasting is the browser's and xterm's between them, and this must not get
  // in the way of either: ctrl-shift-v is left for the browser's paste to fire
  // on, and ctrl-v is left as a byte the TUI reads. Prevented would break the
  // first and returning false would be this code claiming a key it does not
  // implement.
  for (const modifiers of [{ ctrl: true, shift: true }, { ctrl: true }]) {
    const { event, prevented } = chord('KeyV', modifiers)

    expect(keys(event)).toBe(true)
    expect(prevented()).toBe(false)
  }
})

it('leaves ctrl-c to the session', async () => {
  selection = 'a selection that is still lying around'

  const { event, prevented } = chord('KeyC', { ctrl: true })

  expect(keys(event)).toBe(true)
  expect(prevented()).toBe(false)
  expect(copied).toEqual([])
})

it('leaves a chord xterm would have made a character of alone', async () => {
  selection = 'not this'

  // AltGr is ctrl+alt on Windows, and xterm's own mapping stands aside for it.
  // A layout with a character on AltGr+shift+c would lose it if this claimed
  // every ctrl+shift+c it saw.
  const { event, prevented } = chord('KeyC', { ctrl: true, shift: true, alt: true })

  expect(keys(event)).toBe(true)
  expect(prevented()).toBe(false)
  expect(copied).toEqual([])
})

it('stops answering once it is disposed', async () => {
  handle.dispose()

  await arrives(osc52('the pane is gone'))
  // Both halves let go, not just the escape sequence: the key handler is a
  // single slot with no remover, so disposing has to put a pass-through back.
  selection = 'still selected'
  keys(chord('KeyC', { ctrl: true, shift: true }).event)

  expect(copied).toEqual([])
  expect(offered).toEqual([])
})

it('writes desktop OSC text synchronously and reports a rejection', async () => {
  const pending = deferred()
  const writes: string[] = []
  const offers: ClipboardOffer[] = []
  const failures: string[] = []

  routeOsc52(
    'desktop text',
    true,
    (text) => {
      writes.push(text)
      return pending.promise
    },
    (offer) => offers.push(offer),
    (reason) => failures.push(reason),
  )

  expect(writes).toEqual(['desktop text'])
  expect(offers).toEqual([])

  pending.reject(new Error('the shell refused it'))
  await expect(pending.promise).rejects.toThrow('the shell refused it')
  expect(failures).toEqual(['the shell refused it'])
})

it('offers browser OSC text without writing it', () => {
  const writes: string[] = []
  const offers: ClipboardOffer[] = []

  routeOsc52(
    'browser text',
    false,
    async (text) => {
      writes.push(text)
    },
    (offer) => offers.push(offer),
    (reason) => refused.push(reason),
  )
  routeOsc52(
    'browser text',
    false,
    async (text) => {
      writes.push(text)
    },
    (offer) => offers.push(offer),
    (reason) => refused.push(reason),
  )

  expect(writes).toEqual([])
  expect(offers).toHaveLength(2)
  expect(offers[0]?.text).toBe('browser text')
  expect(offers[1]?.text).toBe('browser text')
  expect(offers[0]).not.toBe(offers[1])
})

it('does not invoke the writer for a stale explicit offer', () => {
  const stale: ClipboardOffer = { text: 'stale' }
  const current: ClipboardOffer = { text: 'current' }
  const writes: string[] = []

  copyClipboardOffer(
    stale,
    async (text) => {
      writes.push(text)
    },
    () => current,
    () => refused.push('copied'),
    (reason) => refused.push(reason),
  )

  expect(writes).toEqual([])
  expect(refused).toEqual([])
})

it('starts an explicit offer copy before returning and settles the current offer', async () => {
  const pending = deferred()
  const offer: ClipboardOffer = { text: 'copy me' }
  const current: ClipboardOffer | undefined = offer
  let returned = false
  const settled: string[] = []

  copyClipboardOffer(
    offer,
    (text) => {
      expect(returned).toBe(false)
      expect(text).toBe('copy me')
      return pending.promise
    },
    () => current,
    () => settled.push('copied'),
    (reason) => settled.push(reason),
  )
  returned = true

  pending.resolve()
  await pending.promise
  expect(settled).toEqual(['copied'])
})

it('reports a current explicit offer rejection', async () => {
  const pending = deferred()
  const offer: ClipboardOffer = { text: 'copy me' }
  const failures: string[] = []

  copyClipboardOffer(
    offer,
    () => pending.promise,
    () => offer,
    () => failures.push('copied'),
    (reason) => failures.push(reason),
  )
  pending.reject(new Error('the browser refused it'))

  await expect(pending.promise).rejects.toThrow('the browser refused it')
  expect(failures).toEqual(['the browser refused it'])
})

it.each(['resolve', 'reject'] as const)(
  'ignores a stale offer when its write %s completes',
  async (outcome) => {
    const pending = deferred()
    const first: ClipboardOffer = { text: 'identical text' }
    const second: ClipboardOffer = { text: 'identical text' }
    let current: ClipboardOffer | undefined = first
    const settled: string[] = []

    copyClipboardOffer(
      first,
      () => pending.promise,
      () => current,
      () => settled.push('copied'),
      (reason) => settled.push(reason),
    )
    current = second

    if (outcome === 'resolve') {
      pending.resolve()
      await pending.promise
    } else {
      pending.reject(new Error('stale refusal'))
      await expect(pending.promise).rejects.toThrow('stale refusal')
    }

    expect(current).toBe(second)
    expect(settled).toEqual([])
  },
)

it('ignores pending offer completions after teardown', async () => {
  const resolving = deferred()
  const rejecting = deferred()
  const first: ClipboardOffer = { text: 'first' }
  const second: ClipboardOffer = { text: 'second' }
  let current: ClipboardOffer | undefined = first
  const settled: string[] = []

  for (const [offer, pending] of [
    [first, resolving],
    [second, rejecting],
  ] as const) {
    current = offer
    copyClipboardOffer(
      offer,
      () => pending.promise,
      () => current,
      () => settled.push('copied'),
      (reason) => settled.push(reason),
    )
  }
  current = undefined

  resolving.resolve()
  rejecting.reject(new Error('too late'))
  await resolving.promise
  await expect(rejecting.promise).rejects.toThrow('too late')
  expect(settled).toEqual([])
})
