import type { ComponentPropsWithoutRef, ReactNode } from 'react'
import { SandboxIcon } from './icons.tsx'
import { Details, type DetailsCommand } from './kit.tsx'
import { Tooltip } from './tooltip.tsx'

/**
 * What a settings section is made of: one card, rows inside it.
 *
 * A row states one fact and carries the control that changes it, at the
 * right-hand end: a status dot only where there is a state to report, the
 * fact on the first line, whatever qualifies it on a fainter second, and the
 * actions beside them. The Relay section is the first on this shape; the
 * sections that follow it take the same rows rather than a layout of their own.
 */

/** The bordered box a section's rows sit in. */
export function Card({ children }: { children: ReactNode }) {
  return <div className="overflow-hidden rounded-lg border border-line bg-card">{children}</div>
}

/** The states a dot can report. Anything without one has no dot. */
export type Dot = 'running' | 'waiting' | 'bad' | 'idle'

export function Row({
  dot,
  line,
  note,
  noteTone = 'faint',
  actions,
  reach,
  sub = false,
  ...rest
}: {
  dot?: Dot
  /**
   * Whether this row is one of the things the row above it counted: a stored
   * credential under "2 registries", a node under the logging switch. Indented
   * and on the surface behind the card, so that the count and its members do
   * not read as siblings.
   */
  sub?: boolean
  /** The fact. */
  line: ReactNode
  /** What qualifies it. */
  note?: ReactNode
  noteTone?: 'faint' | 'bad'
  /** The controls, at the right-hand end. */
  actions?: ReactNode
  /** The sandbox mark after the controls, for a row that reaches fewer topics than its section. */
  reach?: Reach
  // `role` and `aria-*` for a row that is a status a spec reads out.
} & Omit<ComponentPropsWithoutRef<'div'>, 'children' | 'className'>) {
  return (
    <div
      className={`flex flex-wrap items-center gap-3 border-t border-line px-3 py-2.5 first:border-t-0
        ${sub ? 'bg-surface pl-9' : ''}`}
      {...rest}
    >
      {dot === undefined ? null : <span className="dot" data-choice={dot} aria-hidden="true" />}
      <div className="min-w-0 flex-1 font-mono">
        <span className="block break-words text-xs text-ink-2">{line}</span>
        {note === undefined ? null : (
          <span
            className={`block text-2xs wrap-anywhere ${noteTone === 'bad' ? 'text-bad-ink' : 'text-faint'}`}
          >
            {note}
          </span>
        )}
      </div>
      {actions}
      {reach === undefined ? null : <ReachMark reach={reach} />}
    </div>
  )
}

/**
 * What a control that saves on change says while the write is in flight, and
 * nothing once it has landed: a "Saved" beside an autosaving control is a word
 * the operator reads on every visit and learns nothing from.
 */
export function Saving({ busy }: { busy: boolean }) {
  return (
    <span role="status" className="font-mono text-2xs text-dim">
      {busy ? 'Saving…' : null}
    </span>
  )
}

/**
 * What a setting reaches. A setting that reaches topics names them, and the
 * string is the sandbox mark's tooltip. A setting that reaches no topic names
 * what it does reach instead: the hub, or this browser.
 */
export type Reach = { sandbox: string } | 'hub' | 'browser'

/** The mark at the right-hand end of a heading or a row, saying what a setting reaches. */
export function ReachMark({ reach }: { reach: Reach }) {
  if (typeof reach === 'string') {
    const label = reach === 'hub' ? 'Hub only' : 'This browser only'
    return (
      <Tooltip content={label}>
        <span
          role="img"
          aria-label={label}
          className="w-12 shrink-0 text-right font-mono text-2xs text-faint"
        >
          {reach}
        </span>
      </Tooltip>
    )
  }
  return (
    <Tooltip content={reach.sandbox}>
      <span
        role="img"
        aria-label={reach.sandbox}
        className="grid size-5 shrink-0 place-items-center text-dim"
      >
        <SandboxIcon />
      </span>
    </Tooltip>
  )
}

/** What a heading's ⓘ says: a sentence or two, the commands, the page. */
export interface About {
  text: ReactNode
  commands?: DetailsCommand[]
  docs?: string
}

/** A page under `docs/`, as published. The hub is a static bundle; the docs are public pages. */
export function docsUrl(page: string): string {
  return `https://github.com/SvenAndBits/distributed-sbx/blob/main/docs/${page}`
}

/**
 * A settings section's heading: its name, the ⓘ with what the section does,
 * the section's own controls, and the reach mark at the end.
 */
export function SectionHeading({
  title,
  about,
  reach,
  actions,
}: {
  title: string
  about: About
  reach: Reach
  actions?: ReactNode
}) {
  return (
    <div className="flex min-h-7 items-center gap-2">
      <h3 className="text-sm font-medium">{title}</h3>
      <Details
        about={title}
        title={title}
        align="start"
        commands={about.commands}
        docs={
          about.docs === undefined
            ? undefined
            : { label: `docs/${about.docs}`, href: docsUrl(about.docs) }
        }
      >
        {about.text}
      </Details>
      <span className="grow" />
      {actions}
      <ReachMark reach={reach} />
    </div>
  )
}
