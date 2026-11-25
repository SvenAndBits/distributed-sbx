/**
 * Getting out of a terminal and onto the address a harness just printed.
 *
 * An agent's output is full of URLs it expects to be followed — the pull
 * request it opened, the preview it deployed, the docs page it is quoting — and
 * until now the only way to reach one was to select it, copy it, and paste it
 * into another window. What is missing is not detection, which xterm's
 * `addon-web-links` does, nor OSC 8, which xterm parses already: it is the
 * decision about what may be opened and by what.
 *
 * That decision is here rather than in the pane for the same reason
 * `clipboard.ts` is not in the pane: what a click is allowed to do is the part
 * worth testing, and it is testable without a document only as long as it does
 * not need one.
 *
 * A link on this screen was written by a program on somebody else's machine. It
 * is not a link the operator wrote, and it is not a link this app can vouch
 * for, so two things stand between it and the system: a modifier, so that no
 * ordinary click in a terminal ever navigates anywhere, and a scheme, so that
 * what is handed out is an address a browser would have followed anyway.
 */

/**
 * Where a link goes.
 *
 * A function rather than `window.open` directly, because there are two of them
 * — a browser tab and the desktop shell's system browser — and because a test
 * needs to read what was opened, which Node has no window to answer.
 */
export type OpenExternally = (href: string) => Promise<void>

/** Open a link and answer with the refusal the interface should show, if any. */
export async function openAndExplain(
  href: string,
  open: OpenExternally,
): Promise<string | undefined> {
  try {
    await open(href)
    return undefined
  } catch (error: unknown) {
    return error instanceof Error ? error.message : 'the link was refused'
  }
}

/**
 * The href to open for `uri`, or undefined when there is not one.
 *
 * http and https and nothing else. The rest of the schemes a URL can carry are
 * not addresses a browser would have followed: `file:` reads the operator's own
 * disk, `javascript:` runs in whatever the shell hands it to, and the various
 * `vscode:`-shaped ones are a program on this machine being started by a
 * program on another one.
 *
 * Both producers already say the same thing, and this is not written as if they
 * did not. `addon-web-links` matches on `/(https?|HTTPS?):[/]{2}…/`, so nothing
 * else is ever found in plain output, and xterm's OSC 8 provider parses the URI
 * and drops everything outside http and https unless `allowNonHttpProtocols`
 * says otherwise — which `terminal-pane.tsx` sets to `false` in as many words
 * rather than leaving to a default.
 *
 * This is the check at the other end: at `window.open`, and at the shell's
 * `openUrl`, which is the operating system. Those are the two sinks this file
 * owns, and what reaches them is decided here rather than by the matcher a
 * caller happened to construct an addon with. It is one `URL` parse, and it is
 * the parse the caller needs anyway — a matched string is not yet an address.
 */
export function openable(uri: string): string | undefined {
  let parsed: URL
  try {
    parsed = new URL(uri)
  } catch {
    return undefined
  }

  return parsed.protocol === 'http:' || parsed.protocol === 'https:' ? parsed.href : undefined
}

/**
 * What a click on a link in a terminal does.
 *
 * Nothing, unless ctrl, cmd or alt was held. A terminal is a surface the operator is
 * mostly typing and selecting in, and a bare click that opens a browser tab is
 * a tab opened by a mis-drag over a line of log output. It is the gesture VS
 * Code and iTerm use, and it is the one that can be wrong without costing
 * anything: a click that does nothing in a terminal is what every click in a
 * terminal already does.
 *
 * Ctrl and cmd, rather than the platform's own: ctrl is what a Linux and
 * Windows operator reaches for, cmd is what a Mac one does, and this app is
 * used from all three against the same nodes. Alt-click opens internally on
 * every platform; ctrl/cmd-click opens externally. The topic-page opener owns
 * that routing decision and gives ctrl/cmd precedence over alt.
 *
 * On a Mac, ctrl-click is also the secondary click, so a Mac operator who uses
 * it gets the context menu as well as the tab. Cmd is the gesture there and the
 * one every Mac terminal uses; ctrl is accepted anyway rather than asking this
 * file which machine it is on, because the cost of accepting it is a menu the
 * operator dismisses and the cost of refusing it is a link that does nothing
 * for somebody who reached for the modifier their other machine uses.
 *
 * `report` is told why an opening did not happen, so whoever draws the terminal
 * can say so on it. There is no other way to find out — a link that refuses to
 * open and a browser that opened one behind the window look identical from in
 * front of the screen.
 */
export function follow(
  uri: string,
  event: { ctrlKey: boolean; metaKey: boolean; altKey?: boolean },
  open: OpenExternally,
  report: (reason: string) => void,
): void {
  if (!event.ctrlKey && !event.metaKey && !event.altKey) return

  const href = openable(uri)
  if (href === undefined) {
    report('only http and https links open from a terminal')

    return
  }

  void openAndExplain(href, open).then((reason) => {
    if (reason !== undefined) report(reason)
  })
}
