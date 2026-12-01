import { readdirSync, readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { dirname, join, sep } from 'node:path'
import type { Plugin } from 'vite'

/**
 * The third-party notices of a bundle, generated from the modules the bundler
 * put into it.
 *
 * Every package a bundled module belongs to is listed with its licence and the
 * complete text of each licence and NOTICE file at its root. The build fails
 * when a bundled package declares a licence outside `ALLOWED_LICENCES`, or has
 * no licence file: the repository is licensed under AGPL-3.0 and individually
 * by its owner, which only permissively licensed bundled code allows. Plain
 * ECMAScript with type annotations, so `daemon/sandbox/opencodelogin/build.mjs`
 * loads it with Node's type stripping.
 */

export const NOTICES_FILE = 'THIRD_PARTY_NOTICES.txt'

/** SPDX identifiers a bundled package may be used under. */
export const ALLOWED_LICENCES = new Set([
  '0BSD',
  'Apache-2.0',
  'BSD-2-Clause',
  'BSD-3-Clause',
  'ISC',
  'MIT',
])

/** A licence that does not come from a bundled package: a font or an icon set. */
export type AssetLicence = {
  name: string
  licence: string
  /** The licence text's file, relative to the working directory of the build. */
  file: string
}

export type NoticesOptions = {
  /** What the notices are for, for the heading. */
  title: string
  /** Absolute paths, or bundler module ids, of every bundled module. */
  modules: Iterable<string>
  /**
   * Licences for packages whose `package.json` has no `license` field, by
   * package name. Each entry names the licence the package's own licence file
   * states.
   */
  declared?: Record<string, string>
  /**
   * Packages whose code reaches the bundle outside the module graph, resolved
   * from the working directory of the build.
   */
  packages?: string[]
  assets?: AssetLicence[]
}

type BundledPackage = {
  name: string
  version: string
  licence: string
  expression: string
  texts: { file: string; text: string }[]
}

const nodeModules = `${sep}node_modules${sep}`

/**
 * The directory of the package a module file belongs to, or `undefined` for a
 * module of the bundle's own source.
 */
export function packageRoot(file: string): string | undefined {
  const at = file.lastIndexOf(nodeModules)
  if (at < 0) return undefined
  const segments = file.slice(at + nodeModules.length).split(sep)
  const depth = segments[0]?.startsWith('@') ? 2 : 1
  return join(file.slice(0, at + nodeModules.length), ...segments.slice(0, depth))
}

/**
 * The licence a package is used under, from its SPDX expression: the
 * expression itself when every part of it is allowed, or the first allowed
 * alternative of an `OR`. `undefined` when no reading of it is allowed, or
 * when it is more than a flat `OR` of flat `AND`s.
 */
export function chooseLicence(expression: string): string | undefined {
  const flat = expression.trim().replace(/^\((.*)\)$/, '$1')
  if (/[()]|\sWITH\s/.test(flat)) return undefined
  return flat
    .split(/\s+OR\s+/)
    .find((alternative) =>
      alternative.split(/\s+AND\s+/).every((part) => ALLOWED_LICENCES.has(part.trim())),
    )
}

const licenceFile = /^(licen[cs]e|copying|notice)([-._].*)?$/i

function readPackage(root: string, declared: Record<string, string>): BundledPackage {
  const manifest = JSON.parse(readFileSync(join(root, 'package.json'), 'utf8'))
  const name = String(manifest.name)
  const expression =
    typeof manifest.license === 'string' ? manifest.license : (declared[name] ?? 'unknown')
  const texts = readdirSync(root, { withFileTypes: true })
    .filter((entry) => entry.isFile() && licenceFile.test(entry.name))
    .map((entry) => entry.name)
    .sort()
    .map((file) => ({ file, text: readFileSync(join(root, file), 'utf8').trim() }))
  return {
    name,
    version: String(manifest.version),
    licence: chooseLicence(expression) ?? '',
    expression,
    texts,
  }
}

/**
 * Bundler-generated modules (`\0` ids) that carry code from a package: the
 * helpers Vite and its bundler inject. Any other generated module fails the
 * build, so its origin is looked at before it ships.
 */
const generatedModuleOwners: [RegExp, string][] = [
  [/^\0vite\//, 'vite'],
  [/^\0rolldown\/runtime/, 'rolldown'],
]

const requireFromHere = createRequire(import.meta.url)

function generatedModuleRoot(id: string): string | undefined {
  const owner = generatedModuleOwners.find(([pattern]) => pattern.test(id))?.[1]
  if (owner === undefined) return undefined
  // rolldown is vite's dependency, so it is resolved from vite's directory.
  const from = owner === 'vite' ? requireFromHere : createRequire(requireFromHere.resolve('vite'))
  return dirname(from.resolve(`${owner}/package.json`))
}

/** The notices text, or an error naming every package that may not be bundled. */
export function thirdPartyNotices(options: NoticesOptions): string {
  const roots = new Set<string>()
  const problems: string[] = []
  for (const module of options.modules) {
    if (module.startsWith('\0')) {
      const root = generatedModuleRoot(module)
      if (root === undefined)
        problems.push(`generated module ${JSON.stringify(module)}: unknown origin`)
      else roots.add(root)
      continue
    }
    const root = packageRoot(module.replace(/[?#].*$/, ''))
    if (root !== undefined) roots.add(root)
  }

  const fromBuild = createRequire(join(process.cwd(), 'package.json'))
  // Through the package's entry point: not every package exports its package.json.
  for (const name of options.packages ?? []) {
    const root = packageRoot(fromBuild.resolve(name))
    if (root === undefined) problems.push(`${name}: not resolved inside node_modules`)
    else roots.add(root)
  }

  const packages = new Map<string, BundledPackage>()
  for (const root of roots) {
    const bundled = readPackage(root, options.declared ?? {})
    packages.set(`${bundled.name}@${bundled.version}`, bundled)
  }
  const sorted = [...packages.entries()].sort(([a], [b]) => a.localeCompare(b))
  for (const [id, bundled] of sorted) {
    if (bundled.licence === '') problems.push(`${id}: licence ${bundled.expression} is not allowed`)
    if (bundled.texts.length === 0) problems.push(`${id}: no licence file`)
  }
  if (problems.length > 0)
    throw new Error(`Third-party notices for ${options.title}:\n  ${problems.join('\n  ')}`)

  const rule = '='.repeat(80)
  const sections = sorted.map(([id, bundled]) => {
    const licence =
      bundled.licence === bundled.expression
        ? bundled.licence
        : `${bundled.licence} (chosen from ${bundled.expression})`
    const texts = bundled.texts.map(({ file, text }) => `--- ${file} ---\n\n${text}`)
    return [rule, id, `License: ${licence}`, '', ...texts].join('\n')
  })
  for (const asset of options.assets ?? []) {
    const text = readFileSync(asset.file, 'utf8').trim()
    sections.push([rule, asset.name, `License: ${asset.licence}`, '', text].join('\n'))
  }
  return `Third-party software in ${options.title}\n\n${sections.join('\n\n')}\n`
}

/**
 * Emits `NOTICES_FILE` beside the bundle, covering every module of every
 * chunk and the given asset licences.
 */
export function thirdPartyNoticesFile(options: Omit<NoticesOptions, 'modules'>): Plugin {
  return {
    name: 'third-party-notices',
    apply: 'build',
    generateBundle(_, bundle) {
      const modules = Object.values(bundle).flatMap((output) =>
        output.type === 'chunk' ? output.moduleIds : [],
      )
      this.emitFile({
        type: 'asset',
        fileName: NOTICES_FILE,
        source: thirdPartyNotices({ ...options, modules }),
      })
    },
  }
}
