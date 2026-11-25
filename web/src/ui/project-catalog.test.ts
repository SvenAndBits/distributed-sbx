import { describe, expect, it } from 'vitest'

import { catalogAnswerScope, catalogRetryDelay } from './project-catalog.ts'

describe('catalogAnswerScope', () => {
  it('rejects an answer from an account effect that was replaced', () => {
    expect(catalogAnswerScope(false, 2, 2)).toBe('discard')
  })

  it('keeps repositories but rejects operator-owned fields after a mutation', () => {
    expect(catalogAnswerScope(true, 2, 3)).toBe('repositories')
  })

  it('accepts every field for the current account and revision', () => {
    expect(catalogAnswerScope(true, 3, 3)).toBe('all')
  })
})

describe('catalogRetryDelay', () => {
  it('retries an initial failure without hammering after stale data exists', () => {
    expect(catalogRetryDelay(false, 2_000, 300_000)).toBe(2_000)
    expect(catalogRetryDelay(true, 2_000, 300_000)).toBe(300_000)
  })
})
