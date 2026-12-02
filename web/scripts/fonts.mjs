import { createHash } from 'node:crypto'
import { mkdirSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

import { gunzipSync, unzipSync } from 'fflate'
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
 *
 * It also fetches Liberation Sans for the PDF viewer into `src/fonts/pdfjs/`,
 * where `vite/pdfjs-assets.ts` takes it in place of the copy in pdfjs-dist.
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
    nerdFont: true,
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
    nerdFont: true,
    faces: {
      'MononokiNerdFont-Regular.ttf': 'mononoki-nerd-font-regular.woff2',
      'MononokiNerdFont-Bold.ttf': 'mononoki-nerd-font-bold.woff2',
      'MononokiNerdFont-Italic.ttf': 'mononoki-nerd-font-italic.woff2',
      'MononokiNerdFont-BoldItalic.ttf': 'mononoki-nerd-font-bold-italic.woff2',
    },
  },
]

/**
 * The licences of the glyph sets Nerd Fonts patches into both Nerd Font
 * families. The list follows the release's `src/glyphs/README.md` and
 * `license-audit.md`; where the release carries no licence file for a set, the
 * text comes from the set's upstream repository at the version that README
 * names, or at a pinned commit where the upstream has no such tag.
 *
 * `ranges` are the Private Use Area code points `font-patcher` places each set
 * at. Every Private Use Area code point of a Nerd Font face must fall in one of
 * them, so a release that patches in a set not listed here stops the run.
 */
