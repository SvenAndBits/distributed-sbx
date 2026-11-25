import { expect, it } from 'vitest'

import type { Overview } from '../api/types.ts'
import { rememberedAddress, restoredSelection, screenFromHash } from './routing.ts'

it('reads the screen a hash names, and leaves the rest alone', () => {
  expect(screenFromHash('#fleet', 'settings', 'hub')).toBe('fleet')
  expect(screenFromHash('#fleet?machineId=machine', 'hub', 'hub')).toBe('fleet')
  expect(screenFromHash('', 'fleet', 'hub')).toBe('hub')
  // A hash nobody here owns: the screen the operator is on stays, unless it
  // was one with an address, which that hash no longer names.
  expect(screenFromHash('', 'settings', 'hub')).toBe('settings')
  expect(screenFromHash('', 'fleet', 'hub')).toBe('hub')
})

it('restores a remembered selection only while the fleet still holds it', () => {
  const overview = {
    browserRequests: [],
    nodeNotices: {},
    unreachable: [],
    ending: [],
    topics: [
      { nodeId: 'nod_1', topic: { id: 'tpc_1' } },
      // A node that is away still lists its topics.
      { nodeId: 'nod_2', topic: { id: 'tpc_3' }, nodeAway: true },
    ],
  } as unknown as Overview

  expect(restoredSelection(overview, { nodeId: 'nod_1', topicId: 'tpc_1' })).toEqual({
    nodeId: 'nod_1',
    topicId: 'tpc_1',
  })
  expect(restoredSelection(overview, { nodeId: 'nod_2', topicId: 'tpc_3' })).toEqual({
    nodeId: 'nod_2',
    topicId: 'tpc_3',
  })
  // A deleted topic, and the same topic id on another node, select nothing.
  expect(restoredSelection(overview, { nodeId: 'nod_1', topicId: 'tpc_gone' })).toBeUndefined()
  expect(restoredSelection(overview, { nodeId: 'nod_9', topicId: 'tpc_1' })).toBeUndefined()
})

it('remembers a screen address', () => {
  expect(rememberedAddress('fleet', '#fleet?machineId=machine')).toBe('fleet?machineId=machine')
  // Another screen's address, or none, leaves this screen's bare address.
  expect(rememberedAddress('fleet', '#settings')).toBe('fleet')
  expect(rememberedAddress('fleet', '')).toBe('fleet')
})
