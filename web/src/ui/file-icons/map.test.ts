import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'

import {
  FALLBACK_ICON,
  FILE_ICONS,
  FOLDER_ICON,
  FOLDER_ICONS,
  iconFor,
  NAMED_ICONS,
  PORT_ICONS,
} from './map.ts'

/**
 * The map and the checked-in SVGs are two halves of one thing, kept in step by
 * `make icons` — and this is what fails when somebody edits the map and does
 * not run it. An entry without its file would be a blank square, found on
 * screen by whoever expands the wrong directory.
 */

const svg = (name: string): string => join(import.meta.dirname, `${name}.svg`)

describe('the file icon map', () => {
  it('records the installed source package version and license', () => {
    const source = join(import.meta.dirname, '../../../node_modules/material-icon-theme')
    const { version } = JSON.parse(readFileSync(join(source, 'package.json'), 'utf8')) as {
      version: string
    }
    const provenance = readFileSync(join(import.meta.dirname, 'PROVENANCE.md'), 'utf8')
    expect(provenance).toContain(`https://www.npmjs.com/package/material-icon-theme/v/${version}`)
    expect(readFileSync(join(import.meta.dirname, 'LICENSE'), 'utf8')).toBe(
      readFileSync(join(source, 'LICENSE'), 'utf8'),
    )
  })

  // A folder icon is a pair: the closed one, and the `-open` twin `iconFor`
  // derives from it — both have to exist or an expanded folder goes blank.
  const folders = [FOLDER_ICON, ...Object.values(FOLDER_ICONS)]

  const names = new Set([
    ...Object.values(NAMED_ICONS),
    ...Object.values(FILE_ICONS),
    ...folders,
    ...folders.map((name) => `${name}-open`),
    FALLBACK_ICON,
    ...PORT_ICONS,
  ])

  it.each([...names])('has the SVG for %s checked in beside it', (name) => {
    expect(existsSync(svg(name)), `run \`make icons\` to copy ${name}.svg`).toBe(true)
  })

  // A port icon's light twin is copied whenever the package has one; a missing
  // one would leave that icon pale grey on the light palette.
  const pkg = join(import.meta.dirname, '../../../node_modules/material-icon-theme/icons')
  const lights = PORT_ICONS.map((name) => `${name}_light`).filter((name) =>
    existsSync(join(pkg, `${name}.svg`)),
  )

  it('finds the light twins in the package', () => {
    expect(lights).toEqual(['bun_light', 'deno_light', 'next_light', 'remix_light'])
  })

  it.each(lights)('has the light twin %s checked in beside it', (name) => {
    expect(existsSync(svg(name)), `run \`make icons\` to copy ${name}.svg`).toBe(true)
  })

  it('ships the licence beside the vendored icons', () => {
    expect(existsSync(join(import.meta.dirname, 'LICENSE'))).toBe(true)
  })
})

describe('iconFor', () => {
  it('answers a folder by whether it is open, whatever it is called', () => {
    expect(iconFor('src.ts', true)).toBe(FOLDER_ICON)
    expect(iconFor('src.ts', true, true)).toBe(`${FOLDER_ICON}-open`)
  })

  it('gives a named folder its own icon, in both states', () => {
    expect(iconFor('src', true)).toBe('folder-src')
    expect(iconFor('src', true, true)).toBe('folder-src-open')
    expect(iconFor('.github', true)).toBe('folder-github')
    expect(iconFor('Docs', true)).toBe('folder-docs')
  })

  it('recognises a Dockerfile in all three shapes', () => {
    expect(iconFor('Dockerfile', false)).toBe('docker')
    expect(iconFor('hubd.Dockerfile', false)).toBe('docker')
    expect(iconFor('Dockerfile.dev', false)).toBe('docker')
    expect(iconFor('Containerfile', false)).toBe('docker')
    expect(iconFor('node.Containerfile', false)).toBe('docker')
    expect(iconFor('Containerfile.dev', false)).toBe('docker')
  })

  it('lets a real extension beat the prefix form', () => {
    expect(iconFor('dockerfile.go', false)).toBe('go')
  })

  it('lets an exact name beat the extension', () => {
    expect(iconFor('package.json', false)).toBe('nodejs')
    expect(iconFor('other.json', false)).toBe('json')
  })

  it('reads the extension case-insensitively, name and all', () => {
    expect(iconFor('Main.GO', false)).toBe('go')
    expect(iconFor('Makefile', false)).toBe('makefile')
  })

  it('treats a leading dot as a hidden name rather than an extension', () => {
    expect(iconFor('.envrc', false)).toBe(FALLBACK_ICON)
    expect(iconFor('.gitignore', false)).toBe('git')
  })

  it('falls back to a plain file for anything unknown', () => {
    expect(iconFor('mystery.xyzzy', false)).toBe(FALLBACK_ICON)
    expect(iconFor('no-extension', false)).toBe(FALLBACK_ICON)
  })
})
