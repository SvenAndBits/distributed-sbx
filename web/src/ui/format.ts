import { useSyncExternalStore } from 'react'

/**
 * Every date, time and number the hub shows, in the formats the operator chose.
 *
 * Every timestamp on the wire is RFC 3339 in UTC, because that is the only
 * thing two machines can agree on. Nothing an operator reads is: they are
 * looking at their own screen, in their own timezone, in the date order, clock
 * and digit separators they picked in Settings › Formats. The words stay
 * English; only those three things move.
 *
 * The choice lives in `localStorage`, which belongs to one origin. The desktop
 * app gives every hub profile an origin of its own, so each profile keeps its
 * own formats. `System` in any field is what the browser's locale says, written
 * with Latin digits and the Gregorian calendar.
 *
 * Nothing outside this file calls `toLocaleString`, `toFixed` or `Intl`, and a
 * test holds the rest of `src/` to that. A quantity interpolated as it is
 * passes that test, so a count that can reach four digits goes through
 * `number` by hand.
 *
 * **There are four date formats, one per way a timestamp is read, and a screen
 * that needs a date picks one of them rather than writing a fifth.**
 *
 * - `when` — read once, in full: a fact in a details panel or a tooltip.
 * - `ago` — how long ago, for a list that is scanned rather than read.
 * - `stamp` — a date in a table column, where every row carries one and they
 *   are compared down the column rather than read one at a time.
 *
 * `clock` is the time of day alone, for a chart whose points are all today.
 */

export type DateFormat = 'system' | 'dmy-dot' | 'dmy-slash' | 'mdy' | 'iso'
export type TimeFormat = 'system' | 'h24' | 'h12'
export type NumberFormat = 'system' | 'comma-dot' | 'dot-comma' | 'space-comma' | 'apostrophe-dot'

export interface Formats {
  date: DateFormat
  time: TimeFormat
  number: NumberFormat
}

export const DATE_FORMATS: DateFormat[] = ['system', 'dmy-dot', 'dmy-slash', 'mdy', 'iso']
export const TIME_FORMATS: TimeFormat[] = ['system', 'h24', 'h12']
export const NUMBER_FORMATS: NumberFormat[] = [
  'system',
  'comma-dot',
  'dot-comma',
  'space-comma',
  'apostrophe-dot',
]

/**
 * The digit-group and decimal separators of each number format. Written out
 * rather than borrowed from a locale: the engines disagree on some of them,
 * such as the Swiss group mark, and the option's label promises one.
 */
const SEPARATORS: Record<Exclude<NumberFormat, 'system'>, { group: string; decimal: string }> = {
  'comma-dot': { group: ',', decimal: '.' },
  'dot-comma': { group: '.', decimal: ',' },
  'space-comma': { group: '\u202f', decimal: ',' },
  'apostrophe-dot': { group: '’', decimal: '.' },
}

/**
 * The browser's locale with Latin digits and the Gregorian calendar, for the
 * System options: the hub's text is English, so System takes the browser's
 * order and separators but not its numerals or calendar.
 */
const SYSTEM_LOCALE = new Intl.Locale(new Intl.DateTimeFormat().resolvedOptions().locale, {
  numberingSystem: 'latn',
  calendar: 'gregory',
}).toString()

/**
 * The browser's own date, kept: a listing formats a date per row, and a fresh
 * `toLocaleDateString` with a locale costs about twenty times a kept formatter.
 */
const SYSTEM_DATE = new Intl.DateTimeFormat(SYSTEM_LOCALE, {
  year: 'numeric',
  month: '2-digit',
  day: '2-digit',
})

/** Whether the browser's locale writes a 12-hour clock, asked once. */
const SYSTEM_TWELVE_HOUR = ['h11', 'h12'].includes(
  new Intl.DateTimeFormat(SYSTEM_LOCALE, { hour: 'numeric' }).resolvedOptions().hourCycle ?? '',
)

const KEY = 'distributed.formats'
const SYSTEM: Formats = { date: 'system', time: 'system', number: 'system' }

let chosen: Formats = stored()
const watchers = new Set<() => void>()

/** The formats in effect. */
export function formats(): Formats {
  return chosen
}

/**
 * Formats every later value with `next`, here and in every later visit. Answers
 * why the choice could not be kept, or nothing: a failed write still applies
 * `next` to this page, and only the next visit starts from the stored value.
 */