const NERD_FONTS = 'https://raw.githubusercontent.com/ryanoasis/nerd-fonts/v3.5.1'
const GLYPH_LICENCES = {
  file: 'LICENSE-nerd-fonts-glyphs',
  sets: [
    {
      set: 'Nerd Fonts (font-patcher, Braille, progress indicators and the patched fonts)',
      ranges: [[0xee00, 0xee0b]],
      licence: 'MIT AND OFL-1.1',
      url: `${NERD_FONTS}/LICENSE`,
      sha256: '1f6ad4edae6479aaace3112ede5279a23284ae54b2a34db66357aef5f64df160',
    },
    {
      set: 'Seti-UI 0.8.1 (with the Nerd Fonts original glyphs)',
      ranges: [[0xe5fa, 0xe6ff]],
      licence: 'MIT',
      url: 'https://raw.githubusercontent.com/jesseweed/seti-ui/v0.8.1/LICENSE.md',
      sha256: 'd4d2d888c6a0a220a7b0e2d6013cf37539b0e05ef937002b3b33bdb364575b88',
    },
    {
      set: 'Heavy angle brackets and box drawing (extraglyphs, from Hack)',
      licence: 'MIT',
      url: 'https://raw.githubusercontent.com/source-foundry/Hack/v3.003/LICENSE.md',
      sha256: '1f61bb7c790c59b4b0ecdf304628b94e42ae4c8020094a8c3da73381ab212623',
    },
    {
      set: 'Devicons 2.17.0',
      ranges: [[0xe700, 0xe958]],
      licence: 'MIT',
      url: 'https://raw.githubusercontent.com/devicons/devicon/v2.17.0/LICENSE',
      sha256: '121194741d4a915b9f5890fdd6dd95121f9b1f816517c792358d72d7c838d664',
    },
    {
      set: 'Codicons 0.0.45',
      ranges: [[0xea60, 0xec84]],
      licence: 'CC-BY-4.0',
      url: `${NERD_FONTS}/src/glyphs/codicons/LICENSE.txt`,
      sha256: 'd6239afa918961b465b07bf7411cbe34ff6685854f58553db7966f4881a0211f',
    },
    {
      set: 'Font Awesome 6.5.1',
      ranges: [[0xed00, 0xf2ff]],
      licence: 'CC-BY-4.0',
      url: `${NERD_FONTS}/src/glyphs/font-awesome/LICENSE.txt`,
      sha256: 'de784a808496d49f5f80dd9d1d6e9a51cff712cfbc339e7c25155631ae3cdb5d',
    },
    {
      set: 'Font Awesome Extension 0.0.3',
      ranges: [[0xe200, 0xe2a9]],
      licence: 'MIT',
      url: 'https://raw.githubusercontent.com/AndreLZGava/font-awesome-extension/09d80249058ee8018a45da30add4339289dbb466/LICENCE',
      sha256: 'b47b15d771c4507a75ff65beca3a78168d6af4cca9b45177a1aa817139c64ba5',
    },
    {
      set: 'Font Logos 1.3.0',
      ranges: [[0xf300, 0xf385]],
      licence: 'Unlicense',
      url: 'https://raw.githubusercontent.com/lukas-w/font-logos/v1.3.0/LICENSE',
      sha256: '88d9b4eb60579c191ec391ca04c16130572d7eedc4a86daa58bf28c6e14c9bcd',
    },
    {
      set: 'Material Design Icons (Pictogrammers)',
      ranges: [[0xf0001, 0xf1af0]],
      licence: 'Apache-2.0',
      url: `${NERD_FONTS}/src/glyphs/materialdesign/LICENSE`,
      sha256: '3bae6305bcaa6d10219b999f65c342034c2d40b1c0e8567fa08605e73ccba829',
    },
    {
      set: 'Apache License 2.0, the full text the Material Design Icons licence names',
      licence: 'Apache-2.0',
      url: 'https://www.apache.org/licenses/LICENSE-2.0.txt',
      sha256: 'cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30',
    },
    {
      set: 'Octicons 18.3.0',
      ranges: [[0xf400, 0xf533]],
      licence: 'MIT',
      url: `${NERD_FONTS}/src/glyphs/octicons/LICENSE`,
      sha256: '4f886642f9e8d99eeadd484acdac011c3fde8a338faf52f5ca1408c13b9a9b63',
    },
    {
      set: 'Pomicons 1.001',
      ranges: [[0xe000, 0xe00a]],
      licence: 'OFL-1.1',
      url: `${NERD_FONTS}/src/glyphs/pomicons/LICENSE`,
      sha256: 'cb4797a9745683f287c28833db596e9d68ec43082d59359b3a49c504f0f610ce',
    },
    {
      set: 'Powerline Extra Symbols 1.200',
      ranges: [
        [0xe0a3, 0xe0a3],
        [0xe0b4, 0xe0c8],
        [0xe0ca, 0xe0ca],
        [0xe0cc, 0xe0d7],
      ],
      licence: 'MIT',
      url: `${NERD_FONTS}/src/glyphs/powerline-extra/LICENSE`,
      sha256: '544307a58e6826c24145b2af1c3578b53e2e21ae0e6c67ab4c6abd544304d26a',
    },
    {
      set: 'Powerline Symbols 1.000',
      ranges: [
        [0xe0a0, 0xe0a2],
        [0xe0b0, 0xe0b3],
      ],
      licence: 'MIT',
      url: `${NERD_FONTS}/src/glyphs/powerline-symbols/LICENSE.txt`,
      sha256: '46d5355e4734468135d8e4a30d0916292cc4df2b3ec30aa68c866f82497933be',
    },
    {
      set: 'IEC Power Symbols',
      licence: 'MIT',
      url: 'https://raw.githubusercontent.com/jloughry/Unicode/805536fb6f93604da985d80e0c6b099f98f8b4d9/LICENSE.txt',
      sha256: '11aef1cdf2d58d822e6857e2574870ccc59d4900052bf5c098e319d750e7ac3d',
    },
    {
      set: 'Weather Icons 2.0.10',
      ranges: [[0xe300, 0xe3eb]],
      licence: 'OFL-1.1',
      url: `${NERD_FONTS}/src/glyphs/weather-icons/OFL.txt`,
      sha256: '69cdedc8a4f57a30d68e4f045af8b9cce0ec3b1a6e7eec1ad41737c894f26790',
    },
  ],
}

