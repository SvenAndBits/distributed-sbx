import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { CompletionContext } from '@codemirror/autocomplete'
import { EditorState } from '@codemirror/state'
import { compileSchema, type JsonSchema } from 'json-schema-library'
import { describe, expect, it } from 'vitest'
import {
  schemaHoverInfo,
  typeName,
  yamlCompletion,
  yamlPlaceAt,
  yamlProblems,
} from './json-schema.ts'

/** A small schema with every shape the glue reads: types, enums, $ref, nesting. */
const SMALL = compileSchema({
  $schema: 'http://json-schema.org/draft-07/schema#',
  type: 'object',
  additionalProperties: false,
  $defs: { mode: { type: 'string', enum: ['plan', 'auto'], description: 'How it runs' } },
  properties: {
    model: { type: 'string', description: 'The model' },
    verbose: { type: 'boolean' },
    retries: { type: 'integer' },
    mode: { $ref: '#/$defs/mode' },
    env: { type: 'object', additionalProperties: { type: 'string' } },
    permissions: {
      type: 'object',
      properties: { allow: { type: 'array', items: { type: 'string' } } },
    },
  },
})

/** The text with `|` marking the cursor, and the cursor's offset. */
function cursor(marked: string): [string, number] {
  const at = marked.indexOf('|')
  return [marked.slice(0, at) + marked.slice(at + 1), at]
}

/** The sandbox configuration schema the project configuration editor is served. */
const SANDBOX = compileSchema(
  JSON.parse(
    readFileSync(join(import.meta.dirname, '../../../daemon/sandbox/sandbox.schema.json'), 'utf8'),
  ) as JsonSchema,
)

describe('yamlProblems against the sandbox schema', () => {
  it('accepts a valid configuration and underlines what the schema refuses', () => {
    expect(yamlProblems('cpus: 2\nharnesses: [opencode]\n', SANDBOX)).toEqual([])
    const text = 'cpus: 0\nharnesses: [vim]\nbogus: 1\n'
    expect(
      yamlProblems(text, SANDBOX).map((problem) => [
        problem.line,
        text.slice(problem.from, problem.to),
      ]),
    ).toEqual([
      [1, 'cpus'],
      [2, 'vim'],
      [3, 'bogus'],
    ])
  })

  it('completes the sandbox keys and enum values', () => {
    const [doc, pos] = cursor('cpus: 2\nharn|')
    const keys = yamlCompletion(SANDBOX)(
      new CompletionContext(EditorState.create({ doc }), pos, false),
    )
    expect(keys?.options.map((option) => option.label)).toContain('harnesses')
    const [value, at] = cursor('harnesses:\n  - o|')
    expect(
      yamlCompletion(SANDBOX)(
        new CompletionContext(EditorState.create({ doc: value }), at, false),
      )?.options.map((option) => option.label),
    ).toEqual(['"claude-code"', '"opencode"'])
  })
})

describe('valuesOf, through completion', () => {
  it('offers the values of type arrays and of enums inside anyOf and oneOf', () => {
    const schema = compileSchema({
      type: 'object',
      $defs: { level: { enum: ['low', 'high'] } },
      properties: {
        flag: { type: ['boolean', 'null'] },
        either: { anyOf: [{ $ref: '#/$defs/level' }, { type: 'boolean' }] },
        one: { oneOf: [{ const: 'only' }, { enum: ['only', 'other'] }] },
      },
    })
    const labels = (marked: string) => {
      const [doc, pos] = cursor(marked)
      const result = yamlCompletion(schema)(
        new CompletionContext(EditorState.create({ doc }), pos, true),
      )
      if (result === null || result instanceof Promise) return []
      return result.options.map((option) => option.label)
    }
    expect(labels('flag: |')).toEqual(['true', 'false', 'null'])
    expect(labels('either: |')).toEqual(['"low"', '"high"', 'true', 'false'])
    expect(labels('one: |')).toEqual(['"only"', '"other"'])
  })
})

describe('typeName', () => {
  it('names a type through $ref and anyOf', () => {
    const schema = compileSchema({
      type: 'object',
      $defs: { text: { type: 'string' } },
      properties: {
        either: { anyOf: [{ $ref: '#/$defs/text' }, { type: 'array' }] },
        picked: { enum: ['a', 'b'] },
      },
    })
    const child = (key: string) => {
      const node = schema.getNodeChild(key).node
      if (node === undefined) throw new Error(`no schema for ${key}`)
      return node
    }
    expect(typeName(child('either'))).toBe('string | array')
    expect(typeName(child('picked'))).toBe('string')
  })
})

