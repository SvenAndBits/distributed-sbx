// @vitest-environment jsdom
import { createServer, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { undo } from '@codemirror/commands'
import { EditorView } from '@codemirror/view'
import { act, createRef } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createClient } from '../api/client.ts'
import type { ProjectConfig } from '../api/types.ts'
import { rangeWithoutLayout } from '../ui/jsdom-range.test-support.ts'
import {
  type ConfigNavigation,
  companionDeclaration,
  ProjectConfigEditor,
} from './project-config-screen.tsx'

rangeWithoutLayout()

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const YAML = 'build: {dockerfile: containers/dev.Dockerfile}\nharnesses: [claude-code]\n'
const CONFIG: ProjectConfig = {
  yaml: YAML,
  dockerfile: 'FROM scratch\n',
  dockerfileEnabled: false,
  generation: 3,
  present: true,
}
const cleanup: (() => Promise<void>)[] = []
beforeEach(() => {
  // jsdom has no text layout. Keep the real CodeMirror views and history, but
  // give their scheduled measurements the same empty geometry as jsdom elements.
  const createRange = document.createRange.bind(document)
  vi.spyOn(document, 'createRange').mockImplementation(() =>
    Object.assign(createRange(), {
      getClientRects: () => Object.assign([], { item: () => null }),
      getBoundingClientRect: () => new DOMRect(),
    }),
  )
  // jsdom has no system theme query; the real editor, tabs and dialogs still run.
  vi.stubGlobal('matchMedia', (media: string) =>
    Object.assign(new EventTarget(), {
      matches: false,
      media,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
    }),
  )
})
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

/** The real client and socket pin serialization and status handling; browser specs use actual hubd. */
async function fixture(adhoc = false) {
  const received: { url: string; method: string; body: unknown; response: ServerResponse }[] = []
  const latest = () => {
    const request = received.at(-1)
    if (!request) throw new Error('Expected a project bundle request')
    return request
  }
  let next = deferred<void>()
  const server = createServer((request, response) => {
    const chunks: Buffer[] = []
    request.on('data', (chunk: Buffer) => chunks.push(chunk))
    request.on('end', () => {
      const source = Buffer.concat(chunks).toString()
      received.push({
        url: request.url ?? '',
        method: request.method ?? '',
        body: source ? (JSON.parse(source) as unknown) : undefined,
        response,
      })
      next.resolve()
    })
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  cleanup.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })
  let delivered = deferred<void>()
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, {
    send: async (input, init) => {
      const response = await fetch(input, init)
      const body = await response.arrayBuffer()
      delivered.resolve()
      return new Response(body, { status: response.status, headers: response.headers })
    },
  })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  const navigation = createRef<ConfigNavigation>()
  const onReturn = vi.fn()
  const onDirty = vi.fn()
  await act(async () =>
    root.render(
      <ProjectConfigEditor
        repo={adhoc ? '0' : '1'}
        namespace="acme/project"
        api={api}
        config={CONFIG}
        schema={{ type: 'object' }}
        onReturn={onReturn}
        navigation={navigation}
        onDirty={onDirty}
      />,
    ),
  )
  const editor = (label: string) => {
    const element = host.querySelector(`[aria-label="${label}"]`)
    if (!element) throw new Error(`Editor ${label} missing`)
    const view = EditorView.findFromDOM(element as HTMLElement)
    if (!view) throw new Error(`CodeMirror view ${label} missing`)
    return view
  }
  const click = async (name: string, scope: ParentNode = document) => {
    const element = [
      ...scope.querySelectorAll<HTMLButtonElement>('button, [role="menuitem"]'),
    ].find((one) => one.textContent?.trim() === name || one.getAttribute('aria-label') === name)
    if (!element) throw new Error(`Control ${name} missing`)
    await act(async () => element.click())
  }
  return {
    host,
    navigation,
    onReturn,
    onDirty,
    received,
    editor,
    click,
    edit: async (label: string, text: string) => {
      const view = editor(label)
      await act(async () =>
        view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: text } }),
      )
    },
    request: async () => {
      await next.promise
      next = deferred<void>()
      return latest()
    },
    answer: async (status: number, body: unknown) => {
      await act(async () => {
        latest()
          .response.writeHead(status, { 'content-type': 'application/json' })
          .end(JSON.stringify(body))
        await delivered.promise
      })
      delivered = deferred<void>()
    },
  }
}

