import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { poll } from './poll.ts'

/**
 * The loop, on a clock the test owns.
 *
 * Fake timers rather than short real waits, because what is being asserted is
 * mostly an absence — that a second round did *not* start while the first was
 * still going — and an absence checked against a real clock is only ever
 * evidence that the machine was busy. Vitest's async timer advance drains the
 * microtask queue as it goes, so a round that resolves is finished by the time
 * the next tick is due.
 */

/** A round whose finish the test decides, counting the ones that started. */
function rounds() {
  const finish: (() => void)[] = []
  let started = 0

  return {
    get started() {
      return started
    },
    /** Let the oldest unfinished round finish. */
    async finishOne() {
      const settle = finish.shift()
      expect(settle, 'a round to finish').toBeDefined()
      settle?.()
      // The `finally` that schedules the next round is a microtask behind the
      // round's own promise.
      await vi.advanceTimersByTimeAsync(0)
    },
    round: () => {
      started += 1

      return new Promise<void>((resolve) => finish.push(resolve))
    },
  }
}

describe('poll', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  it('runs a round straight away', () => {
    const work = rounds()
    const stop = poll(work.round, 1000)

    expect(work.started).toBe(1)
    stop()
  })

  it('does not start a round while the last one is still running', async () => {
    const work = rounds()
    const stop = poll(work.round, 1000)
    expect(work.started).toBe(1)

    // Five cadences' worth of clock with the first round still in flight. An
    // interval would have started five more.
    await vi.advanceTimersByTimeAsync(5000)

    expect(work.started).toBe(1)
    stop()
  })

  it('starts the next round a cadence after the last one finished', async () => {
    const work = rounds()
    const stop = poll(work.round, 1000)

    // A round that takes three cadences to answer.
    await vi.advanceTimersByTimeAsync(3000)
    await work.finishOne()
    expect(work.started).toBe(1)

    // Measured from the finish, not from the start: a whole cadence later.
    await vi.advanceTimersByTimeAsync(999)
    expect(work.started).toBe(1)
    await vi.advanceTimersByTimeAsync(1)
    expect(work.started).toBe(2)

    stop()
  })

  it('stops, and schedules nothing after it is stopped', async () => {
    const work = rounds()
    const stop = poll(work.round, 1000)

    await work.finishOne()
    await vi.advanceTimersByTimeAsync(1000)
    expect(work.started).toBe(2)

    stop()
    await work.finishOne()
    await vi.advanceTimersByTimeAsync(10_000)

    expect(work.started).toBe(2)
  })

  it('keeps a cadence of its own when every round is instant', async () => {
    let started = 0
    const stop = poll(() => {
      started += 1

      return Promise.resolve()
    }, 1000)

    await vi.advanceTimersByTimeAsync(2000)

    // One at the start and one per cadence, and no round that a finished one
    // caused to run early.
    expect(started).toBe(3)
    stop()
  })
})
