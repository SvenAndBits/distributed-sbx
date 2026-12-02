import { createHash } from 'node:crypto'
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { build } from 'vite'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import manifest from '../package.json' with { type: 'json' }
import {
  PDFJS_ASSET_LICENCES,
  pdfjsAssetLicences,
  pdfjsAssetSources,
} from '../vite/pdfjs-assets.ts'
import {
  chooseLicence,
  NOTICES_FILE,
  packageRoot,
  thirdPartyNotices,
} from '../vite/third-party-notices.ts'

const web = join(import.meta.dirname, '..')

describe('choosing a licence', () => {
  it('takes the allowed alternative of a dual licence', () => {
    expect(chooseLicence('(MPL-2.0 OR Apache-2.0)')).toBe('Apache-2.0')
    expect(chooseLicence('MIT OR GPL-3.0-only')).toBe('MIT')
  })

  it('refuses copyleft, unknown and unparsed expressions', () => {
    expect(chooseLicence('GPL-3.0-only')).toBeUndefined()
    expect(chooseLicence('MPL-2.0')).toBeUndefined()
    expect(chooseLicence('unknown')).toBeUndefined()
    expect(chooseLicence('MIT AND LGPL-2.1-only')).toBeUndefined()
    expect(chooseLicence('(MIT OR Apache-2.0) AND BSD-3-Clause')).toBeUndefined()
    expect(chooseLicence('Apache-2.0 WITH LLVM-exception')).toBeUndefined()
  })
})

describe('the notices of a bundle', () => {
  const root = mkdtempSync(join(tmpdir(), 'distributed-notices-'))
  afterAll(() => rmSync(root, { recursive: true, force: true }))

  /** A package under the fixture's node_modules, with one module file. */
  function fixture(name: string, license: string | undefined, licenceText?: string): string {
    const dir = join(root, 'node_modules', name)
    mkdirSync(dir, { recursive: true })
    writeFileSync(join(dir, 'package.json'), JSON.stringify({ name, version: '1.0.0', license }))
    if (licenceText !== undefined) writeFileSync(join(dir, 'LICENSE'), licenceText)
    writeFileSync(join(dir, 'index.js'), '')
    return join(dir, 'index.js')
  }

  it('finds the package of a scoped module', () => {
    expect(packageRoot(join(root, 'node_modules', '@scope', 'name', 'dist', 'a.js'))).toBe(
      join(root, 'node_modules', '@scope', 'name'),
    )
    expect(packageRoot(join(root, 'src', 'a.ts'))).toBeUndefined()
  })

  it('fails on a copyleft licence, a missing licence file and an unknown generated module', () => {
    const modules = [
      fixture('copyleft', 'GPL-3.0-only', 'GNU GENERAL PUBLIC LICENSE'),
      fixture('bare', 'MIT'),
      fixture('undeclared', undefined, 'MIT License'),
      '\0some-plugin/virtual',
    ]
    expect(() => thirdPartyNotices({ title: 'a fixture', modules })).toThrow(
      [
        'Third-party notices for a fixture:',
        '  generated module "\\u0000some-plugin/virtual": unknown origin',
        '  bare@1.0.0: no licence file',
        '  copyleft@1.0.0: licence GPL-3.0-only is not allowed',
        '  undeclared@1.0.0: licence unknown is not allowed',
      ].join('\n'),
    )
  })

  it('lists each package once with its licence text, and a declared licence', () => {
    const permissive = fixture('permissive', 'ISC', 'ISC License text')
    const undeclared = fixture('undeclared', undefined, 'MIT License')
    const notices = thirdPartyNotices({
      title: 'a fixture',
      modules: [permissive, `${permissive}?url`, undeclared, join(root, 'src', 'own.ts')],
      declared: { undeclared: 'MIT' },
    })
    expect(notices).toContain(
      'permissive@1.0.0\nLicense: ISC\n\n--- LICENSE ---\n\nISC License text',
    )
    expect(notices).toContain('undeclared@1.0.0\nLicense: MIT')
    expect(notices.match(/^permissive@/gm)).toHaveLength(1)
  })
})

