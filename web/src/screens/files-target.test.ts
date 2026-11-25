import { describe, expect, it } from 'vitest'

import type { TopicView } from '../api/types.ts'
import { filesTarget } from './files-target.ts'

function view(overrides: Partial<TopicView> = {}): TopicView {
  return {
    nodeId: 'nod_1',
    nodeName: 'laptop',
    topic: {
      id: 'tpc_1',
      name: 'the refactor',
      repo: 'acme/payments-api',
      dir: '/srv/work',
      createdAt: '2026-09-03T12:00:00Z',
    },
    archived: false,
    stopped: false,
    ...overrides,
  }
}

describe('what the rail browses', () => {
  it('roots at the topic’s own directory, and names the topic there too', () => {
    expect(filesTarget(view())).toEqual({
      nodeId: 'nod_1',
      root: '/srv/work',
      topic: { id: 'tpc_1' },
    })
  })

  it('has nothing to browse without a topic, or for a topic with no directory', () => {
    expect(filesTarget(undefined)).toBeUndefined()
    expect(filesTarget(view({ topic: { ...view().topic, dir: '' } }))).toBeUndefined()
  })
})
