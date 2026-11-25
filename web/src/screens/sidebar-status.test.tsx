// @vitest-environment jsdom
import { act, type ComponentProps, createRef } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, expect, it } from 'vitest'

import { createClient, memoryTokens } from '../api/client.ts'
import type { MCPApproval } from '../api/mcp.ts'
import type { FleetRequest, LifecycleSummary, TopicView } from '../api/types.ts'
import { HotkeyProvider } from '../ui/hotkeys.tsx'
import { type Selection, Sidebar, type SidebarActions } from './sidebar.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const timestamp = '2026-10-01T09:00:00Z'
const idleStopped: LifecycleSummary = { state: 'stopped', generation: 1, revision: 2 }

function topic(fields: Partial<TopicView> = {}): TopicView {
  return {
    nodeId: 'nod_1',
    nodeName: 'workstation',
    topic: {
      id: 'tpc_1',
      name: 'Topic status',
      repo: 'acme/app',
      dir: '/project',
      createdAt: timestamp,
    },
    projectId: 1,
    archived: false,
    stopped: false,
    ...fields,
  }
}

function sidebar(
  view: TopicView | TopicView[],
  onChoose: (selection: Selection) => void = () => {},
  options: Partial<
    Pick<
      ComponentProps<typeof Sidebar>,
      'api' | 'chosen' | 'onChange' | 'fleetRequests' | 'mcpApprovals'
    >
  > = {},
) {
  return (
    <HotkeyProvider>
      <Sidebar
        read
        overview={{
          topics: Array.isArray(view) ? view : [view],
          unreachable: [],
          ending: [],
          nodeNotices: {},
          browserRequests: [],
        }}
        nodes={[]}
        icons={[]}
        nodeIcons={[]}
        favorites={[]}
        repositories={[]}
        projectNodes={[]}
        onProjectNode={() => {}}
        api={createClient('http://127.0.0.1:1', { tokens: memoryTokens() })}
        chosen={undefined}
        onChoose={onChoose}
        onChange={async () => {}}
        actionsRef={createRef<SidebarActions>()}
        onActionsReady={() => {}}
        {...options}
      />
    </HotkeyProvider>
  )
}

function markup(view: TopicView): HTMLElement {
  const host = document.createElement('div')
  host.innerHTML = renderToStaticMarkup(sidebar(view))
  return host
}

let mounted: Root | undefined
afterEach(async () => {
  await act(async () => mounted?.unmount())
  mounted = undefined
  document.body.replaceChildren()
})

it('renders active topics as one flat list with no group sections', () => {
  const first = topic()
  const second = topic({ topic: { ...first.topic, id: 'tpc_2', name: 'Second topic' } })
  const host = document.createElement('div')
  host.innerHTML = renderToStaticMarkup(sidebar([first, second]))

  const rows = [...host.querySelectorAll('li[data-topic]')]
  expect(rows.map((row) => row.getAttribute('data-topic'))).toEqual(['tpc_1', 'tpc_2'])
  expect(rows[0]?.parentElement).toBe(rows[1]?.parentElement)
  expect(host.querySelector('section, [data-group], [data-group-header], h2')).toBeNull()
})

it('draws a topic row with its line and no session controls', () => {
  const view = topic()
  const host = markup(view)
  const topicLine = host.querySelector('[data-line]')
  expect(topicLine?.textContent).toContain('acme/app')
  expect(topicLine?.textContent).toContain('workstation')
  expect(topicLine?.querySelector('.dot')).toBeNull()
  expect(host.querySelector('[data-session], [data-session-row], ul ul')).toBeNull()
  expect(host.querySelector('button[aria-label="New session"]')).toBeNull()
  expect(
    host.querySelector('button[aria-label="Expand"], button[aria-label="Collapse"]'),
  ).toBeNull()
  expect(host.textContent).not.toContain('Drag a session')
})

it('selects the topic itself when its row is clicked', async () => {
  const selected: Selection[] = []
  const host = document.createElement('div')
  document.body.append(host)
  mounted = createRoot(host)
  await act(async () => mounted?.render(sidebar(topic(), (selection) => selected.push(selection))))
  const row = host.querySelector<HTMLButtonElement>('li[data-topic] button[class*="text-left"]')
  await act(async () => row?.click())
  expect(selected).toEqual([{ nodeId: 'nod_1', topicId: 'tpc_1' }])
})