it('edits No project configuration without Dockerfile controls and saves to the ad-hoc route', async () => {
  const f = await fixture(true)
  expect(f.host.querySelector('[aria-label="No project configuration editor"]')).not.toBeNull()
  expect(f.host.querySelector('[aria-label="Hub Dockerfile"]')).toBeNull()
  expect(f.host.textContent).not.toContain('Use hub Dockerfile')
  expect(f.host.querySelectorAll('[role="tab"]')).toHaveLength(1)
  await f.edit('No project sandbox configuration YAML', 'network: {allow: [example.com]}\n')
  await f.click('Save')
  const request = await f.request()
  expect(request.url).toBe('/api/adhoc-sandbox-config')
  expect(request.body).toEqual({ yaml: 'network: {allow: [example.com]}\n', generation: 3 })
  await f.answer(200, { yaml: 'network: {allow: [example.com]}\n', present: true, generation: 4 })
  expect(f.onDirty).toHaveBeenLastCalledWith(false)
})

it('keeps real views and undo history across permanent tabs and full-bundle saves; disabled recipes remain editable', async () => {
  const f = await fixture()
  const yaml = f.editor('Project configuration YAML')
  const recipe = f.editor('Hub Dockerfile')
  await f.click('Dockerfile')
  expect(f.host.textContent).toContain('Not used')
  expect(f.host.textContent).toContain('containers/dev.Dockerfile')
  await f.edit('Hub Dockerfile', 'FROM alpine\n')
  await f.click('sandbox.yaml')
  await act(async () => {
    yaml.contentDOM.dispatchEvent(
      new KeyboardEvent('keydown', { key: 's', ctrlKey: true, bubbles: true, cancelable: true }),
    )
  })
  const request = await f.request()
  expect(request.method).toBe('PUT')
  expect(request.body).toEqual({
    yaml: YAML,
    generation: 3,
    dockerfile: 'FROM alpine\n',
    dockerfileEnabled: false,
  })
  expect(f.host.querySelector('[inert]')).not.toBeNull()
  const interrupted = vi.fn()
  await act(async () => f.navigation.current?.request(interrupted))
  expect(interrupted).not.toHaveBeenCalled()
  await f.answer(200, { ...CONFIG, dockerfile: 'server normalized', generation: 4 })
  expect(f.onReturn).not.toHaveBeenCalled()
  expect(f.onDirty).toHaveBeenLastCalledWith(false)
  expect(f.editor('Project configuration YAML')).toBe(yaml)
  expect(f.editor('Hub Dockerfile')).toBe(recipe)
  expect(recipe.state.doc.toString()).toBe('FROM alpine\n')
  await act(async () => {
    expect(undo(recipe)).toBe(true)
  })
  expect(recipe.state.doc.toString()).toBe(CONFIG.dockerfile)
  expect(f.onDirty).toHaveBeenLastCalledWith(true)
})

it('enabling selects the recipe without changing YAML; rejects missing requirements and UTF-8 bounds', async () => {
  const f = await fixture()
  const toggle = f.host.querySelector<HTMLElement>('[role="switch"]')
  if (!toggle) throw new Error('Hub Dockerfile switch missing')
  await act(async () => toggle.click())
  expect(f.host.querySelector('[role="tab"][aria-selected="true"]')?.textContent).toContain(
    'Dockerfile',
  )
  expect(f.editor('Project configuration YAML').state.doc.toString()).toBe(YAML)
  await f.edit('Hub Dockerfile', 'é'.repeat(32769))
  expect(f.host.textContent).toContain('Dockerfile exceeds 64 KiB UTF-8')
  await f.edit('Hub Dockerfile', '')
  expect(f.host.textContent).toContain('Hub Dockerfile must not be empty')
  await f.edit('Project configuration YAML', 'network: {}\n')
  expect(f.host.textContent).toContain('requires an explicit')
  await f.edit('Project configuration YAML', `#${'é'.repeat(32769)}\nnetwork: {}\n`)
  expect(f.host.textContent).toContain('sandbox.yaml exceeds 64 KiB UTF-8')
})

