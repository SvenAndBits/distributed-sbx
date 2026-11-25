import assert from 'node:assert/strict'
import { mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, relative } from 'node:path'
import * as ts from 'typescript/unstable/ast'
import { API } from 'typescript/unstable/sync'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'

let parserDirectory: string

beforeAll(() => {
  parserDirectory = mkdtempSync(join(tmpdir(), 'distributed-text-controls-'))
})

afterAll(() => {
  rmSync(parserDirectory, { recursive: true })
})

// Each signature permits one named control, never every control in its file.
const nativeExceptions = [
  {
    path: 'ui/rename-here.tsx',
    attributes: { 'aria-label': `{\`Rename \${was}\`}`, defaultValue: '{was}' },
    reason: 'Rename in place keeps its inline editor appearance.',
  },
  {
    path: 'screens/file-create.tsx',
    attributes: { 'aria-label': '{label}', ref: '{creating.input}', value: '{name}' },
    reason: 'New file and folder names are edited inside the file tree.',
  },
  {
    path: 'screens/web-pane.tsx',
    attributes: { 'aria-label': 'Page address', readOnly: true, value: '{state.url}' },
    reason: 'The read-only page address is a compact browser toolbar fact.',
  },
] satisfies { path: string; attributes: Record<string, string | boolean>; reason: string }[]

function isProductionTsx(path: string): boolean {
  return path.endsWith('.tsx') && !/\.(test|spec)\.tsx$/.test(path)
}

function sources(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name)
    return entry.isDirectory() ? sources(path) : isProductionTsx(path) ? [path] : []
  })
}

function nativeControlsIn(source: ts.SourceFile, path: string): string[] {
  const offenders: string[] = []
  const usedExceptions = new Set<number>()
  function visit(node: ts.Node): void {
    if (ts.isJsxSelfClosingElement(node) || ts.isJsxOpeningElement(node)) {
      const tag = node.tagName.getText(source)
      if (['input', 'textarea', 'select'].includes(tag)) {
        const attributes = new Map<string, string | boolean>()
        for (const attribute of node.attributes.properties) {
          if (ts.isJsxAttribute(attribute)) {
            const value = attribute.initializer
            attributes.set(
              attribute.name.getText(source),
              value === undefined
                ? true
                : ts.isStringLiteral(value)
                  ? value.text
                  : ts.isJsxExpression(value) &&
                      value.expression !== undefined &&
                      (ts.isStringLiteral(value.expression) ||
                        ts.isNoSubstitutionTemplateLiteral(value.expression))
                    ? value.expression.text
                    : value.getText(source),
            )
          }
        }
        const type = attributes.get('type')
        const nonText =
          tag === 'input' && ['checkbox', 'radio', 'file', 'hidden'].includes(String(type))
        const exception = nativeExceptions.findIndex(
          (entry) =>
            entry.path === path &&
            tag === 'input' &&
            Object.entries(entry.attributes).every(
              ([name, value]) => attributes.get(name) === value,
            ),
        )
        // Enforce shared primitives while allowing only the named inline/read-only control once.
        if (
          path !== 'ui/kit.tsx' &&
          path !== 'ui/select.tsx' &&
          !nonText &&
          (exception === -1 || usedExceptions.has(exception))
        ) {
          const { line, character } = source.getLineAndCharacterOfPosition(node.getStart(source))
          offenders.push(`${line + 1}:${character + 1} <${tag}>`)
        }
        if (exception !== -1) usedExceptions.add(exception)
      }
    }
    node.forEachChild(visit)
  }
  visit(source)
  return offenders
}

function scanControls(inputs: { text: string; path: string }[]) {
  // Use one project and one parser process for the entire scan, with a
  // distinct file for each source so its AST cannot be stale.
  const config = join(parserDirectory, 'tsconfig.json')
  const sources = inputs.map(({ text, path }, i) => {
    const file = join(parserDirectory, `control-${i}.tsx`)
    writeFileSync(file, text)
    return { file, text, path }
  })
  writeFileSync(
    config,
    JSON.stringify({
      compilerOptions: { jsx: 'preserve', noLib: true, noResolve: true },
      files: sources.map(({ file }) => file),
    }),
  )
  const parser = new API({ cwd: parserDirectory })
  try {
    using snapshot = parser.updateSnapshot({ openProjects: [config] })
    const project = snapshot.getProject(config)
    assert.ok(project)
    return sources.map(({ file, text, path }) => {
      const source = project.program.getSourceFile(file)
      assert.ok(source)
      assert.equal(source.text, text)
      return { path, controls: nativeControlsIn(source, path) }
    })
  } finally {
    parser.close()
  }
}

