import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { build } from 'vite'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

import manifest from '../package.json' with { type: 'json' }
import { PDFJS_ASSET_LICENCES, pdfjsAssetLicences } from '../vite/pdfjs-assets.ts'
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
      /^pdf\.js \S+ standard_fonts: Liberation Sans\nLicense: GNU General Public License v\.2 with the exceptions/m,
    )
  })
})
