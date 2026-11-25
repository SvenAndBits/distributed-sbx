import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it } from 'vitest'

import type { NoticeView, TopicView } from '../api/types.ts'
import type { NoticeTopicActions } from './notice-actions.tsx'
import { NoticeBar } from './notice-bar.tsx'

const one = (key: string, topicId = 'tpc_1'): NoticeView => ({
  id: key,
  nodeId: 'nod_1',
  ...(topicId ? { topicId } : {}),
  source: 'test',
  key,
  title: key,
  count: 1,
  firstAt: '2026-09-09T10:00:00Z',
  lastAt: '2026-09-09T10:00:00Z',
})

it('preserves server notice list identity, metadata and safe detail', () => {
  const markup = renderToStaticMarkup(
    createElement(NoticeBar, {
      notices: [
        {
          ...one('environment'),
          title: 'Environment refused',
          count: 3,
          detail: '<unsafe>\nreason',
        },
      ],
      onDismiss: () => {},
    }),
  )
  expect(markup).toContain('<ul aria-label="Notices"')
  expect(markup).toContain('<li data-notice-key="environment">')
  expect(markup).toContain('topic · test')
  expect(markup).toContain('×3 · ')
  expect(markup).toContain('&lt;unsafe&gt;\nreason')
  expect(markup).toContain('Dismiss: Environment refused')
  expect(markup).not.toContain('role="status"')
  expect(markup).not.toContain('aria-atomic')
})

it('shows a node credential condition as one dismissable node notice with its detail', () => {
  const notice: NoticeView = {
    ...one('grant-write-failed:anthropic', ''),
    source: 'oauth',
    title: 'the anthropic login cannot be served to sandboxes',
    detail:
      'write OpenCode grant custody: permission denied\nretry after fixing the state directory',
    count: 3,
  }
  const markup = renderToStaticMarkup(
    createElement(NoticeBar, { notices: [notice], onDismiss: () => {} }),
  )
  expect(markup).toContain('node · oauth')
  expect(markup).toContain(notice.title)
  expect(markup).toContain(notice.detail)
  expect(markup).toContain('×3 · ')
  expect(markup).toContain(`Dismiss: ${notice.title}`)
  expect(markup.match(/<li /g)).toHaveLength(1)
  expect(markup.match(/Dismiss: /g)).toHaveLength(1)
  expect(renderToStaticMarkup(createElement(NoticeBar, { notices: [], onDismiss: () => {} }))).toBe(
    '',
  )
})

const topic: TopicView = {
  nodeId: 'nod_1',
  nodeName: 'node',
  topic: {
    id: 'tpc_1',
    name: 'topic',
    repo: 'acme/project',
    dir: '/checkout',
    createdAt: '',
  },
  archived: false,
  stopped: false,
}
const actions: NoticeTopicActions['actions'] = {
  stop: () => {},
  archive: () => {},
  restart: () => {},
  recreate: () => {},
  changeImage: () => {},
  delete: () => {},
}
const ssh: NoticeView = { ...one('unavailable'), source: 'ssh-agent' }
const login: NoticeView = { ...one('grant-unavailable:anthropic', ''), source: 'oauth' }

function bar(notice: NoticeView, view = topic, available = actions) {
  return renderToStaticMarkup(
    createElement(NoticeBar, {
      notices: [notice],
      onDismiss: () => {},
      topicActions: { view, actions: available },
    }),
  )
}

it('offers restart confirmation only for the matching sandbox SSH notice', () => {
  expect(bar(ssh)).toContain('Restart Sandbox…')
  expect(bar(ssh)).toContain('aria-haspopup="dialog"')
  expect(bar(ssh)).not.toContain('disabled=""')
  for (const view of [
    { ...topic, nodeId: 'another-node' },
    { ...topic, topic: { ...topic.topic, id: 'another-topic' } },
  ])
    expect(bar(ssh, view)).not.toContain('Restart Sandbox…')
})

it('disables recovery mutations for offline, archived, stopped, busy, or unbound topics', () => {
  for (const view of [
    { ...topic, nodeAway: true },
    { ...topic, archived: true },
    { ...topic, stopped: true },
    { ...topic, lifecycle: { state: 'stopped' as const, revision: 2, generation: 1 } },
    { ...topic, lifecycle: { state: 'preparing' as const, revision: 1, generation: 1 } },
  ])
    expect(bar(ssh, view)).toContain('disabled=""')
  expect(bar(ssh, topic, null)).toContain('disabled=""')
})

it('offers node login recovery without topic controls, including operator-defined providers', () => {
  for (const key of [
    'grant-unavailable:anthropic',
    'grant-unavailable:custom-provider',
    'grant-write-failed:anthropic',
    'grant-write-failed:custom-provider',
  ]) {
    const markup = renderToStaticMarkup(
      createElement(NoticeBar, {
        notices: [{ ...login, key }],
        onDismiss: () => {},
      }),
    )
    expect(markup).toContain('Login recovery…')
    expect(markup).not.toContain('disabled=""')
  }
})

it('keeps write recovery available after the independent read notice recovers', () => {
  const write = { ...login, id: 'write-failed', key: 'grant-write-failed:anthropic' }
  const render = (notices: NoticeView[]) =>
    renderToStaticMarkup(createElement(NoticeBar, { notices, onDismiss: () => {} }))
  expect(render([login, write]).match(/Login recovery…/g)).toHaveLength(2)
  const recoveredRead = render([write])
  expect(recoveredRead).toContain('data-notice-key="grant-write-failed:anthropic"')
  expect(recoveredRead).not.toContain('data-notice-key="grant-unavailable:anthropic"')
  expect(recoveredRead.match(/Login recovery…/g)).toHaveLength(1)
  expect(render([])).toBe('')
})

it('does not infer actions from error text, unknown keys, or the wrong scope', () => {
  for (const notice of [
    { ...ssh, key: 'unknown' },
    { ...ssh, source: 'custom' },
    { ...ssh, topicId: undefined },
    { ...login, key: 'grant-unavailable:' },
    { ...login, key: 'grant-write-failed:' },
    { ...login, key: 'other:grant-write-failed:anthropic' },
    { ...login, key: 'grant-write-failed:anthropic', source: 'custom' },
    { ...login, topicId: topic.topic.id },
    { ...one('unknown'), detail: 'SSH agent bridge ended: grant-unavailable:anthropic' },
  ]) {
    const markup = bar(notice)
    expect(markup).not.toContain('Restart Sandbox…')
    expect(markup).not.toContain('recovery…')
    expect(markup).toContain('Dismiss:')
  }
})
