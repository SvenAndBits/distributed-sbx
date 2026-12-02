import { createHash } from 'node:crypto'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'

import { CODE_FAMILY, TERMINAL_FAMILY, TERMINAL_FONT, terminalFaces } from './families.ts'
import provenance from './PROVENANCE.json'

/**
 * The stylesheet's `@font-face` blocks, the constants here, and the files
 * `make fonts` writes are three views of one thing — and this is what fails
 * when somebody edits one without the others. A face whose file is missing
 * would be a silent fall back to whatever the machine has, which is exactly
 * what embedding exists to end.
 */

const css = readFileSync(join(import.meta.dirname, '..', 'globals.css'), 'utf8')
const html = readFileSync(join(import.meta.dirname, '..', '..', 'index.html'), 'utf8')

/** The files `index.html` asks for with the document, by name. */
const preloaded = [...html.matchAll(/<link rel="preload"[^>]*href="[^"]*\/([^"/]+)"/g)].map(
  (match) => match[1],
)

/** Every `@font-face` block, as its declared family and the file it names. */
const faces = [...css.matchAll(/@font-face\s*\{([^}]*)\}/g)].map((match) => {
  const block = match[1] ?? ''
  const family = block.match(/font-family:\s*"([^"]+)"/)?.[1]
  const file = block.match(/url\("\.\/fonts\/([^"]+)"\)/)?.[1]
  if (family === undefined || file === undefined) throw new Error(`unreadable block: ${block}`)

  return { family, file }
})

