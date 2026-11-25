import {
  autocompletion,
  type Completion,
  type CompletionContext,
  type CompletionResult,
} from '@codemirror/autocomplete'
import type { Diagnostic } from '@codemirror/lint'
import type { Extension } from '@codemirror/state'
import { type EditorView, hoverTooltip } from '@codemirror/view'
import type { JsonSchema, SchemaNode } from 'json-schema-library'
import { isMap, isNode, isScalar, isSeq, parseDocument, type Node as YamlNode } from 'yaml'

/**
 * YAML checked and completed against a JSON Schema, for the project
 * configuration editor. The schema work is json-schema-library's — validation, `$ref`,
 * `anyOf` and the reduced schema at a location — and this is the glue that
 * turns it into positions in the text: problems for the lint gutter and the
 * Save button, and completions for the key or value under the cursor.
 *
 * eemeli's parsed YAML nodes give the source offsets, so diagnostics and
 * completion point at the operator's text.
 */

/** A problem with the text, where it is and what it says. */
export interface Problem {
  from: number
  to: number
  /** 1-based, for the list under the editor. */
  line: number
  message: string
}

/**
 * The last text each schema checked, and what it found. The dialog asks for
 * a change's problems to gate Save and the linter asks again to draw them; the
 * second ask is answered from here, so each change is validated once.
 */
const lastYamlChecked = new WeakMap<SchemaNode, { text: string; problems: Problem[] }>()

/** Syntax and schema problems in a YAML mapping document. */
export function yamlProblems(text: string, schema: SchemaNode): Problem[] {
  const last = lastYamlChecked.get(schema)
  if (last?.text === text) return last.problems
  const problems = checkYaml(text, schema)
  lastYamlChecked.set(schema, { text, problems })
  return problems
}

function checkYaml(text: string, schema: SchemaNode): Problem[] {
  if (text.trim() === '') return []
  const doc = parseDocument(text, { uniqueKeys: true, merge: true })
  if (doc.errors.length > 0)
    return doc.errors.map((error) => problem(text, error.pos[0], error.pos[1], error.message))
  if (!isMap(doc.contents))
    return [problem(text, 0, text.length, 'the file must be a YAML mapping')]
  let data: unknown
  try {
    data = yamlData(doc)
  } catch (error) {
    return [problem(text, 0, 1, error instanceof Error ? error.message : String(error))]
  }
  const seen = new Set<string>()
  const problems: Problem[] = []
  for (const error of schema.validate(data).errors) {
    const pointer = typeof error.data?.pointer === 'string' ? error.data.pointer : '#'
    const [from, to] = locateYaml(doc.contents, pointer)
    const key = `${from}:${error.message}`
    if (seen.has(key)) continue
    seen.add(key)
    problems.push(problem(text, from, to, error.message))
  }
  return problems.sort((a, b) => a.from - b.from)
}

// YAML aliases may create a cycle that a JSON Schema cannot examine. The
// server's YAML decoder rejects that document; report it before validation.
function yamlData(doc: ReturnType<typeof parseDocument>): unknown {
  const data: unknown = doc.toJS()
  JSON.stringify(data)
  return data
}

