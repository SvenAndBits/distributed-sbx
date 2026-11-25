import { Terminal } from '@xterm/headless'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'

import { asksAnything, silence } from './answers.ts'

/**
 * A real emulator, because what is asserted here is what xterm does with a
 * sequence rather than what this module believes it does.
 *
 * `@xterm/headless` is the browser's core without a renderer, which pins every
 * question but the colours: those are answered out of the theme, and a terminal
 * that draws nothing has none. `asksAnything` and the registration below are
 * what hold that half.
 */

let screen: Terminal
let said: string[]

/** written waits for xterm to finish parsing, which it does asynchronously. */
async function written(data: string): Promise<void> {
  await new Promise<void>((resolve) => screen.write(data, resolve))
}

beforeEach(() => {
  screen = new Terminal({ allowProposedApi: true })
  said = []
  screen.onData((data) => said.push(data))
})

afterEach(() => {
  screen.dispose()
})

const QUERIES: [string, string][] = [
  ['DA1', '\x1b[c'],
  ['DA2', '\x1b[>c'],
  ['DSR', '\x1b[5n'],
  ['CPR', '\x1b[6n'],
  ['DECDSR', '\x1b[?6n'],
  ['DECRQM', '\x1b[?1049$p'],
]

describe('a terminal nobody silenced', () => {
  // The precondition the rest of this file rests on. Each of these is a second
  // answer to a question the node has already answered, and it is that second
  // answer the operator ends up deleting out of a prompt.
  for (const [name, query] of QUERIES) {
    it(`answers ${name} itself`, async () => {
      await written(query)

      expect(said).not.toEqual([])
    })
  }
})

describe('silence', () => {
  beforeEach(() => {
    silence(screen)
  })

  for (const [name, query] of QUERIES) {
    it(`says nothing to ${name}`, async () => {
      await written(query)

      expect(said).toEqual([])
    })
  }

  it('says nothing to DECRQSS either, which the node now answers', async () => {
    await written('\x1bP$qm\x1b\\')

    expect(said).toEqual([])
  })

  it('claims the palette query the node answers', () => {
    // Asserted on the registration rather than on a reply, because a colour is
    // answered out of a theme this headless terminal has not got.
    expect(registered(silence)).toContain(4)
  })

  it('lets a sequence that changes the screen through', async () => {
    // Nothing in the suppressed list touches screen state, and the way to see
    // that is a mode that both parses through the same handler chain and can be
    // read back afterwards.
    await written('\x1b[?2004h')

    expect(screen.modes.bracketedPasteMode).toBe(true)
  })

  it('leaves what a program prints on the screen', async () => {
    await written('hello')

    expect(screen.buffer.active.getLine(0)?.translateToString(true)).toBe('hello')
  })
})

describe('mixed colour sequences', () => {
  it.each([
    [4, '2;#00ff00;2;?', '2;#00ff00'],
    [10, '#ff0000;?', '#ff0000'],
    [11, '#00ff00;?', '#00ff00'],
    [12, '?', '#0000ff'],
  ])('suppresses all of OSC %s only when it asks', async (ident, mixed, set) => {
    const parsed: string[] = []
    // A real parser's downstream handler sees only pure sets. Headless xterm
    // has no theme, so observing the handler chain checks whole-sequence
    // suppression without claiming headless colour rendering.
    screen.parser.registerOscHandler(ident, (data) => {
      parsed.push(data)
      return true
    })
    const quiet = silence(screen)
    await written(`\x1b]${ident};${mixed}\x07`)
    expect(parsed).toEqual([])
    expect(said).toEqual([])
    await written(`\x1b]${ident};${set}\x07`)
    expect(parsed).toEqual([set])
    quiet.dispose()
    await written(`\x1b]${ident};${mixed}\x07`)
    expect(parsed).toEqual([set, mixed])
  })
})

/** The OSC idents `silence` claims, read off a parser that only records. */
function registered(silencer: typeof silence): number[] {
  const idents: number[] = []
  silencer({
    parser: {
      registerCsiHandler: () => ({ dispose() {} }),
      registerDcsHandler: () => ({ dispose() {} }),
      registerOscHandler: (ident: number) => {
        idents.push(ident)

        return { dispose() {} }
      },
    },
  })

  return idents
}

describe('asksAnything', () => {
  it.each([
    ['?', true],
    ['?;?', true],
    // A question with a set sharing the sequence: refused whole, so the node
    // answers and takes the set with it.
    ['#ff0000;?', true],
    ['1;?', true],
    ['#ff0000', false],
    ['rgb:0b0b/0b0b/0a0a', false],
    ['1;#ff0000', false],
    ['', false],
  ])('reads %s as %s', (data, asks) => {
    expect(asksAnything(data)).toBe(asks)
  })
})
