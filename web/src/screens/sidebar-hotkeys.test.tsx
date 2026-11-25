// @vitest-environment jsdom
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act, createRef } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { createClient } from '../api/client.ts'
import type { TopicView } from '../api/types.ts'
import { HOTKEY_STORAGE_KEY, parsePreferences } from '../ui/hotkey-bindings.ts'
import { HotkeyProvider } from '../ui/hotkeys.tsx'
import { type Selection, Sidebar, type SidebarActions } from './sidebar.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const cleanup: (() => Promise<void>)[] = []
const originalClipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
  localStorage.clear()
  if (originalClipboard) Object.defineProperty(navigator, 'clipboard', originalClipboard)
  else Reflect.deleteProperty(navigator, 'clipboard')
})

function topic(id: string): TopicView {
  return {
    nodeId: 'node',
    nodeName: 'Machine',
    topic: {
      id,
      name: id,
      repo: '',
      dir: '/project',
      createdAt: '2026-10-01T12:00:00Z',
    },
    archived: false,
    stopped: false,
  }
}
function press(target: Element, key: string, ctrlKey = true, shiftKey = false) {
  const event = new KeyboardEvent('keydown', {
    key,
    ctrlKey,
    shiftKey,
    bubbles: true,
    cancelable: true,
  })
  act(() => target.dispatchEvent(event))
  return event.defaultPrevented
}
function button(label: string): HTMLButtonElement {
  const found = [...document.querySelectorAll('button')].find(
    (element) => element.textContent === label,
  )
  if (!found) throw new Error(`Missing button ${label}`)
  return found
}
async function mount(topics: TopicView[], initial: Selection) {
  const bindings = {
    'topic.stop': 'Mod+F8',
    'topic.archive': 'Mod+F9',
    'topic.restart': 'Mod+F10',
    'topic.recreate': 'Mod+F13',
    'topic.changeImage': 'Mod+F14',
    'topic.delete': 'Mod+F15',
  }
  const preferences = JSON.stringify({
    version: 1,
    bindings,
  })
  expect(parsePreferences(preferences)).toEqual(bindings)
  localStorage.setItem(HOTKEY_STORAGE_KEY, preferences)
  const requests: string[] = []
  const views: unknown[] = []
  const server = createServer((request, response) => {
    requests.push(`${request.method} ${request.url}`)
    let body = ''
    request.on('data', (chunk) => {
      body += chunk
    })
    // Answered once the body is read, so a settled request has recorded its view.
    request.on('end', () => {
      if (request.method === 'PUT') views.push(JSON.parse(body))
      response.writeHead(200, { 'content-type': 'application/json' }).end(
        JSON.stringify({
          recorded: false,
          changed: false,
          buildKnown: true,
          buildChanged: false,
          runtimeChanged: false,
        }),
      )
    })
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  cleanup.push(async () => {
    server.closeAllConnections()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })
  let delivered: Promise<void> = Promise.resolve()
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`, {
    send: (input, init) => {
      const response = fetch(input, init).then(async (answer) => {
        const body = await answer.arrayBuffer()
        return new Response(body, { status: answer.status, headers: answer.headers })
      })
      // A barrier for "the request finished"; a request cut off by teardown
      // is reported to the caller through `response`, not through this.
      delivered = response.then(
        () => {},
        () => {},
      )
      return response
    },
  })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
  })
  const choose = vi.fn()
  const actionsRef = createRef<SidebarActions>()
  const ready = () => {}
  const render = async (chosen = initial) => {
    await act(async () => {
      root.render(
        <HotkeyProvider>
          <Sidebar
            read
            overview={{
              topics,
              unreachable: [],
              ending: [],
              nodeNotices: {},
              browserRequests: [],
            }}
            nodes={[]}
            icons={[]}
            nodeIcons={[]}
            favorites={[]}
            repositories={undefined}
            projectNodes={[]}
            onProjectNode={() => {}}
            api={api}
            chosen={chosen}
            onChoose={choose}
            onChange={async () => {}}
            actionsRef={actionsRef}
            onActionsReady={ready}
          />
        </HotkeyProvider>,
      )
    })
    await act(async () => delivered)
  }
  await render()
  return { host, requests, views, choose, render, settle: () => act(async () => delivered) }
}

it('should scope F2 to the selected topic chrome and restore row focus after cancelling', async () => {
  // given
  const page = await mount([topic('one'), topic('two')], { nodeId: 'node', topicId: 'one' })
  const rows = page.host.querySelectorAll<HTMLButtonElement>(
    'button[class*="text-left"][class*="pr-2"]',
  )
  const first = rows[0],
    second = rows[1]
  if (!first || !second) throw new Error('Missing topic rows')
  // when / then
  second.focus()
  expect(press(second, 'F2', false)).toBe(false)
  first.focus()
  expect(press(first, 'F2', false)).toBe(true)
  const input = page.host.querySelector('input')
  if (!input) throw new Error('Missing rename input')
  expect(document.activeElement).toBe(input)
  act(() => input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })))
  expect(document.activeElement).toBe(
    page.host.querySelector('button[class*="text-left"][class*="pr-2"]'),
  )
})

it('should restore topic row focus after Enter commits the rename', async () => {
  // given
  const page = await mount([topic('one')], { nodeId: 'node', topicId: 'one' })
  const row = page.host.querySelector<HTMLButtonElement>(
    'button[class*="text-left"][class*="pr-2"]',
  )
  if (!row) throw new Error('Missing topic row')
  row.focus()
  expect(press(row, 'F2', false)).toBe(true)
  const input = page.host.querySelector('input')
  if (!input) throw new Error('Missing rename input')
  input.value = 'Renamed'
  // when
  expect(press(input, 'Enter', false)).toBe(true)
  await page.settle()
  // then
  expect(page.host.querySelector('input')).toBeNull()
  expect(document.activeElement).toBe(
    page.host.querySelector('button[class*="text-left"][class*="pr-2"]'),
  )
  expect(page.requests.filter((request) => !request.startsWith('GET'))).toEqual([
    'PATCH /api/topics/one',
  ])
})

for (const gesture of ['Tab', 'click']) {
  it(`should preserve the surviving ${gesture} destination when rename commits on blur`, async () => {
    // given
    const page = await mount([topic('one')], { nodeId: 'node', topicId: 'one' })
    const row = page.host.querySelector<HTMLButtonElement>(
      'button[class*="text-left"][class*="pr-2"]',
    )
    if (!row) throw new Error('Missing topic row')
    row.focus()
    expect(press(row, 'F2', false)).toBe(true)
    const input = page.host.querySelector('input')
    if (!input) throw new Error('Missing rename input')
    input.value = 'Renamed'
    const next = button('archived · 0')
    // when
    act(() => {
      if (gesture === 'Tab') {
        input.dispatchEvent(
          new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true }),
        )
      } else {
        next.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
      }
      // jsdom has no native Tab traversal or pointer focus; perform its focus transfer explicitly.
      next.focus()
    })
    await page.settle()
    // then
    expect(page.host.querySelector('input')).toBeNull()
    expect(document.activeElement).toBe(next)
    expect(page.requests.filter((request) => !request.startsWith('GET'))).toEqual([
      'PATCH /api/topics/one',
    ])
  })
}

it('should expose only the selected topic menu actions across away and pending states', async () => {
  // given
  const one = topic('one'),
    two = topic('two')
  const page = await mount([one, two], { nodeId: 'node', topicId: 'one' })
  // when / then
  expect(press(page.host, 'F8')).toBe(true)
  await page.settle()
  expect(page.requests.filter((request) => request.startsWith('PUT'))).toEqual([
    'PUT /api/topic-views/node/one',
  ])
  one.nodeAway = true
  await page.render()
  expect(press(page.host, 'F7')).toBe(false)
  expect(press(page.host, 'F9')).toBe(true)
  await page.settle()
  one.lifecycle = {
    state: 'preparing',
    generation: 1,
    revision: 1,
    operation: { id: 'op', kind: 'prepare', status: 'running' },
  }
  await page.render()
  expect(press(page.host, 'F8')).toBe(false)
  expect(press(page.host, 'F9')).toBe(false)
  expect(press(page.host, 'F15')).toBe(true)
  expect(document.querySelector('[role="alertdialog"]')?.textContent).toContain('Delete topic?')
})

it('should archive a topic at once', async () => {
  // given
  const one = topic('one')
  const page = await mount([one], { nodeId: 'node', topicId: 'one' })
  // when
  expect(press(page.host, 'F9')).toBe(true)
  await page.settle()
  // then
  expect(document.querySelector('[role="alertdialog"]')).toBeNull()
  expect(page.requests.filter((request) => !request.startsWith('GET'))).toEqual([
    'PUT /api/topic-views/node/one',
  ])
})

for (const condition of ['offline', 'failed preparation']) {
  it(`should match the sandbox menu's unavailable actions during ${condition}`, async () => {
    // given
    const one = topic('one')
    if (condition === 'offline') one.nodeAway = true
    else
      one.lifecycle = {
        state: 'failed',
        generation: 1,
        revision: 1,
        operation: { id: 'op', kind: 'prepare', status: 'failed' },
      }
    const page = await mount([one], { nodeId: 'node', topicId: 'one' })
    // when / then
    for (const key of ['F7', 'F10', 'F13', 'F14']) expect(press(page.host, key)).toBe(false)
    if (condition === 'failed preparation') {
      expect(press(page.host, 'F8')).toBe(false)
      expect(press(page.host, 'F9')).toBe(false)
    }
    expect(press(page.host, 'F15')).toBe(true)
    expect(document.querySelector('[role="alertdialog"]')?.textContent).toContain('Delete topic?')
    expect(page.requests.filter((request) => !request.startsWith('GET'))).toEqual([])
  })
}

