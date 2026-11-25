// @vitest-environment jsdom
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { chooseFormats, clock, type Formats, formats, number, stamp, when } from './format.ts'

const H24: Formats = { date: 'iso', time: 'h24', number: 'comma-dot' }

afterEach(() => {
  vi.restoreAllMocks()
  chooseFormats({ date: 'system', time: 'system', number: 'system' })
  localStorage.clear()
})

describe('a moment in a table column', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-09-06T12:00:00Z'))
    chooseFormats(H24)
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('says the day, the month and the time inside the current year', () => {
    // Built from local parts so the assertion is about the format rather than
    // about the timezone the test happens to run in.
    const at = new Date(2026, 8, 6, 10, 12)
    expect(stamp(at.toISOString())).toBe('06 Sep 10:12')
  })

  it('pads the day and the time, so the varying field starts in one place', () => {
    expect(stamp(new Date(2026, 0, 1, 9, 5).toISOString())).toBe('01 Jan 09:05')
    expect(stamp(new Date(2026, 11, 31, 23, 59).toISOString())).toBe('31 Dec 23:59')
    // Seven characters before the field that differs between rows, whether
    // that field is a time or a year — which is the whole of the alignment.
    for (const at of [new Date(2026, 0, 1, 9, 5), new Date(2025, 8, 6, 10, 12)]) {
      expect(stamp(at.toISOString()).slice(0, 7)).toMatch(/^\d{2} [A-Z][a-z]{2} $/)
    }
  })

  it('spends the last field on the year once the year is not this one', () => {
    expect(stamp(new Date(2025, 8, 6, 10, 12).toISOString())).toBe('06 Sep 2025')
    expect(stamp(new Date(2027, 1, 3, 0, 0).toISOString())).toBe('03 Feb 2027')
  })

  it('follows the 12-hour clock with a padded hour, and ignores the date order', () => {
    chooseFormats({ date: 'dmy-dot', time: 'h12', number: 'system' })
    expect(stamp(new Date(2026, 8, 6, 14, 12).toISOString())).toBe('06 Sep 02:12 PM')
    expect(stamp(new Date(2026, 8, 6, 0, 5).toISOString())).toBe('06 Sep 12:05 AM')
    expect(stamp(new Date(2026, 8, 6, 12, 0).toISOString())).toBe('06 Sep 12:00 PM')
  })
})

describe('a moment in full', () => {
  const at = new Date(2026, 9, 3, 14, 5, 9).toISOString()

  it.each([
    [{ date: 'dmy-dot', time: 'h24' }, '03.10.2026 14:05:09'],
    [{ date: 'dmy-slash', time: 'h24' }, '03/10/2026 14:05:09'],
    [{ date: 'mdy', time: 'h12' }, '10/03/2026 2:05:09 PM'],
    [{ date: 'iso', time: 'h24' }, '2026-10-03 14:05:09'],
  ] as const)('formats %o as %s', (choice, expected) => {
    chooseFormats({ ...choice, number: 'system' })
    expect(when(at)).toBe(expected)
    expect(clock(at)).toBe(expected.slice(expected.indexOf(' ') + 1))
  })
})

it('writes midnight and noon as 12 on a 12-hour clock, with an unpadded hour', () => {
  chooseFormats({ date: 'iso', time: 'h12', number: 'system' })
  expect(when(new Date(2026, 9, 3, 0, 5, 9).toISOString())).toBe('2026-10-03 12:05:09 AM')
  expect(clock(new Date(2026, 9, 3, 12, 0, 0).getTime())).toBe('12:00:00 PM')
  expect(clock(new Date(2026, 9, 3, 9, 7, 1).getTime())).toBe('9:07:01 AM')
})

describe('numbers', () => {
  it.each([
    ['comma-dot', '1,234,567.5'],
    ['dot-comma', '1.234.567,5'],
    ['space-comma', '1 234 567,5'],
    ['apostrophe-dot', '1’234’567.5'],
  ] as const)('separates %s', (choice, expected) => {
    chooseFormats({ date: 'system', time: 'system', number: choice })
    expect(number(1_234_567.5, 1)).toBe(expected)
  })

  it('keeps fixed digits and drops optional zeros', () => {
    chooseFormats(H24)
    expect(number(1.5, 1)).toBe('1.5')
    expect(number(2, 1)).toBe('2.0')
    expect(number(2, 0, 2)).toBe('2')
    expect(number(2.345, 0, 2)).toBe('2.35')
    expect(number(9.6)).toBe('10')
  })
})