/**
 * Liberation Sans 2.1.5, under the SIL Open Font License 1.1, which the PDF
 * viewer ships in place of the Liberation Sans 1.07 that pdfjs-dist carries
 * under the GPL v.2 with font exceptions. pdf.js asks for these four files by
 * name as the Helvetica fallback, so they are copied unchanged under the names
 * the release gives them, and the licence keeps the name pdf.js gives its own.
 */
const PDFJS_FONTS = {
  url: 'https://github.com/liberationfonts/liberation-fonts/files/7261482/liberation-fonts-ttf-2.1.5.tar.gz',
  archive: 'liberation-fonts-ttf-2.1.5.tar.gz',
  sha256: '7191c669bf38899f73a2094ed00f7b800553364f90e2637010a69c0e268f25d0',
  directory: 'pdfjs',
  licence: { entry: 'liberation-fonts-ttf-2.1.5/LICENSE', file: 'LICENSE_LIBERATION' },
  faces: Object.fromEntries(
    ['Regular', 'Bold', 'Italic', 'BoldItalic'].map((style) => [
      `liberation-fonts-ttf-2.1.5/LiberationSans-${style}.ttf`,
      `LiberationSans-${style}.ttf`,
    ]),
  ),
}

/** The regular files of a tar archive, by name. */
function untar(bytes) {
  const files = {}
  const text = (at, length) =>
    new TextDecoder().decode(bytes.subarray(at, at + length)).replace(/\0.*$/s, '')
  for (let at = 0; at + 512 <= bytes.length && bytes[at] !== 0; ) {
    const prefix = text(at + 345, 155)
    const name = prefix === '' ? text(at, 100) : `${prefix}/${text(at, 100)}`
    const size = Number.parseInt(text(at + 124, 12).trim() || '0', 8)
    const type = text(at + 156, 1)
    if (type === '0' || type === '') files[name] = bytes.slice(at + 512, at + 512 + size)
    at += 512 + Math.ceil(size / 512) * 512
  }
  return files
}

/**
 * The code points a TrueType font maps, from its format 12 `cmap` subtable. A
 * Nerd Font has one, since Material Design Icons sit outside the Basic
 * Multilingual Plane, and it lists every mapping of the font.
 */
function codepoints(entry, ttf) {
  const view = new DataView(ttf.buffer, ttf.byteOffset, ttf.byteLength)
  let cmap
  for (let table = 0; table < view.getUint16(4); table++) {
    const record = 12 + table * 16
    if (new TextDecoder().decode(ttf.subarray(record, record + 4)) === 'cmap')
      cmap = view.getUint32(record + 8)
  }
  for (let subtable = 0; cmap !== undefined && subtable < view.getUint16(cmap + 2); subtable++) {
    const at = cmap + view.getUint32(cmap + 8 + subtable * 8)
    if (view.getUint16(at) !== 12) continue
    const mapped = new Set()
    for (let group = 0; group < view.getUint32(at + 12); group++) {
      const end = view.getUint32(at + 20 + group * 12)
      for (let code = view.getUint32(at + 16 + group * 12); code <= end; code++) mapped.add(code)
    }
    return mapped
  }
  console.error(`${entry}: no format 12 cmap subtable`)
  process.exit(1)
}

/** The glyph sets a Nerd Font face carries; exits on a Private Use Area code point of none. */
function glyphSets(entry, ttf) {
  const privateUse = [...codepoints(entry, ttf)].filter(
    (code) => (code >= 0xe000 && code <= 0xf8ff) || code >= 0xf0000,
  )
  const inSet = (set, code) => set.ranges.some(([start, end]) => code >= start && code <= end)
  const sets = GLYPH_LICENCES.sets.filter((set) => set.ranges !== undefined)
  const unlicensed = privateUse.filter((code) => !sets.some((set) => inSet(set, code)))
  if (unlicensed.length > 0) {
    const first = unlicensed[0].toString(16)
    console.error(
      `${entry}: ${unlicensed.length} code points in no listed glyph set, first U+${first}`,
    )
    process.exit(1)
  }
  return sets.filter((set) => privateUse.some((code) => inSet(set, code))).map((set) => set.set)
}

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
    const face = { entry, sourceSha256: sha256(ttf), file, sha256: sha256(woff2) }
    if (family.nerdFont) face.glyphSets = glyphSets(entry, ttf)
    faces.push(face)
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

