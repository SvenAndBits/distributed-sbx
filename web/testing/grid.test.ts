import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { Terminal } from '@xterm/headless'
import { describe, expect, it } from 'vitest'
import { SCROLLBACK_ROWS } from '../src/ui/terminal.ts'
import { type Grid, gridOf } from './grid.ts'

// The browser half of the terminal fidelity check.
//
// The daemon runs its own VT emulator so it always knows what the screen is,
// and hands a reconnecting client an ANSI reconstruction of it. That only works
// if xterm.js reaches the same screen the daemon believes in — two independent
// emulators, so the only honest way to know is to run real harness output
// through both and diff the result.
//
// The fixtures are recordings of Claude Code, opencode and htop, made with
// daemon/cmd/recordterm. daemon/pty/grid_test.go writes the goldens from
// them; this reads them. Refresh both with `make golden`.

const fixtureDir = fileURLToPath(new URL('../../testdata/terminal', import.meta.url))

// Recordings are made at this size, and replayed at it on both sides.
const cols = 100
const rows = 30

const fixtures = readdirSync(fixtureDir)
  .filter((name) => name.endsWith('.raw'))
  .map((name) => name.slice(0, -'.raw'.length))
  .sort()

const read = (name: string) => new Uint8Array(readFileSync(join(fixtureDir, name)))

const golden = (name: string): Grid =>
  JSON.parse(readFileSync(join(fixtureDir, `${name}.grid.json`), 'utf8'))

const replay = async (input: Uint8Array): Promise<Grid> => {
  const term = new Terminal({ cols, rows, allowProposedApi: true })
  await new Promise<void>((resolve) => term.write(input, resolve))
  return gridOf(term)
}

const replayTerminal = async (input: Uint8Array, before?: string): Promise<Terminal> => {
  const term = new Terminal({ cols, rows, allowProposedApi: true, scrollback: SCROLLBACK_ROWS })
  if (before !== undefined) {
    await new Promise<void>((resolve) => term.write(before, resolve))
  }
  await new Promise<void>((resolve) => term.write(input, resolve))
  return term
}

it('has fixtures to check', () => {
  expect(fixtures.length).toBeGreaterThan(0)
})

describe.each(fixtures)('%s', (name) => {
  // If this fails the two emulators disagree about the recording itself, which
  // means the daemon's idea of the screen is not what a browser would show.
  it('renders to the grid the daemon recorded', async () => {
    expect(await replay(read(`${name}.raw`))).toEqual(golden(name))
  })

  // And this is the reattach path: the snapshot alone, with none of the history
  // that produced it, has to land on the same screen.
  it('reaches the same grid from the snapshot alone', async () => {
    expect(await replay(read(`${name}.snapshot.ansi`))).toEqual(golden(name))
  })
})

it('restores normal-buffer scrollback from a snapshot', async () => {
  const raw = await replayTerminal(read('claude-help.raw'))
  const snapshot = await replayTerminal(read('claude-help.snapshot.ansi'))

  expect(raw.buffer.normal.length).toBeGreaterThan(rows)
  expect(snapshot.buffer.normal.length).toBe(raw.buffer.normal.length)
  expect(snapshot.buffer.normal.getLine(0)?.translateToString(true)).toBe(
    raw.buffer.normal.getLine(0)?.translateToString(true),
  )
})

it('retains the daemon scrollback limit rather than xterm defaulting to 1,000 rows', async () => {
  const lines = Array.from({ length: 1_100 }, (_, index) => `${index}\r\x1bD`).join('')
  const term = await replayTerminal(new TextEncoder().encode(lines))

  expect(term.buffer.normal.length - rows).toBeGreaterThan(1_000)
})

it('crops the right edge when resized without an authoritative repaint', async () => {
  const term = new Terminal({ cols: 8, rows: 3, allowProposedApi: true })
  await new Promise<void>((resolve) => term.write('abcdefghi', resolve))

  term.resize(4, 3)
  term.resize(8, 3)
  await new Promise<void>((resolve) => term.write('Z', resolve))

  expect(term.buffer.active.getLine(0)?.translateToString(true)).toBe('abcd')
  expect(term.buffer.active.getLine(1)?.translateToString(true)).toBe('iZ')
  expect(term.buffer.active.getLine(2)?.translateToString(true)).toBe('')
})

it('restores the input modes a full-screen TUI left active', async () => {
  const snapshot = new TextEncoder().encode(
    '\x1b[?25l\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1004h\x1b[?1006h' +
      '\x1b[?1049h\x1b[?2004h\x1b[2J\x1b[Hterminal modes',
  )
  const term = await replayTerminal(snapshot)

  expect(term.buffer.active).toBe(term.buffer.alternate)
  expect(term.buffer.active.length).toBe(rows)
  expect(term.modes.mouseTrackingMode).toBe('any')
  expect(term.modes.bracketedPasteMode).toBe(true)
})

it('clears input modes left on a reused terminal', async () => {
  const snapshot = new TextEncoder().encode('\x1bc\x1b[?25l\x1b[2J\x1b[Hnormal screen')
  const term = await replayTerminal(snapshot, '\x1b[?1049h\x1b[?1003h\x1b[?2004h')

  expect(term.buffer.active).toBe(term.buffer.normal)
  expect(term.modes.mouseTrackingMode).toBe('none')
  expect(term.modes.bracketedPasteMode).toBe(false)
})