export function chooseFormats(next: Formats): string | undefined {
  chosen = next
  for (const watcher of watchers) watcher()
  try {
    localStorage.setItem(KEY, JSON.stringify(next))
    return undefined
  } catch (error) {
    return `Could not save formats: ${error instanceof Error ? error.message : String(error)}`
  }
}

/** The formats, for a component that has to redraw when they change. */
export function useFormats(): Formats {
  return useSyncExternalStore(watch, formats)
}

/**
 * Tells `listener` about a change made here, or in another window of the same
 * profile, which shares this origin's storage. One storage listener serves
 * every watcher, so a change is read once and every watcher sees the same value.
 */
function watch(listener: () => void): () => void {
  if (watchers.size === 0) {
    // Nobody listened while no screen was subscribed, so a change another
    // window made meanwhile is read now.
    chosen = stored()
    window.addEventListener('storage', elsewhere)
  }
  watchers.add(listener)
  return () => {
    watchers.delete(listener)
    if (watchers.size === 0) window.removeEventListener('storage', elsewhere)
  }
}

function elsewhere(event: StorageEvent): void {
  // A null key is another window clearing the whole store, this value with it.
  if (event.key !== KEY && event.key !== null) return
  chosen = stored()
  for (const watcher of watchers) watcher()
}

function stored(): Formats {
  let saved: unknown
  try {
    saved = JSON.parse(localStorage.getItem(KEY) ?? '{}')
  } catch {
    // Disk integrity: storage switched off, or text this module did not
    // write. The hub still draws, in the browser's formats.
    return SYSTEM
  }
  // Disk integrity: JSON this module did not write, such as `null` or a list.
  if (typeof saved !== 'object' || saved === null || Array.isArray(saved)) return SYSTEM

  const fields: Partial<Record<keyof Formats, unknown>> = saved

  return {
    date: pick(DATE_FORMATS, fields.date),
    time: pick(TIME_FORMATS, fields.time),
    number: pick(NUMBER_FORMATS, fields.number),
  }
}

/**
 * The stored option, or System. Version handling: a field holding an option a
 * later release removed, or no field at all, reads as System rather than as a
 * choice nothing can format with.
 */
function pick<T extends string>(options: T[], value: unknown): T {
  return options.find((option) => option === value) ?? (options[0] as T)
}

/**
 * A number with the chosen separators: `fixed` fraction digits always, up to
 * `upTo` when the value has them.
 */
export function number(value: number, fixed = 0, upTo = fixed): string {
  if (chosen.number === 'system') return formatter(SYSTEM_LOCALE, fixed, upTo).format(value)
  const { group, decimal } = SEPARATORS[chosen.number]

  return formatter('en-US', fixed, upTo)
    .formatToParts(value)
    .map((part) => (part.type === 'group' ? group : part.type === 'decimal' ? decimal : part.value))
    .join('')
}

/**
 * The number formatters in use, kept: a file listing or a process table formats
 * a number per row on every redraw, and building one is the expensive part.
 */
const formatters = new Map<string, Intl.NumberFormat>()

function formatter(locale: string, fixed: number, upTo: number): Intl.NumberFormat {
  const key = `${locale} ${fixed} ${upTo}`
  let kept = formatters.get(key)
  if (kept === undefined) {
    kept = new Intl.NumberFormat(locale, {
      minimumFractionDigits: fixed,
      maximumFractionDigits: upTo,
    })
    formatters.set(key, kept)
  }

  return kept
}

/** Whether times are on a 12-hour clock: the choice, or the browser's locale for System. */
function twelveHour(): boolean {
  return chosen.time === 'system' ? SYSTEM_TWELVE_HOUR : chosen.time === 'h12'
}

/**
 * What System means in each field on this browser, for the labels of the
 * System options: the date of `at`, 14:05 on its clock, and 1234.5.
 */
export function systemExamples(at: Date): Record<keyof Formats, string> {
  return {
    date: SYSTEM_DATE.format(at),
    time: SYSTEM_TWELVE_HOUR ? '2:05 PM' : '14:05',
    number: formatter(SYSTEM_LOCALE, 0, 1).format(1234.5),
  }
}

function pad(value: number): string {
  return String(value).padStart(2, '0')
}

/**
 * The time of day. `padded` keeps a 12-hour hour at two digits, for a column
 * whose rows must line up.
 */