it('preserves both drafts through conflict, cancelled reload and failed GET; confirmed successful reload replaces the bundle', async () => {
  const f = await fixture()
  await f.edit('Hub Dockerfile', 'FROM alpine\n')
  await f.click('Save')
  await f.request()
  await f.answer(409, { error: 'project configuration changed; reload before saving' })
  await f.click('Reload')
  expect(f.received).toHaveLength(1)
  await f.click('Keep editing')
  expect(f.editor('Hub Dockerfile').state.doc.toString()).toBe('FROM alpine\n')
  await f.click('Reload')
  await f.click('Discard & reload')
  expect((await f.request()).method).toBe('GET')
  await f.answer(503, { error: 'hub unavailable' })
  expect(f.editor('Hub Dockerfile').state.doc.toString()).toBe('FROM alpine\n')
  expect(document.body.textContent).toContain('hub unavailable')
  await f.click('Discard & reload')
  await f.request()
  await f.answer(200, {
    ...CONFIG,
    yaml: 'network: {}\n',
    dockerfile: 'FROM busybox\n',
    dockerfileEnabled: true,
    generation: 8,
  })
  expect(f.editor('Project configuration YAML').state.doc.toString()).toBe('network: {}\n')
  expect(f.editor('Hub Dockerfile').state.doc.toString()).toBe('FROM busybox\n')
})

it('defers a complete navigation action until successful PUT, retains its first destination, and cancels or discards explicitly', async () => {
  const f = await fixture()
  await f.edit('Hub Dockerfile', 'FROM alpine\n')
  const action = vi.fn()
  const other = vi.fn()
  await act(async () => {
    f.navigation.current?.request(action)
    f.navigation.current?.request(other)
  })
  await f.click('Save & return')
  await f.request()
  expect(action).not.toHaveBeenCalled()
  await f.answer(503, { error: 'cannot save' })
  expect(action).not.toHaveBeenCalled()
  await f.click('Keep editing')
  await act(async () => f.navigation.current?.request(other))
  await f.click('Save & return')
  await f.request()
  await f.answer(200, { ...CONFIG, dockerfile: 'FROM alpine\n', generation: 4 })
  expect(other).toHaveBeenCalledOnce()
  expect(action).not.toHaveBeenCalled()
  await f.edit('Hub Dockerfile', 'FROM busybox\n')
  await f.click('← Project')
  await f.click('Discard changes')
  expect(f.onReturn).toHaveBeenCalledOnce()
})

it.each(['Escape', 'Keep editing'])(
  'restores Configuration actions focus after cancelling Delete with %s',
  async (cancel) => {
    const f = await fixture()
    const trigger = f.host.querySelector('[aria-label="Configuration actions"]')
    if (!trigger) throw new Error('Configuration actions trigger missing')
    await f.click('Configuration actions')
    await f.click('Delete configuration')
    const modal = document.querySelector('[role="alertdialog"]')
    if (!modal) throw new Error('Delete confirmation missing')
    if (cancel === 'Escape') {
      await act(async () => {
        modal.dispatchEvent(
          new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
        )
      })
    } else await f.click('Keep editing', modal)
    await vi.waitFor(() => expect(document.activeElement).toBe(trigger))
    expect(f.received).toHaveLength(0)
  },
)

it('preserves Delete configuration through the actual menu and confirmed whole-bundle deletion', async () => {
  const f = await fixture()
  await f.click('Configuration actions')
  await f.click('Delete configuration')
  expect(f.received).toHaveLength(0)
  const modal = document.querySelector('[role="alertdialog"]')
  if (!modal) throw new Error('Delete confirmation missing')
  await f.click('Delete configuration', modal)
  const request = await f.request()
  expect(request.body).toEqual({ generation: 3 })
  expect(request.method).toBe('DELETE')
  await f.answer(200, {
    yaml: '',
    dockerfile: '',
    dockerfileEnabled: false,
    generation: 4,
    present: false,
  })
  expect(f.editor('Hub Dockerfile').state.doc.toString()).toBe('')
  expect(f.host.textContent).toContain('Not used')
})

it('reads quoted, flow, alias and merged YAML declarations and rejects invalid enable declarations', () => {
  expect(
    companionDeclaration('build: {dockerfile: "containers/my recipe"}\nharnesses: [opencode]'),
  ).toEqual({ path: 'containers/my recipe', valid: true })
  expect(
    companionDeclaration(
      'recipe: &recipe containers/dev.Dockerfile\nbuild: {dockerfile: *recipe}\nharnesses: [claude-code]',
    ),
  ).toEqual({ path: 'containers/dev.Dockerfile', valid: true })
  for (const source of [
    'build: {dockerfile: Dockerfile}',
    'build: {dockerfile: Dockerfile}\nharnesses: []',
  ])
    expect(companionDeclaration(source)).toEqual({ path: 'Dockerfile', valid: true })
  for (const source of [
    'build: {dockerfile: ../Dockerfile}\nharnesses: [opencode]',
    'harnesses: [opencode]',
    'build: {dockerfile: *missing}',
  ])
    expect(companionDeclaration(source).valid).toBe(false)
})
