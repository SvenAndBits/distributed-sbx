import type { Language, LanguageSupport, StreamParser } from '@codemirror/language'

/**
 * Syntax highlighting for the file pane: CodeMirror 6's languages, loaded one
 * at a time.
 *
 * One engine serves both the read-only view and the editing that comes after
 * it, so a file never changes how it is coloured by becoming editable. Every
 * language is behind a dynamic `import()` the bundler splits out — a Lezer
 * grammar where CodeMirror ships one, a `StreamLanguage` over a legacy mode
 * for the long tail — and each is a chunk of its own, fetched the first time
 * a file of that language is opened. The main bundle carries only the maps
 * below: every import here is a type or an `import()`, so opening the hub
 * fetches no CodeMirror at all — the view itself is lazy too, and the maps
 * are what the pane consults before deciding to want it. A file whose
 * language is not here still shows, as plain text.
 *
 * The colours live with the view, in `code-view.tsx`, because they are only
 * ever wanted by whoever is drawing one.
 */

/**
 * Above this, no highlighting: the parser walks the whole text on the main
 * thread, and a bundle or a lockfile of a few megabytes freezes the tab for
 * as long as that takes. A quarter megabyte of source is a large hand-written
 * file and still highlights in the time a paint takes; past it the pane falls
 * back to plain text, which is instant at any size. It gates the markdown
 * renderer for the same reason.
 */
export const HIGHLIGHT_CAP = 256 * 1024

/**
 * Whole filenames whose language no extension carries, lowercased. Each also
 * matches as a prefix — `Dockerfile.dev` is the same language as `Dockerfile`,
 * a convention Docker's own tooling honours.
 */
export const NAMED_LANGUAGES: Record<string, string> = {
  dockerfile: 'dockerfile',
  containerfile: 'dockerfile',
  makefile: 'makefile',
  gnumakefile: 'makefile',
  // CodeMirror publishes no dotenv grammar. The shell mode reads one as it is
  // written — `KEY=value`, `export KEY=value`, quotes, `#` comments — so an
  // `.env` and its `.env.local`, `.env.production` variants are shell, and so
  // is an `.envrc`, which is one.
  '.env': 'bash',
  '.envrc': 'bash',
}

/** Extensions, lowercased and without the dot. */
export const FILE_LANGUAGES: Record<string, string> = {
  go: 'go',
  ts: 'typescript',
  mts: 'typescript',
  cts: 'typescript',
  tsx: 'tsx',
  js: 'javascript',
  mjs: 'javascript',
  cjs: 'javascript',
  jsx: 'jsx',
  json: 'json',
  jsonc: 'jsonc',
  yaml: 'yaml',
  yml: 'yaml',
  toml: 'toml',
  ini: 'ini',
  rs: 'rust',
  py: 'python',
  rb: 'ruby',
  php: 'php',
  java: 'java',
  kt: 'kotlin',
  kts: 'kotlin',
  swift: 'swift',
  c: 'c',
  h: 'c',
  cpp: 'cpp',
  cc: 'cpp',
  cxx: 'cpp',
  hpp: 'cpp',
  cs: 'csharp',
  sql: 'sql',
  sh: 'bash',
  // `prod.env`, `.env` by another name.
  env: 'bash',
  bash: 'bash',
  zsh: 'bash',
  css: 'css',
  html: 'html',
  htm: 'html',
  xml: 'xml',
  diff: 'diff',
  patch: 'diff',
  // No `md` entry: `decide()` sends markdown to the renderer before this map
  // is consulted. The language is in `GRAMMARS` for the renderer's source
  // face, which names it directly.
  mk: 'makefile',
  // `hubd.Dockerfile` — the extension form of the named files above.
  dockerfile: 'dockerfile',
  containerfile: 'dockerfile',
}

/**
 * What a loader hands back: either a `LanguageSupport` bundle from one of
 * CodeMirror's own language packages, or a bare `Language` — which is what a
 * legacy mode wrapped in `StreamLanguage` is. Both are extensions, so the
 * view configures either one the same way.
 */
export type Grammar = LanguageSupport | Language

/**
 * A legacy CodeMirror 5 mode as a language. `StreamLanguage` is fetched with
 * the mode rather than imported: this module is reached from the file pane's
 * first render, and nothing of CodeMirror should be in that chunk.
 */
async function legacy(parser: StreamParser<unknown>): Promise<Language> {
  const { StreamLanguage } = await import('@codemirror/language')

  return StreamLanguage.define(parser)
}

/**
 * One loader per language the maps can name, each a literal `import()` so the
 * bundler can see it and split it. The audit test walks the maps against this
 * record and runs every entry, so a map entry without its loader — or a
 * loader that will not resolve, or that names an export the package does not
 * have — fails there rather than on whoever opens the wrong file.
 *
 * A Lezer grammar wherever CodeMirror publishes one; a legacy mode where it
 * does not. `makefile` is neither: CodeMirror has never shipped one, and this
 * repository is read through its `Makefile`s, so `makefile-mode.ts` is ours.
 */
