import { Terminal } from '@xterm/headless'

import { type Attachment, attach } from '../src/ui/terminal.ts'
import { until } from './machine.ts'
import type { Vault } from './secrets.ts'

/**
 * Driving a real program on another computer from a terminal, the way the app
 * does it.
 *
 * The page's own emulator, the page's own client, the page's own ticketed
 * socket — so what a test types goes the whole way round: browser client, hub,
 * tunnel, node, PTY inside the microVM, and back.
 */

/**
 * How long a harness gets for anything it does: start, draw, settle, and answer
 * a question a model has to be asked. The last of those is the reason it is
 * two minutes rather than twenty seconds.
 */
export const HARNESS_TIMEOUT = 120_000

/**
 * How long a screen has to hold still to count as finished. Long enough to
 * outlast the pause between two frames of a harness's start-up animation,
 * short enough that a harness sitting at a prompt is not waited on for nothing.
 */
const STILL_FOR = 4_000

/** A terminal on something running somewhere else, as a test drives one. */
export interface Viewer {
  type: (keystrokes: string) => void
  shows: (text: string) => Promise<void>
  screen: () => string
  /** Closes this tab, as an operator does — the process is not told to stop. */
  close: () => void
}

/**
 * viewer attaches an emulator to a ticketed URL and returns the ways a test has
 * of talking to what is on the other end.
 *
 * A ticket per attach, because that is how the page does it: a browser cannot
 * put a header on an upgrade, so the socket carries its own single-use
 * credential instead. The caller fetches the URL — a session's or a terminal's —
 * and this does not care which.
 *
 * `vault` is the run's credentials, and this screen is scrubbed of all of them
 * before anybody sees it. Applied here rather than at each message because this
 * is the one place everything a guest draws passes through: every failure in
 * these suites quotes the grid, and a caller that remembered to guard one of
 * them and forgot the next is the leak this shape removes. The whole vault
 * rather than a list the caller assembles, for the same reason — the version of
 * this that took a list was given one value out of four.
 *
 * It cannot weaken an assertion. What these tests look for positively is a
 * placeholder, a word from a model, or a marker they invented — never a value
 * they are trying to prove absent. A test that searched this screen for a
 * redacted value would be one asserting the boundary had already failed, and it
 * would find `«redacted»` and fail, which is the right answer.
 */
export function viewer(url: string, keep: Attachment[], vault?: Vault): Viewer {
  const screen = new Terminal({ cols: 100, rows: 30, allowProposedApi: true })
  const attachment = attach({ url, screen })
  keep.push(attachment)

  const shown = () => {
    const buffer = screen.buffer.active
    const lines: string[] = []
    for (let row = 0; row < buffer.length; row++) {
      lines.push(buffer.getLine(row)?.translateToString(true) ?? '')
    }

    // The emulator wraps at the terminal's width, so a value long enough to
    // straddle two rows is not a substring of this text and would survive the
    // replacement. This is the second line of defence, not the first: the rule
    // remains that a value which must not be printed is never typed at a guest.
    const text = lines.join('\n')

    return vault === undefined ? text : vault.redact(text)
  }

  return {
    type: (keystrokes) => screen.input(keystrokes),
    // The screen is read when the wait fails, not when it starts: an empty
    // grid is what every one of these waits begins with, and reporting that
    // is how a screen full of output gets mistaken for no output at all.
    shows: async (text) => {
      try {
        await until(
          () => (shown().includes(text) ? true : undefined),
          HARNESS_TIMEOUT,
          `the terminal to show ${JSON.stringify(text)}`,
        )
      } catch (cause) {
        throw new Error(`${(cause as Error).message}; it showed:\n${shown()}`, { cause })
      }
    },
    screen: shown,
    close: () => attachment.close(),
  }
}

/**
 * Waits for a screen to stop changing, and gives back what it settled on.
 *
 * It takes a way of asking rather than a screen, because there are two: the
 * emulator these tests attach to themselves, and the pane in the browser.
 */
export async function still(
  read: () => string | Promise<string>,
  whatFor: string,
): Promise<string> {
  let last = ''
  let since = Date.now()

  return await until(
    async () => {
      const now = await read()
      if (now !== last) {
        last = now
        since = Date.now()
      }

      return now.trim() !== '' && Date.now() - since >= STILL_FOR ? now : undefined
    },
    HARNESS_TIMEOUT,
    whatFor,
  )
}