it('should stop a running topic and start a stopped one, idle-stopped included', async () => {
  // given
  const running = topic('running'),
    stopped = { ...topic('stopped'), stopped: true },
    idle = {
      ...topic('idle'),
      lifecycle: { state: 'stopped' as const, generation: 1, revision: 2 },
    }
  const page = await mount([running, stopped, idle], { nodeId: 'node', topicId: 'running' })
  // when
  expect(press(page.host, 'F8')).toBe(true)
  await page.settle()
  await page.render({ nodeId: 'node', topicId: 'stopped' })
  expect(press(page.host, 'F8')).toBe(true)
  await page.settle()
  await page.render({ nodeId: 'node', topicId: 'idle' })
  expect(press(page.host, 'F8')).toBe(true)
  await page.settle()
  // then
  expect(page.requests.filter((request) => request.startsWith('PUT'))).toEqual([
    'PUT /api/topic-views/node/running',
    'PUT /api/topic-views/node/stopped',
    'PUT /api/topic-views/node/idle',
  ])
  expect(page.views).toEqual([{ stopped: true }, { stopped: false }, { stopped: false }])
  expect(page.host.querySelector('section[aria-label="Stopped topics"]')?.textContent).toContain(
    'stopped · 1',
  )
})

it('should offer Start and not Restart on a stopped topic, idle-stopped included', async () => {
  // given
  const running = topic('running'),
    stopped = { ...topic('stopped'), stopped: true },
    idle = {
      ...topic('idle'),
      lifecycle: { state: 'stopped' as const, generation: 1, revision: 2 },
    }
  const page = await mount([running, stopped, idle], { nodeId: 'node', topicId: 'stopped' })
  // when / then
  expect(press(page.host, 'F10')).toBe(false)
  await page.render({ nodeId: 'node', topicId: 'idle' })
  expect(press(page.host, 'F10')).toBe(false)
  expect(page.requests.filter((request) => !request.startsWith('GET'))).toEqual([])
  await page.render({ nodeId: 'node', topicId: 'running' })
  expect(press(page.host, 'F10')).toBe(true)
})

it('should not offer Restart on an archived topic, whose suspend has settled or not', async () => {
  // given
  const archived = { ...topic('archived'), archived: true },
    settled = {
      ...topic('settled'),
      archived: true,
      lifecycle: { state: 'stopped' as const, generation: 1, revision: 2 },
    }
  const page = await mount([archived, settled], { nodeId: 'node', topicId: 'archived' })
  await act(async () => button('archived · 2').click())
  // when / then
  expect(press(page.host, 'F10')).toBe(false)
  await page.render({ nodeId: 'node', topicId: 'settled' })
  expect(press(page.host, 'F10')).toBe(false)
  expect(page.requests.filter((request) => !request.startsWith('GET'))).toEqual([])
  // The archived topic's menu is mounted: Destroy & recreate stays offered.
  expect(press(page.host, 'F13')).toBe(true)
})