describe('the pdf.js asset licences', () => {
  const root = mkdtempSync(join(tmpdir(), 'distributed-pdfjs-'))
  afterAll(() => rmSync(root, { recursive: true, force: true }))
  writeFileSync(join(root, 'package.json'), JSON.stringify({ version: '1.0.0' }))
  for (const [directory, files] of Object.entries({
    fonts: ['a.ttf', 'LICENSE_A', 'LICENSE_B'],
    maps: ['b.bcmap'],
    wasm: ['c.wasm', 'LICENSE_QUICKJS'],
  })) {
    mkdirSync(join(root, directory))
    for (const file of files) writeFileSync(join(root, directory, file), '')
  }

  it('fails on a folder without an entry, a missing file and an undeclared licence file', () => {
    const declared = {
      fonts: [{ name: 'A', licence: 'MIT', file: 'LICENSE_A' }],
      wasm: [{ name: 'C', licence: 'MIT', file: 'LICENSE_C' }],
    }
    expect(() => pdfjsAssetLicences(['fonts', 'maps', 'wasm'], declared, root)).toThrow(
      [
        'pdf.js asset licences:',
        '  fonts/LICENSE_B: licence file without a declared entry',
        '  maps: no declared licence',
        '  wasm/LICENSE_C: missing',
      ].join('\n'),
    )
  })

  it('names each group with the pdf.js version and its folder', () => {
    const declared = {
      fonts: [
        { name: 'A', licence: 'MIT', file: 'LICENSE_A' },
        { name: 'B', licence: 'MIT', file: 'LICENSE_B' },
      ],
    }
    expect(pdfjsAssetLicences(['fonts'], declared, root).map(({ name }) => name)).toEqual([
      'pdf.js 1.0.0 fonts: A',
      'pdf.js 1.0.0 fonts: B',
    ])
  })
})

describe('the pdf.js asset sources', () => {
  const root = mkdtempSync(join(tmpdir(), 'distributed-pdfjs-sources-'))
  afterAll(() => rmSync(root, { recursive: true, force: true }))
  mkdirSync(join(root, 'fonts'))
  for (const file of ['a.ttf', 'LiberationSans-Regular.ttf', 'LICENSE_LIBERATION'])
    writeFileSync(join(root, 'fonts', file), '')

  it('fails on a Liberation file without a replacement and on a replacement of no file', () => {
    const replacements = {
      fonts: {
        from: '/replacement',
        files: ['LiberationSans-Regular.ttf', 'LiberationSans-Bold.ttf'],
      },
    }
    expect(() => pdfjsAssetSources('fonts', root, replacements)).toThrow(
      [
        'pdf.js assets:',
        "  fonts/LICENSE_LIBERATION: pdfjs-dist's GPL-licensed copy has no replacement",
        '  fonts/LiberationSans-Bold.ttf: replaced, but pdfjs-dist has no such file',
      ].join('\n'),
    )
  })

  it('reads a replaced file from its replacement and every other file from pdfjs-dist', () => {
    const replacements = {
      fonts: { from: '/replacement', files: ['LiberationSans-Regular.ttf', 'LICENSE_LIBERATION'] },
    }
    expect(Object.fromEntries(pdfjsAssetSources('fonts', root, replacements))).toEqual({
      'a.ttf': join(root, 'fonts', 'a.ttf'),
      'LiberationSans-Regular.ttf': join('/replacement', 'LiberationSans-Regular.ttf'),
      LICENSE_LIBERATION: join('/replacement', 'LICENSE_LIBERATION'),
    })
  })
})

/**
 * Liberation Sans 2.1.5 from liberation-fonts-ttf-2.1.5.tar.gz (sha256
 * 7191c669bf38899f73a2094ed00f7b800553364f90e2637010a69c0e268f25d0), as
 * reviewed: the four faces and the archive's SIL Open Font License 1.1.
 */
const LIBERATION_SANS_OFL: Record<string, string> = {
  'LiberationSans-Regular.ttf': '76d04c18ea243f426b7de1f3ad208e927008f961dc5945e5aad352d0dfde8ee8',
  'LiberationSans-Bold.ttf': '788abee4c806d660e8aee46689dd8540cd4bb98da03dcc9d171ce3efd99a9173',
  'LiberationSans-Italic.ttf': 'e5bae5c4cde31f22142753855f4f8fb86da6ff39955ed3c0a11248b0d16948b0',
  'LiberationSans-BoldItalic.ttf':
    '698da70fc191cc5f33ad4d6d3fe830fe4624b898ea2e3169955928b7c491f1ee',
  LICENSE_LIBERATION: '93fed46019c38bbe566b479d22148e2e8a1e85ada614accb0211c37b2c61c19b',
}