/**
 * System, under a browser locale the runner does not have: the module reads
 * the locale once as it loads, so each case loads it afresh.
 */
describe('System formats', () => {
  async function loadedUnder(locale: string) {
    const real = Intl.DateTimeFormat.prototype.resolvedOptions
    // The first question the module asks is the browser's locale.
    vi.spyOn(Intl.DateTimeFormat.prototype, 'resolvedOptions').mockImplementationOnce(function (
      this: Intl.DateTimeFormat,
    ) {
      return { ...real.call(this), locale }
    })
    vi.resetModules()
    const loaded = await import('./format.ts')
    vi.restoreAllMocks()
    loaded.chooseFormats({ date: 'system', time: 'system', number: 'system' })
    return loaded
  }

  it('takes the separators and the date order from the browser', async () => {
    const de = await loadedUnder('de-DE')
    expect(de.number(1234.5, 1)).toBe('1.234,5')
    expect(de.systemExamples(new Date(2026, 9, 3)).date).toBe('03.10.2026')
    expect(de.clock(new Date(2026, 9, 3, 14, 5, 9).getTime())).toBe('14:05:09')
  })

  it('takes the 12-hour clock from a browser that uses one', async () => {
    const us = await loadedUnder('en-US')
    expect(us.clock(new Date(2026, 9, 3, 14, 5, 9).getTime())).toBe('2:05:09 PM')
    expect(us.systemExamples(new Date(2026, 9, 3)).date).toBe('10/03/2026')
    expect(us.systemExamples(new Date(2026, 9, 3)).time).toBe('2:05 PM')
  })

  it('writes Latin digits and Gregorian years whatever the browser numbers with', async () => {
    const ar = await loadedUnder('ar-EG')
    expect(ar.number(1234.5, 1)).toMatch(/^1\D?234\D5$/)
    expect(ar.when(new Date(2026, 9, 3, 14, 5, 9).toISOString())).toMatch(/2026/)
    const th = await loadedUnder('th-TH')
    expect(th.when(new Date(2026, 9, 3, 14, 5, 9).toISOString())).toMatch(/2026/)
  })
})

describe('the stored choice', () => {
  it('is written on every change and read back on the next load', async () => {
    expect(chooseFormats(H24)).toBeUndefined()
    expect(JSON.parse(localStorage.getItem('distributed.formats') ?? '')).toEqual(H24)

    vi.resetModules()
    const fresh = await import('./format.ts')
    expect(fresh.formats()).toEqual(H24)
  })

  it('reads an unknown option or an unreadable value as System', async () => {
    localStorage.setItem(
      'distributed.formats',
      JSON.stringify({ date: 'retired', time: 'h12', number: 7 }),
    )
    vi.resetModules()
    expect((await import('./format.ts')).formats()).toEqual({
      date: 'system',
      time: 'h12',
      number: 'system',
    })

    for (const unreadable of ['{not json', 'null', '[]', '"h12"']) {
      localStorage.setItem('distributed.formats', unreadable)
      vi.resetModules()
      expect((await import('./format.ts')).formats()).toEqual({
        date: 'system',
        time: 'system',
        number: 'system',
      })
    }
  })

  it('applies a choice it could not save, and says why', () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('quota exceeded')
    })
    expect(chooseFormats(H24)).toBe('Could not save formats: quota exceeded')
    expect(formats()).toEqual(H24)
  })
})

/**
 * The setting reaches every value only while nothing else in the hub formats
 * one: a `toLocaleString` or `toFixed` anywhere else is a value it misses.
 */
describe('formatting outside this module', () => {
  const root = join(import.meta.dirname, '..')
  const sources = (dir: string): string[] =>
    readdirSync(dir).flatMap((name) => {
      const path = join(dir, name)
      if (statSync(path).isDirectory()) return sources(path)
      return /\.tsx?$/.test(name) && !/\.test\.tsx?$/.test(name) ? [path] : []
    })

  it('does not exist', () => {
    const files = sources(root)
    expect(files.length).toBeGreaterThan(50)
    const offenders = files
      .filter((path) => !path.endsWith(join('ui', 'format.ts')))
      .filter((path) =>
        /\.toLocale(Date|Time)?String\(|\.toFixed\(|\bIntl\./.test(readFileSync(path, 'utf8')),
      )
      .map((path) => path.slice(root.length + 1))
    expect(offenders).toEqual([])
  })
})
