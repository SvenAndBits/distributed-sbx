import type { IBufferCell, Terminal } from '@xterm/headless'

/**
 * A terminal screen reduced to the things two independent emulators can be
 * expected to agree on: what each cell says, and how it is styled.
 *
 * This is the browser half of the terminal. The daemon decides what the screen
 * is and the browser has to arrive at the same answer, so both sides reduce
 * their screen to this shape and the goldens in testdata/terminal are where
 * they meet. The Go side is daemon/pty/grid.go — the two must stay
 * identical, field names and colour spellings included.
 */
export type Grid = {
  cols: number
  rows: number
  lines: Line[]
}

/**
 * One row: its text, plus the styling of any run of cells that is not simply
 * default-on-default.
 *
 * Text is trimmed of trailing blanks, because a terminal cannot tell the
 * difference between a space and an untouched cell and the two emulators fill
 * them at different times.
 */
type Line = {
  text: string
  runs?: Run[]
}

/** A stretch of cells sharing one style. */
type Run = {
  x: number
  len: number
  fg?: string
  bg?: string
  /**
   * A stable subset of SGR attributes, one letter each: b bold, d dim,
   * i italic, u underline, r reverse, s strikethrough.
   */
  attrs?: string
}

/** Reduces a terminal's visible screen to a Grid. */
export const gridOf = (term: Terminal): Grid => {
  const buffer = term.buffer.active
  const lines: Line[] = []

  for (let y = 0; y < term.rows; y++) {
    lines.push(lineOf(term, buffer.getLine(buffer.baseY + y)))
  }

  return { cols: term.cols, rows: term.rows, lines }
}

type BufferLine = ReturnType<Terminal['buffer']['active']['getLine']>

const lineOf = (term: Terminal, line: BufferLine): Line => {
  let text = ''
  const runs: Run[] = []
  let cell: IBufferCell | undefined

  for (let x = 0; x < term.cols; ) {
    cell = line?.getCell(x, cell)
    if (!cell) {
      x++
      continue
    }

    // The trailing half of a wide character is its own cell holding nothing.
    // The character was already emitted by the cell that owns it.
    const width = cell.getWidth()
    if (width === 0) {
      x++
      continue
    }

    text += cell.getChars() || ' '

    const style = describeCell(cell)
    const last = runs.at(-1)
    if (style && last && last.x + last.len === x && sameStyle(last, style)) {
      last.len += width
    } else if (style) {
      runs.push({ x, len: width, ...style })
    }

    x += width
  }

  return runs.length > 0
    ? { text: trimEnd(text), runs }
    : // Matches Go's `omitempty`: a line with no styling has no runs key at all.
      { text: trimEnd(text) }
}

const trimEnd = (s: string) => s.replace(/ +$/, '')

const sameStyle = (a: Run, b: Omit<Run, 'x' | 'len'>) =>
  a.fg === b.fg && a.bg === b.bg && a.attrs === b.attrs

/**
 * Reduces a cell's style to the comparable subset, or undefined when the cell
 * is default-styled — those are left out of the golden entirely.
 */
const describeCell = (cell: IBufferCell): Omit<Run, 'x' | 'len'> | undefined => {
  let attrs = ''
  if (cell.isBold()) attrs += 'b'
  if (cell.isDim()) attrs += 'd'
  if (cell.isItalic()) attrs += 'i'
  if (cell.isInverse()) attrs += 'r'
  if (cell.isStrikethrough()) attrs += 's'
  if (cell.isUnderline()) attrs += 'u'

  const fg = describeColor(cell.isFgDefault(), cell.isFgPalette(), cell.getFgColor())
  const bg = describeColor(cell.isBgDefault(), cell.isBgPalette(), cell.getBgColor())

  if (!fg && !bg && !attrs) return undefined

  const style: Omit<Run, 'x' | 'len'> = {}
  if (fg) style.fg = fg
  if (bg) style.bg = bg
  if (attrs) style.attrs = attrs
  return style
}

/**
 * Names a colour the same way daemon/pty/grid.go does: the default colour
 * is the empty string, palette entries are their index, and anything else is
 * its 24-bit value.
 */
const describeColor = (isDefault: boolean, isPalette: boolean, value: number): string => {
  if (isDefault) return ''
  if (isPalette) return `idx:${value}`
  return `rgb:${value.toString(16).padStart(6, '0')}`
}
