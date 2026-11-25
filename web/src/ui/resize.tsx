import { createContext, type ReactNode, useContext, useRef, useState } from 'react'
import { Group, Panel, type PanelImperativeHandle, Separator } from 'react-resizable-panels'

import {
  DEFAULTS,
  MAX,
  MIN,
  remPx,
  type Side,
  storedWidth,
  storeWidth,
  TERMINAL_MIN,
} from './widths.ts'

/**
 * The resizable columns of the Hub screen.
 *
 * The dragging, the keyboard and the clamps are `react-resizable-panels`',
 * which is what shadcn's Resizable is composed on. What is here is this app's
 * part of it: which columns there are, what they may not go under, what an
 * operator's browser remembers about them, and what they are painted like.
 *
 * Below `lg` there is nothing beside anything to move. That is done in CSS, on
 * this same tree, rather than by replacing the group: the terminal retains its
 * state across the breakpoint. The narrow layout is
 * four `!important` rules that beat the inline styles the library writes —
 * `display: contents` on both of a panel's wrappers, which takes their boxes
 * out of the layout and leaves the contents as children of a stack.
 */

/**
 * What the three parts of this file say to each other.
 *
 * A panel is told to resize by a handle that is its sibling, and its width is
 * read when the *group* says a gesture has finished — neither of which is a
 * parent-to-child call, so both are put where all three can reach them.
 *
 * `moving` is which handle the operator has hold of, written by the handle on
 * the press or the key that starts a change. The library says *that* a layout
 * change was a gesture; this says which side asked for it.
 */
interface Splitter {
  panels: Map<Side, PanelImperativeHandle>
  moving: { current: Side | undefined }
}

// The default is what `createContext` insists on and nothing reads: a column
// and a handle are only ever rendered inside `Columns`, which always provides.
const Held = createContext<Splitter>({
  panels: new Map(),
  moving: { current: undefined },
})

/**
 * What turns the row into a stack below `lg`, and why each rule is `!`:
 * `flex-direction`, `overflow` and a panel's `display` are all written as
 * inline styles by the library, and an inline style is not something a class
 * can outrank any other way. The library's own layout still runs at these
 * widths — it just has no boxes to size, because both wrappers are
 * `display: contents`.
 */
const STACKED = `max-lg:flex-col! max-lg:overflow-y-auto!
  max-lg:[&>[data-panel]]:contents! max-lg:[&>[data-panel]>*]:contents!`

/** The whole row. `flex-1` and no height of its own, so the header keeps its. */
export function Columns({ children }: { children: ReactNode }): ReactNode {
  const held = useRef<Splitter>({
    panels: new Map(),
    moving: { current: undefined },
  }).current

  return (
    <Held.Provider value={held}>
      <Group
        className={`min-h-0 flex-1 ${STACKED}`}
        // The group writes `height: 100%`, which in this column would be the
        // window's height and not what is left under the header. Its own style
        // prop is the only way past that, and it is applied over the default.
        style={{ height: 'auto' }}
        onLayoutChanged={(_, meta) => {
          // Only what the operator did. The same callback reports the window
          // being resized, and a narrow window is not a request.
          if (!meta.isUserInteraction) return

          // And only the side whose own handle they had hold of. A drag can
          // push the far column along — right to its floor, once the middle
          // one is at its reserve — and that is this window's answer rather
          // than an answer about how wide that column should be. Write it
          // down and the laptop somebody opened in a hotel becomes the last
          // word on a width they set at their desk.
          for (const [side, panel] of held.panels) {
            if (side !== held.moving.current) continue

            storeWidth(side, panel.getSize().inPixels / remPx())
          }
        }}
      >
        {children}
      </Group>
    </Held.Provider>
  )
}

/** A sidebar: remembered, resizable, and held between the two clamps. */
export function Column({ side, children }: { side: Side; children: ReactNode }): ReactNode {
  const { panels } = useContext(Held)
  // Read once. `defaultSize` is a prop the library watches, and this module
  // writes the storage it comes from — so a value re-read after every drag
  // would hand the panel a new default in the middle of the gesture that made
  // it.
  const [initial] = useState(() => storedWidth(side))

  return (
    <Panel
      id={side}
      defaultSize={`${initial}rem`}
      minSize={`${MIN}rem`}
      maxSize={`${MAX}rem`}
      // A window that gets wider gives the room to the terminal. A sidebar is
      // as wide as the operator dragged it, in rem, not a share of the screen.
      groupResizeBehavior="preserve-pixel-size"
      panelRef={(panel) => {
        if (panel === null) panels.delete(side)
        else panels.set(side, panel)
      }}
      style={PANE}
    >
      {children}
    </Panel>
  )
}

/**
 * The main panel, which takes whatever the fixed-width columns leave and never
 * drops under its reserve. It gives up width when the window grows or shrinks,
 * which every group needs exactly one of.
 */
export function Middle({
  stacked = false,
  children,
}: {
  stacked?: boolean
  children: ReactNode
}): ReactNode {
  return (
    <Panel
      id="terminal"
      minSize={`${TERMINAL_MIN}rem`}
      style={stacked ? { ...PANE, flexDirection: 'column' } : PANE}
    >
      {children}
    </Panel>
  )
}

/**
 * The handle between a remembered column and the group's main panel.
 *
 * ARIA's window splitter, made by the library: `role="separator"`, focusable,
 * with a value, arrows to move it, Home and End to the ends of its travel. The
 * double click is ours, because "the default" here means the width this app
 * ships with rather than the width this browser last remembered — and an
 * imperative resize is not a gesture, so it is written down by hand.
 */
export function ResizeHandle({ side }: { side: Side }): ReactNode {
  const { panels, moving } = useContext(Held)
  // Whatever happens next to the layout, this side is the one that asked for
  // it. Both are what the library itself listens for — a press on a handle and
  // a key while it has focus are the only two things it calls a gesture — and
  // React's own listener runs before the document's, on the same event.
  const holding = () => {
    moving.current = side
  }

  return (
    <Separator
      aria-label={LABELS[side]}
      onPointerDown={holding}
      onKeyDown={holding}
      disableDoubleClick
      onDoubleClick={() => {
        const panel = panels.get(side)
        // The handle and the panel it names are rendered as siblings, so this
        // is set before a pointer can reach here. Loudly rather than quietly:
        // the line below writes a width down, and a width remembered that was
        // never applied is a defect nobody sees until their next visit.
        if (panel === undefined) throw new Error(`Cannot restore missing ${side} panel`)

        panel.resize(`${DEFAULTS[side]}rem`)
        storeWidth(side, DEFAULTS[side])
      }}
      // `data-separator` is the library's own state, and `hover` is the one
      // worth taking from it: it is true across the whole hit region the
      // library will actually accept a press in, which is wider than the six
      // pixels this is drawn as. `active` is a drag in progress. The keyboard
      // is left to `:focus-visible`, so a handle the pointer just let go of
      // does not stay lit — the library focuses it on press, deliberately.
      className="-mx-0.75 z-10 w-1.5 cursor-col-resize bg-transparent transition-colors
        outline-none focus-visible:bg-accent data-[separator=active]:bg-accent
        data-[separator=hover]:bg-line-2 max-lg:hidden"
    />
  )
}

/**
 * What a panel's own box is. The library puts the class name on an inner
 * element and gives it `overflow: auto`; the columns each scroll their own
 * insides, so this hands that back and lets the column fill the panel.
 */
const PANE = { display: 'flex', overflow: 'hidden' } as const

const LABELS: Record<Side, string> = {
  sidebar: 'Resize the topics sidebar',
  rail: 'Resize the detail rail',
}
