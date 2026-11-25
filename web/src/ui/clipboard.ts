import { inDesktopShell, writeThroughShell } from '../api/desktop.ts'

/**
 * Getting what is on the node's screen onto the operator's clipboard.
 *
 * The other direction was never a problem: a paste is keystrokes, and
 * keystrokes already go down the socket into the PTY. Coming back is two acts
 * that share nothing but a destination — the operator selecting text with the
 * mouse, and the harness deciding on its own that something belongs on the
 * clipboard — so both are here, but only the operator's selection ends at the
 * immediate `put`. An OSC 52 is decoded and handed to the caller to decide
 * whether this environment can write it now or has to offer an explicit copy.
 *
 * Kept away from React and away from the browser's own clipboard for the same
 * reason `terminal.ts` is: what happens to a selection and to an escape
 * sequence is the part worth testing, and it is testable against a real
 * terminal only as long as it does not need a document to run.
 */

/**
 * Where copied text goes.
 *
 * A function rather than the browser's clipboard directly, because a test needs
 * to read what was copied and Node has nothing to read it from.
 */
export type Clipboard = (text: string) => Promise<void>

/** One browser OSC 52 offer. Object identity distinguishes repeated text. */
export interface ClipboardOffer {
  readonly text: string
}

function failureReason(error: unknown): string {
  return error instanceof Error ? error.message : 'Could not copy to the clipboard'
}

/** Routes decoded OSC 52 text without weakening the browser's activation boundary. */
export function routeOsc52(
  text: string,
  desktop: boolean,
  put: Clipboard,
  offer: (offered: ClipboardOffer) => void,
  report: (reason: string) => void,
): void {
  if (!desktop) {
    offer({ text })
    return
  }

  put(text).catch((error: unknown) => report(failureReason(error)))
}

/** Writes a current user-activated offer and settles it only while it remains current. */
export function copyClipboardOffer(
  offered: ClipboardOffer,
  put: Clipboard,
  current: () => ClipboardOffer | undefined,
  copied: () => void,
  refused: (reason: string) => void,
): void {
  if (current() !== offered) return

  put(offered.text).then(
    () => {
      if (current() === offered) copied()
    },
    (error: unknown) => {
      if (current() === offered) refused(failureReason(error))
    },
  )
}

/** What a terminal has to be able to do to have things copied out of it. */
interface Copyable {
  parser: {
    registerOscHandler(ident: number, callback: (data: string) => boolean): { dispose(): void }
  }
  hasSelection(): boolean
  getSelection(): string
  attachCustomKeyEventHandler(handler: (event: KeyboardEvent) => boolean): void
}

/**
 * The system clipboard, which exists only in a secure context.
 *
 * `navigator.clipboard` is undefined on a plain-HTTP origin that is not
 * localhost, and a hub reached at `http://10.0.0.4:8080` is exactly that. This
 * says so rather than doing nothing, because a copy that silently fails is a
 * copy the operator tries three more times before pasting the wrong thing.
 */
export const system: Clipboard = async (text) => {
  if (!navigator.clipboard) {
    throw new Error('Clipboard API unavailable: use HTTPS or localhost')
  }

  await navigator.clipboard.writeText(text)
}

/**
 * The clipboard this build can actually reach.
 *
 * In the desktop shell the write is handed through the preload bridge, whose
 * capability is write-only for the reason the OSC 52 read below is refused.
 * Everywhere else it is `system`, refusal and all. One chooser, because every
 * copy in the app faces the same two destinations.
 */
export function chooseClipboard(): Clipboard {
  return inDesktopShell() ? writeThroughShell : system
}

/**
 * Makes a terminal copy out of.
 *
 * `report` is told why a copy did not happen, so that whoever is drawing the
 * terminal can say so on it. There is no other way for the operator to find
 * out: nothing about pressing a key and getting nothing distinguishes a
 * clipboard the browser refused from a selection that was empty.
 */
