import { expect, it } from 'vitest'
import { PDFJS_ASSET_DIRECTORIES, pdfjsAssetFiles } from '../vite/pdfjs-assets.ts'

it('ships the decoders but not the engine that runs PDF JavaScript', () => {
  const wasm = pdfjsAssetFiles('wasm')
  // Precondition: the folder is the pinned package's, decoders included.
  expect(wasm).toContain('openjpeg.wasm')
  expect(wasm).toContain('jbig2.wasm')
  for (const directory of PDFJS_ASSET_DIRECTORIES)
    expect(pdfjsAssetFiles(directory).filter((name) => /quickjs/i.test(name))).toEqual([])
})
