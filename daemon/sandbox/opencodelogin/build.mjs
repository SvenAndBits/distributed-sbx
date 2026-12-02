import { mkdir, readFile, writeFile } from 'node:fs/promises'
import { resolve } from 'node:path'
import { buildSync } from 'esbuild'
import { NOTICES_FILE, thirdPartyNotices } from '../../../web/vite/third-party-notices.ts'

// The guest's login plugin: guest-auth.ts alone, so nothing else of
// distributed-sbx's OpenCode integration runs in a sandbox.
const output = process.argv[2] ?? 'dist'
await mkdir(output, { recursive: true })
const { metafile } = buildSync({
  entryPoints: ['src/guest-auth.ts'],
  bundle: true,
  format: 'esm',
  platform: 'node',
  external: ['@opencode/*'],
  outfile: `${output}/index.js`,
  metafile: true,
})
// The inputs esbuild wrote bytes from, which leaves out what it tree-shook.
const modules = Object.values(metafile.outputs).flatMap((bundle) =>
  Object.entries(bundle.inputs)
    .filter(([, input]) => input.bytesInOutput > 0)
    .map(([path]) => resolve(path)),
)
await writeFile(
  `${output}/${NOTICES_FILE}`,
  thirdPartyNotices({
    title: 'the Distributed guest OpenCode login plugin',
    modules,
    // Its package.json has no `license` field; its LICENSE file and README
    // state MIT.
    declared: { '@ex-machina/opencode-anthropic-auth': 'MIT' },
  }),
)
const manifest = JSON.parse(await readFile('package.json', 'utf8'))
await writeFile(
  `${output}/package.json`,
  JSON.stringify({
    name: manifest.name,
    version: manifest.version,
    license: manifest.license,
    type: 'module',
    exports: manifest.exports,
  }),
)
