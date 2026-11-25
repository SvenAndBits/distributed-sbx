/**
 * Which icon a file gets in the tree, curated by hand.
 *
 * The names are `material-icon-theme`'s own, and the SVGs beside this module
 * are a checked-in subset of that package, copied by `make icons` (see
 * `web/scripts/icons.mjs`) so the bundle builds offline and the CSP never has
 * to name another host. A unit test asserts every name here has its file — an
 * entry without one would otherwise be a blank square found on screen.
 *
 * Curated rather than generated from the package's thousand-entry manifest,
 * because a subset is the point: these are the files agents actually leave in
 * a working directory, and every entry costs its SVG in the bundle.
 */

/**
 * Exact filenames first, lowercased — a `Makefile` is not a `.mk` file. When
 * no extension answers either, each also matches as a prefix, so a
 * `Dockerfile.dev` wears the whale too.
 */
export const NAMED_ICONS: Record<string, string> = {
  dockerfile: 'docker',
  containerfile: 'docker',
  makefile: 'makefile',
  license: 'certificate',
  'license.md': 'certificate',
  'license.txt': 'certificate',
  copying: 'certificate',
  readme: 'readme',
  'readme.md': 'readme',
  '.gitignore': 'git',
  '.gitattributes': 'git',
  '.gitmodules': 'git',
  'go.mod': 'go-mod',
  'go.sum': 'go-mod',
  'package.json': 'nodejs',
  'package-lock.json': 'npm',
  'pnpm-lock.yaml': 'pnpm',
  'pnpm-workspace.yaml': 'pnpm',
  'yarn.lock': 'yarn',
  'cargo.toml': 'rust',
  'cargo.lock': 'rust',
  'tsconfig.json': 'tsconfig',
  'biome.json': 'biome',
  '.env': 'tune',
}

/** Extensions, lowercased and without the dot. */
export const FILE_ICONS: Record<string, string> = {
  ts: 'typescript',
  mts: 'typescript',
  cts: 'typescript',
  tsx: 'react_ts',
  js: 'javascript',
  mjs: 'javascript',
  cjs: 'javascript',
  jsx: 'react',
  json: 'json',
  jsonc: 'json',
  md: 'markdown',
  markdown: 'markdown',
  go: 'go',
  rs: 'rust',
  py: 'python',
  rb: 'ruby',
  java: 'java',
  c: 'c',
  h: 'h',
  cpp: 'cpp',
  cc: 'cpp',
  hpp: 'hpp',
  cs: 'csharp',
  fs: 'fsharp',
  css: 'css',
  scss: 'sass',
  sass: 'sass',
  html: 'html',
  htm: 'html',
  yaml: 'yaml',
  yml: 'yaml',
  toml: 'toml',
  xml: 'xml',
  sh: 'console',
  bash: 'console',
  fish: 'console',
  zsh: 'console',
  ps1: 'powershell',
  sql: 'database',
  sqlite: 'database',
  db: 'database',
  svg: 'svg',
  png: 'image',
  jpg: 'image',
  jpeg: 'image',
  gif: 'image',
  webp: 'image',
  avif: 'image',
  ico: 'image',
  pdf: 'pdf',
  zip: 'zip',
  tar: 'zip',
  gz: 'zip',
  tgz: 'zip',
  xz: 'zip',
  zst: 'zip',
  txt: 'document',
  log: 'log',
  csv: 'table',
  tsv: 'table',
  env: 'tune',
  ini: 'settings',
  conf: 'settings',
  cfg: 'settings',
  vue: 'vue',
  svelte: 'svelte',
  swift: 'swift',
  kt: 'kotlin',
  php: 'php',
  lua: 'lua',
  zig: 'zig',
  dart: 'dart',
  ex: 'elixir',
  exs: 'elixir',
  hs: 'haskell',
  ml: 'ocaml',
  mli: 'ocaml',
  r: 'r',
  scala: 'scala',
  tf: 'terraform',
  proto: 'proto',
  graphql: 'graphql',
  gql: 'graphql',
  prisma: 'prisma',
  ttf: 'font',
  otf: 'font',
  woff: 'font',
  woff2: 'font',
  mp3: 'audio',
  wav: 'audio',
  mp4: 'video',
  mov: 'video',
  webm: 'video',
  tex: 'tex',
  diff: 'diff',
  patch: 'diff',
  lock: 'lock',
  wasm: 'assembly',
  nim: 'nim',
  clj: 'clojure',
  erl: 'erlang',
  pl: 'perl',
  cmake: 'cmake',
  gradle: 'gradle',
  groovy: 'groovy',
  doc: 'word',
  docx: 'word',
  // `hubd.Dockerfile` — the extension form of the named files above.
  dockerfile: 'docker',
  containerfile: 'docker',
}

/**
 * Folders whose name says what is inside, lowercased. The value is the closed
 * icon; the open one is the same name with `-open`, which is
 * `material-icon-theme`'s own convention and what `make icons` copies.
 */
export const FOLDER_ICONS: Record<string, string> = {
  src: 'folder-src',
  test: 'folder-test',
  tests: 'folder-test',
  e2e: 'folder-test',
  docs: 'folder-docs',
  doc: 'folder-docs',
  node_modules: 'folder-node',
  dist: 'folder-dist',
  build: 'folder-dist',
  out: 'folder-dist',
  target: 'folder-target',
  '.github': 'folder-github',
  scripts: 'folder-scripts',
  packaging: 'folder-packages',
  packages: 'folder-packages',
  config: 'folder-config',
  '.config': 'folder-config',
  public: 'folder-public',
  assets: 'folder-images',
  images: 'folder-images',
  img: 'folder-images',
  tools: 'folder-tools',
  examples: 'folder-examples',
}

/**
 * Every icon the Listening ports card draws, from `screens/listening-ports.ts`:
 * badges, and the framework beside a process title. These alone also get the
 * package's `<name>_light.svg` when it has one — drawn on the light palette,
 * where a few (next, bun, deno, remix) are otherwise pale grey on white.
 */
export const PORT_ICONS: readonly string[] = [
  'docker',
  'database',
  'nginx',
  'php',
  'nodejs',
  'bun',
  'deno',
  'python',
  'ruby',
  'java',
  'go',
  'console',
  'next',
  'vite',
  'nuxt',
  'astro',
  'remix',
  'svelte',
  'storybook',
  'webpack',
  'nodemon',
  'django',
]

/** The two icons that are not about a name at all. */
export const FALLBACK_ICON = 'file'
export const FOLDER_ICON = 'folder'

/**
 * The icon for one entry: a folder's says whether it is open, a file's comes
 * from its exact name first and its extension second, and anything unknown is
 * a plain file rather than a gap.
 */
export function iconFor(name: string, dir: boolean, open = false): string {
  const lower = name.toLowerCase()
  if (dir) {
    const folder = FOLDER_ICONS[lower] ?? FOLDER_ICON
    return open ? `${folder}-open` : folder
  }

  const named = NAMED_ICONS[lower]
  if (named !== undefined) return named

  const dot = lower.lastIndexOf('.')
  // Not `> -1`: a leading dot is a hidden file's name, not an extension.
  if (dot <= 0) return FALLBACK_ICON

  // The named files match as a prefix when the extension says nothing:
  // `Dockerfile.dev` before the first dot is `dockerfile`, and `.dev` carries
  // no icon of its own. A real extension still wins.
  return (
    FILE_ICONS[lower.slice(dot + 1)] ??
    NAMED_ICONS[lower.slice(0, lower.indexOf('.'))] ??
    FALLBACK_ICON
  )
}
