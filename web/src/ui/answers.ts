/**
 * Keeping a viewer from answering for the terminal.
 *
 * A program on the far end asks the terminal about itself — what are you (DA),
 * where is the cursor (CPR), is this mode set (DECRQM), what colour do you draw
 * on (OSC 10/11) — and waits for an answer. There is exactly one terminal here
 * and it is the node's: `daemon/pty` runs the emulator that owns the screen, and
 * it writes its answers straight back up the PTY.
 *
 * xterm answers those same questions, and everything xterm emits goes down the
 * socket as if it had been typed. So every question got two answers: the node's,
 * which the program reads, and this one, which arrives a round trip later —
 * after the program has stopped listening. The shell then echoes it, and the
 * operator has to delete `^[[57;1R` out of their password prompt.
 *
 * A second viewer would add a third answer. The fix is not to race the node but
 * to stay quiet: a window onto a terminal is not the terminal.
 *
 * The rule is what the node answers, this does not — and the node answers
 * everything xterm does, so there is nothing outside the rule. That was not
 * always true: DECRQSS, a palette entry by OSC 4 and a colour question of more
 * than one value used to be left here because the node had no answer for them,
 * and each moved out of this file as it grew one.
 */

/** What a terminal has to be able to do to be kept quiet. */
interface Questioned {
  parser: {
    registerCsiHandler(
      id: { prefix?: string; intermediates?: string; final: string },
      callback: (params: (number | number[])[]) => boolean,
    ): { dispose(): void }
    registerDcsHandler(
      id: { prefix?: string; intermediates?: string; final: string },
      callback: (data: string, params: (number | number[])[]) => boolean,
    ): { dispose(): void }
    registerOscHandler(ident: number, callback: (data: string) => boolean): { dispose(): void }
  }
}

/**
 * The sequences whose whole purpose is to be answered.
 *
 * Each is swallowed outright, because none of them changes the screen: a handler
 * that returns true is the last one xterm tries, so its own reply is never
 * written. Sequences that both set and ask — the colours below — are not in here.
 *
 * `CSI t` is xterm's remaining reply and is absent because it is never reached:
 * the window operations that report a size are gated on `windowOptions`, which
 * this pane leaves off. Turning one on brings a second answer back, and this is
 * the list it joins.
 */
const QUESTIONS = [
  { final: 'c' }, // DA1 — what terminal are you
  { prefix: '>', final: 'c' }, // DA2 — and what version
  { final: 'n' }, // DSR — are you well, where is the cursor
  { prefix: '?', final: 'n' }, // DECDSR — the DEC-private forms of the same
  { intermediates: '$', final: 'p' }, // DECRQM — is this ANSI mode set
  { prefix: '?', intermediates: '$', final: 'p' }, // DECRQM — is this DEC mode set
] as const

/**
 * DECRQSS — what is this setting now, which vim asks at startup. A DCS rather
 * than a CSI, and answered on the node like the rest.
 */
const REQUESTED_SETTING = { intermediates: '$', final: 'q' } as const

/**
 * The colour sequences, which ask and set through the same opcode.
 *
 * A payload with a question anywhere in it is refused. One that only sets goes
 * to xterm, because that half really is the viewer's business — the program is
 * telling this window what to paint with — and the node applies it to its own
 * screen from the same bytes.
 *
 * These are answered out of the theme, which only a rendering terminal has, and
 * that is what made them the visible half of this bug: the reply an operator
 * found in their prompt carried the hub's own background colour. The node now
 * answers from `protocol/terminal-palette.json`, which is where that theme comes
 * from, so what it says is what this window shows.
 */
const COLOURS = [
  4, // OSC 4 — a palette entry
  10, // OSC 10 — the foreground
  11, // OSC 11 — the background
  12, // OSC 12 — the cursor
] as const

/**
 * Whether an OSC 4/10/11/12 payload asks anything.
 *
 * The payload is values — `?` to ask, a colour to set — walked in order by both
 * terminals, and the node walks as far as xterm does. A sequence that only sets
 * is left to xterm, which is what paints. One with a question anywhere in it is
 * refused whole, so a set sharing that sequence reaches the node's screen and
 * not this one: the node reports the new colour, the window keeps drawing the
 * old. Nobody writes that sequence, and the alternative is the reply landing in
 * the operator's prompt.
 */
export function asksAnything(data: string): boolean {
  return data.split(';').includes('?')
}

/**
 * Silences the answers `terminal` would give on the node's behalf.
 *
 * Returns the handle that puts them back, which nothing but a disposed terminal
 * wants: this is registered for the life of the pane.
 */
export function silence(terminal: Questioned): { dispose(): void } {
  const registered: { dispose(): void }[] = []

  for (const id of QUESTIONS) registered.push(terminal.parser.registerCsiHandler(id, () => true))
  registered.push(terminal.parser.registerDcsHandler(REQUESTED_SETTING, () => true))
  for (const ident of COLOURS) {
    registered.push(terminal.parser.registerOscHandler(ident, asksAnything))
  }

  return {
    dispose(): void {
      for (const handler of registered) handler.dispose()
    },
  }
}