describe('the embedded fonts', () => {
  it('records every embedded face exactly once with its primary source and output checksum', () => {
    const files = provenance.sources.flatMap((source) => source.faces.map((face) => face.file))
    expect(files.sort()).toEqual(faces.map((face) => face.file).sort())
    expect(new Set(files).size).toBe(files.length)
    expect(provenance.conversion).toBe('wawoff2 2.0.1; full upstream glyph coverage')
    expect(provenance.sources.map((source) => source.url)).toEqual([
      'https://github.com/uswds/public-sans/releases/download/v2.001/public-sans-v2.001.zip',
      'https://github.com/JetBrains/JetBrainsMono/releases/download/v2.304/JetBrainsMono-2.304.zip',
      'https://github.com/ryanoasis/nerd-fonts/releases/download/v3.5.1/CascadiaMono.zip',
      'https://github.com/ryanoasis/nerd-fonts/releases/download/v3.5.1/Mononoki.zip',
    ])
    for (const source of provenance.sources) {
      expect(source.sha256).toMatch(/^[0-9a-f]{64}$/)
      for (const face of source.faces) {
        expect(face.sourceSha256).toMatch(/^[0-9a-f]{64}$/)
        const bytes = readFileSync(join(import.meta.dirname, face.file))
        expect(createHash('sha256').update(bytes).digest('hex')).toBe(face.sha256)
      }
      const licence = readFileSync(join(import.meta.dirname, source.licence.file))
      expect(createHash('sha256').update(licence).digest('hex')).toBe(source.licence.sha256)
    }
  })

  it("records the PDF viewer's Liberation Sans with its source and checksums", () => {
    const { pdfjsFonts } = provenance
    expect(pdfjsFonts.url).toBe(
      'https://github.com/liberationfonts/liberation-fonts/files/7261482/liberation-fonts-ttf-2.1.5.tar.gz',
    )
    expect(pdfjsFonts.faces.map((face) => face.file)).toEqual([
      'pdfjs/LiberationSans-Regular.ttf',
      'pdfjs/LiberationSans-Bold.ttf',
      'pdfjs/LiberationSans-Italic.ttf',
      'pdfjs/LiberationSans-BoldItalic.ttf',
    ])
    for (const { file, sha256 } of [...pdfjsFonts.faces, pdfjsFonts.licence]) {
      const bytes = readFileSync(join(import.meta.dirname, file))
      expect(createHash('sha256').update(bytes).digest('hex')).toBe(sha256)
    }
  })

  it('licenses every Nerd Fonts glyph set the Nerd Font faces carry', () => {
    const { glyphLicences } = provenance
    const text = readFileSync(join(import.meta.dirname, glyphLicences.file))
    expect(createHash('sha256').update(text).digest('hex')).toBe(glyphLicences.sha256)
    const licensed = glyphLicences.sources.map((source) => source.set)
    const nerdFaces: { file: string; glyphSets?: string[] }[] = provenance.sources
      .filter((source) => source.url.includes('/nerd-fonts/'))
      .flatMap((source) => source.faces)
    // Precondition: `make fonts` recorded the sets it found in each face.
    expect(nerdFaces).toHaveLength(8)
    for (const face of nerdFaces) {
      const sets = face.glyphSets ?? []
      expect(sets.length).toBeGreaterThan(0)
      for (const set of sets) expect(licensed).toContain(set)
    }
    for (const source of glyphLicences.sources)
      expect(text.toString('utf8')).toContain(`${source.set}\nLicense: ${source.licence}\n`)
  })

  it('parsed a face list worth asserting on', () => {
    expect(faces.length).toBeGreaterThanOrEqual(10)
  })

  it.each(faces)('has the file behind $family → $file checked in', ({ file }) => {
    expect(existsSync(join(import.meta.dirname, file)), `run \`make fonts\``).toBe(true)
  })

  it('declares four faces of the terminal family, under its real name', () => {
    expect(faces.filter((face) => face.family === TERMINAL_FAMILY)).toHaveLength(4)
  })

  it('declares four faces of the code family, under its real name', () => {
    expect(faces.filter((face) => face.family === CODE_FAMILY)).toHaveLength(4)
  })

  it('spells the terminal font string from the family xterm will measure', () => {
    expect(TERMINAL_FONT).toContain(`"${TERMINAL_FAMILY}"`)
  })

  it('asks for as many terminal faces as the stylesheet declares', () => {
    // The fourth view of the same thing: a face declared but never asked for is
    // one the browser fetches only after xterm has already drawn without it.
    const declared = faces.filter((face) => face.family === TERMINAL_FAMILY)

    expect(terminalFaces(13).all).toHaveLength(declared.length)
  })

  it('asks for each terminal face by weight and style, at the size given', () => {
    const { regular, all } = terminalFaces(13)

    expect(regular).toBe(`13px "${TERMINAL_FAMILY}"`)
    expect(all).toEqual([
      `13px "${TERMINAL_FAMILY}"`,
      `bold 13px "${TERMINAL_FAMILY}"`,
      `italic 13px "${TERMINAL_FAMILY}"`,
      `bold italic 13px "${TERMINAL_FAMILY}"`,
    ])
  })

  it('asks for every terminal face with the document, not when a cell needs it', () => {
    // A `@font-face` is fetched the first time something has to be drawn in it,
    // which for bold is after the terminal has drawn a bold row in a stand-in.
    // The preload is what keeps that race short; `ui/faces.ts` is what repairs
    // it when the race is lost anyway.
    const declared = faces
      .filter((face) => face.family === TERMINAL_FAMILY)
      .map((face) => face.file)
      .sort()

    expect(preloaded.sort()).toEqual(declared)
  })

  it('reaches code views through the --font-code token', () => {
    expect(css).toMatch(new RegExp(`--font-code:\\s*"${CODE_FAMILY}"`))
  })

  it.each([
    'LICENSE-public-sans',
    'LICENSE-jetbrains-mono',
    'LICENSE-caskaydia-mono-nf',
    'LICENSE-mononoki-nerd-font',
    'LICENSE-nerd-fonts-glyphs',
  ])('ships the licence %s beside the vendored faces', (licence) => {
    expect(existsSync(join(import.meta.dirname, licence))).toBe(true)
  })
})
