import { ensureSyntaxTree, LanguageSupport, StreamLanguage } from '@codemirror/language'
import { EditorState } from '@codemirror/state'
import { classHighlighter, highlightTree } from '@lezer/highlight'
import { describe, expect, it } from 'vitest'

import {
  FILE_LANGUAGES,
  grammarFor,
  grammarNames,
  languageFor,
  NAMED_LANGUAGES,
} from './highlight.ts'

/**
 * The maps and the grammar loaders are two halves of one thing — like the
 * icon map and its SVGs — and this is what fails when an entry is added
 * without its loader, or with a loader that names an export its package does
 * not have. `grammarFor` rejects on an unknown language, so a dangling entry
 * would be a broken file view found by whoever opens the wrong file.
 *
 * The imports are the real ones — no mock stands in for the thing being
 * audited — so a chunk that will not resolve fails here.
 */

describe('the language map', () => {
  // `markdown` is in no map — the source face names it directly — and it
  // still has to load like the rest.
  const names = new Set([
    ...Object.values(NAMED_LANGUAGES),
    ...Object.values(FILE_LANGUAGES),
    'markdown',
  ])

  it('names no grammar it has no loader for, and keeps no loader nothing names', () => {
    expect([...names].sort()).toEqual(grammarNames().sort())
  })

  it.each([...names])('loads the %s grammar', async (name) => {
    const loaded = await grammarFor(name)
    // Either of the two shapes a loader may hand back, and nothing else: a
    // package whose export moved would resolve to `undefined` here.
    expect(loaded instanceof LanguageSupport || loaded instanceof StreamLanguage).toBe(true)
  })
})

describe('languageFor', () => {
  it.each([
    ['#!/usr/bin/python3', 'python'],
    ['#!/usr/local/bin/python3.12 -u', 'python'],
    ['#!/usr/bin/env python3\r', 'python'],
    ['#!/usr/bin/env -S python3 -u', 'python'],
    ['#!/usr/bin/env -S /usr/bin/python3 -u', 'python'],
    ['#! /bin/bash', 'bash'],
    ['#!/bin/sh', 'bash'],
    ['#!/usr/bin/env node', 'javascript'],
    ['#!/usr/bin/env ruby', 'ruby'],
    ['#!/usr/bin/php', 'php'],
  ])('detects %s in an extensionless script', (directive, language) => {
    expect(languageFor('run', `${directive}\nprint('hello')\n`)).toBe(language)
    expect(languageFor('run.unknown', `${directive}\n`)).toBe(language)
  })

  it.each([
    'print("python3")',
    '#!',
    '\n#!/usr/bin/python3',
    '#!/usr/bin/python-wrapper',
    '#!/usr/bin/env',
    '#!/usr/bin/env -S',
    '#!/usr/bin/env --unknown python3',
    '#!/usr/bin/env bun',
    '#!/usr/bin/fish',
  ])('leaves unsupported or missing directives plain: %s', (text) => {
    expect(languageFor('run', text)).toBeUndefined()
  })

  it('keeps recognised filenames ahead of shebangs', () => {
    expect(languageFor('run.ts', '#!/usr/bin/env node')).toBe('typescript')
    expect(languageFor('Makefile', '#!/usr/bin/python3')).toBe('makefile')
  })

  it('reads the extension, case-insensitively', () => {
    expect(languageFor('main.go')).toBe('go')
    expect(languageFor('Main.GO')).toBe('go')
  })

  it('sends tsx and jsx to their own grammars, not plain typescript', () => {
    expect(languageFor('kit.tsx')).toBe('tsx')
    expect(languageFor('kit.jsx')).toBe('jsx')
  })

  it('lets a whole name answer where no extension does', () => {
    expect(languageFor('Makefile')).toBe('makefile')
    expect(languageFor('Dockerfile')).toBe('dockerfile')
  })

  it('recognises a Dockerfile in all three shapes', () => {
    expect(languageFor('Dockerfile')).toBe('dockerfile')
    expect(languageFor('hubd.Dockerfile')).toBe('dockerfile')
    expect(languageFor('Dockerfile.dev')).toBe('dockerfile')
    expect(languageFor('Containerfile')).toBe('dockerfile')
    expect(languageFor('node.Containerfile')).toBe('dockerfile')
    expect(languageFor('Containerfile.dev')).toBe('dockerfile')
  })

  it('lets a real extension beat the prefix form', () => {
    expect(languageFor('dockerfile.go')).toBe('go')
  })

  it('treats a leading dot as a hidden name rather than an extension', () => {
    expect(languageFor('.go')).toBeUndefined()
  })

  it('reads a dotenv file, and its variants, as shell', () => {
    expect(languageFor('.env')).toBe('bash')
    expect(languageFor('.env.local')).toBe('bash')
    expect(languageFor('.env.production')).toBe('bash')
    expect(languageFor('.envrc')).toBe('bash')
    expect(languageFor('prod.env')).toBe('bash')
    expect(languageFor('.env.go')).toBe('go')
  })

  it('answers nothing for a language it does not carry, which stays plain', () => {
    expect(languageFor('program.cob')).toBeUndefined()
    expect(languageFor('no-extension')).toBeUndefined()
  })
})

