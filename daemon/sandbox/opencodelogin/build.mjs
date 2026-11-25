import { mkdir, readFile, writeFile } from 'node:fs/promises'
import { buildSync } from 'esbuild'

// The guest's login plugin: guest-auth.ts alone, so nothing else of
// distributed-sbx's OpenCode integration runs in a sandbox.
const output = process.argv[2] ?? 'dist'
await mkdir(output, { recursive: true })
buildSync({
  entryPoints: ['src/guest-auth.ts'],
  bundle: true,
  format: 'esm',
  platform: 'node',
  external: ['@opencode/*'],
  outfile: `${output}/index.js`,
})
const manifest = JSON.parse(await readFile('package.json', 'utf8'))
await writeFile(
  `${output}/package.json`,
  JSON.stringify({
    name: manifest.name,
    version: manifest.version,
    type: 'module',
    exports: manifest.exports,
  }),
)