describe('the built hub bundle', () => {
  const outDir = mkdtempSync(join(tmpdir(), 'distributed-web-build-'))
  let notices = ''
  beforeAll(async () => {
    await build({ root: web, logLevel: 'error', build: { outDir, emptyOutDir: true } })
    notices = readFileSync(join(outDir, NOTICES_FILE), 'utf8')
  })
  afterAll(() => rmSync(outDir, { recursive: true, force: true }))

  /** The package ids the notices list, `name@version`. */
  const listed = () =>
    [...notices.matchAll(/^={80}\n(\S+@\d\S*)$/gm)].map((match) => match[1] ?? '')

  it('lists every runtime dependency and no build tool it does not bundle', () => {
    const names = listed().map((id) => id.slice(0, id.lastIndexOf('@')))
    for (const dependency of Object.keys(manifest.dependencies)) expect(names).toContain(dependency)
    for (const tool of ['@biomejs/biome', 'vitest', 'typescript', 'material-icon-theme'])
      expect(names).not.toContain(tool)
  })

  it('records dompurify as taken under Apache-2.0', () => {
    expect(notices).toMatch(
      /^dompurify@\S+\nLicense: Apache-2\.0 \(chosen from \(MPL-2\.0 OR Apache-2\.0\)\)$/m,
    )
  })

  it('carries the font and icon licences in full', () => {
    for (const file of [
      'src/fonts/LICENSE-public-sans',
      'src/fonts/LICENSE-jetbrains-mono',
      'src/fonts/LICENSE-caskaydia-mono-nf',
      'src/fonts/LICENSE-mononoki-nerd-font',
      'src/fonts/LICENSE-nerd-fonts-glyphs',
      'src/ui/LICENSE.lucide',
      'src/ui/file-icons/LICENSE',
    ])
      expect(notices).toContain(readFileSync(join(web, file), 'utf8').trim())
  })

  it('carries the licence of every pdf.js asset folder it ships', () => {
    const shipped = readdirSync(join(outDir, 'pdfjs'))
    expect(shipped.sort()).toEqual(Object.keys(PDFJS_ASSET_LICENCES).sort())
    for (const directory of shipped)
      for (const { file, licence } of PDFJS_ASSET_LICENCES[directory] ?? []) {
        expect(notices).toMatch(
          new RegExp(
            `^pdf\\.js \\S+ ${directory}: .*\nLicense: ${licence.replace(/[.()]/g, '\\$&')}$`,
            'm',
          ),
        )
        expect(notices).toContain(
          readFileSync(join(outDir, 'pdfjs', directory, file), 'utf8').trim(),
        )
      }
    expect(notices).toMatch(
      /^pdf\.js \S+ standard_fonts: Liberation Sans 2\.1\.5\nLicense: OFL-1\.1$/m,
    )
  })

  it('declares no file under a GPL licence', () => {
    const licences = [...notices.matchAll(/^License: (.*)$/gm)].map((match) => match[1] ?? '')
    // Precondition: the notices list the packages and the assets.
    expect(licences.length).toBeGreaterThan(20)
    expect(licences.filter((licence) => /GPL|General Public License/i.test(licence))).toEqual([])
  })

  it("ships the pinned Liberation Sans under the OFL instead of pdf.js's GPL copy", () => {
    const fonts = join(outDir, 'pdfjs', 'standard_fonts')
    const shipped = readdirSync(fonts).filter((name) => /liberation/i.test(name))
    expect(shipped.sort()).toEqual(Object.keys(LIBERATION_SANS_OFL).sort())
    for (const name of shipped)
      expect(
        createHash('sha256')
          .update(readFileSync(join(fonts, name)))
          .digest('hex'),
      ).toBe(LIBERATION_SANS_OFL[name])
    expect(readFileSync(join(fonts, 'LICENSE_LIBERATION'), 'utf8')).toContain(
      'licensed under the SIL Open Font License,\nVersion 1.1.',
    )
  })
})
