import { readdirSync, readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { dirname, join } from 'node:path'
import type { Plugin } from 'vite'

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

/** The files of one asset folder that ship, by name. */
export function pdfjsAssetFiles(directory: string): string[] {
  return readdirSync(join(packageRoot, directory), { withFileTypes: true })
    .filter((entry) => entry.isFile() && !/quickjs/i.test(entry.name))
    .map((entry) => entry.name)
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