describe('grammarFor', () => {
  it('reads a Go file with the real grammar: the keyword is a keyword', async () => {
    expect(await tokens('func main() { s := "hi" }', 'go')).toMatchObject({
      func: 'keyword',
      '"hi"': 'string',
    })
  })

  it('reads tsx with the JSX-aware grammar, and typescript without it', async () => {
    const jsx = 'const a = <div className="x" />'
    // The attribute is a name inside an element, which only a JSX-aware
    // parse produces; the same line read as plain TypeScript is a syntax
    // error, so the two configurations are really two grammars.
    expect(await tokens(jsx, 'tsx')).toMatchObject({ className: 'propertyName' })
    expect(await tokens(jsx, 'typescript')).not.toMatchObject({ className: 'propertyName' })
  })

  it('reads toml with the real mode, not the ini double', async () => {
    // A bare datetime is a TOML value; a properties file would see prose.
    expect(await tokens('born = 1979-05-27T07:32:00Z', 'toml')).toMatchObject({
      '1979-05-27T07:32:00Z': 'atom',
    })
  })

  it('colours a Makefile, which CodeMirror ships no mode for', async () => {
    expect(await tokens('build: deps\n\tgo build $(FLAGS)\n', 'makefile')).toMatchObject({
      build: 'variableName definition',
      '$(FLAGS)': 'variableName',
    })
  })

  it('keeps colouring a jsonc file on the far side of a comment', async () => {
    // CodeMirror publishes no jsonc, so the map sends it to JSON's grammar.
    // The comment is the one thing that parser does not know: what this
    // proves is that it recovers from it rather than giving up, so the pair
    // on the line after is still a key and a number.
    expect(await tokens('{\n  // why\n  "a": 1\n}\n', 'jsonc')).toMatchObject({
      '"a"': 'propertyName',
      '1': 'number',
    })
  })

  it('rejects a language no map can name', async () => {
    await expect(grammarFor('cobol')).rejects.toThrow('no grammar for cobol')
  })
})

/**
 * `text` parsed by `language`'s real grammar, as the tokens it produced: the
 * source text of every highlighted range against the tag names the highlight
 * style keys on. Highlighting the parse tree is what the view does, so this
 * is that, without a DOM.
 */
async function tokens(text: string, language: string): Promise<Record<string, string>> {
  const loaded = await grammarFor(language)
  const state = EditorState.create({ doc: text, extensions: [loaded] })
  const tree = ensureSyntaxTree(state, state.doc.length, 5000)
  if (tree === null) throw new Error(`${language} did not parse in time`)

  const found: Record<string, string> = {}
  highlightTree(tree, classHighlighter, (from, to, classes) => {
    found[state.doc.sliceString(from, to)] = classes.replaceAll('tok-', '').trim()
  })

  return found
}
