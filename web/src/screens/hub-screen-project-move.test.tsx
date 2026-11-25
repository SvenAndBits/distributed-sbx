// @vitest-environment jsdom
import { createServer, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { EditorView } from '@codemirror/view'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, onTestFailed, vi } from 'vitest'
import { createClient } from '../api/client.ts'
import type {
  GithubState,
  Overview,
  ProjectConfig,
  ProjectCredentialStatus,
  ProjectMove,
} from '../api/types.ts'
import { rangeWithoutLayout } from '../ui/jsdom-range.test-support.ts'
import { rememberView, storedView } from '../ui/view-memory.ts'
import { HubScreen } from './hub-screen.tsx'

rangeWithoutLayout()

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
beforeEach(() => {
  // jsdom does not expose system theme or viewport queries; navigation and editors remain real.
  vi.stubGlobal('matchMedia', (media: string) =>
    Object.assign(new EventTarget(), {
      matches: false,
      media,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
    }),
  )
  // jsdom has no layout observer; pane sizing is exercised by the real browser specs.
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  )
  // jsdom has no animation engine for Base UI's scroll-area measurement.
  Element.prototype.getAnimations = () => []
})
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
  localStorage.clear()
  window.history.replaceState(null, '', window.location.pathname)
  vi.unstubAllGlobals()
})
function deferred<T>() {
  let resolve!: (value: T) => void
  let settled = false
  const promise = new Promise<T>((done) => {
    resolve = (value) => {
      settled = true
      done(value)
    }
  })
  return {
    promise,
    resolve,
    get settled() {
      return settled
    },
  }
}

