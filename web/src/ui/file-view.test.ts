import { afterEach, beforeEach, describe, expect, it } from 'vitest'

import { decide, diffable, editable, sized } from './file-view.ts'
import { chooseFormats } from './format.ts'
import { HIGHLIGHT_CAP } from './highlight.ts'

/**
 * What a file's bytes are shown as. The component only follows the answer, so
 * the answer is what gets tested: which names are images, what counts as
 * text, and what is left for the "this is not something the pane can show"
 * card.
 */

const utf8 = (text: string) => new TextEncoder().encode(text)

describe('deciding what a file is shown as', () => {
  it('detects a script from its decoded shebang, within the highlighting cap', () => {
    const text = '#!/usr/bin/env -S python3 -u\nprint("hello")\n'
    expect(decide('run', utf8(text), 'text/plain')).toEqual({
      kind: 'code',
      text,
      language: 'python',
    })
    expect(decide('run', utf8(text + ' '.repeat(HIGHLIGHT_CAP)), 'text/plain')).toMatchObject({
      kind: 'text',
    })
    expect(decide('notes.md', utf8(text), 'text/plain')).toMatchObject({ kind: 'markdown' })
  })

  it('shows an image by its extension, with the type the img tag needs', () => {
    expect(decide('logo.png', new Uint8Array([0x89]), 'image/png')).toEqual({
      kind: 'image',
      mime: 'image/png',
    })
    expect(decide('photo.JPEG', new Uint8Array([0xff]), 'image/jpeg')).toMatchObject({
      mime: 'image/jpeg',
    })
    // The case the sniff cannot decide: an SVG answers as XML on the wire,
    // and only the name says the browser can draw it.
    expect(decide('diagram.svg', utf8('<svg/>'), 'text/xml; charset=utf-8')).toEqual({
      kind: 'image',
      mime: 'image/svg+xml',
    })
  })

  it('opens empty new files as editable text even with an image extension', () => {
    for (const name of ['notes.md', 'file.txt', 'drawing.svg', 'image.png']) {
      expect(editable(decide(name, new Uint8Array(), 'text/plain'), 0)).toBe(true)
    }
  })

  it('shows valid UTF-8 with no better answer as text', () => {
    expect(decide('no-extension', utf8('plain'), 'text/plain')).toMatchObject({ kind: 'text' })
    expect(decide('naïve.txt', utf8('déjà vu ✓'), 'text/plain')).toEqual({
      kind: 'text',
      text: 'déjà vu ✓',
    })
  })

  it('sends markdown to the renderer, by either of its extensions', () => {
    expect(decide('notes.md', utf8('# notes'), 'text/plain')).toEqual({
      kind: 'markdown',
      source: '# notes',
    })
    expect(decide('notes.MARKDOWN', utf8('# notes'), 'text/plain')).toMatchObject({
      kind: 'markdown',
    })
    // `.md` the whole name is a dotfile, not a nameless document.
    expect(decide('.md', utf8('x'), 'text/plain')).toMatchObject({ kind: 'text' })
  })

  it('names the grammar for a source file it can highlight', () => {
    expect(decide('main.go', utf8('package main'), 'text/plain')).toEqual({
      kind: 'code',
      text: 'package main',
      language: 'go',
    })
    expect(decide('Makefile', utf8('all:'), 'text/plain')).toMatchObject({
      kind: 'code',
      language: 'makefile',
    })
  })

  it('shows a file past the cap as plain text, whatever it is called', () => {
    // One byte over: highlighting is a main-thread walk of the whole text,
    // so past HIGHLIGHT_CAP both the grammar and the markdown renderer are
    // skipped and the view draws the characters, which is instant at any size.
    const big = utf8('a'.repeat(HIGHLIGHT_CAP + 1))
    expect(decide('big.go', big, 'text/plain')).toMatchObject({ kind: 'text' })
    expect(decide('big.md', big, 'text/plain')).toMatchObject({ kind: 'text' })
    expect(decide('fits.go', utf8('package main'), 'text/plain')).toMatchObject({ kind: 'code' })
  })

  it('shows a BOMed UTF-8 file with the BOM stripped', () => {
    // The three bytes some editors still prepend. TextDecoder strips them,
    // and this pins that: a text starting with an invisible character would
    // look fine on screen and copy wrong.
    const bommed = new Uint8Array([0xef, 0xbb, 0xbf, ...utf8('# notes')])
    expect(decide('notes.md', bommed, 'text/plain')).toEqual({
      kind: 'markdown',
      source: '# notes',
    })
  })

  it('sends a UTF-16 file to the card rather than showing mojibake', () => {
    // 'hi' in UTF-16LE behind its byte-order mark. The 0xFF can start no
    // UTF-8 sequence, so this is not text this pane reads — better a card
    // saying so than every other character rendered as noise.
    const utf16 = new Uint8Array([0xff, 0xfe, 0x68, 0x00, 0x69, 0x00])
    expect(decide('legacy.txt', utf16, 'text/plain; charset=utf-16le')).toEqual({
      kind: 'other',
      type: 'text/plain; charset=utf-16le',
      size: 6,
    })
  })

  it('says what everything else is, and how big', () => {
    // 0xFF can start no UTF-8 sequence, so this cannot be read as text.
    const bytes = new Uint8Array([0xff, 0xfe, 0x00, 0x01])
    expect(decide('data.bin', bytes, 'application/octet-stream')).toEqual({
      kind: 'other',
      type: 'application/octet-stream',
      size: 4,
    })
  })

  it('does not let a dotfile pass as an extension', () => {
    // `.png` the whole name is a dotfile, not a nameless image.
    expect(decide('.png', utf8('config'), 'text/plain')).toMatchObject({ kind: 'text' })
  })
})

