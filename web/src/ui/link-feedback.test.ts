import { describe, expect, it, vi } from 'vitest'
import { type LinkFeedback, linkFeedback } from './link-feedback.ts'
import { loopbackTarget } from './relay.ts'

const modified = { ctrlKey: true, metaKey: false }
const local = 'http://localhost:3000/preview'
const isRelay = (href: string) => loopbackTarget(href) !== undefined

function pending() {
  let resolve!: () => void
  let reject!: (reason: Error) => void
  const promise = new Promise<void>((yes, no) => {
    resolve = yes
    reject = no
  })
  return { promise, resolve, reject }
}

describe('terminal link feedback lifetime', () => {
  it.each(['success', 'error'] as const)(
    'does not resurrect a dismissed outcome when an older opening ends in %s',
    async (outcome) => {
      const report = vi.fn<(feedback: LinkFeedback | undefined) => void>()
      const links = linkFeedback(report)
      const older = pending()
      links.follow(local, modified, () => older.promise, isRelay)
      links.follow(local, modified, async () => {}, isRelay)
      await vi.waitFor(() => expect(report.mock.lastCall?.[0]?.phase).toBe('success'))
      links.dismiss()
      expect(report).toHaveBeenLastCalledWith(undefined)
      const count = report.mock.calls.length
      if (outcome === 'success') {
        older.resolve()
        await older.promise
      } else {
        older.reject(new Error('obsolete refusal'))
        await expect(older.promise).rejects.toThrow('obsolete refusal')
      }
      // Drain openAndExplain's completion after the controlled opening settles.
      await Promise.resolve()
      await Promise.resolve()
      expect(report).toHaveBeenCalledTimes(count)
      expect(report).toHaveBeenLastCalledWith(undefined)
    },
  )
  it.each(['success', 'error'] as const)(
    'keeps the latest outcome when an older attempt ends in %s',
    async (outcome) => {
      const report = vi.fn<(feedback: LinkFeedback | undefined) => void>()
      const links = linkFeedback(report)
      const older = pending()
      const newer = pending()
      links.follow(local, modified, () => older.promise, isRelay)
      links.follow(local, modified, () => newer.promise, isRelay)
      expect(report).toHaveBeenLastCalledWith({
        phase: 'progress',
        message: 'Opening topic port through relay...',
      })
      newer.reject(new Error('newest refusal'))
      await vi.waitFor(() =>
        expect(report).toHaveBeenLastCalledWith({
          phase: 'error',
          message: 'Nothing was opened: newest refusal',
        }),
      )
      const count = report.mock.calls.length
      if (outcome === 'success') older.resolve()
      else older.reject(new Error('obsolete refusal'))
      if (outcome === 'success') await older.promise
      else await expect(older.promise).rejects.toThrow('obsolete refusal')
      // Drain openAndExplain's completion after the controlled opening settles.
      await Promise.resolve()
      await Promise.resolve()
      expect(report).toHaveBeenCalledTimes(count)
    },
  )

  it('ignores completions from a disposed terminal generation without cancelling opening', async () => {
    const report = vi.fn<(feedback: LinkFeedback | undefined) => void>()
    const old = linkFeedback(report)
    const opening = pending()
    const opened = vi.fn(async () => {
      await opening.promise
    })
    old.follow(local, modified, opened, isRelay)
    old.dispose()
    const current = linkFeedback(report)
    current.follow(local, modified, async () => {}, isRelay)
    await vi.waitFor(() =>
      expect(report).toHaveBeenLastCalledWith({
        phase: 'success',
        message: 'Topic port opened through relay',
      }),
    )
    const count = report.mock.calls.length
    opening.reject(new Error('old generation'))
    await expect(opening.promise).rejects.toThrow('old generation')
    await Promise.resolve()
    await Promise.resolve()
    expect(opened).toHaveBeenCalledOnce()
    expect(report).toHaveBeenCalledTimes(count)
  })

  it('dismisses outcomes and clears obsolete errors after an ordinary external opening', async () => {
    const report = vi.fn<(feedback: LinkFeedback | undefined) => void>()
    const links = linkFeedback(report)
    links.follow(
      local,
      modified,
      async () => {
        throw new Error('blocked')
      },
      isRelay,
    )
    await vi.waitFor(() => expect(report.mock.lastCall?.[0]?.phase).toBe('error'))
    links.dismiss()
    expect(report).toHaveBeenLastCalledWith(undefined)
    links.follow(local, modified, async () => {}, isRelay)
    await vi.waitFor(() => expect(report.mock.lastCall?.[0]?.phase).toBe('success'))
    links.dismiss()
    expect(report).toHaveBeenLastCalledWith(undefined)
    links.follow(
      local,
      modified,
      async () => {
        throw new Error('blocked again')
      },
      isRelay,
    )
    await vi.waitFor(() => expect(report.mock.lastCall?.[0]?.phase).toBe('error'))
    const external = vi.fn(async () => {})
    links.follow('https://example.com/', modified, external, isRelay)
    await vi.waitFor(() => expect(report).toHaveBeenLastCalledWith(undefined))
    expect(external).toHaveBeenCalledWith('https://example.com/')
  })

  it('leaves bare clicks inert and reports unsafe links as text', async () => {
    const report = vi.fn<(feedback: LinkFeedback | undefined) => void>()
    const links = linkFeedback(report)
    const open = vi.fn(async () => {})
    links.follow('not a URL', { ctrlKey: false, metaKey: false }, open, isRelay)
    expect(open).not.toHaveBeenCalled()
    expect(report).not.toHaveBeenCalled()
    links.follow('http://user:secret@localhost/', modified, open, isRelay)
    await vi.waitFor(() =>
      expect(report.mock.lastCall?.[0]).toEqual({
        phase: 'error',
        message: 'Nothing was opened: Relay links cannot contain credentials',
      }),
    )
    expect(open).not.toHaveBeenCalled()
  })
})