const GRAMMARS: Record<string, () => Promise<Grammar>> = {
  bash: async () => await legacy((await import('@codemirror/legacy-modes/mode/shell')).shell),
  c: async () => await legacy((await import('@codemirror/legacy-modes/mode/clike')).c),
  cpp: async () => (await import('@codemirror/lang-cpp')).cpp(),
  csharp: async () => await legacy((await import('@codemirror/legacy-modes/mode/clike')).csharp),
  css: async () => (await import('@codemirror/lang-css')).css(),
  diff: async () => await legacy((await import('@codemirror/legacy-modes/mode/diff')).diff),
  dockerfile: async () =>
    await legacy((await import('@codemirror/legacy-modes/mode/dockerfile')).dockerFile),
  go: async () => (await import('@codemirror/lang-go')).go(),
  html: async () => (await import('@codemirror/lang-html')).html(),
  ini: async () =>
    await legacy((await import('@codemirror/legacy-modes/mode/properties')).properties),
  java: async () => (await import('@codemirror/lang-java')).java(),
  javascript: async () => (await import('@codemirror/lang-javascript')).javascript(),
  json: async () => (await import('@codemirror/lang-json')).json(),
  // JSON's own grammar, because CodeMirror publishes no jsonc. A Lezer parse
  // recovers from what it does not know rather than giving up on the file, so
  // the comment costs the lines around it nothing.
  jsonc: async () => (await import('@codemirror/lang-json')).json(),
  jsx: async () => (await import('@codemirror/lang-javascript')).javascript({ jsx: true }),
  kotlin: async () => await legacy((await import('@codemirror/legacy-modes/mode/clike')).kotlin),
  makefile: async () => await legacy((await import('./makefile-mode.ts')).makefile),
  markdown: async () => (await import('@codemirror/lang-markdown')).markdown(),
  php: async () => (await import('@codemirror/lang-php')).php(),
  python: async () => (await import('@codemirror/lang-python')).python(),
  ruby: async () => await legacy((await import('@codemirror/legacy-modes/mode/ruby')).ruby),
  rust: async () => (await import('@codemirror/lang-rust')).rust(),
  sql: async () => (await import('@codemirror/lang-sql')).sql(),
  swift: async () => await legacy((await import('@codemirror/legacy-modes/mode/swift')).swift),
  toml: async () => await legacy((await import('@codemirror/legacy-modes/mode/toml')).toml),
  tsx: async () =>
    (await import('@codemirror/lang-javascript')).javascript({ typescript: true, jsx: true }),
  typescript: async () =>
    (await import('@codemirror/lang-javascript')).javascript({ typescript: true }),
  xml: async () => (await import('@codemirror/lang-xml')).xml(),
  yaml: async () => (await import('@codemirror/lang-yaml')).yaml(),
}

/** Prefer a recognised name; otherwise inspect the text's interpreter directive. */
export function languageFor(name: string, text = ''): string | undefined {
  return languageForName(name) ?? shebangLanguage(text)
}

function languageForName(name: string): string | undefined {
  const lower = name.toLowerCase()
  const named = NAMED_LANGUAGES[lower]
  if (named !== undefined) return named
  const dot = lower.lastIndexOf('.')
  if (dot <= 0) return undefined

  // The named files match as a prefix when the extension says nothing:
  // `Dockerfile.dev` before the first dot is `dockerfile`, and `.dev` carries
  // no language of its own. A real extension still wins, so a `dockerfile.go`
  // would stay Go. A hidden name's leading dot is part of the name, so the
  // prefix of `.env.local` is `.env`, not the empty string before it.
  return (
    FILE_LANGUAGES[lower.slice(dot + 1)] ?? NAMED_LANGUAGES[lower.slice(0, lower.indexOf('.', 1))]
  )
}

/** Only explicit interpreters on the first line count; source text is never executed. */
function shebangLanguage(text: string): string | undefined {
  const directive = /^#![^\r\n]*/.exec(text)?.[0]
  // The caller's text may be ordinary prose rather than a script.
  if (directive === undefined) return undefined
  const words = directive
    .slice(2)
    .trim()
    .split(/[\t ]+/)
  let interpreter = words.shift()?.split('/').pop()
  if (interpreter === 'env') {
    if (words[0] === '-S') words.shift()
    interpreter = words.shift()?.split('/').pop()
  }
  // Unsupported or incomplete env arguments do not identify a language.
  if (interpreter === undefined) return undefined
  if (/^python(?:\d+(?:\.\d+)*)?$/.test(interpreter)) return 'python'
  switch (interpreter) {
    case 'sh':
    case 'bash':
    case 'dash':
    case 'zsh':
    case 'ksh':
      return 'bash'
    case 'node':
    case 'nodejs':
      return 'javascript'
    case 'ruby':
      return 'ruby'
    case 'php':
      return 'php'
    default:
      return undefined
  }
}

/**
 * `language` as a CodeMirror extension, fetching its chunk on the way.
 *
 * Async because the grammar is still a chunk on the server: the first file of
 * a language awaits its fetch, every later one finds it cached by the module
 * loader.
 */
export function grammarFor(language: string): Promise<Grammar> {
  const load = GRAMMARS[language]
  if (load === undefined) return Promise.reject(new Error(`no grammar for ${language}`))

  return load()
}

/** Every language a map may name, for the test that audits the loaders. */
export function grammarNames(): string[] {
  return Object.keys(GRAMMARS)
}