it.each([
  { status: 200, survivor: 1 },
  { status: 503, survivor: 1 },
  { status: 200, survivor: 2 },
])(
  'holds Configuration Edit across Move $status with surviving project $survivor',
  async ({ status, survivor }) => {
    const from = 'acme/old-project'
    const to = 'acme/new-project'
    const selected = status === 200 ? String(survivor) : '1'
    const configPath = `/api/project-config/${selected}`
    const move: ProjectMove = {
      id: 1,
      projectId: 1,
      provider: 'github',
      instance: 'https://github.com',
      from,
      to,
      upstreamId: 42,
      refused: false,
      detectedAt: '2026-10-01T12:00:00Z',
      nodes: [],
    }
    const pending = deferred<ServerResponse>()
    const pendingSave = deferred<ServerResponse>()
    const moved = deferred<void>()
    const saved = deferred<void>()
    let config: ProjectConfig = {
      yaml: 'network: {}\n',
      dockerfile: '',
      dockerfileEnabled: false,
      present: true,
      generation: 1,
    }
    const puts: unknown[] = []
    let completed = false
    const requests: string[] = []
    const unexpected: string[] = []
    // Exercise the late provider response that must render before catalog reads can start.
    const releaseGitlab = deferred<void>()
    const releaseProjects = deferred<void>()
    const releaseReloadProviders = deferred<void>()
    let restoring = false
    let progress = deferred<void>()
    let phase = { name: 'initial render', paths: [] as string[] }
    const delivered = new Map<string, ReturnType<typeof deferred<void>>>()
    const delivery = (path: string) => {
      let signal = delivered.get(path)
      if (!signal) {
        signal = deferred<void>()
        delivered.set(path, signal)
      }
      return signal
    }
    const read = async (paths: string[], name: string) => {
      // A response can queue state whose effect starts another request. Flush
      // that work without holding act open on the dependent response itself.
      phase = { name, paths }
      for (;;) {
        const changed = progress.promise
        await act(async () => {})
        if (paths.every((path) => delivery(path).settled)) break
        await changed
      }
      await act(async () => {})
    }
    onTestFailed(() => {
      expect(
        phase.paths.filter((path) => !delivery(path).settled),
        `${phase.name}; requests: ${requests.join(', ')}`,
      ).toEqual([])
    })
    const server = createServer((request, response) => {
      const path = request.url ?? ''
      requests.push(`${request.method} ${path}`)
      if (request.method === 'POST' && path === '/api/project-moves/1') {
        pending.resolve(response)
        return
      }
      const current = completed ? to : from
      if (request.method === 'PUT' && path === configPath) {
        const chunks: Buffer[] = []
        request.on('data', (chunk: Buffer) => chunks.push(chunk))
        request.on('end', () => {
          const submitted = JSON.parse(Buffer.concat(chunks).toString()) as ProjectConfig
          puts.push(submitted)
          config = { ...submitted, generation: submitted.generation + 1, present: true }
          pendingSave.resolve(response)
        })
        return
      }
      const bodies: Record<string, unknown> = {
        '/api/nodes': [],
        '/api/gitlab': { linked: false, connections: [] },
        '/api/node-icons': [],
        '/api/fleet/requests': { requests: [] },
        '/api/mcp/approvals': { approvals: [] },
        '/api/overview': {
          browserRequests: [],
          nodeNotices: {},
          topics: [],
          unreachable: [],
          ending: [],
        } satisfies Overview,
        '/api/github': {
          linked: true,
          connections: [
            {
              id: 1,
              name: 'Work',
              login: 'operator',
              linkedAt: '2026-10-01T12:00:00Z',
              kind: 'pat',
              revision: 1,
              present: true,
              pauses: [],
            },
          ],
          deviceFlow: false,
        } satisfies GithubState,
        '/api/project-moves': {
          moves: completed
            ? survivor === 2
              ? []
              : [{ ...move, movedAt: '2026-10-02T12:00:00Z' }]
            : [move],
        },
        '/api/repositories': {
          state: 'ready',
          errors: [],
          repositories: [
            {
              projectId: completed ? survivor : 1,
              upstreamId: move.upstreamId,
              provider: 'github',
              instance: 'https://github.com',
              namespace: completed ? to : from,
              source: null,
              webUrl: `https://github.com/${current}`,
              defaultBranch: 'main',
              description: '',
              activityAt: null,
              private: false,
            },
            ...(!completed && survivor === 2
              ? [
                  {
                    projectId: 2,
                    upstreamId: 42,
                    provider: 'github',
                    instance: 'https://github.com',
                    namespace: to,
                    source: null,
                    webUrl: `https://github.com/${to}`,
                    defaultBranch: 'main',
                    description: '',
                    activityAt: null,
                    private: false,
                  },
                ]
              : []),
          ],
        },
        '/api/projects': {
          projects: [
            {
              projectId: completed ? survivor : 1,
              provider: 'github',
              instance: 'https://github.com',
              namespace: current,
              upstreamId: 42,
            },
            ...(!completed && survivor === 2
              ? [
                  {
                    projectId: 2,
                    provider: 'github',
                    instance: 'https://github.com',
                    namespace: to,
                    upstreamId: 42,
                  },
                ]
              : []),
          ],
        },
        '/api/project-icons': [],
        '/api/project-favorites': [
          { projectId: completed ? survivor : 1, createdAt: '2026-10-01T12:00:00Z' },
        ],
        '/api/project-nodes': [],
        [`/api/docker-cache/${completed ? survivor : 1}`]: [],
        [`/api/project-credentials/${completed ? survivor : 1}`]: {
          projectId: completed ? survivor : 1,
          present: false,
          repo: current,
          login: '',
          last4: '',
          kind: '',
          read: false,
          write: false,
          pr: false,
          expiry: '',
          valid: false,
          updatedAt: '',
        } satisfies ProjectCredentialStatus,
        [`/api/project-denials/${completed ? survivor : 1}`]: { destinations: [] },
        [`/api/project-network-silence/${completed ? survivor : 1}`]: { global: [], projects: [] },
        [`/api/project-config/${completed ? survivor : 1}`]: config,
        '/api/sandbox-config-schema': { type: 'object' },
      }
      if (!Object.hasOwn(bodies, path)) {
        unexpected.push(path)
        response
          .writeHead(404, { 'content-type': 'application/json' })
          .end(JSON.stringify({ error: `Unexpected test request ${path}` }))
        return
      }
      const reply = () =>
        response
          .writeHead(200, { 'content-type': 'application/json' })
          .end(JSON.stringify(bodies[path]))
      // Fixture ordering: GitLab completes after the other initial hub reads.
      if (restoring && (path === '/api/github' || path === '/api/gitlab'))
        void releaseReloadProviders.promise.then(reply)
      else if (path === '/api/gitlab') void releaseGitlab.promise.then(reply)
      else if (path === '/api/projects') void releaseProjects.promise.then(reply)
      else reply()
    })
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
    cleanup.push(async () => {
      server.closeAllConnections()
      await new Promise<void>((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
    })
    const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, {
      send: async (input, init) => {
        const path = new URL(String(input)).pathname
        // Capture this render's signal before I/O: an old response must not
        // satisfy the new render's barrier after delivered.clear().
        const signal = delivery(path)
        const response = await fetch(input, init)
        const body = await response.arrayBuffer()
        if (init?.method === 'POST') moved.resolve()
        else if (init?.method === 'PUT') saved.resolve()
        else signal.resolve()
        const changed = progress
        progress = deferred<void>()
        changed.resolve()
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
    // A configuration subpage without its owner must restore the Projects screen.
    rememberView({
      screen: 'project-config',
      project: undefined,
      address: 'fleet?machineId=previous',
    })
    await act(async () =>
      root.render(
        <HubScreen
          api={api}
          hub={undefined}
          onLogOut={() => {
            throw new Error('Unexpected logout')
          }}
        />,
      ),
    )
    await read(
      ['/api/nodes', '/api/github', '/api/overview', '/api/project-moves'],
      'initial hub responses',
    )
    // Catalog loading requires both providers. Do not await its reads inside the
    // act that still needs to flush the delayed GitLab state update.
    releaseGitlab.resolve()
    await read(
      [
        '/api/gitlab',
        '/api/repositories',
        '/api/project-favorites',
        '/api/project-icons',
        '/api/project-nodes',
      ],
      'catalog after GitLab',
    )
    // The catalog also awaits saved projects. Hold that response until the
    // other four reads finish, then flush it before inspecting project cards.
    expect(host.querySelector('button[data-project="1"]')).toBeNull()
    releaseProjects.resolve()
    await read(['/api/projects'], 'saved projects')
    expect(storedView().screen).toBe('projects')
    expect(storedView().address).toBeUndefined()
    const click = async (name: string, scope: ParentNode = host) => {
      const button = [...scope.querySelectorAll<HTMLButtonElement>('button')].find(
        (one) => one.textContent?.trim() === name,
      )
      if (!button) throw new Error(`Navigation control ${name} missing`)
      await act(async () => button.click())
    }
    await click('Projects')
    const project = host.querySelector<HTMLButtonElement>('button[data-project="1"]')
    if (!project) throw new Error('Source project card missing')
    await act(async () => project.click())
    expect(host.querySelector('h2')?.textContent).toBe(from)
    if (survivor === 2) {
      const moveControl = [...host.querySelectorAll<HTMLButtonElement>('button')].find(
        (one) => one.textContent?.trim() === 'Move',
      )
      const editControl = host.querySelector<HTMLButtonElement>(
        '[aria-label="Configuration"] button',
      )
      if (!moveControl || !editControl) throw new Error('Move or Configuration Edit missing')
      // Navigation already queued when Move starts must retain the config subpage
      // when its source identity is merged into the preexisting destination.
      await act(async () => {
        moveControl.click()
        editControl.click()
      })
      await read(
        ['/api/project-config/1', '/api/sandbox-config-schema'],
        'configuration opened during Move',
      )
      expect(storedView()).toMatchObject({ screen: 'project-config', project: '1' })
    } else {
      await click('Move')
    }
    const response = await pending.promise
    if (survivor === 1) {
      const edit = host.querySelector<HTMLButtonElement>('[aria-label="Configuration"] button')
      if (!edit) throw new Error('Configuration Edit missing')
      expect(edit.disabled).toBe(true)
      await act(async () => edit.click())
      expect(host.querySelector('[aria-label="Project configuration editor"]')).toBeNull()
      expect(requests.some((path) => path.includes('/project-config/'))).toBe(false)
    }
    await act(async () => {
      completed = status === 200
      response.writeHead(status, { 'content-type': 'application/json' }).end(
        JSON.stringify(
          status === 200
            ? {
                projectId: survivor,
                moves: survivor === 2 ? [] : [{ ...move, movedAt: '2026-10-02T12:00:00Z' }],
              }
            : { error: 'Move failed' },
        ),
      )
      await moved.promise
    })
    const current = status === 200 ? to : from
    if (survivor === 2) {
      await read([configPath], 'configuration after identity merge')
      expect(storedView()).toMatchObject({ screen: 'project-config', project: selected })
      expect(host.querySelector('[aria-label="Project configuration editor"]')).not.toBeNull()
      expect(requests).toContain(`GET ${configPath}`)
      await click('← Project')
    }
    expect(host.querySelector('h2')?.textContent).toBe(current)
    const enabled = host.querySelector<HTMLButtonElement>('[aria-label="Configuration"] button')
    expect(enabled?.disabled).toBe(false)
    delivered.delete(configPath)
    delivered.delete('/api/sandbox-config-schema')
    await click('Edit')
    await read([configPath, '/api/sandbox-config-schema'], 'configuration before reload')
    expect(storedView()).toMatchObject({ screen: 'project-config', project: selected })
    // Recreate the actual hub as a profile reload would, using its remembered route and project.
    delivered.clear()
    restoring = true
    await act(async () =>
      root.render(
        <HubScreen
          key="restored"
          api={api}
          hub={undefined}
          onLogOut={() => {
            throw new Error('Unexpected logout')
          }}
        />,
      ),
    )
    await read(['/api/overview'], 'reload before provider responses')
    expect(delivery('/api/github').settled, 'reload must still await GitHub').toBe(false)
    expect(delivery('/api/gitlab').settled, 'reload must still await GitLab').toBe(false)
    expect(delivery('/api/repositories').settled, 'catalog must await both provider states').toBe(
      false,
    )
    releaseReloadProviders.resolve()
    await read(
      [
        configPath,
        '/api/sandbox-config-schema',
        '/api/repositories',
        '/api/projects',
        '/api/project-icons',
        '/api/project-favorites',
        '/api/project-nodes',
      ],
      'reload after delayed providers',
    )
    const element = host.querySelector<HTMLElement>('[aria-label="Project configuration YAML"]')
    if (!element) throw new Error('Project YAML editor missing after completed move')
    const editor = EditorView.findFromDOM(element)
    if (!editor) throw new Error('CodeMirror view missing')
    await act(async () =>
      editor.dispatch({
        changes: {
          from: 0,
          to: editor.state.doc.length,
          insert: 'network: {allow: [example.com]}\n',
        },
      }),
    )
    // Restoring a completed move refreshes the catalog again. Wait for its rendered
    // namespace, not the first response from a refresh the hub may have superseded.
    await vi.waitFor(async () => {
      await act(async () => {})
      expect(
        host.querySelector('[aria-label="Project configuration editor"]')?.textContent,
      ).toContain(current)
    })
    expect(editor.state.doc.toString()).toBe('network: {allow: [example.com]}\n')
    await click('← Project')
    await click('Keep editing', document)
    expect(storedView()).toMatchObject({ screen: 'project-config', project: selected })
    expect(editor.state.doc.toString()).toBe('network: {allow: [example.com]}\n')
    // A requested browser address must not reach autosave while navigation is deferred.
    await act(async () => {
      window.history.pushState(null, '', '#fleet')
      window.dispatchEvent(new PopStateEvent('popstate'))
    })
    expect(window.location.hash).toBe('')
    window.dispatchEvent(new Event('pagehide'))
    expect(storedView()).toMatchObject({ screen: 'project-config', project: selected })
    expect(storedView().address).toBeUndefined()
    await click('Keep editing', document)
    await click('← Project')
    await click('Save & return', document)
    const responseSave = await pendingSave.promise
    expect(storedView()).toMatchObject({ screen: 'project-config', project: selected })
    expect(puts).toEqual([
      {
        yaml: 'network: {allow: [example.com]}\n',
        generation: 1,
        dockerfile: '',
        dockerfileEnabled: false,
      },
    ])
    await act(async () => {
      responseSave
        .writeHead(200, { 'content-type': 'application/json' })
        .end(JSON.stringify(config))
      await saved.promise
    })
    expect(host.querySelector('h2')?.textContent).toBe(current)
    expect(storedView()).toMatchObject({ screen: 'project', project: selected })
    delivered.delete(configPath)
    delivered.delete('/api/sandbox-config-schema')
    await click('Edit')
    await read([configPath, '/api/sandbox-config-schema'], 'configuration after save')
    const nextElement = host.querySelector<HTMLElement>('[aria-label="Project configuration YAML"]')
    if (!nextElement) throw new Error('Returned project editor missing')
    const nextEditor = EditorView.findFromDOM(nextElement)
    if (!nextEditor) throw new Error('Returned CodeMirror view missing')
    expect(nextEditor.state.doc.toString()).toBe(config.yaml)
    await act(async () =>
      nextEditor.dispatch({
        changes: {
          from: 0,
          to: nextEditor.state.doc.length,
          insert: 'network: {allow: [discarded.example.com]}\n',
        },
      }),
    )
    await click('Projects')
    expect(storedView()).toMatchObject({ screen: 'project-config', project: selected })
    await click('Discard changes', document)
    expect(storedView().screen).toBe('projects')
    expect(puts).toHaveLength(1)
    expect(requests).toContain('GET /api/docker-cache/1')
    expect(requests).toContain(`GET /api/docker-cache/${selected}`)
    expect(unexpected).toEqual([])
  },
)