/**
 * Runs a command at a shell on a terminal, and gives back what it printed.
 *
 * A terminal is a screen rather than a pipe, so there is no exit status and no
 * clean end of output to wait for — only a grid that stops changing. The
 * command is therefore bracketed by two markers it echoes itself, and what
 * lands between them is the answer. Markers rather than "wait for the prompt",
 * because a prompt is whatever the image's shell was configured to draw and a
 * command whose own output ends in something prompt-shaped would end the read
 * early.
 *
 * The end marker is printed after a newline of its own, and that is not
 * decoration. A terminal has no notion of "the command's output ended": a
 * command whose last write has no trailing newline leaves the cursor mid-line,
 * and the marker lands glued to it — `(tried)` and `zz…-end` on one line,
 * which matches nothing looking for the marker alone. So the bracket makes its
 * own line instead of asking every caller to.
 * The blank line it costs is taken back off the result below.
 *
 * The screen is a fixed number of columns wide and the emulator wraps, so a
 * long line comes back in pieces. Callers assert on substrings that fit, or on
 * output they arranged to be short. The markers themselves are held out of that
 * hazard by being typed as a variable and printed expanded — see below.
 *
 * Nothing here quotes the screen into a message that is built before the
 * failure it describes. A template string interpolates when it is *constructed*,
 * so a wait's description would carry the grid as it looked at the start — an
 * empty one — and pay a read on every passing call. Both failures below read
 * the screen at the moment they fire instead. That also keeps this honest about
 * what reaches a job log: whatever a caller typed at this shell is on that
 * grid, so the rule for callers is that the guest is never handed a value that
 * must not be printed.
 */
export async function ran(view: Viewer, command: string, whatFor: string): Promise<string> {
  const marker = `zz${Math.random().toString(36).slice(2, 10)}`

  // The markers are typed as a shell variable and printed expanded, so the
  // echo of the command and the output of it never say the same thing. That is
  // not a flourish: what this waits for is a marker, and the echo used to carry
  // one verbatim, so the wait had to count occurrences and take the second —
  // which quietly assumed the echo contributes exactly one line with the whole
  // marker on it. A screen is a fixed width and the emulator wraps, so a
  // command long enough to wrap mid-marker contributes none, the count never
  // reaches two, and the read times out on a command that had already answered.
  // That is a failure that depends on the length of the caller's command, which
  // is the worst kind to leave in a helper. Expanded markers cannot appear in
  // an echo at all, so the wait is now the same question the read below asks: is
  // there a line that *is* the end marker.
  //
  // The guest's login shell is whatever the image made default — fish since
  // 2.1.0 — and the callers write POSIX shell, so the whole line runs under
  // its own bash: nothing a command does — cd, export, set -e — reaches the
  // next call. Single quotes are the one quoting fish, zsh and bash agree
  // on, and `'\''` closes, escapes and reopens one identically in all three.
  const script = `m=${marker}; printf '%s\\n' "$m-begin"; ${command}; printf '\\n%s\\n' "$m-end"`
  view.type(`bash -c '${script.replaceAll("'", "'\\''")}'\r`)

  try {
    await until(
      () =>
        view
          .screen()
          .split('\n')
          .some((line) => line.trim() === `${marker}-end`)
          ? true
          : undefined,
      HARNESS_TIMEOUT,
      whatFor,
    )
  } catch (cause) {
    throw new Error(`${(cause as Error).message}; it showed:\n${view.screen()}`, { cause })
  }

  const lines = view.screen().split('\n')
  const last = (what: string): number => {
    for (let row = lines.length - 1; row >= 0; row--) {
      if (lines[row]?.trim() === what) return row
    }

    return -1
  }

  const begin = last(`${marker}-begin`)
  const end = last(`${marker}-end`)
  if (begin === -1 || end === -1 || end < begin) {
    throw new Error(`could not read what ${whatFor} printed; it showed:\n${view.screen()}`)
  }

  // Without the blank line the bracket above put there, so what comes back is
  // what the command printed and nothing this helper added to read it.
  const printed = lines.slice(begin + 1, end)
  if (printed.at(-1)?.trim() === '') printed.pop()

  return printed.join('\n')
}