function timeOf(at: Date, seconds: boolean, padded: boolean): string {
  const rest = `:${pad(at.getMinutes())}${seconds ? `:${pad(at.getSeconds())}` : ''}`
  if (!twelveHour()) return `${pad(at.getHours())}${rest}`
  const hour = at.getHours() % 12 || 12

  return `${padded ? pad(hour) : hour}${rest} ${at.getHours() < 12 ? 'AM' : 'PM'}`
}

/** A date as its fields and the separators between them, in reading order. */
type DayPart = { field: 'day' | 'month' | 'year' } | { literal: string }

const D: DayPart = { field: 'day' }
const M: DayPart = { field: 'month' }
const Y: DayPart = { field: 'year' }
const LAYOUTS: Record<Exclude<DateFormat, 'system'>, DayPart[]> = {
  'dmy-dot': [D, { literal: '.' }, M, { literal: '.' }, Y],
  'dmy-slash': [D, { literal: '/' }, M, { literal: '/' }, Y],
  mdy: [M, { literal: '/' }, D, { literal: '/' }, Y],
  iso: [Y, { literal: '-' }, M, { literal: '-' }, D],
}

/** A day in a chosen order, with the day and month at two digits. */
function laidOut(order: keyof typeof LAYOUTS, year: number, month: number, day: number): string {
  return LAYOUTS[order]
    .map((part) =>
      'literal' in part
        ? part.literal
        : part.field === 'year'
          ? String(year)
          : pad(part.field === 'month' ? month : day),
    )
    .join('')
}

/** The calendar date in the chosen order. */
function dateOf(at: Date): string {
  if (chosen.date === 'system') return SYSTEM_DATE.format(at)

  return laidOut(chosen.date, at.getFullYear(), at.getMonth() + 1, at.getDate())
}

/** A moment, in full, in the reader's own timezone. For facts you read once. */
export function when(timestamp: string): string {
  const at = new Date(timestamp)

  return `${dateOf(at)} ${timeOf(at, true, false)}`
}

/** The time of day of a moment, with seconds. */
export function clock(timestamp: string | number): string {
  return timeOf(new Date(timestamp), true, false)
}

/**
 * How long ago, in the terms a list needs: this is scanned, not read, so it is
 * two characters wherever two will do.
 */
export function ago(timestamp: string): string {
  const seconds = Math.max(0, (Date.now() - new Date(timestamp).getTime()) / 1000)

  if (seconds < 60) return 'now'
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m`
  if (seconds < 86400) return `${Math.floor(seconds / 3600)}h`

  return `${number(Math.floor(seconds / 86400))}d`
}

/**
 * A moment in a table column: `06 Sep 10:12` (`06 Sep 10:12 AM` on a 12-hour
 * clock) inside the current year, `06 Sep 2025` outside it.
 *
 * A column of dates is read downwards, so what varies between rows is what
 * should be at the end of each: within a year that is the time of day, and
 * across years it is the year. Neither can be dropped for the other — a file
 * listing holds both something written this morning and something written
 * three years ago — so the older row spends its last field on the year rather
 * than on a minute nobody is going to compare.
 *
 * Every one of these opens with the same seven characters — a two-digit day,
 * a space, a three-letter month, a space — which is the other half of being
 * read downwards: the field that varies starts in the same place on every row
 * whether it is a time or a year. That is why the day is padded like the hour,
 * and why the date order setting does not reach this format: a column whose
 * rows change shape no longer lines up. The clock setting does, with a
 * 12-hour hour padded for the same reason. The cell carrying one asks for
 * `tabular-nums` to finish the job. The full timestamp is `when`, which is
 * what such a cell puts in its title.
 */
export function stamp(timestamp: string): string {
  const at = new Date(timestamp)
  const day = pad(at.getDate())
  const month = MONTHS.slice(at.getMonth() * 3, at.getMonth() * 3 + 3)
  if (at.getFullYear() !== new Date().getFullYear()) {
    return `${day} ${month} ${at.getFullYear()}`
  }

  return `${day} ${month} ${timeOf(at, false, true)}`
}

/**
 * The month names `stamp` uses, three characters each, sliced rather than
 * indexed: `slice` answers a string for any argument, so there is no absent
 * element to have an opinion about and no fallback pretending to defend
 * against one.
 */
const MONTHS = 'JanFebMarAprMayJunJulAugSepOctNovDec'
