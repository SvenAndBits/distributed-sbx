import { AlertDialog } from '@base-ui/react/alert-dialog'
import { Collapsible } from '@base-ui/react/collapsible'
import { Dialog } from '@base-ui/react/dialog'
import { Field as BaseField } from '@base-ui/react/field'
import { NumberField } from '@base-ui/react/number-field'
import { Popover } from '@base-ui/react/popover'
import { Radio } from '@base-ui/react/radio'
import { RadioGroup } from '@base-ui/react/radio-group'
import { Switch as BaseSwitch } from '@base-ui/react/switch'
import {
  type ComponentPropsWithoutRef,
  createContext,
  type PointerEvent,
  type ReactNode,
  type Ref,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import { createPortal } from 'react-dom'
import { canCopy, copyText } from './copy.ts'
import { number } from './format.ts'
import { ChevronLeftIcon, CopyIcon, ExternalWindowIcon } from './icons.tsx'
import { Scrolled } from './scroll-area.tsx'
import { StoredIcon } from './stored-icon.tsx'
import { Tooltip } from './tooltip.tsx'

/**
 * The four things this app asks a question with.
 *
 * They exist because the app had been asking with native form controls — a
 * `<select>` for the project, another for the node, a third for the provider —
 * and a `<select>` cannot show a status dot, cannot say *default for this
 * project* beside one row and *unreachable* beside another, and cannot be read
 * at a glance. Every question here has more to say about its options than their
 * names, so none of them is a dropdown.
 *
 * Nothing in here knows what a topic or a node is. That is the point: the
 * screens decide what to ask, and these decide how a question looks.
 */

/**
 * A dialog, over everything, with somewhere fixed to put the two buttons.
 *
 * Modal rather than a panel in the sidebar because these questions have four or
 * five parts and the sidebar is nineteen rems wide. Escape cancels every one of
 * them, and a press outside cancels all but the ones marked `insists` below: a
 * dialog that can only be dismissed by finding the right button is a dialog
 * people learn to dread, and the two exceptions say at their call sites why
 * they are exceptions. `sealed` is the third and strongest: nothing dismisses
 * such a dialog while it says so.
 *
 * The behaviour is Base UI's, for the same reason the menus are — the trap, the
 * scroll lock and the one owner of Escape are the hard half, and this app had
 * none of the three. What is left here is the shape of the box, in one place,
 * so the next dialog cannot drift.
 *
 * Rendered when it is open and unmounted when it is not, which is how every
 * caller already worked: `open` is a constant here, and closing is the caller
 * dropping this from its tree.
 *
 * A dialog never opens over another one. A `Modal` rendered inside another is
 * a page of it: the page takes the panel's place, with a button back to the
 * dialog it was opened from, and the dialog under it keeps its state until the
 * page closes. A question about one control inside a dialog is an `Anchored`
 * popover instead.
 */
export function Modal(props: ModalProps) {
  const layer = useContext(ModalLayer)
  return layer === undefined ? <RootModal {...props} /> : <ModalPage layer={layer} {...props} />
}

type ModalProps = {
  title: string
  /** The line under the title, when the dialog is about something in particular. */
  subtitle?: string
  /** Decorative mark beside the title; the text remains the accessible name. */
  icon?: ReactNode
  onCancel: () => void
  /**
   * Where the keyboard goes when this closes, for a dialog opened by something
   * that does not survive opening it.
   *
   * What had focus at the moment of opening is the right answer whenever it is
   * still there, and it usually is — a button that opens a dialog stays on the
   * screen behind it, and that is what happens with no `opener` at all. It is
   * not there when the opener was a menu item: the menu closes in the same
   * commit the dialog mounts, so by the time focus is handed back the document
   * has already fallen back to `<body>`, and restoring that is exactly the "top
   * of the document" this exists to prevent. Then the row's own `⋯` is the
   * place to go back to, and naming it here is what says so.
   */
  opener?: Dialog.Popup.Props['finalFocus']
  /**
   * Whether this is a question that has to be answered rather than escaped
   * from — a deletion, an overwrite, anything with nothing behind it.
   *
   * A page takes its role and its outside-press handling from the dialog it is
   * drawn in, so this only changes a page's response to a press outside when
   * that dialog does not insist itself.
   *
   * Such a dialog is an `alertdialog` rather than a `dialog`, and the
   * difference that matters is that a press outside no longer cancels it. A
   * misplaced click is how somebody dismisses a question they had not read; for
   * the questions that only offer to destroy something that is the safe way
   * round, and for the one that asks whether to destroy it, it is not. Escape
   * still works, because a deliberate key is not a misplaced click.
   */
  insists?: boolean
  /**
   * Whether this dialog cannot be left at all for as long as it says so.
   *
   * Stronger than `insists`, and for one thing rather than for a question: work
   * the operator started is running somewhere else and the dialog is the only
   * place it is being reported. Escape, a press outside and the caller's own
   * Cancel all stop working — the sandbox preparation dialog is the case, where
   * leaving would abandon a VM being built with nothing left watching it
   * (SBX-07). The caller turns it off again the moment the work is ready or
   * failed, so this is never a dialog somebody is stuck in.
   */
  sealed?: boolean
  /**
   * Whether this dialog asks enough to want two columns.
   *
   * One question in the app is a long list and the rest are two lines each, and
   * standing them side by side is what keeps that dialog off the fold. The
   * columns themselves are the screen's — this only says how much room there is
   * to lay them out in, because a width is the dialog's own business and a
   * layout is not.
   */
  wide?: boolean
  footer: ReactNode
  children: ReactNode
}

/** A page open in a dialog: what the panel needs to show it and to route Escape to it. */
interface Page {
  id: string
  depth: number
  title: string
  wide: boolean
  insists: boolean
  sealed: boolean
  cancel: () => void
  /** Where the keyboard goes when the page closes. */
  returnTo: HTMLElement | null
}

/** What a `Modal` rendered inside a dialog reads to become a page of it. */
interface Layer {
  /** The dialog or page a page opened here goes back to. */
  title: string
  depth: number
  /** The page on screen, when one is. */
  top: string | undefined
  /** The element in the panel that pages are drawn into. */
  slot: HTMLElement | null
  /** Shows a page, or updates it, and returns what closes it. */
  open: (page: Page) => () => void
  /** Marks a popup open in the dialog (`HeldInDialog`), and returns what unmarks it. */
  hold: () => () => void
}

const ModalLayer = createContext<Layer | undefined>(undefined)

/** The deepest page, the last opened among equals: the one the operator sees. */
function topPage(pages: Page[]): Page | undefined {
  return pages.reduce<Page | undefined>(
    (top, page) => (top === undefined || page.depth >= top.depth ? page : top),
    undefined,
  )
}

function RootModal({
  title,
  subtitle,
  icon,
  onCancel,
  opener,
  insists = false,
  sealed = false,
  wide = false,
  footer,
  children,
}: ModalProps) {
  // Base UI's alert dialog is the ordinary one with a different `Root`: every
  // other part — `Portal`, `Backdrop`, `Popup` — is the same component,
  // re-exported under both names, and reads whichever root is above it. So the
  // box below is written once, and this is the whole of the difference.
  const Root = insists ? AlertDialog.Root : Dialog.Root
  const [pages, setPages] = useState<Page[]>([])
  const [slot, setSlot] = useState<HTMLElement | null>(null)
  const closed = useRef<Page>(undefined)
  const shown = useRef<string>(undefined)
  const open = useCallback((page: Page) => {
    setPages((previous) =>
      previous.some((p) => p.id === page.id)
        ? previous.map((p) => (p.id === page.id ? page : p))
        : [...previous, page],
    )
    return () => {
      closed.current = page
      setPages((previous) => previous.filter((p) => p.id !== page.id))
    }
  }, [])
  const held = useRef(0)
  const hold = useCallback(() => {
    held.current++
    return () => {
      held.current--
    }
  }, [])
  // Whether the press now under way began while a popover was open. Base UI
  // closes the popover when that press moves focus, and this dialog on the
  // press's `click`, by which time the popup has already closed.
  const pressedHeld = useRef(false)
  useEffect(() => {
    const press = () => {
      pressedHeld.current = held.current > 0
    }
    window.addEventListener('pointerdown', press, true)
    return () => window.removeEventListener('pointerdown', press, true)
  }, [])
  const top = topPage(pages)
  const layer = useMemo(
    () => ({ title, depth: 1, top: top?.id, slot, open, hold }),
    [title, top?.id, slot, open, hold],
  )
  // Focus follows the page on screen: into a page when it opens, and back to
  // the control that opened it when it closes. A page whose props changed is
  // closed and opened again in one commit, so a page still listed did not close.
  useLayoutEffect(() => {
    const back = closed.current
    closed.current = undefined
    if (back !== undefined && !pages.some((page) => page.id === back.id)) {
      back.returnTo?.focus()
    } else if (top !== undefined && top.id !== shown.current) {
      const page = [...(slot?.children ?? [])].find(
        (child) => child instanceof HTMLElement && child.dataset.page === top.id,
      )
      // The page's first tabbable control past its Back button; Back when the
      // page has no other. Tabbable, because Base UI's radios and switches
      // carry a hidden `tabindex="-1"` input beside the element that takes focus.
      const controls = [
        ...(page?.querySelectorAll<HTMLElement>(
          'button, input, select, textarea, a[href], [tabindex]',
        ) ?? []),
      ].filter(
        (control) =>
          control.tabIndex >= 0 &&
          !control.matches(':disabled') &&
          control.closest('[aria-hidden="true"]') === null,
      )
      ;(controls.find((control) => control.closest('header') === null) ?? controls[0])?.focus()
    }
    // A page drawn before the slot exists is focused once it does.
    if (slot !== null) shown.current = top?.id
  }, [pages, top, slot])

  return (
    <Root
      open
      onOpenChange={(next, details) => {
        if (next) return
        // A press meant for an open popup is the popup's alone: one that is
        // still open, or the press that began while one was. Escape needs
        // nothing here, because Base UI stops it at the popup.
        if (held.current > 0 || (details.reason === 'outside-press' && pressedHeld.current)) {
          return
        }
        // Escape and a press outside belong to the page on top, the only part
        // of the dialog on screen.
        if (top !== undefined) {
          if (top.sealed || (top.insists && details.reason === 'outside-press')) return
          top.cancel()
          return
        }
        // A sealed dialog swallows every close Base UI offers — Escape and the
        // outside press both arrive here — and `open` above is a constant, so
        // ignoring the request is the whole of staying open.
        if (!sealed) onCancel()
      }}
    >
      <Dialog.Portal>
        {/*
          A plain backdrop, where this used to be a real `<button aria-label=
          "Close">` — and that button was right until the focus trap arrived.
          It was reachable and named because Tab could get to it; now Tab cannot
          leave the panel, so a named control nothing can reach is a promise to
          a screen reader that no reader can take up. Escape is the way out
          without the pointer, and the panel's own buttons are the way out with
          it.
        */}
        <Dialog.Backdrop className="fixed inset-0 z-50 bg-scrim" />
        {/*
          Flex rather than a centring grid, and that is what makes the panel
          below fit a phone: a flex item shrinks to the room it has, and the
          room here is the viewport less this padding. A grid column sized to
          its own item is exactly as wide as the item, so thirty-four rems
          stayed thirty-four rems on a 390px screen and this overlay scrolled
          sideways to hide it — where no assertion about the document scrolling
          could see it. The panel's `my-auto` is what centres it vertically, and
          what lets one taller than the viewport scroll from its top rather than
          being clipped there.

          It is also what the page scrolls in while a dialog is open. Base UI
          locks the document's scroll for as long as one is; a dialog taller
          than the window has to be readable anyway, and this is the box that
          holds the overflow.
        */}
        <div className="fixed inset-0 z-50">
          <Scrolled className="h-full" content="flex h-full justify-center p-6">
            <Dialog.Popup
              // Named by the string rather than by the heading below it. The two
              // say the same thing, and every locator in the browser suite is
              // written against this one.
              aria-label={top?.title ?? title}
              finalFocus={opener}
              onPointerDown={holdStill}
              // Either width is a preference rather than a promise: the overlay
              // above shrinks the panel to what there is on a narrow screen.
              // `max-w-full` says the same thing a second way, for a day when
              // something here stops being a shrinkable flex item.
              className={`relative my-auto grid max-h-full max-w-full grid-rows-[auto_1fr_auto]
              overflow-hidden rounded-xl border border-line bg-card shadow-2xl outline-none
              ${(top?.wide ?? wide) ? 'w-[46rem]' : 'w-[34rem]'}`}
            >
              {/* Hidden rather than unmounted under a page, so what the
                  operator entered is still there when the page closes. */}
              <div className={top === undefined ? 'contents' : 'hidden'}>
                <ModalLayer.Provider value={layer}>
                  <Face title={title} subtitle={subtitle} icon={icon} footer={footer}>
                    {children}
                  </Face>
                </ModalLayer.Provider>
              </div>
              <div ref={setSlot} className="contents" />
            </Dialog.Popup>
          </Scrolled>
        </div>
      </Dialog.Portal>
    </Root>
  )
}

/** A `Modal` rendered inside a dialog: drawn in the dialog's panel in its place. */
function ModalPage({
  layer,
  title,
  subtitle,
  icon,
  onCancel,
  opener,
  insists = false,
  sealed = false,
  wide = false,
  footer,
  children,
}: ModalProps & { layer: Layer }) {
  const id = useId()
  const cancel = useRef(onCancel)
  useLayoutEffect(() => {
    cancel.current = onCancel
  })
  // What had focus when the page opened, as a dialog's `finalFocus` would.
  const [focused] = useState(() =>
    document.activeElement instanceof HTMLElement ? document.activeElement : null,
  )
  const { open, depth, slot } = layer
  useLayoutEffect(() => {
    const named = typeof opener === 'object' && opener !== null ? opener.current : null
    return open({
      id,
      depth,
      title,
      wide,
      insists,
      sealed,
      cancel: () => cancel.current(),
      returnTo: named ?? focused,
    })
  }, [open, id, depth, title, wide, insists, sealed, opener, focused])
  const inner = useMemo(() => ({ ...layer, title, depth: depth + 1 }), [layer, title, depth])
  // The slot is the root's panel element, set after the root's first render;
  // a page opened with its dialog draws on the render after that.
  if (slot === null) return null
  return createPortal(
    <div data-page={id} className={layer.top === id ? 'contents' : 'hidden'}>
      <ModalLayer.Provider value={inner}>
        <Face
          title={title}
          subtitle={subtitle}
          icon={icon}
          back={
            <Tooltip content={`Back to ${layer.title}`}>
              <button
                type="button"
                aria-label={`Back to ${layer.title}`}
                className="btn grid size-8 shrink-0 place-items-center p-0"
                disabled={sealed}
                onClick={() => cancel.current()}
              >
                <ChevronLeftIcon />
              </button>
            </Tooltip>
          }
          footer={footer}
        >
          {children}
        </Face>
      </ModalLayer.Provider>
    </div>,
    slot,
  )
}

/** A dialog's header, body and footer, the same for a dialog and its pages. */
function Face({
  title,
  subtitle,
  icon,
  back,
  footer,
  children,
}: {
  title: string
  subtitle?: string
  icon?: ReactNode
  back?: ReactNode
  footer: ReactNode
  children: ReactNode
}) {
  return (
    <>
      <header className="flex items-center gap-3 border-b border-line px-5 py-4">
        {back}
        {icon === undefined ? null : (
          <span aria-hidden="true" className="flex shrink-0">
            {icon}
          </span>
        )}
        <div className="min-w-0">
          <h2 className="text-lg font-medium">{title}</h2>
          {subtitle === undefined ? null : (
            <p className="pt-0.5 font-mono text-2xs break-words text-faint">{subtitle}</p>
          )}
        </div>
      </header>

      <Scrolled content="grid gap-4 p-5">{children}</Scrolled>

      <footer className="flex justify-end gap-2 border-t border-line px-5 py-3.5">{footer}</footer>
    </>
  )
}

/**
 * Rendered first inside every popup's `Popup` — menus, selects, comboboxes and
 * popovers.
 *
 * Inside a dialog it holds the dialog's closes for as long as that popup is
 * open. Base UI does not nest a popup under the dialog it is opened from, so
 * one press outside an open popup would otherwise close the popup on the press
 * and the dialog on its click. Outside a dialog it does nothing.
 *
 * Open is read from the popup's `data-open`, not from this being mounted: a
 * Select keeps its popup mounted once its trigger has had focus.
 */
export function HeldInDialog() {
  const hold = useContext(ModalLayer)?.hold
  const mark = useRef<HTMLSpanElement>(null)
  useLayoutEffect(() => {
    const popup = mark.current?.parentElement
    if (hold === undefined || popup == null) return
    let release: (() => void) | undefined
    const follow = () => {
      const open = popup.hasAttribute('data-open')
      if (open && release === undefined) release = hold()
      if (!open && release !== undefined) {
        release()
        release = undefined
      }
    }
    follow()
    const watch = new MutationObserver(follow)
    watch.observe(popup, { attributes: true, attributeFilter: ['data-open'] })
    return () => {
      watch.disconnect()
      release?.()
    }
  }, [hold])
  return <span hidden ref={mark} />
}

/**
 * A question or a few facts raised from inside a dialog, anchored to the
 * control that raised it and drawn above the dialog.
 *
 * Rendered when it is open, like `Modal`. Escape and a press outside cancel it
 * unless it is `busy`, and never reach the dialog underneath; the keyboard goes
 * back to the anchor when it closes.
 */
export function Anchored({
  anchor,
  title,
  subtitle,
  busy = false,
  onCancel,
  footer,
  children,
}: {
  anchor: RefObject<HTMLElement | null>
  title: string
  subtitle?: string
  /** The answer is being carried out: nothing but its own result closes it. */
  busy?: boolean
  onCancel: () => void
  footer: ReactNode
  children?: ReactNode
}) {
  return (
    <Popover.Root
      open
      onOpenChange={(open) => {
        if (!open && !busy) onCancel()
      }}
    >
      <Popover.Portal>
        <Popover.Positioner
          anchor={anchor}
          side="bottom"
          align="end"
          sideOffset={6}
          className="z-[60]"
        >
          <Popover.Popup
            finalFocus={anchor}
            className="grid w-[min(20rem,calc(100vw-2rem))] gap-2 rounded-lg border border-line-2
              bg-card p-3 text-left shadow-xl outline-none"
          >
            <HeldInDialog />
            <div>
              <Popover.Title className="text-sm font-medium text-ink">{title}</Popover.Title>
              {subtitle === undefined ? null : (
                <p className="pt-0.5 font-mono text-2xs break-words text-faint">{subtitle}</p>
              )}
            </div>
            {children}
            <div className="flex justify-end gap-2 pt-1">{footer}</div>
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  )
}

/**
 * Keeps a dialog's panel where it is for as long as a press inside it lasts.
 *
 * The panel is centred, so when its content changes height every control in
 * it moves by half the change. A dialog's content changes on its own schedule
 * — the New topic dialog shrinks by a card when the node answers its probe —
 * and a change that lands between a press and its release moves the row out
 * from under the pointer: the press focuses the row, the release lands beside
 * it, and the browser sends the click to their common ancestor instead. The
 * choice is lost with nothing on screen saying so.
 *
 * So the top margin centring resolved to is pinned at the press and handed
 * back to centring at the release. The browser has already decided
 * where the release landed by the time a listener hears it, so the panel
 * moving then cannot take the click with it.
 */
function holdStill(event: PointerEvent<HTMLDivElement>): void {
  const panel = event.currentTarget
  // Measured rather than read: `getComputedStyle` answered `0px` for the auto
  // margin of a short dialog at the press, and pinning that jumped the
  // short dialog to the top of the screen — the very move this exists to
  // prevent. The margin is how far the panel sits below where it would with none.
  const centred = panel.getBoundingClientRect().top
  panel.style.marginTop = '0px'
  panel.style.marginTop = `${centred - panel.getBoundingClientRect().top}px`

  const release = () => {
    panel.style.marginTop = ''
    window.removeEventListener('pointerup', release, true)
    window.removeEventListener('pointercancel', release, true)
  }
  window.addEventListener('pointerup', release, true)
  window.addEventListener('pointercancel', release, true)
}

/**
 * A small square button for the corner of a row: the sidebar's `+` and `⋯`,
 * the file tree's `⋯` and its refresh. In the kit because it grew a second
 * caller, which is the moment an abstraction is allowed to happen.
 */
export function IconButton({
  label,
  tooltip = label,
  ref,
  className = '',
  children,
  ...rest
}: {
  label: string
  /** Defaults to the label; null omits the tooltip for exempt glyphs. Can include a binding. */
  tooltip?: ReactNode
  /** For a caller that has to put the keyboard back on it later. */
  ref?: Ref<HTMLButtonElement>
  /** Appended, for a caller that hides the button until its row is touched. */
  className?: string
  children: ReactNode
  // Everything else lands on the button. This is what lets a menu use one as
  // its trigger: `Menu.Trigger render={<IconButton …/>}` hands over a ref, a
  // click handler and the `aria-haspopup`/`aria-expanded` pair, and a
  // component that named its props one at a time would silently drop them.
} & Omit<ComponentPropsWithoutRef<'button'>, 'className' | 'children' | 'aria-label' | 'title'>) {
  const button = (
    <button
      ref={ref}
      type="button"
      aria-label={label}
      className={`grid size-5 shrink-0 cursor-pointer place-items-center rounded border-0
          bg-transparent font-mono text-xs text-dim hover:bg-wash-2 hover:text-ink ${className}`}
      {...rest}
    >
      {children}
    </button>
  )
  // An explicit null opts exempt glyphs out while retaining the button's accessible name.
  return tooltip === null ? button : <Tooltip content={tooltip}>{button}</Tooltip>
}

/** One choice in an OptionList: what it is, and what is true of it. */
export interface Choice {
  /** What the option is worth, and what comes back when it is picked. */
  value: string
  /** What it is called. */
  label: string
  /**
   * The mark at the left. A `dot` carries a state's colour; a `glyph` is a
   * character, for a project that has no picture. Nothing is also fine.
   */
  dot?: 'running' | 'idle' | 'bad'
  glyph?: string
  /** A small picture, for a project that has one. */
  icon?: string
  /** Remains visible when a caller folds a long list after its first choices. */
  pinned?: boolean
  /** The quiet line at the right: why this one is the default, or why it cannot be used. */
  note?: string
  /** Identity facts below the label, without narrowing the label's line. */
  subtitle?: string
  /** A note that is a problem rather than an aside. */
  wrong?: boolean
  disabled?: boolean
}

/**
 * Past this many options the list stops being something you read and becomes
 * something you search. It is also the point where the dialog stops fitting on
 * a laptop screen — a list of forty repositories made a modal taller than the
 * window, with the buttons somewhere below the fold.
 */
const TOO_MANY = 8

/**
 * A row, in pixels, and the space between two of them.
 *
 * They are here as numbers because the cap below is arithmetic rather than a
 * guess: a crowded list is as tall as a whole number of rows, so its bottom
 * edge always lands in a gap. A cap in round rems does not — `max-h-56` cut the
 * sixth row in half, which reads as a rendering fault rather than as "there is
 * more below", and is what this pair exists to stop.
 *
 * Both are load-bearing, and both are stated once here and once as the `h-9`
 * and `gap-1.5` on the elements themselves. That is a fixed row height rather
 * than a padded one for the same reason: a row that grew with its content would
 * put the arithmetic back where it started.
 */
const ROW = 36
const GAP = 6

/** How tall a list of exactly this many rows is, gaps and all. */
function capFor(rows: number): number {
  return rows * ROW + (rows - 1) * GAP
}

/**
 * A question whose options each have something to say.
 *
 * A radio group under the surface, because that is what this is: one of
 * several, arrow keys between them, and a name a screen reader reads out. The
 * group and its radios are Base UI's, like the menus and the dialogs — the
 * roles, `aria-checked` and the arrow keys are the library's, and what is kept
 * here is the rows, the notes and the filter. The filter input sits beside the
 * group rather than in it, so typing in it never lands on the group's own
 * keyboard handling.
 */
export function OptionList({
  name,
  choices,
  chosen,
  onChoose,
  rows = 7,
  filter,
  collapsedAfter,
}: {
  /** What the group is called, which is also how a test finds it. */
  name: string
  choices: Choice[]
  chosen: string
  onChoose: (value: string) => void
  /**
   * The filter box, for a screen that wants to put the keyboard in it.
   *
   * Null until there are enough options to have one at all, and that is the
   * case a caller has to survive rather than the exception: this list is often
   * not on the screen when its dialog opens.
   */
  filter?: Ref<HTMLInputElement>
  /**
   * How many rows the list shows before it scrolls. Whatever it is, it is a
   * whole number of them — see `capFor`.
   *
   * This is the cap on what is *unfolded*: `collapsedAfter` below decides how
   * much of a long list is offered at all, and this decides how much of what is
   * offered fits on the screen at once. Folded to five, nothing here applies;
   * expanded to seventy, or searched down to twenty, this is what stops the
   * dialog growing past the window.
   */
  rows?: number
  /** Show this many ordinary choices until the operator asks for the rest. */
  collapsedAfter?: number
}) {
  const [query, setQuery] = useState('')
  const [expanded, setExpanded] = useState(false)
  const listId = useId()

  const folded =
    collapsedAfter !== undefined &&
    choices.filter((choice) => !choice.pinned).length > collapsedAfter
  const crowded = choices.length > TOO_MANY || folded
  const matching = crowded ? choices.filter((choice) => matches(choice, query)) : choices
  const shown =
    query !== '' || expanded || collapsedAfter === undefined
      ? matching
      : foldedChoices(matching, chosen, collapsedAfter)
  const hidden = choices.length - shown.length
  // Only what is on offer needs capping. A folded list is already short by
  // construction, and capping it too would be a scrollbar on five rows.
  const cap = shown.length > rows ? capFor(rows) : undefined

  return (
    <Collapsible.Root open={expanded} onOpenChange={setExpanded} className="grid gap-1.5">
      {crowded ? (
        <Input
          ref={filter}
          type="search"
          value={query}
          onChange={(event) => setQuery(event.target.value)}
          placeholder={`filter ${number(choices.length)} ${name.toLowerCase()}s`}
          aria-label={`Filter ${name}`}
          className="w-full"
        />
      ) : null}

      {/*
        Capped and scrolled rather than paged. A cap alone is a lie about what
        is there; a filter alone still leaves forty rows on screen. Together the
        dialog is a fixed height and everything is still reachable.

        The bar is drawn over the rows rather than beside them, so filtering a
        list down to what fits does not widen every row in it by the width of a
        scrollbar.
      */}
      <Scrolled style={cap === undefined ? undefined : { maxHeight: cap }}>
        <RadioGroup
          id={listId}
          aria-label={name}
          value={chosen}
          onValueChange={(value) => onChoose(value as string)}
          className="grid gap-1.5"
        >
          {shown.length === 0 ? (
            <p className="px-3 py-2 font-mono text-2xs text-faint">
              nothing here matches “{query}”
            </p>
          ) : null}
          {shown.map((choice) => {
            const here = choice.value === chosen

            return (
              /*
              The row is the radio, rather than a label over an invisible
              input: the whole row is the target, which is how it reads and how
              it is used, and the chosen look keys off the same `chosen` prop
              the group is told.

              Named by the label alone, and told about the note separately.
              Left to the browser, the name of this row is every piece of text
              in it run together — `Break out into its own topicnew topic`,
              which is what an option is called said into what is true of it.
              Nothing can name that exactly, a reader hears one word made of
              two, and the note is the part that varies: a topic's name is the
              operator's, and two of them that share a prefix are two rows
              nothing can tell apart.
            */
              /*
                `min-w-0`, so the row can be narrower than its own name. The row
                is a grid item, and a grid item's automatic minimum is its
                min-content: the label is a `truncate`, one nowrap line, so its
                min-content is the whole project name and the row inherited it.
                Left alone the row grew the track past the pane and carried the
                name off the edge of a list that draws no sideways bar, with the
                truncation given no width to truncate against. Held to zero, the
                row takes the width it is handed and the label ellipsizes.
              */
              <Radio.Root
                key={choice.value}
                value={choice.value}
                disabled={choice.disabled}
                aria-label={choice.label}
                aria-describedby={
                  [
                    choice.subtitle === undefined ? undefined : `${noteId(name, choice)}-subtitle`,
                    choice.note === undefined ? undefined : noteId(name, choice),
                  ]
                    .filter(Boolean)
                    .join(' ') || undefined
                }
                className={`flex ${choice.subtitle === undefined ? 'h-9' : 'min-h-9 py-1.5'} min-w-0 cursor-pointer items-center gap-2.5 rounded-lg border px-3
                ${here ? 'border-accent bg-accent/6' : 'border-line-2 bg-card hover:bg-paper'}
                ${choice.disabled ? 'cursor-default opacity-55' : ''}`}
              >
                {choice.icon === undefined ? null : (
                  <StoredIcon icon={choice.icon} className="size-4 shrink-0 rounded-xs" />
                )}
                {choice.icon === undefined && choice.dot !== undefined ? (
                  <span className="dot shrink-0" data-choice={choice.dot} />
                ) : null}
                {choice.icon === undefined && choice.dot === undefined ? (
                  // Hidden from the name a browser computes for the row, because
                  // it is a stand-in for a picture and not part of what the option
                  // is called: read aloud, `· No project` is a label with
                  // punctuation in it, and matched against, it is a label no
                  // exact locator can name.
                  <span
                    aria-hidden="true"
                    className="w-3 shrink-0 text-center font-mono text-2xs text-faint"
                  >
                    {choice.glyph ?? ''}
                  </span>
                ) : null}

                <span className="grid min-w-0 flex-1">
                  <span
                    className={`truncate font-mono text-sm ${here ? 'text-accent-deep' : 'text-ink-2'}`}
                  >
                    {choice.label}
                  </span>
                  {choice.subtitle === undefined ? null : (
                    <span
                      id={`${noteId(name, choice)}-subtitle`}
                      className="break-all font-mono text-2xs text-faint"
                    >
                      {choice.subtitle}
                    </span>
                  )}
                </span>

                {choice.note === undefined ? null : (
                  <span
                    id={noteId(name, choice)}
                    className={`shrink-0 font-mono text-2xs ${choice.wrong ? 'text-bad-ink' : 'text-faint'}`}
                  >
                    {choice.note}
                  </span>
                )}
              </Radio.Root>
            )
          })}
        </RadioGroup>
      </Scrolled>

      {!folded || query !== '' ? null : (
        <Collapsible.Trigger
          aria-controls={listId}
          className="cursor-pointer rounded-lg border-0 bg-transparent px-3 py-1.5 font-mono
            text-2xs text-link hover:bg-wash"
        >
          {expanded ? 'Show less' : `Show more · ${hidden}`}
        </Collapsible.Trigger>
      )}
    </Collapsible.Root>
  )
}

/** First choices plus any pinned row, keeping a selected search result visible. */
export function foldedChoices(choices: Choice[], chosen: string, limit: number): Choice[] {
  const ordinary = choices.filter((choice) => !choice.pinned)
  const visible = ordinary.slice(0, limit)
  const selected = ordinary.find((choice) => choice.value === chosen)
  if (selected !== undefined && !visible.includes(selected)) {
    visible.splice(Math.max(0, visible.length - 1), 1, selected)
  }
  const included = new Set([...visible, ...choices.filter((choice) => choice.pinned)])

  return choices.filter((choice) => included.has(choice))
}

/**
 * What to call the note beside an option, so its row can point at it.
 *
 * The group's name and the option's value, which is the pair that is unique on a
 * screen: two lists can offer the same node, and no list offers it twice.
 * Whitespace out, because this ends up in an `id`.
 */
function noteId(name: string, choice: Choice): string {
  return `${name}-${choice.value}-note`.replace(/\s+/g, '-')
}

/** Whether a choice survives what has been typed into the filter. */
function matches(choice: Choice, query: string): boolean {
  const wanted = query.trim().toLowerCase()

  return wanted === '' || choice.label.toLowerCase().includes(wanted)
}

/**
 * What there is to say about a problem, on demand.
 *
 * A small ⓘ beside the two words that name the problem, and behind it the
 * whole of it: what happened, the machine's own message, and the one thing to
 * do. On demand rather than under the field, because the dialog is used a
 * hundred times for every time something is wrong, and a line that appears
 * and disappears moves everything under it every time it does.
 *
 * Base UI's popover, like the menus and the tooltips: dismissal, focus and the
 * screen edge are the hard half, and they are the library's.
 */
export function Details({
  about,
  title,
  code,
  commands,
  docs,
  align = 'end',
  children,
}: {
  /** What the details are about, for the trigger's name: "Details on Sandbox". */
  about: string
  title: string
  /** The machine's own words, verbatim, in a block of their own. */
  code?: string
  /** Commands the operator runs, each with where it runs, under the text. */
  commands?: DetailsCommand[]
  /** The documentation page, linked last. */
  docs?: { label: string; href: string }
  /** Which edge of the trigger the popup lines up with. */
  align?: 'start' | 'end'
  /** What it means and what to do about it. */
  children?: ReactNode
}) {
  return (
    <Popover.Root>
      <Tooltip content={`Details on ${about}`}>
        <Popover.Trigger
          aria-label={`Details on ${about}`}
          className="grid size-4 cursor-pointer place-items-center rounded-full border-0
          bg-transparent p-0 text-link hover:text-accent-deep"
        >
          <svg viewBox="0 0 12 12" aria-hidden="true" className="size-3">
            <circle cx="6" cy="6" r="5" fill="none" stroke="currentColor" strokeWidth="1.2" />
            <path
              d="M6 5.2v3.3M6 3.4v.3"
              stroke="currentColor"
              strokeWidth="1.3"
              strokeLinecap="round"
            />
          </svg>
        </Popover.Trigger>
      </Tooltip>
      <Popover.Portal>
        <Popover.Positioner side="bottom" align={align} sideOffset={6} className="z-50">
          <Popover.Popup
            className="grid w-80 gap-2 rounded-lg border border-line-2 bg-card p-3 text-left
              shadow-xl outline-none"
          >
            <HeldInDialog />
            <Popover.Title className="text-sm font-medium text-ink">{title}</Popover.Title>
            {code === undefined ? null : (
              <Scrolled
                className="max-h-40"
                content="rounded-md bg-paper p-2 font-mono text-2xs text-ink-2"
              >
                {/* The wrapping is the pre's own: the browser's `white-space: pre` on
                    it would override anything inherited and hand the reader a
                    sideways scroll inside a popover. */}
                <pre className="m-0 whitespace-pre-wrap break-all">{code}</pre>
              </Scrolled>
            )}
            {children === undefined ? null : (
              <Popover.Description className="text-xs leading-relaxed text-ink-2">
                {children}
              </Popover.Description>
            )}
            {commands === undefined || commands.length === 0 ? null : (
              <ul className="m-0 grid list-none gap-1.5 p-0">
                {commands.map((command, index) => (
                  <li key={command.run} className="grid gap-0.5">
                    {/* Consecutive commands run in one place say where once. */}
                    {commands[index - 1]?.where === command.where ? null : (
                      <span className="font-mono text-2xs text-faint">{command.where}</span>
                    )}
                    <CommandLine run={command.run} />
                  </li>
                ))}
              </ul>
            )}
            {docs === undefined ? null : (
              <a
                href={docs.href}
                target="_blank"
                rel="noreferrer"
                className="flex w-fit items-center gap-1 font-mono text-2xs text-link hover:text-accent-deep"
              >
                {docs.label}
                <ExternalWindowIcon />
              </a>
            )}
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  )
}

/** A command in a `Details` popup, and where the operator runs it. */
export interface DetailsCommand {
  /** "On the node", "In a sandbox terminal". */
  where: string
  run: string
}

/** One command, selectable, with a copy button where the clipboard is offered. */
function CommandLine({ run }: { run: string }) {
  const [copied, setCopied] = useState(false)
  return (
    <div className="flex items-start gap-1 rounded-md bg-paper py-1 pr-1 pl-2">
      <code className="min-w-0 flex-1 select-all break-all py-0.5 font-mono text-2xs text-ink-2">
        {run}
      </code>
      {canCopy() ? (
        <IconButton
          label={`Copy ${run}`}
          tooltip={copied ? 'Copied' : 'Copy'}
          onClick={() => {
            void copyText(run).then(
              () => setCopied(true),
              // A refused clipboard leaves the command on screen to select.
              () => undefined,
            )
          }}
          onPointerLeave={() => setCopied(false)}
        >
          <CopyIcon />
        </IconButton>
      ) : null}
    </div>
  )
}

type InputProps = { className?: string } & (
  | ({ multiline?: false; ref?: Ref<HTMLInputElement> } & ComponentPropsWithoutRef<'input'>)
  | ({ multiline: true; ref?: Ref<HTMLTextAreaElement> } & ComponentPropsWithoutRef<'textarea'>)
)

/** One text-control style, with Base UI owning field associations and validation. */
export function Input({ className = '', ...props }: InputProps) {
  const classes = `text-control ${className}`
  // Caller-supplied names take precedence over Base UI's automatic label
  // reference. Field.Label still targets the control for click-to-focus.
  const explicitName =
    props['aria-label'] && props['aria-labelledby'] === undefined
      ? { 'aria-labelledby': undefined }
      : {}
  if (props.multiline) {
    const { multiline: _, ref, ...nativeProps } = props
    return (
      <BaseField.Control
        className={classes}
        id={nativeProps.id}
        name={nativeProps.name}
        value={nativeProps.value}
        defaultValue={nativeProps.defaultValue}
        disabled={nativeProps.disabled}
        autoFocus={nativeProps.autoFocus}
        {...explicitName}
        // Base UI types Control's events as input events. Put textarea-native
        // props on its render element; Base UI merges its own handlers and ref.
        render={<textarea {...nativeProps} ref={ref} />}
      />
    )
  }
  const { multiline: _, ...nativeProps } = props
  return <BaseField.Control {...nativeProps} {...explicitName} className={classes} />
}

type NumberInputProps = {
  /** Names the stepper tooltips; the input keeps its own Field or explicit name. */
  label: string
  className?: string
  ref?: Ref<HTMLInputElement>
} & Pick<
  NumberField.Root.Props,
  | 'value'
  | 'defaultValue'
  | 'onValueChange'
  | 'onValueCommitted'
  | 'min'
  | 'max'
  | 'step'
  | 'smallStep'
  | 'required'
  | 'disabled'
  | 'readOnly'
  | 'name'
> &
  Omit<
    ComponentPropsWithoutRef<'input'>,
    'value' | 'defaultValue' | 'onChange' | 'min' | 'max' | 'step' | 'type' | 'children'
  >

/** Base UI number editing, with the shared text control and tooltip steppers. */
export function NumberInput({
  label,
  className = '',
  ref,
  id,
  value,
  defaultValue,
  onValueChange,
  onValueCommitted,
  min,
  max,
  step = 1,
  smallStep = 1,
  required,
  disabled,
  readOnly,
  name,
  ...inputProps
}: NumberInputProps) {
  return (
    <NumberField.Root
      id={id}
      value={value}
      defaultValue={defaultValue}
      onValueChange={onValueChange}
      onValueCommitted={onValueCommitted}
      min={min}
      max={max}
      step={step}
      smallStep={smallStep}
      required={required}
      disabled={disabled}
      readOnly={readOnly}
      name={name}
      // Caller validation must see manually entered out-of-range values.
      // Base UI still clamps button and keyboard stepping to these bounds.
      allowOutOfRange
      format={{ useGrouping: false }}
      className={className}
    >
      <NumberField.Group className="relative flex items-center">
        <NumberField.Input
          {...inputProps}
          {...(inputProps['aria-label'] && inputProps['aria-labelledby'] === undefined
            ? { 'aria-labelledby': undefined }
            : {})}
          ref={ref}
          className="text-control pr-14"
        />
        <div className="absolute right-1 flex gap-0.5">
          <NumberField.Decrement
            aria-label={`Decrease ${label}`}
            render={
              <IconButton
                label={`Decrease ${label}`}
                tooltip={null}
                className="disabled:cursor-not-allowed disabled:opacity-35"
              >
                −
              </IconButton>
            }
          >
            −
          </NumberField.Decrement>
          <NumberField.Increment
            aria-label={`Increase ${label}`}
            render={
              <IconButton
                label={`Increase ${label}`}
                tooltip={null}
                className="disabled:cursor-not-allowed disabled:opacity-35"
              >
                +
              </IconButton>
            }
          >
            +
          </NumberField.Increment>
        </div>
      </NumberField.Group>
    </NumberField.Root>
  )
}

/** A labelled control, or a non-associating heading for grouped choices and facts. */
export function Field({
  label,
  control = false,
  labelExtra,
  className = '',
  helper,
  wrong,
  children,
}: {
  label: string
  /** Associate a single Input; groups and facts keep the non-associating layout. */
  control?: boolean
  /** Actions beside the label, never part of the control's accessible name. */
  labelExtra?: ReactNode
  className?: string
  helper?: string
  /** The helper is a problem rather than an aside. */
  wrong?: boolean
  children: ReactNode
}) {
  if (control) {
    return (
      <BaseField.Root className={`field ${className}`} invalid={wrong}>
        {labelExtra === undefined ? (
          <BaseField.Label>{label}</BaseField.Label>
        ) : (
          <div className="flex items-center gap-2">
            <BaseField.Label>{label}</BaseField.Label>
            {labelExtra}
          </div>
        )}
        <div className="grid gap-1.5 tracking-normal normal-case">{children}</div>
        {helper === undefined ? null : wrong ? (
          <BaseField.Error
            match
            className="font-mono text-2xs tracking-normal text-bad-ink normal-case"
          >
            {helper}
          </BaseField.Error>
        ) : (
          <BaseField.Description className="font-mono text-2xs tracking-normal text-faint normal-case">
            {helper}
          </BaseField.Description>
        )}
      </BaseField.Root>
    )
  }
  return (
    // Not a <label>, deliberately. What goes inside is whatever the screen
    // passes — an input, a radio group, a read-only value — and a label that
    // wraps a group of radios labels none of them. Each control carries its own
    // accessible name instead, and this supplies the heading, the layout and
    // the line underneath.
    <div className={`field ${className}`}>
      {labelExtra === undefined ? (
        <span aria-hidden="true">{label}</span>
      ) : (
        <div className="flex items-center gap-2">
          <span aria-hidden="true">{label}</span>
          {labelExtra}
        </div>
      )}
      {/*
        The label is the only uppercase thing here. `.field` sets that for the
        whole block — which is right when the block is a label and an input,
        because the input resets it — and wrong the moment the content is
        anything else. A repository shouted at you in capitals is not a
        repository you can read.
      */}
      <div className="grid gap-1.5 tracking-normal normal-case">{children}</div>
      {helper === undefined ? null : (
        <span
          className={`font-mono text-2xs tracking-normal normal-case
            ${wrong ? 'text-bad-ink' : 'text-faint'}`}
        >
          {helper}
        </span>
      )}
    </div>
  )
}

/**
 * One labelled switch, with a note under it when the label alone does not name
 * what it turns on: the "Integrations" rows in the new-topic dialog, the card titles on the topic dashboard, the storage defaults.
 *
 * Base UI's switch underneath: the track is a button with `role="switch"`,
 * named by the label beside it, so it is reachable by Space and by the label's
 * text. A switch and never a checkbox — these turn a thing on rather than
 * selecting it, and one grammar for all of them is the point.
 */
export function Switch({
  name,
  label,
  note,
  checked,
  disabled = false,
  onChange,
}: {
  /** A stable id for the tests that address the row; generated when absent. */
  name?: string
  label: string
  note?: string
  checked: boolean
  disabled?: boolean
  onChange: (checked: boolean) => void
}) {
  const generated = useId()
  const id = name === undefined ? generated : `switch-${name}`

  return (
    <div className="flex min-w-0 items-start gap-2.5">
      <BaseSwitch.Root
        id={id}
        name={name}
        checked={checked}
        disabled={disabled}
        onCheckedChange={onChange}
        aria-describedby={note === undefined ? undefined : `${id}-note`}
        className="relative mt-0.5 h-4 w-7 shrink-0 cursor-pointer rounded-full border border-line-2
          bg-surface outline-none focus-visible:ring-1 focus-visible:ring-accent
          data-[checked]:border-accent data-[checked]:bg-accent data-disabled:cursor-default
          data-disabled:opacity-45"
      >
        <BaseSwitch.Thumb
          className="absolute top-px left-px size-3 rounded-full bg-ink-3
            data-[checked]:translate-x-3 data-[checked]:bg-on-accent"
        />
      </BaseSwitch.Root>
      {/*
        The note stands beside the label rather than inside it: a label's text
        is the control's name, and a note reading "a directory, not a project"
        would name this switch for every query that asks for "Directory".
      */}
      <div className="grid min-w-0 gap-0.5">
        <label
          htmlFor={id}
          className={`min-w-0 cursor-pointer text-sm ${disabled ? 'text-faint' : 'text-ink'}`}
        >
          {label}
        </label>
        {note === undefined ? null : (
          <span id={`${id}-note`} className="font-mono text-2xs text-faint">
            {note}
          </span>
        )}
      </div>
    </div>
  )
}
