import { describe, expect, it } from 'vitest'

import { FILE_STATUSES } from '../api/protocol.ts'
import { statusMark, statusText } from './file-status.tsx'

describe('statusMark', () => {
  it('draws every status the protocol can carry', () => {
    for (const status of FILE_STATUSES) {
      const mark = statusMark(status)
      expect(mark, `${status} has no mark`).toBeDefined()
      expect(mark?.letter).toHaveLength(1)
      expect(mark?.className).not.toBe('')
      expect(mark?.label).not.toBe('')
    }
  })

  it('draws nothing for an entry git said nothing about', () => {
    expect(statusMark(undefined)).toBeUndefined()
  })

  it('gives each status its own letter and colour', () => {
    const marks = FILE_STATUSES.map((status) => statusMark(status))
    expect(new Set(marks.map((mark) => mark?.letter)).size).toBe(FILE_STATUSES.length)
    expect(new Set(marks.map((mark) => mark?.className)).size).toBe(FILE_STATUSES.length)
  })

  it('marks a conflict with the palette the hub uses for trouble', () => {
    expect(statusMark('conflicted')?.className).toBe('text-bad')
  })

  it("writes git's own letters", () => {
    expect(statusMark('modified')?.letter).toBe('M')
    expect(statusMark('added')?.letter).toBe('A')
    expect(statusMark('untracked')?.letter).toBe('?')
    expect(statusMark('conflicted')?.letter).toBe('U')
  })
})

describe('statusText', () => {
  it('names the row the status belongs to', () => {
    const mark = statusMark('modified')
    if (mark === undefined) throw new Error('modified has no mark')
    expect(statusText('app.ts', mark)).toBe('app.ts, modified')
  })
})
