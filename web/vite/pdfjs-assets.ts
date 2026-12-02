import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { dirname, join } from 'node:path'
import type { Plugin } from 'vite'

import type { AssetLicence } from './third-party-notices.ts'

/**
 * The files pdf.js fetches at runtime: character maps for CJK text, the
 * standard fonts a PDF names without embedding, image decoders compiled to
 * WebAssembly with their JavaScript fallbacks, and the CMYK colour profile.
 *
 * The hub's policy loads nothing from another host, so these ship beside the
 * page under `pdfjs/`, and `src/ui/pdf.ts` points pdf.js at that folder. The
 * dev server answers the same paths from the package. The QuickJS engine that
 * runs PDF JavaScript stays out: the hub never enables pdf.js scripting.
 */
export const PDFJS_ASSET_DIRECTORIES = ['cmaps', 'standard_fonts', 'wasm', 'iccs'] as const

const packageRoot = dirname(createRequire(import.meta.url).resolve('pdfjs-dist/package.json'))

/**
 * The licence of every group of files an asset folder ships, as the licence
 * file pdfjs-dist puts beside them states it, by folder. The files are outside
 * the module graph, so the third-party notices list these instead.
 */
export const PDFJS_ASSET_LICENCES: Record<
  string,
  { name: string; licence: string; file: string }[]
> = {
  cmaps: [{ name: 'Adobe CMaps', licence: 'BSD-3-Clause', file: 'LICENSE' }],
  standard_fonts: [
    { name: 'Foxit fonts (PDFium)', licence: 'BSD-3-Clause', file: 'LICENSE_FOXIT' },
    {
      name: 'Liberation Sans',
      licence:
        'GNU General Public License v.2 with the exceptions set forth in the Liberation Font Software licence agreement',
      file: 'LICENSE_LIBERATION',
    },
  ],
  wasm: [
    {
      name: 'JBIG2 decoder (PDFium)',
      licence: 'BSD-3-Clause AND Apache-2.0',
      file: 'LICENSE_JBIG2',
    },
    { name: 'JBIG2 decoder build (pdf.js)', licence: 'Apache-2.0', file: 'LICENSE_PDFJS_JBIG2' },
    { name: 'OpenJPEG', licence: 'BSD-2-Clause', file: 'LICENSE_OPENJPEG' },
    { name: 'OpenJPEG build (pdf.js)', licence: 'BSD-2-Clause', file: 'LICENSE_PDFJS_OPENJPEG' },
    { name: 'qcms', licence: 'MIT', file: 'LICENSE_QCMS' },
    { name: 'qcms build (pdf.js)', licence: 'MIT', file: 'LICENSE_PDFJS_QCMS' },
  ],
  iccs: [{ name: 'CGATS001Compat-v2-micro ICC profile', licence: 'CC0-1.0', file: 'LICENSE' }],
}

/** The files of one asset folder that ship, by name. */
export function pdfjsAssetFiles(directory: string, root = packageRoot): string[] {
  return readdirSync(join(root, directory), { withFileTypes: true })
    .filter((entry) => entry.isFile() && !/quickjs/i.test(entry.name))
    .map((entry) => entry.name)
}

/**
 * The asset licences of the given folders, for the third-party notices. Fails
 * when a folder has no declared licence, a declared licence file is missing,
 * or the folder ships a licence file no entry declares: each means files would
 * ship without their licence in the notices.
 */
export function pdfjsAssetLicences(
  directories: readonly string[] = PDFJS_ASSET_DIRECTORIES,
  declared = PDFJS_ASSET_LICENCES,
  root = packageRoot,
): AssetLicence[] {
  const version = String(JSON.parse(readFileSync(join(root, 'package.json'), 'utf8')).version)
  const problems: string[] = []
  const licences: AssetLicence[] = []
  for (const directory of directories) {
    const entries = declared[directory] ?? []
    if (entries.length === 0) problems.push(`${directory}: no declared licence`)
    for (const entry of entries) {
      const file = join(root, directory, entry.file)
      if (!existsSync(file)) problems.push(`${directory}/${entry.file}: missing`)
      licences.push({
        name: `pdf.js ${version} ${directory}: ${entry.name}`,
        licence: entry.licence,
        file,
      })
    }
    for (const name of pdfjsAssetFiles(directory, root))
      if (/^licen[cs]e/i.test(name) && !entries.some((entry) => entry.file === name))
        problems.push(`${directory}/${name}: licence file without a declared entry`)
  }
  if (problems.length > 0) throw new Error(`pdf.js asset licences:\n  ${problems.join('\n  ')}`)
  return licences
}

const contentTypes: Record<string, string> = {
  '.js': 'text/javascript',
  '.wasm': 'application/wasm',
}

export function pdfjsAssets(): Plugin {
  return {
    name: 'pdfjs-assets',
    configureServer(server) {
      server.middlewares.use('/pdfjs', (request, response, next) => {
        // The URL relative to the middleware's `/pdfjs` mount, on a placeholder origin.
        const [directory = '', name = '', ...rest] = new URL(
          request.url ?? '/',
          'http://dev',
        ).pathname
          .split('/')
          .slice(1)
        // Caller validation: only a file directly inside one of the package's asset folders.
        if (
          rest.length > 0 ||
          !PDFJS_ASSET_DIRECTORIES.some((known) => known === directory) ||
          !pdfjsAssetFiles(directory).includes(name)
        )
          return next()
        response.setHeader(
          'Content-Type',
          contentTypes[name.slice(name.lastIndexOf('.'))] ?? 'application/octet-stream',
        )
        response.end(readFileSync(join(packageRoot, directory, name)))
      })
    },
    generateBundle() {
      for (const directory of PDFJS_ASSET_DIRECTORIES)
        for (const name of pdfjsAssetFiles(directory))
          this.emitFile({
            type: 'asset',
            fileName: `pdfjs/${directory}/${name}`,
            source: readFileSync(join(packageRoot, directory, name)),
          })
    },
  }
}
