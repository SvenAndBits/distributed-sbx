import { createHash } from 'node:crypto'
import { writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

import { unzipSync } from 'fflate'
import wawoff2 from 'wawoff2'

/**
 * Fetches the four font families the app embeds — Public Sans for the UI,
 * JetBrains Mono for metadata, CaskaydiaMono NF for the terminal and Mononoki
 * Nerd Font for file and code views — converts the
 * faces to woff2, and writes them with each family's OFL licence into
 * `src/fonts/`, where `globals.css` points. Run as `make fonts` to regenerate,
 * which only bumping the pinned release below should ever require.
 *
 * The release is pinned by URL *and* by checksum: a regenerator that trusts
 * whatever the network answers is a supply-chain hole, so a zip that does not
 * hash to what was reviewed stops the run instead of landing in the tree.
 *
 * The full glyph set is kept on purpose. The Nerd Font icon ranges are the
 * point — a TUI's spinners, powerline prompts and file icons render — so
 * nothing here subsets.
 */

const RELEASE = 'https://github.com/ryanoasis/nerd-fonts/releases/download/v3.5.1'

const FAMILIES = [
  {
    url: 'https://github.com/uswds/public-sans/releases/download/v2.001/public-sans-v2.001.zip',
    zip: 'public-sans-v2.001.zip',
    sha256: '88cacdf7cd03b31af8f1f83e1f51e0eb5a6052565a6c014c90c385f1ff2d13a5',
    licence: { entry: 'OFL.txt', file: 'LICENSE-public-sans' },
    faces: { 'fonts/variable/PublicSans[wght].ttf': 'public-sans-variable.woff2' },
  },
  {
    url: 'https://github.com/JetBrains/JetBrainsMono/releases/download/v2.304/JetBrainsMono-2.304.zip',
    zip: 'JetBrainsMono-2.304.zip',
    sha256: '6f6376c6ed2960ea8a963cd7387ec9d76e3f629125bc33d1fdcd7eb7012f7bbf',
    licence: { entry: 'OFL.txt', file: 'LICENSE-jetbrains-mono' },
    faces: { 'fonts/variable/JetBrainsMono[wght].ttf': 'jetbrains-mono-variable.woff2' },
  },
  {
    url: `${RELEASE}/CascadiaMono.zip`,
    zip: 'CascadiaMono.zip',
    sha256: 'de0cf0969685720f958788400cce5a065d6bb49ff1f865c964341a604b01cbd8',
    licence: { entry: 'LICENSE', file: 'LICENSE-caskaydia-mono-nf' },
    faces: {
      'CaskaydiaMonoNerdFont-Regular.ttf': 'caskaydia-mono-nf-regular.woff2',
      'CaskaydiaMonoNerdFont-Bold.ttf': 'caskaydia-mono-nf-bold.woff2',
      'CaskaydiaMonoNerdFont-Italic.ttf': 'caskaydia-mono-nf-italic.woff2',
      'CaskaydiaMonoNerdFont-BoldItalic.ttf': 'caskaydia-mono-nf-bold-italic.woff2',
    },
  },
  {
    url: `${RELEASE}/Mononoki.zip`,
    zip: 'Mononoki.zip',
    sha256: '6f091b7380eb6e22999d36d758a4c9495d16ae694284f8f718182b7b15ce1874',
    licence: { entry: 'LICENSE.txt', file: 'LICENSE-mononoki-nerd-font' },
    faces: {
      'MononokiNerdFont-Regular.ttf': 'mononoki-nerd-font-regular.woff2',
      'MononokiNerdFont-Bold.ttf': 'mononoki-nerd-font-bold.woff2',
      'MononokiNerdFont-Italic.ttf': 'mononoki-nerd-font-italic.woff2',
      'MononokiNerdFont-BoldItalic.ttf': 'mononoki-nerd-font-bold-italic.woff2',
    },
  },
]

const target = join(dirname(fileURLToPath(import.meta.url)), '..', 'src', 'fonts')
const provenance = []
const sha256 = (bytes) => createHash('sha256').update(bytes).digest('hex')

for (const family of FAMILIES) {
  const response = await fetch(family.url)
  if (!response.ok) {
    console.error(`${family.zip}: ${response.status} ${response.statusText}`)
    process.exit(1)
  }
  const bytes = new Uint8Array(await response.arrayBuffer())

  const digest = sha256(bytes)
  if (digest !== family.sha256) {
    console.error(`${family.zip}: sha256 is ${digest}, pinned ${family.sha256} — refusing it`)
    process.exit(1)
  }

  const entries = unzipSync(bytes, {
    filter: (entry) => entry.name in family.faces || entry.name === family.licence.entry,
  })

  const faces = []
  for (const [entry, file] of Object.entries(family.faces)) {
    const ttf = entries[entry]
    if (ttf === undefined) {
      console.error(`${family.zip}: no ${entry} in the archive`)
      process.exit(1)
    }
    const woff2 = await wawoff2.compress(ttf)
    writeFileSync(join(target, file), woff2)
    faces.push({ entry, sourceSha256: sha256(ttf), file, sha256: sha256(woff2) })
    process.stdout.write(`${file} from ${entry}\n`)
  }

  const licence = entries[family.licence.entry]
  if (licence === undefined) {
    console.error(`${family.zip}: no ${family.licence.entry} in the archive`)
    process.exit(1)
  }
  writeFileSync(join(target, family.licence.file), licence)
  provenance.push({
    url: family.url,
    sha256: digest,
    faces,
    licence: { ...family.licence, sha256: sha256(licence) },
  })
}

writeFileSync(
  join(target, 'PROVENANCE.json'),
  `${JSON.stringify({ conversion: 'wawoff2 2.0.1; full upstream glyph coverage', sources: provenance }, null, 2)}\n`,
)
process.stdout.write('wrote the woff2 faces, licences and provenance into src/fonts/\n')