describe('a byte count, said', () => {
  // The separators these sizes are written with, whatever the runner's locale.
  beforeEach(() => {
    chooseFormats({ date: 'system', time: 'system', number: 'comma-dot' })
  })
  afterEach(() => {
    chooseFormats({ date: 'system', time: 'system', number: 'system' })
  })

  it('keeps bytes as bytes and rounds the rest to one decimal', () => {
    expect(sized(0)).toBe('0 B')
    expect(sized(1023)).toBe('1,023 B')
    expect(sized(1024)).toBe('1.0 KiB')
    expect(sized(1536)).toBe('1.5 KiB')
    expect(sized(5 * 1024 * 1024)).toBe('5.0 MiB')
  })
})

describe('what opens editable', () => {
  const under = HIGHLIGHT_CAP - 1

  it('lets an operator edit anything shown as characters', () => {
    expect(editable(decide('notes.txt', utf8('hi'), 'text/plain'), 2)).toBe(true)
    expect(editable(decide('main.go', utf8('package main'), 'text/plain'), 12)).toBe(true)
    expect(editable(decide('plan.md', utf8('# hi'), 'text/markdown'), 4)).toBe(true)
  })

  it('refuses what is not text at all', () => {
    expect(editable(decide('logo.png', new Uint8Array([0x89]), 'image/png'), 1)).toBe(false)
    expect(
      editable(decide('a.bin', new Uint8Array([0xff, 0xfe]), 'application/octet-stream'), 2),
    ).toBe(false)
  })

  // The cap is the byte count, not the text's length: the pane hands over the
  // size it read off the wire, and a file of accented characters is longer in
  // bytes than in characters.
  it('refuses anything past the highlight cap, whatever it is called', () => {
    const shown = decide('big.txt', utf8('x'), 'text/plain')
    expect(editable(shown, under)).toBe(true)
    expect(editable(shown, HIGHLIGHT_CAP)).toBe(true)
    expect(editable(shown, HIGHLIGHT_CAP + 1)).toBe(false)
  })
})

describe('which files get a diff', () => {
  it('offers the face right up to the highlight cap and not past it', () => {
    expect(diffable(0)).toBe(true)
    expect(diffable(HIGHLIGHT_CAP)).toBe(true)
    expect(diffable(HIGHLIGHT_CAP + 1)).toBe(false)
  })

  it('is the same cap the highlighting uses, so a plain file is an undiffed one', () => {
    // The pane draws a file past the cap as plain text; the gate above is why
    // that file has no Changes face either — both are the main thread doing
    // work proportional to the file.
    const huge = 'x'.repeat(HIGHLIGHT_CAP + 1)
    expect(decide('main.go', utf8(huge), 'text/plain')).toMatchObject({ kind: 'text' })
    expect(diffable(huge.length)).toBe(false)
  })
})