const glyphTexts = []
const glyphSources = []
for (const glyphs of GLYPH_LICENCES.sets) {
  const response = await fetch(glyphs.url)
  if (!response.ok) {
    console.error(`${glyphs.url}: ${response.status} ${response.statusText}`)
    process.exit(1)
  }
  const bytes = new Uint8Array(await response.arrayBuffer())
  const digest = sha256(bytes)
  if (digest !== glyphs.sha256) {
    console.error(`${glyphs.url}: sha256 is ${digest}, pinned ${glyphs.sha256} — refusing it`)
    process.exit(1)
  }
  const text = new TextDecoder().decode(bytes).trim()
  glyphTexts.push(
    `${'-'.repeat(80)}\n${glyphs.set}\nLicense: ${glyphs.licence}\nSource: ${glyphs.url}\n\n${text}`,
  )
  glyphSources.push({ set: glyphs.set, licence: glyphs.licence, url: glyphs.url, sha256: digest })
}
const glyphLicences = `${glyphTexts.join('\n\n')}\n`
writeFileSync(join(target, GLYPH_LICENCES.file), glyphLicences)

const pdfjsResponse = await fetch(PDFJS_FONTS.url)
if (!pdfjsResponse.ok) {
  console.error(`${PDFJS_FONTS.archive}: ${pdfjsResponse.status} ${pdfjsResponse.statusText}`)
  process.exit(1)
}
const pdfjsArchive = new Uint8Array(await pdfjsResponse.arrayBuffer())
const pdfjsDigest = sha256(pdfjsArchive)
if (pdfjsDigest !== PDFJS_FONTS.sha256) {
  console.error(
    `${PDFJS_FONTS.archive}: sha256 is ${pdfjsDigest}, pinned ${PDFJS_FONTS.sha256} — refusing it`,
  )
  process.exit(1)
}
const pdfjsEntries = untar(gunzipSync(pdfjsArchive))
mkdirSync(join(target, PDFJS_FONTS.directory), { recursive: true })
const pdfjsWritten = {}
for (const [entry, file] of [
  ...Object.entries(PDFJS_FONTS.faces),
  [PDFJS_FONTS.licence.entry, PDFJS_FONTS.licence.file],
]) {
  const content = pdfjsEntries[entry]
  if (content === undefined) {
    console.error(`${PDFJS_FONTS.archive}: no ${entry} in the archive`)
    process.exit(1)
  }
  const path = `${PDFJS_FONTS.directory}/${file}`
  writeFileSync(join(target, path), content)
  pdfjsWritten[entry] = { entry, file: path, sha256: sha256(content) }
  process.stdout.write(`${path} from ${entry}\n`)
}
const pdfjsFonts = {
  url: PDFJS_FONTS.url,
  sha256: pdfjsDigest,
  faces: Object.keys(PDFJS_FONTS.faces).map((entry) => pdfjsWritten[entry]),
  licence: pdfjsWritten[PDFJS_FONTS.licence.entry],
}

writeFileSync(
  join(target, 'PROVENANCE.json'),
  `${JSON.stringify(
    {
      conversion: 'wawoff2 2.0.1; full upstream glyph coverage',
      sources: provenance,
      glyphLicences: {
        file: GLYPH_LICENCES.file,
        sha256: sha256(glyphLicences),
        sources: glyphSources,
      },
      pdfjsFonts,
    },
    null,
    2,
  )}\n`,
)
process.stdout.write('wrote the woff2 faces, licences and provenance into src/fonts/\n')
