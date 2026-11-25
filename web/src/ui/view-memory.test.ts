// @vitest-environment jsdom
import { afterEach, expect, it } from 'vitest'

import { rememberScroll, rememberView, storedScroll, storedView } from './view-memory.ts'

/**
 * The view memory: what one origin, and so one desktop profile, keeps of where
 * the operator was. Whether each value still names something is the screen's
 * question; this is only what survives a load.
 */

afterEach(() => localStorage.clear())

it('remembers each field, keeps the others, and forgets one set to undefined', () => {
  expect(storedView()).toEqual({})

  rememberView({ screen: 'fleet', address: 'fleet?machineId=machine' })
  rememberView({
    selection: { nodeId: 'nod_1', topicId: 'tpc_1' },
    pane: { kind: 'terminal', topicId: 'tpc_1', terminalId: 'trm_1' },
  })
  expect(storedView()).toEqual({
    screen: 'fleet',
    address: 'fleet?machineId=machine',
    selection: { nodeId: 'nod_1', topicId: 'tpc_1' },
    pane: { kind: 'terminal', topicId: 'tpc_1', terminalId: 'trm_1' },
  })

  rememberView({ screen: 'nodes', address: undefined, pane: undefined })
  expect(storedView()).toEqual({
    screen: 'nodes',
    selection: { nodeId: 'nod_1', topicId: 'tpc_1' },
  })
})

it('drops what it cannot read, field by field', () => {
  localStorage.setItem(
    'distributed.view',
    JSON.stringify({
      screen: 'settings',
      project: 7,
      selection: { nodeId: 'nod_1' },
      pane: { kind: 'terminal', topicId: 'tpc_1' },
    }),
  )
  expect(storedView()).toEqual({ screen: 'settings' })

  localStorage.setItem('distributed.view', 'not json')
  expect(storedView()).toEqual({})
  localStorage.setItem('distributed.view', 'null')
  expect(storedView()).toEqual({})
})

it('reads every pane kind back as written', () => {
  const panes = [
    { kind: 'terminal', topicId: 'tpc_1', terminalId: 'trm_1' },
    { kind: 'file', topicId: 'tpc_1', path: '/work/notes.md' },
    { kind: 'browser', topicId: 'tpc_1' },
  ] as const
  for (const pane of panes) {
    rememberView({ pane })
    expect(storedView().pane).toEqual(pane)
  }
})

it('keeps a list offset, and the top as no entry', () => {
  expect(storedScroll('topics')).toBe(0)

  rememberScroll('topics', 240.6)
  expect(storedScroll('topics')).toBe(241)
  expect(localStorage.getItem('distributed.scroll.topics')).toBe('241')

  rememberScroll('topics', 0)
  expect(localStorage.getItem('distributed.scroll.topics')).toBeNull()

  localStorage.setItem('distributed.scroll.topics', 'NaN')
  expect(storedScroll('topics')).toBe(0)
})