export function copying(
  terminal: Copyable,
  put: Clipboard,
  onOsc52: (text: string) => void,
  report: (reason: string) => void,
): { dispose(): void } {
  const copySelection = (text: string): void => {
    if (text === '') return

    put(text).catch((error: unknown) => report(failureReason(error)))
  }

  // A harness putting something on the clipboard itself, which is what OSC 52
  // is for and the only mechanism a program on the far end of a PTY has. The
  // node broadcasts the bytes it read from the PTY without touching them, so
  // the sequence arrives here exactly as the harness wrote it; xterm parses it
  // and, with nothing registered for 52, used to drop it on the floor.
  const osc = terminal.parser.registerOscHandler(52, (data) => {
    // `Pc ; Pd` — which buffer, then the payload. Anything else is not an
    // OSC 52 and is nobody's to act on.
    const separator = data.indexOf(';')
    if (separator < 0) return true

    const payload = data.slice(separator + 1)

    // A read request: the harness asking what is on the operator's clipboard.
    // It is answered by not answering. The far end of this socket is a machine
    // running agents, the clipboard is the operator's own, and a protocol that
    // hands one to the other on request is an exfiltration channel that looks
    // like a terminal feature.
    if (payload === '?') return true

    const text = decode(payload)
    if (text === undefined) {
      report('the node sent a clipboard sequence this could not decode')

      return true
    }

    onOsc52(text)

    return true
  })

  // The operator's own selection.
  //
  // xterm copies it on the browser's `copy` event, which is how Cmd+C works on
  // a Mac and the whole of why nothing is needed there. Ctrl+C never gets that
  // far: `evaluateKeyboardEvent` maps ctrl with a letter to a control character,
  // and `_keyDown` calls `preventDefault` precisely because that produced a key
  // — so `copy` never fires. Ctrl+C stays as it is regardless: it is how the
  // agent is interrupted.
  //
  // Ctrl-shift-c arrives here because that mapping is guarded by `ctrlKey &&
  // !shiftKey && !altKey && !metaKey`, so xterm makes nothing of the chord and
  // nothing cancels it. What a browser also does not do is copy on it — `copy`
  // is raised for Ctrl+C — so the copying is done here. The chord is claimed
  // whether or not there was a selection: a key bound to copying does one thing
  // or nothing, and never falls through to whatever the terminal would
  // otherwise make of it.
  //
  // The guard below matches xterm's, alt and meta included, so that this claims
  // exactly the chord xterm leaves alone. AltGr is ctrl+alt on Windows, and a
  // layout with a character on AltGr+Shift+C would otherwise lose it here.
  //
  // Pasting needs nothing, which is worth writing down because its absence
  // reads as an omission. Ctrl-shift-v is unclaimed for the same reason, the
  // browser's own paste fires on it, and xterm hands what the `paste` event
  // carries to the session. Ctrl-v alone stays a byte the TUI reads, as it is
  // on every other terminal.
  const keys = (event: KeyboardEvent): boolean => {
    if (event.type !== 'keydown') return true
    if (!event.ctrlKey || !event.shiftKey || event.altKey || event.metaKey) return true
    if (event.code !== 'KeyC') return true

    event.preventDefault()
    if (terminal.hasSelection()) copySelection(terminal.getSelection())

    return false
  }
  terminal.attachCustomKeyEventHandler(keys)

  return {
    // Both halves, because they are attached differently and only one of them
    // knows how to detach: `attachCustomKeyEventHandler` is a single slot with
    // no remover, so the way to give it up is to put a handler back that does
    // nothing. Disposing a pane also disposes its terminal, which would take
    // both with it — but a `dispose` that leaves half of itself attached is a
    // trap for the first caller who reuses a terminal.
    dispose: () => {
      osc.dispose()
      terminal.attachCustomKeyEventHandler(() => true)
    },
  }
}

/**
 * The payload of an OSC 52, which is base64 of UTF-8.
 *
 * Undefined when it is neither. This is input from another machine, so it is
 * not assumed to be well formed — but it is not swallowed either: the caller
 * says so on the screen, because a harness whose copies quietly do nothing is
 * worse than one that says it tried.
 */
function decode(base64: string): string | undefined {
  try {
    const binary = atob(base64)
    const bytes = Uint8Array.from(binary, (character) => character.charCodeAt(0))

    return new TextDecoder('utf-8', { fatal: true }).decode(bytes)
  } catch {
    return undefined
  }
}