function locateYaml(root: YamlNode, pointer: string): [number, number] {
  let node: YamlNode | null = root
  let key: YamlNode | null = null
  for (const step of pointer.replace(/^#/, '').split('/').slice(1).map(unescapePointer)) {
    if (isMap(node)) {
      const pair = [...node.items]
        .reverse()
        .find((item) => isScalar(item.key) && String(item.key.value) === step)
      if (pair === undefined) break
      key = pair.key as YamlNode
      node = pair.value as YamlNode | null
    } else if (isSeq(node)) {
      key = null
      node = node.items[Number(step)] as YamlNode | null
    } else break
  }
  const range = key?.range ?? node?.range
  return range ? [range[0], range[1]] : [0, 1]
}

function problem(text: string, from: number, to: number, message: string): Problem {
  const line = text.slice(0, from).split('\n').length
  return { from, to: Math.max(to, Math.min(from + 1, text.length)), line, message }
}

function unescapePointer(step: string): string {
  return step.replaceAll('~1', '/').replaceAll('~0', '~')
}

function escapePointer(step: string): string {
  return step.replaceAll('~', '~0').replaceAll('/', '~1')
}

/** The problems as CodeMirror diagnostics, read off the editor's own text. */
export function schemaLint(schema: SchemaNode) {
  return (view: EditorView): Diagnostic[] =>
    yamlProblems(view.state.doc.toString(), schema).map(({ from, to, message }) => ({
      from,
      to,
      message,
      severity: 'error',
    }))
}

/** Where the cursor stands in the document, read from the text before it. */
export interface Place {
  /** The keys and indexes leading to the innermost object or array. */
  path: Array<string | number>
  /** A key being written, or a value of the named key or array index. */
  kind: 'key' | 'value'
  /** For a value: the key or index it is the value of. */
  of?: string | number
  /** For a key: the keys the object already has before the cursor. */
  keys?: string[]
}

/**
 * Completions from the schema at the cursor: the keys a mapping may have,
 * with their type and description, and the values a key's schema names —
 * its enum, its const, or true and false.
 *
 * Accepting a key writes the key and its colon, with the cursor where the
 * value goes.
 */
export function schemaAutocompletion(schema: SchemaNode): Extension {
  return autocompletion({ override: [yamlCompletion(schema)] })
}

/** The innermost YAML mapping or sequence at the cursor, including unfinished keys. */
export function yamlPlaceAt(text: string, pos: number): Place | undefined {
  const root = parseDocument(text, { merge: true }).contents
  if (!root) return { path: [], kind: 'key', keys: [] }
  return yamlPlaceIn(root, text, pos, [])
}

function yamlPlaceIn(
  node: YamlNode,
  text: string,
  pos: number,
  path: Array<string | number>,
): Place {
  if (isSeq(node)) {
    const index = node.items.findIndex(
      (item) => isNode(item) && item.range && pos >= item.range[0] && pos <= item.range[2],
    )
    const child = node.items[index]
    if (child && (isMap(child) || isSeq(child)))
      return yamlPlaceIn(child, text, pos, [...path, index])
    return { path, kind: 'value', of: index < 0 ? node.items.length : index }
  }
  if (!isMap(node)) return { path, kind: 'value' }
  const keys = node.items.flatMap((pair) => (isScalar(pair.key) ? [String(pair.key.value)] : []))
  for (const pair of node.items) {
    if (!isScalar(pair.key) || !pair.key.range) continue
    const key = String(pair.key.value)
    const range = isNode(pair.value) ? pair.value.range : undefined
    if (range && pos >= range[0] && pos <= range[2] && (isMap(pair.value) || isSeq(pair.value)))
      return yamlPlaceIn(pair.value, text, pos, [...path, key])
    if (range && pos >= range[0] && pos <= range[2] && isScalar(pair.value)) {
      const keyLine = text.lastIndexOf('\n', pair.key.range[0] - 1) + 1
      const valueLine = text.lastIndexOf('\n', range[0] - 1) + 1
      if (valueLine > keyLine && range[0] - valueLine > pair.key.range[0] - keyLine)
        return { path: [...path, key], kind: 'key', keys: [] }
    }
    if (pos >= pair.key.range[0] && pos <= pair.key.range[1]) return { path, kind: 'key', keys }
    const lineEnd = text.indexOf('\n', pair.key.range[1])
    if (
      pos >= pair.key.range[1] &&
      pos <= (lineEnd < 0 ? text.length : lineEnd) &&
      text.slice(pair.key.range[1], pos).includes(':')
    )
      return { path, kind: 'value', of: key }
  }
  const lineStart = text.lastIndexOf('\n', pos - 1) + 1
  const indent = text.slice(lineStart, pos).match(/^ */)?.[0].length ?? 0
  const previous = [...node.items]
    .reverse()
    .find((pair) => isScalar(pair.key) && pair.key.range && pair.key.range[0] < lineStart)
  if (previous && isScalar(previous.key) && previous.key.range) {
    const keyLine = text.lastIndexOf('\n', previous.key.range[0] - 1) + 1
    if (indent > previous.key.range[0] - keyLine) {
      if (isMap(previous.value) || isSeq(previous.value))
        return yamlPlaceIn(previous.value, text, pos, [...path, String(previous.key.value)])
      if (previous.value === null)
        return { path: [...path, String(previous.key.value)], kind: 'key', keys: [] }
    }
  }
  return { path, kind: 'key', keys }
}

export function yamlCompletion(schema: SchemaNode) {
  return (context: CompletionContext): CompletionResult | null => {
    const { pos, state } = context
    const doc = state.doc.toString()
    const place = yamlPlaceAt(doc, pos)
    if (!place) return null
    const before = state.doc.lineAt(pos).text.slice(0, pos - state.doc.lineAt(pos).from)
    const word = /[\w./-]*$/.exec(before)?.[0] ?? ''
    if (!word && !context.explicit) return null
    let data: unknown
    try {
      data = yamlData(parseDocument(doc, { merge: true }))
    } catch {
      return null // The linter reports this conversion error beside the draft.
    }
    const container = nodeAt(schema, place.path, data) ?? nodeAt(schema, place.path, undefined)
    if (!container) return null
    if (place.kind === 'key') {
      const keys = Object.keys(propertiesOf(container))
      const currentKey = /^\s*([\w./-]+)(?=:)/.exec(state.doc.lineAt(pos).text)?.[1]
      const options: Completion[] = keys
        .filter((key) => !place.keys?.includes(key) || key === currentKey)
        .map((key) => {
          const child = container.getNodeChild(key, valueAt(data, place.path)).node
          return {
            label: key,
            detail: child ? typeName(child) : '',
            info: child?.schema.description,
            type: 'property',
            apply: (view: EditorView, _completion: Completion, from: number, to: number) => {
              const end = to + (/^[\w./-]*/.exec(view.state.sliceDoc(to))?.[0].length ?? 0)
              const line = view.state.doc.lineAt(to).text
              const hasValue = line.slice(end - view.state.doc.lineAt(to).from).startsWith(':')
              view.dispatch({
                changes: { from, to: end, insert: hasValue ? key : `${key}: ` },
                selection: { anchor: from + key.length + (hasValue ? 0 : 2) },
                userEvent: 'input.complete',
              })
            },
          }
        })
      return options.length ? { from: pos - word.length, options, validFor: /^[\w./-]*$/ } : null
    }
    if (place.of === undefined) return null
    const child = container.getNodeChild(place.of, valueAt(data, place.path)).node
    if (!child) return null
    const values = valuesOf(child)
    return values.length
      ? {
          from: pos - word.length,
          options: values.map((value) => ({
            label: JSON.stringify(value),
            type: 'enum',
            apply: (view: EditorView, completion: Completion, from: number, to: number) => {
              let end = to + (/^[\w./-]*/.exec(view.state.sliceDoc(to))?.[0].length ?? 0)
              const quote = from > 0 ? view.state.sliceDoc(from - 1, from) : ''
              const start = quote === '"' || quote === "'" ? from - 1 : from
              if (start !== from && view.state.sliceDoc(end, end + 1) === quote) end++
              view.dispatch({
                changes: { from: start, to: end, insert: completion.label },
                selection: { anchor: start + completion.label.length },
                userEvent: 'input.complete',
              })
            },
          })),
          validFor: /^[\w./-]*$/,
        }
      : null
  }
}

export interface HoverInfo {
  from: number
  to: number
  description?: string
  values: unknown[]
}

/** Schema information on a property name or value. */
export function schemaHoverInfo(
  text: string,
  pos: number,
  schema: SchemaNode,
): HoverInfo | undefined {
  const yamlDoc = parseDocument(text, { merge: true })
  let data: unknown
  try {
    data = yamlData(yamlDoc)
  } catch {
    return undefined // The linter reports this conversion error beside the draft.
  }
  const found = yamlHoverPath(yamlDoc.contents, pos, [])
  if (!found) return undefined
  const [path, from, to] = found
  const node = nodeAt(schema, path, data) ?? nodeAt(schema, path, undefined)
  if (!node) return undefined
  const description = node.resolveRef?.().schema.description ?? node.schema.description
  const values = valuesOf(node)
  if (typeof description !== 'string' && !values.length) return undefined
  return {
    from,
    to,
    description: typeof description === 'string' ? description : undefined,
    values,
  }
}

type HoverPath = [Array<string | number>, number, number]

function yamlHoverPath(
  node: YamlNode | null,
  pos: number,
  path: Array<string | number>,
): HoverPath | undefined {
  if (!node?.range || pos < node.range[0] || pos > node.range[2]) return undefined
  if (isMap(node)) {
    for (const pair of node.items) {
      if (!isScalar(pair.key)) continue
      const key = String(pair.key.value)
      const range = pair.key.range
      if (range && pos >= range[0] && pos <= range[1]) return [[...path, key], range[0], range[1]]
      const found = yamlHoverPath(pair.value as YamlNode | null, pos, [...path, key])
      if (found) return found
    }
  } else if (isSeq(node)) {
    for (const [index, child] of node.items.entries()) {
      const found = yamlHoverPath(child as YamlNode | null, pos, [...path, index])
      if (found) return found
    }
  }
  return [path, node.range[0], node.range[1]]
}

export function schemaHover(schema: SchemaNode): Extension {
  return hoverTooltip((view, pos) => {
    const info = schemaHoverInfo(view.state.doc.toString(), pos, schema)
    if (!info) return null
    return {
      pos: info.from,
      end: info.to,
      create: () => {
        const dom = document.createElement('div')
        dom.className = 'cm-completionInfo'
        dom.textContent = [
          info.description,
          info.values.length
            ? `Values: ${info.values.map((value) => JSON.stringify(value)).join(', ')}`
            : undefined,
        ]
          .filter(Boolean)
          .join('\n')
        dom.style.whiteSpace = 'pre-wrap'
        return { dom }
      },
    }
  })
}

function valueAt(data: unknown, path: Array<string | number>): unknown {
  let value = data
  for (const step of path) {
    if (value === null || typeof value !== 'object') return undefined
    value = (value as Record<string | number, unknown>)[step]
  }
  return value
}

function nodeAt(
  schema: SchemaNode,
  path: Array<string | number>,
  data: unknown,
): SchemaNode | undefined {
  const pointer = `#${path.map((step) => `/${escapePointer(String(step))}`).join('')}`
  return schema.getNode(pointer, data).node ?? undefined
}

function propertiesOf(node: SchemaNode): Record<string, JsonSchema> {
  const properties = node.schema.properties
  return properties !== null && typeof properties === 'object' ? properties : {}
}

/**
 * The values a schema names outright — its enum, its const, true and false for
 * a boolean, null for a null — through `$ref` and across anyOf and oneOf
 * branches, each value once.
 */
function valuesOf(node: SchemaNode): unknown[] {
  const values: unknown[] = []
  const add = (value: unknown) => {
    if (!values.some((held) => JSON.stringify(held) === JSON.stringify(value))) values.push(value)
  }
  const collect = (candidate: SchemaNode) => {
    const { schema, anyOf, oneOf } = candidate.resolveRef?.() ?? candidate
    if (Array.isArray(schema.enum)) for (const value of schema.enum) add(value)
    else if ('const' in schema) add(schema.const)
    else {
      const types = Array.isArray(schema.type) ? schema.type : [schema.type]
      if (types.includes('boolean')) for (const value of [true, false]) add(value)
      if (types.includes('null')) add(null)
    }
    for (const branch of [...(anyOf ?? []), ...(oneOf ?? [])]) collect(branch)
  }
  collect(node)
  return values
}

/** What the schema says a value is, for the completion's detail and template. */
export function typeName(node: SchemaNode): string {
  const names = new Set<string>()
  const collect = (candidate: SchemaNode) => {
    const resolved = candidate.resolveRef?.() ?? candidate
    const { type } = resolved.schema
    if (typeof type === 'string') names.add(type)
    else if (Array.isArray(type)) for (const one of type) names.add(String(one))
    else if (Array.isArray(resolved.schema.enum))
      for (const value of resolved.schema.enum) names.add(value === null ? 'null' : typeof value)
    for (const branch of [...(resolved.anyOf ?? []), ...(resolved.oneOf ?? [])]) collect(branch)
  }
  collect(node)
  return [...names].join(' | ')
}