function nativeControls(text: string, path = 'screens/example.tsx'): string[] {
  const [result] = scanControls([{ text, path }])
  assert.ok(result)
  return result.controls
}

describe('text control source guard', () => {
  it.each([
    '<input />',
    '<input type="text" />',
    '<input type="number" />',
    '<input type="password" />',
    '<input type="search" />',
    '<input type={kind} />',
    '<input {...props} />',
    '<input className="field" />',
    '<textarea />',
    '<select><option>Style</option></select>',
    '<label className="field"><input /></label>',
  ])('rejects native text controls: %s', (text) => {
    expect(nativeControls(text)).toHaveLength(1)
  })

  it.each([
    '<Input />',
    '<Input multiline />',
    '<NumberInput />',
    '<Select />',
    '<input type="checkbox" />',
    '<input type="radio" />',
    '<input type="file" />',
    '<input type="hidden" name="projectId" />',
    '<input type={"checkbox"} />',
    '<input type={`radio`} />',
    'const example = \'<input className="field" />\'',
    '// <input />',
  ])('allows shared controls and non-text source: %s', (text) => {
    expect(nativeControls(text)).toEqual([])
  })

  it.each(['ui/kit.tsx', 'ui/select.tsx'])('allows primitive implementation in %s', (path) => {
    expect(nativeControls('<><input /><textarea /><select /></>', path)).toEqual([])
  })

  it.each(nativeExceptions)(
    'allows only the named control in $path: $reason',
    ({ path, attributes }) => {
      const props = Object.entries(attributes)
        .map(([name, value]) =>
          value === true
            ? name
            : `${name}=${String(value).startsWith('{') ? value : JSON.stringify(value)}`,
        )
        .join(' ')
      const control = `<input ${props} />`
      expect(nativeControls(control, path)).toEqual([])
      expect(
        nativeControls(`<>${control}<input aria-label="Another control" /></>`, path),
      ).toHaveLength(1)
      expect(nativeControls(`<>${control}${control}</>`, path)).toHaveLength(1)
      expect(nativeControls(`<>${control}\n  ${control}</>`, path)).toEqual(['2:3 <input>'])
      expect(nativeControls(control, 'screens/unrelated.tsx')).toHaveLength(1)
    },
  )

  it('requires the page address exception to remain read-only', () => {
    expect(
      nativeControls(
        '<input aria-label="Page address" value={state.url} />',
        'screens/web-pane.tsx',
      ),
    ).toHaveLength(1)
  })

  it('reports each control with its source location', () => {
    expect(nativeControls('<>\n<input />\n<textarea />\n</>')).toEqual([
      '2:1 <input>',
      '3:1 <textarea>',
    ])
  })

  it('reports UTF-16 columns and CRLF source locations', () => {
    expect(nativeControls('<>😀<input /></>')).toEqual(['1:5 <input>'])
    expect(nativeControls('<>\r\n  <input />\r\n  <textarea />\r\n</>')).toEqual([
      '2:3 <input>',
      '3:3 <textarea>',
    ])
  })

  it('includes production TSX and excludes test files', () => {
    expect(isProductionTsx('screens/settings-screen.tsx')).toBe(true)
    expect(isProductionTsx('ui/kit.tsx')).toBe(true)
    expect(isProductionTsx('screens/settings-screen.test.tsx')).toBe(false)
    expect(isProductionTsx('screens/settings-screen.spec.tsx')).toBe(false)
    expect(isProductionTsx('ui/text-controls.test.ts')).toBe(false)
  })

  it('uses shared primitives for production text controls', () => {
    const root = join(import.meta.dirname, '..')
    const files = sources(root).sort()
    expect(files.length).toBeGreaterThan(50)
    for (const entry of nativeExceptions) expect(files).toContain(join(root, entry.path))
    expect(files).toContain(join(root, 'ui/kit.tsx'))
    expect(files).toContain(join(root, 'ui/select.tsx'))
    const inputs = files.map((path) => ({
      text: readFileSync(path, 'utf8'),
      path: relative(root, path),
    }))
    const offenders = scanControls(inputs).flatMap(({ path, controls }) =>
      controls.map((control) => `${path}:${control}`),
    )
    expect(offenders).toEqual([])
  })
})