it('should show notice and denial badges', () => {
  // given
  const view = topic({ notices: 3, denials: 2 })
  // when
  const host = markup(view)
  // then
  expect(host.querySelector('button[aria-label="3 notices"]')).not.toBeNull()
  expect(host.querySelector('button[aria-label="2 denied destinations"]')).not.toBeNull()
})

it('lists a stopped topic in its lane, counted on the lane header', () => {
  const view = topic({ stopped: true })
  const host = markup(view)
  expect(host.querySelector('[aria-label="Stopped, 1 topic"]')).not.toBeNull()
  expect(host.textContent).toContain('stopped · 1')
  expect(
    host.querySelector('section[aria-label="Stopped topics"] li[data-topic="tpc_1"]'),
  ).not.toBeNull()
})

it('keeps an idle-stopped topic in the active list, marked stopped', () => {
  const view = topic({ lifecycle: idleStopped })
  const host = markup(view)
  expect(host.querySelector('section[aria-label="Stopped topics"]')).toBeNull()
  expect(host.querySelector('li[data-topic="tpc_1"]')?.textContent).toContain('· stopped')
})

it('marks topic rows with a pending Fleet connection or MCP approval until it is resolved', async () => {
  // given
  const named = (id: string) => {
    const view = topic()
    return { ...view, topic: { ...view.topic, id, name: id } }
  }
  const topics = [named('fleet'), named('mcp'), named('quiet')]
  const fleet: FleetRequest = {
    requestId: 'req_1',
    topicId: 'fleet',
    machineId: 'mch_1',
    nodeId: 'nod_1',
    machine: 'build box',
    account: 'deploy',
    address: 'build.example',
    port: 22,
    deadline: timestamp,
  }
  const mcp: MCPApproval = {
    id: 'apr_1',
    topicId: 'mcp',
    tool: 'topics_create',
    arguments: {},
    expiresAt: timestamp,
  }
  const host = document.createElement('div')
  document.body.append(host)
  mounted = createRoot(host)
  const marked = () =>
    [...host.querySelectorAll('li[data-topic]')]
      .filter((row) => row.querySelector('[data-approval-pending][aria-label="Approval pending"]'))
      .map((row) => row.getAttribute('data-topic'))

  // when
  await act(async () =>
    mounted?.render(sidebar(topics, () => {}, { fleetRequests: [fleet], mcpApprovals: [mcp] })),
  )

  // then
  expect(marked()).toEqual(['fleet', 'mcp'])
  expect(host.querySelector('li[data-topic="quiet"] [data-attention]')).toBeNull()

  // when
  await act(async () =>
    mounted?.render(sidebar(topics, () => {}, { fleetRequests: [], mcpApprovals: [mcp] })),
  )
  // then
  expect(marked()).toEqual(['mcp'])

  // when
  await act(async () =>
    mounted?.render(sidebar(topics, () => {}, { fleetRequests: [], mcpApprovals: [] })),
  )
  // then
  expect(marked()).toEqual([])
})

it('leaves stopped, idle-stopped and archived topic rows unmarked while an approval is pending', async () => {
  // given
  const named = (id: string, overrides: Partial<TopicView>) => {
    const view = topic(overrides)
    return { ...view, topic: { ...view.topic, id, name: id } }
  }
  const topics = [
    named('running', {}),
    named('stopped', { stopped: true }),
    named('idle', { lifecycle: idleStopped }),
    named('archived', { archived: true }),
  ]
  const approvals: MCPApproval[] = topics.map((view) => ({
    id: `apr_${view.topic.id}`,
    topicId: view.topic.id,
    tool: 'topics_create',
    arguments: {},
    expiresAt: timestamp,
  }))
  const host = document.createElement('div')
  document.body.append(host)
  mounted = createRoot(host)
  const marked = () =>
    [...host.querySelectorAll('li[data-topic]')]
      .filter((row) => row.querySelector('[data-approval-pending]'))
      .map((row) => row.getAttribute('data-topic'))

  // when
  await act(async () =>
    mounted?.render(sidebar(topics, () => {}, { fleetRequests: [], mcpApprovals: approvals })),
  )

  // then
  expect(host.querySelector('li[data-topic="stopped"]')).not.toBeNull()
  expect(host.querySelector('li[data-topic="idle"]')).not.toBeNull()
  expect(marked()).toEqual(['running'])

  // when
  const toggle = [...host.querySelectorAll('button')].find((button) =>
    button.textContent?.startsWith('archived'),
  )
  await act(async () => toggle?.click())

  // then
  expect(host.querySelector('li[data-topic="archived"]')).not.toBeNull()
  expect(marked()).toEqual([])
})
