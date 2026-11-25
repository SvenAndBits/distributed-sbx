import '@xterm/xterm/css/xterm.css'
import type { Terminal } from '@xterm/xterm'
import { type RefObject, useEffect, useRef, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import { inDesktopShell } from '../api/desktop.ts'
import { TERMINAL_FONT, terminalFaces } from '../fonts/families.ts'
import { silence } from '../ui/answers.ts'
import {
  type ClipboardOffer,
  chooseClipboard,
  copyClipboardOffer,
  copying,
  routeOsc52,
} from '../ui/clipboard.ts'
import { redraw, redrawNeeded } from '../ui/faces.ts'
import { type LinkFeedback, linkFeedback } from '../ui/link-feedback.ts'
import { Notice } from '../ui/notice.tsx'
import { BACKDROP, TERMINAL_THEME } from '../ui/palette.ts'
import { loopbackTarget } from '../ui/relay.ts'
import {
  type Connection,
  HIDDEN_GRACE_MS,
  type KeptAttachment,
  keepAttached,
  SCROLLBACK_ROWS,
} from '../ui/terminal.ts'
import { useTheme } from '../ui/theme.ts'
import { useTopicPageOpener } from '../ui/topic-pages.tsx'
import { type ImagePasteTarget, terminalImagePastes } from './terminal-image-paste.ts'

/**
 * An xterm.js terminal bound to one of a topic's shell terminals.
 *
 * xterm is loaded inside the effect rather than imported at the top: it is a
 * large dependency that only this screen needs, and a hub opened on the nodes
 * page should not pay for a terminal it is not showing. The `Terminal` above is
 * a type and nothing else, so it costs the bundle nothing.
 */

const TERMINAL_FALLBACK = 'monospace'
/** The size the terminal is set in, asked for and drawn at. */
const TERMINAL_SIZE = 13
const { regular: REGULAR, all: FACES } = terminalFaces(TERMINAL_SIZE)

type WebglAddon = import('@xterm/addon-webgl').WebglAddon
type WebglAddonConstructor = new () => WebglAddon

function promoteAfterFontLoad(
  request: Promise<unknown>,
  promotion: { current?: () => void },
): void {
  void request.then(() => promotion.current?.())
}

function attachWebgl(
  screen: Terminal,
  Addon: WebglAddonConstructor,
  onLoss: (renderer: WebglAddon) => void,
): WebglAddon | null {
  let renderer: WebglAddon | undefined
  try {
    renderer = new Addon()
    const active = renderer
    active.onContextLoss(() => {
      // Dispose before the handler: disposing reinstates xterm's DOM renderer,
      // so a replacement attached first would be overwritten by it.
      active.dispose()
      onLoss(active)
    })
    screen.loadAddon(active)
    return active
  } catch {
    // A browser can expose WebGL2 but still refuse the real context or its
    // resources. Disposing a partly activated addon restores xterm's renderer.
    renderer?.dispose()
    return null
  }
}

/** Where a terminal's WebGL renderer lives, and how to wait for the next one. */
interface RendererSlots {
  renderer: { current: WebglAddon | null }
  terminal: { current: Terminal | null }
  host: { current: HTMLDivElement | null }
  waiting: { current: (() => void) | null }
}

/**
 * Attaches a WebGL renderer to `screen` and says what to do when it is lost.
 *
 * The addon waits three seconds for a lost context to restore and only then
 * reports the loss, so the dead canvas is on screen for that long. The loss
 * arrives with the addon already disposed — `attachWebgl` does that first — so
 * the DOM renderer is what the operator is looking at when this runs. Losing it
 * without a restore is not rare — the GPU process restarts after a driver reset
 * — so the first loss gets one immediate attempt. An addon made by that attempt
 * is marked: if it is lost too, the pane stops rebuilding at once and tries
 * once per gesture instead, on a press in the pane or a key in the terminal,
 * until one holds.
 */
function attachWebglWithRecovery(
  screen: Terminal,
  Addon: WebglAddonConstructor,
  slots: RendererSlots,
): WebglAddon | null {
  const loss = (lost: WebglAddon, tried: boolean): void => {
    // A theme change or `stop` may already have replaced or dropped the
    // renderer, and then this loss is about an addon nobody is showing.
    if (slots.renderer.current !== lost || slots.terminal.current !== screen) return
    slots.renderer.current = null
    console.warn('the terminal lost its WebGL renderer; drawing with the DOM renderer')
    if (!tried) {
      const immediate = attachWebgl(screen, Addon, (next) => loss(next, true))
      if (immediate !== null) {
        slots.renderer.current = immediate
        return
      }
    }
    const host = slots.host.current
    const attempt = () => {
      const made = attachWebgl(screen, Addon, (next) => loss(next, true))
      // The browser still refuses a context; the next gesture tries again.
      if (made === null) return
      slots.renderer.current = made
      slots.waiting.current?.()
    }
    const onKey = screen.onKey(attempt)
    const onPointer = () => attempt()
    host?.addEventListener('pointerdown', onPointer)
    slots.waiting.current = () => {
      onKey.dispose()
      host?.removeEventListener('pointerdown', onPointer)
      slots.waiting.current = null
    }
  }
  return attachWebgl(screen, Addon, (lost) => loss(lost, false))
}

/**
 * A way to put text into a terminal that is open, and the one fact about that
 * terminal anybody writing into it has to know.
 *
 * `brackets` is whether the program on the far end has turned bracketed paste
 * on — `CSI ? 2004 h`, which xterm tracks for itself. When it has, xterm wraps
 * what is pasted and the program reads it as one lump of text however many
 * lines it is. When it has not, xterm sends the bytes as they are, and a
 * newline in them is the enter key: a shell would run the first line. Nothing
 * here changes that — wrapping unconditionally would put a literal `[200~` into
 * every harness that never asked — but whoever is about to paste several lines
 * can say so first.
 */
export interface Typing {
  paste(text: string): void
  /**
   * A key the operator could not press: the Keys menu's chords, sent exactly
   * as a keyboard would have.
   */
  type(bytes: string): void
  /**
   * Hands the keyboard to the terminal. The menu that typed a chord calls this
   * as it closes, so the next keystroke goes where the chord went — and calls
   * it then rather than on the pick, because a menu closing puts the keyboard
   * back where it found it unless told otherwise at that moment.
   */
  focus(): void
  brackets: boolean
}

export function TerminalPane({
  api,
  topicId,
  open,
  node,
  terminal: shell,
  onPaste,
  onReady,
  imageTarget,
  focusFrom,
}: {
  api: HubClient
  /** One-shot selecting control; mounting consumes it, restoration supplies null. */
  focusFrom: RefObject<Element | null>
  topicId: string | undefined
  /**
   * Asks for a URL to attach to. A function rather than a string because the
   * URL carries a ticket that is good once and for thirty seconds, so it has to
   * be minted when the socket is about to be opened rather than when the pane
   * was rendered.
   */
  open: (reconnect: boolean) => Promise<string>
  node: string
  /**
   * The topic terminal on screen, written onto the element. A listed terminal
   * has a PTY behind it: the node forgets a shell the moment its process ends.
   */
  terminal: string
  /**
   * Hands up a way to put text into this terminal, and takes it away again when
   * there is nothing on the other end of it.
   *
   * This is how text is sent to a terminal: `paste` is xterm's own, which
   * fires exactly what typing fires, so the bytes go out over the socket this
   * pane already holds. xterm decides whether to wrap them in
   * `ESC[200~`/`ESC[201~` by whether the program on the far end asked for
   * bracketed paste, which is not a thing to reimplement — wrapping
   * unconditionally puts a literal `[200~` into any program that never asked.
   *
   * Only while a socket is really open — the handshake finished, not merely a
   * `WebSocket` constructed. A terminal whose connection has dropped is still on
   * the screen, because it is the last thing the operator was reading, but
   * nothing put into it goes anywhere: it is held against a socket that may
   * never open, and thrown away with it if it does not. A paste that vanished
   * with no trace would be worse than a button that says it cannot, because
   * xterm draws nothing locally — what appears on the screen is the far end
   * echoing.
   */
  onPaste?: (typing: Typing | undefined) => void
  onReady?: (ready: boolean) => void
  imageTarget?: ImagePasteTarget
}) {
  const host = useRef<HTMLDivElement>(null)
  const imageShell = useRef(imageTarget)
  imageShell.current = imageTarget
  const [imageFailure, setImageFailure] = useState<string>()
  const [linkStatus, setLinkStatus] = useState<LinkFeedback>()
  const linkFeedbackController = useRef<ReturnType<typeof linkFeedback>>(null)
  const openPage = useTopicPageOpener(api)
  const relayContext = useRef({ openPage, topicId })
  relayContext.current = { openPage, topicId }
  // The terminal itself, so that a theme changed while it is on screen can be
  // handed to it. Held apart from the attachment because it outlives one.
  const terminal = useRef<Terminal>(null)
  const renderer = useRef<WebglAddon>(null)
  const rendererType = useRef<WebglAddonConstructor>(null)
  // Set while a lost renderer waits for a gesture to try again; calling it
  // removes the listeners and clears itself.
  const waiting = useRef<() => void>(null)
  const theme = useTheme()
  // Read rather than depended on, for the same reason as `live` below: a
  // terminal is built once and handed the new colour when the theme changes,
  // never rebuilt for it. Rebuilding would throw away the screen.
  const now = useRef(theme)
  now.current = theme
  const writeClipboard = useRef(chooseClipboard()).current
  const [note, setNote] = useState<string>()
  const [offeredCopy, setOfferedCopy] = useState<ClipboardOffer>()
  const currentOffer = useRef<ClipboardOffer>(undefined)
  const [copyFailure, setCopyFailure] = useState<string>()
  const [clipboardStatus, setClipboardStatus] = useState('')
  // How the socket underneath is doing. Undefined until the first attempt has
  // said something, which is the moment before anything is on screen anyway.
  const [connection, setConnection] = useState<Connection>()
  const held = useRef<KeptAttachment>(null)
  const [snapshotFresh, setSnapshotFresh] = useState(false)
  // Retain this mount's intent across effect replay, not across later panes.
  const focusOrigin = useRef(focusFrom.current)
  // Read rather than depended on: this pane is built once
  // per attachment, and a callback that changed identity would rebuild the
  // terminal — throwing away the screen — every time the hub above it polled.
  const report = useRef(onPaste)
  report.current = onPaste
  const readiness = useRef((ready: boolean) => onReady?.(ready))
  readiness.current = (ready) => onReady?.(ready)
  useEffect(() => {
    readiness.current?.(false)
    let readyFrame: number | undefined
    let stop = () => {}
    let cancelled = false
    let exited = false
    let snapshotRendered = false
    const fontPromotion: { current?: () => void } = {}
    setNote(undefined)
    setConnection(undefined)
    currentOffer.current = undefined
    setOfferedCopy(undefined)
    setCopyFailure(undefined)
    setClipboardStatus('')
    setLinkStatus(undefined)
    const links = linkFeedback(setLinkStatus)
    linkFeedbackController.current = links

    const focusedBySelection = focusOrigin.current
    focusFrom.current = null

    void (async () => {
      // Ask for the embedded faces while xterm loads, but do not make the
      // terminal depend on FontFaceSet settling: WebKit can leave a failed
      // request pending. Open in the fallback unless all four are already here,
      // then promote and redraw below as they arrive. A fallback terminal is
      // degraded; no terminal is broken.
      const fontLoaded = FACES.every((face) => document.fonts.check(face))
      const fontRequest = fontLoaded
        ? undefined
        : Promise.all(FACES.map((face) => document.fonts.load(face))).catch(() => undefined)
      const [{ Terminal }, { FitAddon }, { WebglAddon }, { WebLinksAddon }] = await Promise.all([
        import('@xterm/xterm'),
        import('@xterm/addon-fit'),
        import('@xterm/addon-webgl'),
        import('@xterm/addon-web-links'),
      ])
      if (cancelled || !host.current) return

      const screen = new Terminal({
        fontSize: TERMINAL_SIZE,
        fontFamily: fontLoaded ? TERMINAL_FONT : TERMINAL_FALLBACK,
        scrollback: SCROLLBACK_ROWS,
        theme: { ...TERMINAL_THEME, background: BACKDROP[now.current] },
      })
      terminal.current = screen
      const fit = new FitAddon()
      screen.loadAddon(fit)
      screen.open(host.current)
      // The node's emulator answers what the program asks the terminal, and its
      // answer is the one the program reads. This one would answer again, a
      // round trip late, into whatever is reading the PTY by then.
      const quiet = silence(screen)
      // WebKit's DOM renderer lays out and paints the terminal rows on every
      // busy harness redraw. Keep those cells on the GPU instead. A WebGL
      // context can be lost after suspend or under memory pressure; disposing
      // this addon then restores xterm's built-in renderer.
      rendererType.current = WebglAddon
      renderer.current = attachWebglWithRecovery(screen, WebglAddon, {
        renderer,
        terminal,
        host,
        waiting,
      })
      fit.fit()
      // Clicking a terminal means typing into it — but only take the keyboard
      // if it is still where that click left it. An operator who has focused
      // something else while xterm loaded is mid-gesture there.
      //
      // Renderer loading is asynchronous: a menu or dialog may have opened since
      // the terminal was selected. Taking focus would close a menu on blur or send
      // typing to the terminal instead of the dialog. Check the current popup
      // state rather than relying on the element sampled at mount.
      // `alertdialog` beside `dialog`, because the confirmations carry that
      // role and not this one — and a question about deleting a folder is
      // precisely the dialog a late grab must not type through.
      const engaged =
        document.querySelector('[role="menu"], [role="dialog"], [role="alertdialog"]') !== null
      if (
        !engaged &&
        (document.activeElement === focusedBySelection || document.activeElement === document.body)
      ) {
        screen.focus()
      }

      // Copying out of the terminal: ctrl-shift-c immediately writes what the
      // operator selected. OSC 52 is immediate only in the desktop shell,
      // whose adapter is not subject to browser user-activation rules; a
      // browser retains the decoded text for the explicit offer below instead.
      // Selection, malformed OSC and desktop OSC failures are written onto the
      // terminal, where the operator was looking when they happened.
      //
      // In the desktop shell the write is handed through the preload bridge,
      // the way requests are. OSC 52 stays write-only; image reads belong only
      // to the operator's paste handler, never to a request from the harness.
      const reportCopyFailure = (reason: string) =>
        screen.write(`\r\n\x1b[31m!! nothing was copied · ${reason}\x1b[0m\r\n`)
      const clipboard = copying(
        screen,
        writeClipboard,
        (text) =>
          routeOsc52(
            text,
            inDesktopShell(),
            writeClipboard,
            (offered) => {
              currentOffer.current = offered
              setOfferedCopy(offered)
              setCopyFailure(undefined)
              setClipboardStatus('the harness offered text for the clipboard')
            },
            reportCopyFailure,
          ),
        reportCopyFailure,
      )

      // Following a link out of the terminal, which is the other direction the
      // screen's text wants to travel and the one that had nothing under it:
      // until now a URL a harness printed could be selected and copied, and
      // that was all.
      //
      // Two kinds of link, one door. `WebLinksAddon` finds the URLs a program
      // simply printed, which is most of them; `linkHandler` is what xterm
      // calls for an OSC 8 hyperlink, where the harness said which text is a
      // link and where it points. Both end at `follow`, which is where the
      // modifier is decided and where what reaches the browser or the system
      // is decided again — `allowNonHttpProtocols` is written out rather than
      // left to its default, so that what xterm refuses before this is ever
      // asked is a decision on the page rather than a library's opinion.
      //
      // Refusals are React text, never escape sequences from an untrusted peer.
      let hoveredLink = false
      let linkPressed = false
      const linkHover = {
        hover: () => {
          hoveredLink = true
        },
        leave: () => {
          hoveredLink = false
        },
      }
      const followLink = (event: MouseEvent, uri: string) => {
        // Only activate primary clicks whose press Hub claimed before PTY reporting.
        if (event.button !== 0 || !linkPressed) return
        links.follow(
          uri,
          event,
          async (href) => {
            const context = relayContext.current
            // The caller must identify the topic; never fall back to this machine's localhost.
            if (!context.topicId) throw new Error('This terminal has no topic for page opening')
            await context.openPage({
              source: {
                kind: 'url',
                topicId: context.topicId,
                url: href,
                title: new URL(href).host,
              },
              modifiers: event,
            })
          },
          (href) => loopbackTarget(href) !== undefined,
        )
      }
      screen.loadAddon(new WebLinksAddon(followLink, linkHover))
      screen.options.linkHandler = {
        activate: (event, text) => followLink(event, text),
        allowNonHttpProtocols: false,
        ...linkHover,
      }

      const linkSurface = screen.element?.querySelector<HTMLElement>('.xterm-screen')
      // An opened terminal must have its screen; failing here exposes a changed xterm DOM contract.
      if (!linkSurface) throw new Error('Could not find the terminal screen for link clicks')
      const claimLinkPress = (event: MouseEvent) => {
        // Leave ordinary TUI clicks, non-link clicks and secondary buttons to xterm.
        if (
          event.button !== 0 ||
          !hoveredLink ||
          (!event.ctrlKey && !event.metaKey && !event.altKey)
        )
          return
        linkPressed = true
        event.preventDefault()
        event.stopPropagation()
        screen.focus()
      }
      const releaseLinkPress = (event: MouseEvent) => {
        // Keep the claimed release out of the PTY even if the modifier or hover changed.
        if (event.button !== 0 || !linkPressed) return
        linkPressed = false
        event.preventDefault()
        event.stopPropagation()
      }
      const clearLinkPress = () => {
        linkPressed = false
      }
      // xterm's linkifier runs on the screen before these listeners. Stop bubbling
      // to its outer terminal/document mouse reporters, not to the linkifier itself.
      linkSurface.addEventListener('mousedown', claimLinkPress)
      linkSurface.addEventListener('mouseup', releaseLinkPress)
      document.addEventListener('mouseup', clearLinkPress)
      window.addEventListener('blur', clearLinkPress)

      // Whether there is somewhere for a paste to go, and whether the far end
      // brackets one. Both are reported up together, because the panel that
      // offers a paste has to say the second before anybody presses it — and
      // both change under this pane rather than at its edges: a socket opens, a
      // TUI starts up and turns bracketing on.
      let attached = false
      let attachment: KeptAttachment | undefined
      const stopImagePastes = terminalImagePastes(host.current, api, {
        target: () => imageShell.current,
        socket: () => (attached ? attachment?.openSocket() : undefined),
        paste: (text) => screen.paste(text),
        report: setImageFailure,
      })
      // Whether a socket has ever finished its handshake here. The line below
      // says a connection was lost mid-stream, and a first attempt that fails
      // — the hub refusing a ticket, a node that is not up yet — is not that:
      // there was no stream. Same fact as the one `keepAttached` keeps for the
      // strip, kept again here because this one is about a socket having
      // opened rather than about an attempt having resolved.
      let everOpen = false
      let brackets = screen.modes.bracketedPasteMode
      const sayPasting = () =>
        report.current?.(
          attached
            ? {
                paste: (text: string) => screen.paste(text),
                type: (bytes: string) => screen.input(bytes),
                focus: () => screen.focus(),
                brackets,
              }
            : undefined,
        )
      // Every mode is read off the parser, so the only honest moment to look is
      // after something has been parsed. Cheap, and only reported when the
      // answer actually moved: this fires on every write a busy harness makes.
      const parsed = screen.onWriteParsed(() => {
        if (screen.modes.bracketedPasteMode === brackets) return

        brackets = screen.modes.bracketedPasteMode
        sayPasting()
      })

      let attachmentGeneration = 0
      const startAttachment = () => {
        attachmentGeneration += 1
        const started = attachmentGeneration
        exited = true
        attachment?.close()
        attached = false
        sayPasting()
        if (readyFrame !== undefined) cancelAnimationFrame(readyFrame)
        exited = false
        everOpen = false
        snapshotRendered = false
        readiness.current?.(false)
        setSnapshotFresh(false)
        setNote(undefined)
        setConnection(undefined)
        attachment = keepAttached({
          onSnapshot: () => {
            // Ignore parser work completed by the attachment being replaced.
            if (started !== attachmentGeneration) return
            readyFrame = requestAnimationFrame(() => {
              // A replaced socket's pending paint cannot make its successor fresh.
              if (!cancelled && started === attachmentGeneration) {
                snapshotRendered = true
                setSnapshotFresh(!exited)
                readiness.current?.(true)
              }
            })
          },
          open,
          screen,
          onExit: (code) => {
            // A queued exit frame belongs only to the socket that delivered it.
            if (started !== attachmentGeneration) return
            exited = true
            setSnapshotFresh(false)
            if (snapshotRendered) readiness.current?.(true)
            setNote(`the shell exited with code ${code}`)
          },
          // The socket, rather than what the status line below is drawn from: a
          // paste has to reach a socket that is really open, and `Connection.live`
          // is true from the moment one is constructed.
          onOpen: (up) => {
            // Closing the replaced socket must not change its successor's input.
            if (started !== attachmentGeneration) return
            if (!up && !exited) {
              if (readyFrame !== undefined) cancelAnimationFrame(readyFrame)
              readiness.current?.(false)
            }
            if (!up) setSnapshotFresh(false)
            attached = up
            if (up) everOpen = true
            sayPasting()
          },
          onChange: (state) => {
            if (cancelled || exited || started !== attachmentGeneration) return

            setConnection(state)
            // Written into the terminal the first time a connection drops, not
            // beside it: this is the last line of the screen the operator was
            // reading, and it says where that screen actually lives — which is
            // the answer to "have I lost my work". It says reconnecting rather
            // than telling anybody to do something, because something already
            // is. The snapshot that arrives with the next attachment begins by
            // clearing the screen, so this line disappears when it is no longer
            // true.
            //
            // Only once a socket has actually been open. A terminal whose first
            // attempt failed has not lost anything mid-stream, and writing that
            // it had was the same untruth the strip used to tell — in the one
            // place an operator reads first.
            if (!state.live && state.attempt === 1 && everOpen) {
              screen.write(
                `\r\n\x1b[31m!! connection to ${node} lost mid-stream · the terminal is on the node, not here · reconnecting…\x1b[0m\r\n`,
              )
            }
          },
        })
        held.current = attachment
      }
      startAttachment()

      // A page the browser has hidden — the machine locked, the window
      // minimised, the tab in the background — cannot keep up with the stream
      // and has no one to keep up for: see `KeptAttachment.pause`. Unlocking
      // the machine used to play the whole absence back as a fast-forward.
      //
      // On macOS a locked screen occludes the window, so this fires there. On
      // Linux Chromium does not track occlusion, and a locked screen leaves
      // the page visible: nothing to do, and nothing wrong there either.
      let grace: ReturnType<typeof setTimeout> | undefined
      const visibility = () => {
        if (document.visibilityState === 'hidden') {
          grace = setTimeout(() => attachment?.pause(), HIDDEN_GRACE_MS)
          return
        }

        clearTimeout(grace)
        attachment?.resume()
      }
      document.addEventListener('visibilitychange', visibility)
      // And asked once now: a pane can be built into a page that is already
      // hidden — the hub restored into a background tab, or a terminal that
      // came back while the machine was locked — and that one has no event
      // coming to tell it so.
      visibility()

      // Watched on the element rather than on the window, because the pane
      // changes size for reasons the window knows nothing about: the rail
      // opening or the sidebar closing. A window listener missed those, and
      // the terminal only caught up when something else happened to trigger a
      // redraw — which read as a resize that waited for the next keystroke.
      const refit = () => {
        fit.fit()
        attachment?.propose(screen.cols, screen.rows)
      }
      const watcher = new ResizeObserver(refit)
      watcher.observe(host.current)
      // How many faces this terminal has been drawn with. `redrawNeeded` is
      // where what that means is decided; here it is only kept.
      let drawnWith = FACES.filter((face) => document.fonts.check(face)).length
      const promoteFont = () => {
        if (cancelled || terminal.current !== screen) return

        const arrived = FACES.filter((face) => document.fonts.check(face)).length
        const promoted = screen.options.fontFamily === TERMINAL_FONT
        if (
          !redrawNeeded({
            arrived,
            drawn: drawnWith,
            promoted,
            regular: document.fonts.check(REGULAR),
          })
        ) {
          return
        }

        drawnWith = arrived
        redraw(screen, TERMINAL_FONT, renderer.current, refit)
      }
      document.fonts.addEventListener('loadingdone', promoteFont)
      // A face may have arrived between the first check and this listener.
      promoteFont()
      // WebKit can resolve an already decoded face without emitting loadingdone.
      fontPromotion.current = promoteFont
      if (fontRequest !== undefined) promoteAfterFontLoad(fontRequest, fontPromotion)

      // Closing the attachment is what takes the paste away, in both of these:
      // it reports the socket going, and `sayPasting` above is the one place
      // that decides what that means.
      stop = () => {
        stopImagePastes.dispose()
        linkSurface.removeEventListener('mousedown', claimLinkPress)
        linkSurface.removeEventListener('mouseup', releaseLinkPress)
        document.removeEventListener('mouseup', clearLinkPress)
        window.removeEventListener('blur', clearLinkPress)
        watcher.disconnect()
        clearTimeout(grace)
        document.removeEventListener('visibilitychange', visibility)
        document.fonts.removeEventListener('loadingdone', promoteFont)
        clipboard.dispose()
        quiet.dispose()
        parsed.dispose()
        attachment?.close()
        held.current = null
        terminal.current = null
        renderer.current = null
        rendererType.current = null
        waiting.current?.()
        screen.dispose()
      }
    })()

    return () => {
      cancelled = true
      if (readyFrame !== undefined) cancelAnimationFrame(readyFrame)
      readiness.current?.(false)
      links.dispose()
      linkFeedbackController.current = null
      fontPromotion.current = undefined
      currentOffer.current = undefined
      stop()
    }
  }, [open, node, writeClipboard, api, focusFrom])

  // A theme changed under a terminal that is already on screen. Handed over
  // rather than rebuilt: the screen holds the conversation the operator is
  // reading, and there is no second copy of it in this browser.
  useEffect(() => {
    if (!terminal.current) return

    const screen = terminal.current
    screen.options.theme = { ...TERMINAL_THEME, background: BACKDROP[theme] }

    // WebKit retains the previous WebGL frame's clear colour across an xterm
    // theme change. Replace only the renderer; the terminal buffer stays put.
    const active = renderer.current
    const Addon = rendererType.current
    if (!active || !Addon) return

    renderer.current = null
    active.dispose()
    renderer.current = attachWebglWithRecovery(screen, Addon, {
      renderer,
      terminal,
      host,
      waiting,
    })
  }, [theme])

  const copyOffered = (offered: ClipboardOffer): void => {
    copyClipboardOffer(
      offered,
      writeClipboard,
      () => currentOffer.current,
      () => {
        currentOffer.current = undefined
        setOfferedCopy(undefined)
        setCopyFailure(undefined)
        setClipboardStatus('copied text from harness')
      },
      setCopyFailure,
    )
  }

  return (
    <>
      <div className="terminal-pane min-h-0 flex-1 bg-term p-2.5" data-terminal={shell}>
        <div ref={host} className={snapshotFresh ? undefined : 'grayscale'} />
      </div>
      {imageFailure ? <Notice severity="error">{imageFailure}</Notice> : null}
      <span role="status" aria-label="Clipboard status" className="sr-only">
        {clipboardStatus}
      </span>
      <Notice
        label="Terminal link status"
        severity={linkStatus?.phase === 'progress' ? 'info' : linkStatus?.phase}
        className="border-t border-line"
        dismissLabel="Dismiss terminal link notice"
        onDismiss={
          linkStatus && linkStatus.phase !== 'progress'
            ? () => {
                linkFeedbackController.current?.dismiss()
                terminal.current?.focus()
              }
            : undefined
        }
      >
        {linkStatus?.message}
      </Notice>
      {offeredCopy !== undefined ? (
        <div
          className="flex shrink-0 items-center gap-3 border-t border-line bg-surface px-4 py-2
          font-mono text-2xs text-dim"
        >
          <span aria-hidden="true">the harness offered text for the clipboard</span>
          {copyFailure ? (
            <span role="alert" className="min-w-0 flex-1 truncate text-bad-ink">
              {copyFailure}
            </span>
          ) : (
            <span className="flex-1" />
          )}
          <button
            type="button"
            aria-label="Copy from harness"
            className="btn h-6 shrink-0 px-2 font-mono text-2xs lowercase"
            onClick={() => copyOffered(offeredCopy)}
          >
            copy from harness
          </button>
        </div>
      ) : null}
      {/*
        One line under the clipboard offer, for the two lifecycle things worth
        saying about a terminal you are looking at: that its connection went away
        and is coming back, and that its shell ended.

        The reattach button is here even though nothing needs pressing. Waiting
        eight seconds because a machine came back a moment ago is a bad trade
        when the operator is sitting in front of it, and an automatic retry with
        no way to say "now" is the same dead end as before with a nicer message.
      */}
      {connection && !connection.live ? (
        <div
          className="flex shrink-0 items-center gap-3 border-t border-line bg-surface px-4 py-2
          font-mono text-2xs text-bad-ink"
        >
          <span className="min-w-0 flex-1 truncate">{waitingFor(connection, node)}</span>
          <button
            type="button"
            className="btn h-6 shrink-0 px-2 font-mono text-2xs lowercase"
            onClick={() => held.current?.retryNow()}
          >
            reattach now
          </button>
        </div>
      ) : note ? (
        <p
          className="shrink-0 border-t border-line bg-surface px-4 py-2 font-mono text-2xs
          text-dim"
        >
          {note}
        </p>
      ) : null}
    </>
  )
}

/**
 * What to say while the socket is away.
 *
 * The reason comes first when there is one, because "the node refused the
 * ticket" and "the tunnel dropped" are different problems and the operator can
 * only tell them apart if they are told. The attempt count is left out: it is a
 * number that only goes up and says nothing about whether waiting will help.
 */
function waitingFor(connection: Connection, node: string): string {
  const what = connection.reason === '' ? `lost the connection to ${node}` : connection.reason

  return connection.waiting === 0
    ? `${what} · reconnecting…`
    : `${what} · trying again in ${Math.round(connection.waiting / 1000)}s`
}