describe('YAML schema glue', () => {
  it('locates nested mapping keys, array values and syntax failures', () => {
    const text = 'permissions:\n  allow:\n    - Bash\n    - 3\nmodel: 4\n'
    expect(yamlProblems(text, SMALL).map(({ from, to }) => text.slice(from, to))).toEqual([
      '3',
      'model',
    ])
    const invalid = 'mode: [unterminated'
    expect(yamlProblems(invalid, SMALL)[0]?.from).toBeGreaterThan(0)
    expect(yamlProblems('[]', SMALL)[0]?.message).toBe('the file must be a YAML mapping')
    expect(yamlProblems('', SMALL)).toEqual([])
    expect(yamlProblems(text, SMALL)).toBe(yamlProblems(text, SMALL))
  })

  it('reports unresolved aliases and accepts YAML merge keys like the server decoder', () => {
    const unknown = yamlProblems('mode: *missing\n', SMALL)
    expect(unknown).toHaveLength(1)
    expect(unknown[0]?.message).toContain('Unresolved alias')
    expect(yamlProblems('<<: {mode: plan}\n', SMALL)).toEqual([])
    const [doc, at] = cursor('mode: *miss|ing\n')
    expect(
      yamlCompletion(SMALL)(new CompletionContext(EditorState.create({ doc }), at, true)),
    ).toBeNull()
    expect(schemaHoverInfo(doc, at, SMALL)).toBeUndefined()
    const cyclic = 'network: &n {allow: [*n]}\n'
    expect(yamlProblems(cyclic, SMALL)[0]?.message).toContain('circular')
    expect(schemaHoverInfo(cyclic, cyclic.indexOf('allow'), SMALL)).toBeUndefined()
  })

  it('reads the key and value context of incomplete nested YAML', () => {
    const text = 'permissions:\n  allow:\n    - Bash\n  |'
    const [doc, pos] = cursor(text)
    expect(yamlPlaceAt(doc, pos)).toEqual({ path: ['permissions'], kind: 'key', keys: ['allow'] })
    const [value, at] = cursor('mode: p|')
    expect(yamlPlaceAt(value, at)).toEqual({ path: [], kind: 'value', of: 'mode' })
    const [nested, nestedAt] = cursor('permissions:\n  all|')
    const result = yamlCompletion(SMALL)(
      new CompletionContext(EditorState.create({ doc: nested }), nestedAt, false),
    )
    expect(result?.options.map((option) => option.label)).toContain('allow')
  })

  it('completes YAML keys and schema enum values', () => {
    const [doc, pos] = cursor('mode: plan\nmo|')
    const result = yamlCompletion(SMALL)(
      new CompletionContext(EditorState.create({ doc }), pos, false),
    )
    expect(result?.options.map((option) => option.label)).toContain('model')
    expect(result?.options.map((option) => option.label)).not.toContain('mode')
    const [value, at] = cursor('mode: p|')
    expect(
      yamlCompletion(SMALL)(
        new CompletionContext(EditorState.create({ doc: value }), at, false),
      )?.options.map((option) => option.label),
    ).toEqual(['"plan"', '"auto"'])
  })

  it('replaces a half-written YAML key and value without leaving a suffix', () => {
    for (const [marked, label, expected] of [
      ['mo|del: x', 'model', 'model: x'],
      ['mode: pl|an', '"plan"', 'mode: "plan"'],
      ['mode: "pl|an"', '"plan"', 'mode: "plan"'],
      ["mode: 'pl|an'", '"plan"', 'mode: "plan"'],
    ] as const) {
      const [doc, pos] = cursor(marked)
      const state = EditorState.create({ doc })
      const result = yamlCompletion(SMALL)(new CompletionContext(state, pos, false))
      const option = result?.options.find((one) => one.label === label)
      if (!result || !option || typeof option.apply !== 'function') throw new Error(`no ${label}`)
      let after = state
      const view = {
        state,
        dispatch: (spec: Parameters<EditorState['update']>[0]) => {
          after = after.update(spec).state
        },
      }
      option.apply(view as never, option, result.from, pos)
      expect(after.doc.toString()).toBe(expected)
    }
  })
})

describe('schema hover', () => {
  it('shows descriptions and enum values on keys and values', () => {
    for (const pos of [2, 7]) {
      const info = schemaHoverInfo('mode: plan\n', pos, SMALL)
      expect(info?.description).toBe('How it runs')
      expect(info?.values).toEqual(['plan', 'auto'])
    }
  })
})
